package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

// Client auto-update: the forwarded Hub is checked before any command
// consumes stdin or submits work.

// Language is the language the CLI answers in: the one the shell selects,
// else the OS's.
func Language(ctx context.Context, lookup base.LookupEnv) string { return language(ctx, lookup) }

// binaryTimeout bounds the download of a client binary.
const binaryTimeout = 120 * time.Second

// PrepareUpdate is executable replaced by the Hub's client build when the
// Hub runs another version, or "" when this build goes on. The CLI's
// consent credential reads the Hub's version.
func PrepareUpdate(ctx context.Context, env Environment, executable string, stderr io.Writer) (string, error) {
	if ProtectedRunner() {
		return "", nil
	}
	return prepareWith(ctx, env, executable, stderr, func(data, language string) (*OwnerClient, error) {
		owner, _, err := cliServer(ctx, data, language, env)
		return owner, err
	})
}

// PrepareRunnerUpdate is PrepareUpdate for a serving runner, which checks
// the runner API of server with its own token, so its machine needs no CLI
// consent credential while nobody is logged in.
func PrepareRunnerUpdate(ctx context.Context, env Environment, executable, server string, token func() (string, error), stderr io.Writer) (string, error) {
	if ProtectedRunner() {
		key, err := os.ReadFile(filepath.Join(filepath.Dir(executable), "release.pub"))
		if err != nil {
			return "", err
		}
		if len(key) != ed25519.PublicKeySize {
			return "", errors.New(base.T(language(ctx, env.Lookup), "cli.server.runner_windows_key"))
		}
		env.releaseKey = key
	}
	return prepareWith(ctx, env, executable, stderr, func(_, language string) (*OwnerClient, error) {
		token, err := token()
		if err != nil {
			return nil, err
		}
		return runnerClient(server, language, token), nil
	})
}

// runnerClient is the runner API of the normalized server with a runner's
// token, which the runner sends without a proof, as it does to claim.
func runnerClient(server, language, token string) *OwnerClient {
	return &OwnerClient{http: newHTTP(), origin: server + "/api/v1/runner", token: strings.TrimSpace(token), language: language}
}

func prepareWith(ctx context.Context, env Environment, executable string, stderr io.Writer,
	client func(data, language string) (*OwnerClient, error)) (string, error) {
	if strings.HasSuffix(base.BuildVersion(), ".dev") {
		return "", nil
	}
	language := language(ctx, env.Lookup)
	data, err := base.DataDir(env.Lookup)
	if err != nil {
		return "", err
	}
	// The Hub uses its checkout build and must not perform another authentication.
	running, err := protocol.Running(data, language)
	if err != nil || running != nil {
		return "", err
	}
	owner, err := client(data, language)
	if err != nil {
		return "", err
	}
	return prepareAt(ctx, owner, executable, base.BuildVersion(), updateTarget(runtime.GOOS+"/"+runtime.GOARCH), env, stderr)
}

// updateTarget is the client build this process is, or "unsupported".
func updateTarget(platform string) string {
	switch platform {
	case "windows/amd64":
		return protocol.ClientTargets[0].Triple
	case "linux/amd64":
		return protocol.ClientTargets[1].Triple
	case "darwin/arm64":
		return protocol.ClientTargets[2].Triple
	}
	return "unsupported"
}

// serverAdvice is the Hub's own message about a release, shown as it is.
type serverAdvice struct{ message string }

func (a *serverAdvice) Error() string { return a.message }

// prepareAt replaces executable with the target's build of the version the
// owner's Hub runs, unless it runs ownVersion. env is the environment
// executable is asked its version with.
func prepareAt(ctx context.Context, owner *OwnerClient, executable, ownVersion, target string, env Environment, stderr io.Writer) (string, error) {
	if strings.HasSuffix(ownVersion, ".dev") {
		return "", nil
	}
	language := owner.language
	var health map[string]any
	if err := owner.health(ctx, &health); err != nil {
		return "", err
	}
	version, ok := health["version"].(string)
	if !ok || version == "" {
		return "", errors.New(base.T(language, "cli.server.update_invalid_version"))
	}
	if version == ownVersion {
		return "", nil
	}
	if target == "unsupported" {
		return "", errors.New(base.T(language, "cli.server.update_unsupported"))
	}
	updated, err := downloadUpdate(ctx, owner, executable, version, target, env, stderr)
	if err != nil {
		if _, advice := errors.AsType[*serverAdvice](err); !advice {
			err = errors.New(base.T(language, "cli.server.update_failed", "reason", err.Error()))
		}
	}
	return updated, err
}

func downloadUpdate(ctx context.Context, owner *OwnerClient, executable, version, target string, env Environment, stderr io.Writer) (string, error) {
	language := owner.language
	mac := target == updateTarget("darwin/arm64")
	if mac {
		// A PATH symlink must share the managed binary's signing record and lock.
		resolved, err := base.Canonicalize(executable)
		if err != nil {
			return "", err
		}
		executable = resolved
	}
	lock, err := base.HoldLock(strings.TrimSuffix(executable, filepath.Ext(executable))+".update.lock", base.SharedWriteTimeout)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	// Another caller may already have installed this version while we waited.
	if env.releaseKey == nil && installedVersion(ctx, executable, env.Entries) == version {
		return executable, nil
	}
	path := "/clients/" + target
	var manifest map[string]any
	manifestPath, nonce := path, ""
	if env.releaseKey != nil {
		nonce = hex.EncodeToString(randBytes())
		manifestPath += "?nonce=" + nonce
	}
	if err := fetch(ctx, owner, manifestPath, requestTimeout, func(body io.Reader) error {
		return json.UnmarshalRead(io.LimitReader(body, 1<<20), &manifest)
	}); err != nil {
		return "", err
	}
	if manifest["version"] != version || manifest["target"] != target {
		return "", errors.New(base.T(language, "cli.server.update_changed"))
	}
	hash, ok := manifest["sha256"].(string)
	if !ok {
		return "", errors.New(base.T(language, "cli.server.update_missing_hash"))
	}
	if env.releaseKey != nil {
		signed, _ := manifest["signature"].(string)
		signature, err := hex.DecodeString(signed)
		if err != nil || len(env.releaseKey) != ed25519.PublicKeySize || !ed25519.Verify(env.releaseKey, protocol.ClientProof(nonce, version, target, hash), signature) {
			return "", errors.New(base.T(language, "cli.server.runner_windows_key"))
		}
	}
	var binary []byte
	if err := fetch(ctx, owner, path+"/binary", binaryTimeout, func(body io.Reader) (err error) {
		binary, err = io.ReadAll(io.LimitReader(body, (128<<20)+1))
		return err
	}); err != nil {
		return "", err
	}
	if len(binary) > 128<<20 || protocol.ClientDigest(binary) != hash {
		return "", errors.New(base.T(language, "cli.server.update_hash_mismatch"))
	}
	if env.releaseKey != nil {
		// The supervisor atomically promotes this candidate after the worker
		// has exited. Never run the normal installer from the privileged task.
		candidate := executable + ".next.exe"
		if err := base.AtomicWriteMode(candidate, binary, 0755); err != nil {
			return "", err
		}
		probe, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		if installedVersion(probe, candidate, env.Entries) != version {
			return "", errors.Join(errors.New(base.T(language, "cli.server.update_invalid_version")), os.Remove(candidate))
		}
		return candidate, nil
	}
	if mac {
		err = env.writeMacCLI(ctx, executable, binary, "", language)
	} else {
		err = replaceExecutable(executable, binary)
	}
	if err != nil {
		return "", err
	}
	if _, err := io.WriteString(stderr, base.T(language, "cli.server.update_installed", "version", version)+"\n"); err != nil {
		return "", err
	}
	return executable, nil
}

// installedVersion is what executable says its version is, "" when it
// cannot say.
func installedVersion(ctx context.Context, executable string, entries []string) string {
	if !filepath.IsAbs(executable) {
		return ""
	}
	var stdout bytes.Buffer
	cmd := base.Command(ctx, executable, []string{"version"}, append([]string{}, entries...), filepath.Dir(executable))
	cmd.Stdout = &stdout
	if cmd.Run() != nil {
		return ""
	}
	return strings.TrimSpace(base.UTF8Lossy(stdout.Bytes()))
}

// fetch reads the owner's path within limit; a refusal with a message is
// the Hub's advice.
func fetch(ctx context.Context, owner *OwnerClient, path string, limit time.Duration, read func(io.Reader) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	res, err := owner.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return withoutURL(err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var answer struct {
			Message string `json:"message"`
		}
		if json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &answer) == nil && strings.TrimSpace(answer.Message) != "" {
			return &serverAdvice{answer.Message}
		}
		return errors.New("HTTP " + res.Status)
	}
	return read(res.Body)
}

// oldPrefix starts the names Windows keeps a replaced running image under.
func oldPrefix(path string) string { return filepath.Base(path) + ".old-" }

// cleanupOld removes the images of path an earlier update kept, which no
// process runs any more; one still running stays.
func cleanupOld(path string) error {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), oldPrefix(path)) && entry.Type().IsRegular() {
			_ = os.Remove(filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}
	return nil
}

// replaceExecutable writes binary as path. Windows cannot overwrite a
// running image: it moves to a unique old name, kept until every process
// using it exits, and comes back when the write fails.
func replaceExecutable(path string, binary []byte) error {
	if runtime.GOOS != "windows" {
		return base.AtomicWriteMode(path, binary, 0o755)
	}
	if err := cleanupOld(path); err != nil {
		return err
	}
	reserved, err := os.CreateTemp(filepath.Dir(path), oldPrefix(path)+"*")
	if err != nil {
		return err
	}
	old := reserved.Name()
	if err := reserved.Close(); err != nil {
		return err
	}
	if err := os.Remove(old); err != nil {
		return err
	}
	if err := os.Rename(path, old); err != nil {
		return err
	}
	if err := base.AtomicWrite(path, binary); err != nil {
		if restore := os.Rename(old, path); restore != nil {
			return restore
		}
		return err
	}
	return nil
}
