package hubcli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/server/ops/clientrelease"
)

func (e cliEntry) server(ctx context.Context, action string, args serverArguments) int {
	var err error
	switch action {
	case "start":
		return e.serverStart(args.Start.Services)
	case "git-hook":
		return branvil.RunHook(args.GitHook.Name, os.Getenv, e.stdin, e.stderr)
	case "stop":
		err = e.serverStop(ctx, args.Stop.Force, args.Stop.Interrupt)
	case "hub-credentials":
		err = installCredentials(e.language)
	case "hub-probe":
		switch {
		case args.HubProbe.Source:
			fmt.Fprintln(e.stdout, base.SourceRoot())
		case args.HubProbe.ExitTimeout:
			fmt.Fprintln(e.stdout, int(forcedStopTimeout.Seconds()))
		default:
			code, err := e.probe(ctx, args.HubProbe.Ready, args.HubProbe.Serving)
			if err != nil {
				return e.outcome(err)
			}
			return code
		}
	case "hub-build-info":
		err = buildInfo(ctx, args.HubBuildInfo.Checkout, args.HubBuildInfo.To)
	case "hub-phase":
		data, running, err := e.running()
		if err != nil {
			return e.outcome(err)
		}
		owner, err := e.owner(ctx, data, running)
		if err != nil {
			return e.outcome(err)
		}
		phase := args.HubPhase
		body := map[string]any{"clear": phase.Clear, "subject": phase.Subject}
		if phase.Phase != nil {
			body["phase"] = *phase.Phase
		}
		if phase.Commit != nil {
			body["commit"] = *phase.Commit
		}
		err = owner.Post(ctx, "/hub-status", body, nil)
		return e.outcome(err)
	case "windows-release-key":
		err = e.windowsReleaseKey()
	case "hub-clients":
		err = e.hubClients(ctx, args.HubClients.System, args.HubClients.Previous)
	case "hub-releases":
		err = e.operation(e.hubReleases(ctx, args.HubReleases.Repo, args.HubReleases.Checkout, args.HubReleases.Since))
	case "hub-notify":
		err = e.operation(e.hubNotify(ctx, "hub_update:"+args.HubNotify.Key, args.HubNotify.Sent, args.HubNotify.Asked))
	case "hub-migration":
		var declaration migrationDeclaration
		declaration, err = embeddedMigration()
		if err == nil {
			err = printJSON(e.stdout, declaration, false)
		}
	case "hub-prune":
		err = e.hubPrune(args.HubPrune.Builds, args.HubPrune.Keep)
	case "hub-data transfer-key", "hub-data export", "hub-data import", "hub-data backup", "hub-data restore", "hub-data check", "hub-data upgrade", "hub-data reindex", "hub-data relocate":
		err = e.operation(e.hubData(ctx, strings.TrimPrefix(action, "hub-data "), *args.HubData))
	case "hub-auto-update":
		err = e.hubAutoUpdate(ctx, args.HubAutoUpdate.Checkout, args.HubAutoUpdate.Once)
	}
	return e.outcome(err)
}

func (e cliEntry) operation(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(e.sentence("hub_operation_failed", "reason", err.Error()))
}

func codeHostDirectory(env base.LookupEnv, data string) (string, error) {
	const variable = "GUILDBOTICS_CODE_HOST_DATA_DIR"
	if named, ok := env(variable); ok {
		if named == "" {
			return "", errors.New(variable + " is empty")
		}
		return named, nil
	}
	return filepath.Join(data, "code-host"), nil
}

func (e cliEntry) localOwner(ctx context.Context, data string) (string, string, error) {
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return "", "", err
	}
	return client.LocalOwner(ctx, data, port, e.language)
}

func gitOutput(ctx context.Context, checkout string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", checkout}, args...)...)
	out, err := cmd.Output()
	// Git's stderr can contain credentials from a remote.
	return strings.TrimSpace(string(out)), err
}

func (e cliEntry) hubReleases(ctx context.Context, repo, checkout, since string) error {
	var origin string
	if checkout != "" {
		var err error
		origin, err = gitOutput(ctx, checkout, "remote", "get-url", "origin")
		if err != nil {
			return errors.New("could not read checkout origin")
		}
	}
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	hub, token, err := e.localOwner(ctx, data)
	if err != nil {
		return err
	}
	releases, err := branvil.HubReleases(ctx, hub, token, repo, origin, since)
	if err != nil {
		return err
	}
	return printJSON(e.stdout, releases, false)
}

func (e cliEntry) windowsReleaseKey() error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	lock, err := base.HoldLock(filepath.Join(data, "windows-release.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	key, err := clientrelease.PublicKey(branvilvault.New(identity, filepath.Dir(data), e.keys(filepath.Dir(data), e.language)))
	if err != nil {
		return fmt.Errorf("%s: %w", base.T(e.language, "cli.server.runner_windows_key"), err)
	}
	_, err = fmt.Fprintf(e.stdout, "%x\n", []byte(key))
	return err
}

type hubNotifyResult struct {
	Sent bool `json:"sent"`
	// Stored is whether the Hub keeps the notice for the owner's screen.
	Stored bool `json:"stored"`
	// Asked is whether the Hub may have sent the notice without saying so.
	Asked bool `json:"asked"`
}

// hubNotify prints what became of the notice, also when it fails.
func (e cliEntry) hubNotify(ctx context.Context, key string, sent, asked bool) error {
	result, err := e.notifyOwner(ctx, key, sent, asked)
	return errors.Join(err, printJSON(e.stdout, result, false))
}

// notifyOwner hands the notice to the live Hub, which sends it. Without a Hub
// that takes it, it goes straight to the webhook, unless that has it already.
// Once the Hub may have taken it, only the Hub is asked, with the same key.
func (e cliEntry) notifyOwner(ctx context.Context, key string, sent, asked bool) (hubNotifyResult, error) {
	failed := hubNotifyResult{Asked: asked}
	message, err := io.ReadAll(e.stdin)
	if err != nil {
		return failed, err
	}
	data, running, err := e.running()
	if err != nil {
		return failed, err
	}
	unavailable := e.textError("not_running")
	if running != nil {
		hub, token, err := e.localOwner(ctx, data)
		if err == nil {
			err = branvil.RequestNotice(ctx, hub, token, key, string(message), sent)
			if err == nil {
				return hubNotifyResult{Sent: true, Stored: true}, nil
			}
			if !errors.Is(err, branvil.ErrHubUnavailable) {
				_, refused := errors.AsType[branvil.WebhookProblem](err)
				return hubNotifyResult{Asked: !refused}, err
			}
		}
		unavailable = err
	}
	if sent || asked {
		return failed, unavailable
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return failed, err
	}
	dir, err := codeHostDirectory(os.LookupEnv, data)
	if err != nil {
		return failed, err
	}
	vault := branvilvault.New(identity, filepath.Dir(data), e.keys(filepath.Dir(data), e.language))
	delivered, err := branvil.HubNotify(ctx, vault, dir, string(message))
	return hubNotifyResult{Sent: delivered}, err
}

type migrationDeclaration struct {
	Version uint64  `json:"manual_update_version"`
	Ticket  *string `json:"instructions"`
}

func parseMigration(raw []byte) (migrationDeclaration, error) {
	var fields map[string]jsontext.Value
	if err := base.DecodeJSON(raw, &fields); err != nil {
		return migrationDeclaration{}, base.RecordDecodeError("", "hub-update.json", err)
	}
	var out migrationDeclaration
	if raw, set := fields["manual_update_version"]; set {
		if err := base.DecodeJSON(raw, &out.Version); err != nil {
			return migrationDeclaration{}, base.RecordDecodeError("", "hub-update.json (manual_update_version)", err)
		}
	}
	if out.Version > 0 {
		if instructions, found := fields["instructions"]; found {
			if err := json.Unmarshal(instructions, &out.Ticket); err != nil {
				return migrationDeclaration{}, base.RecordDecodeError("", "hub-update.json (instructions)", err)
			}
		}
		if out.Ticket == nil {
			return migrationDeclaration{}, errors.New("manual update needs a ticket URL")
		}
		u, err := url.Parse(*out.Ticket)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
			u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(*out.Ticket, "#") {
			return migrationDeclaration{}, errors.New("manual update needs an HTTP(S) ticket URL without credentials")
		}
	}
	return out, nil
}

func embeddedMigration() (migrationDeclaration, error) {
	content, err := guildbotics.Assets.ReadFile("hub-update.json")
	if err != nil {
		return migrationDeclaration{}, err
	}
	return parseMigration(content)
}

func buildInfo(ctx context.Context, checkout, target string) error {
	git := func(args ...string) (string, error) {
		output, err := gitOutput(ctx, checkout, args...)
		if err != nil {
			//lint:ignore ST1005 Preserve the existing CLI sentence.
			return "", errors.New("Cannot read Hub build identity")
		}
		return output, nil
	}
	sha, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	subject, err := git("show", "-s", "--format=%s", sha)
	if err != nil {
		return err
	}
	tags, err := git("tag", "--list", "--points-at", sha, "--sort=-version:refname", "release/*", "preview/*", "stable/*")
	if err != nil {
		return err
	}
	var tag, remote *string
	if chosen := os.Getenv(hubTag); chosen != "" {
		if !publicTag.MatchString(chosen) {
			return errInvalidRelease
		}
		tag = &chosen
	} else if first, _, _ := strings.Cut(tags, "\n"); first != "" {
		tag = &first
	}
	remotes, err := git("remote")
	if err != nil {
		return err
	}
	if slices.Contains(strings.Split(remotes, "\n"), "origin") {
		origin, err := git("remote", "get-url", "origin")
		if err != nil {
			return err
		}
		if parsed, err := url.Parse(origin); err == nil && parsed.IsAbs() && parsed.Host != "" {
			parsed.User, parsed.RawQuery, parsed.Fragment, parsed.RawFragment, parsed.ForceQuery = nil, "", "", "", false
			origin = parsed.String()
		} else if at := strings.LastIndexByte(origin, '@'); at >= 0 {
			origin = "git@" + origin[at+1:]
		}
		remote = &origin
	}
	payload, err := json.Marshal(struct {
		SHA     string  `json:"sha"`
		Subject string  `json:"subject"`
		Tag     *string `json:"tag"`
		Remote  *string `json:"remote"`
	}{sha, subject, tag, remote})
	if err != nil {
		return err
	}
	return base.AtomicWrite(filepath.Join(target, "hub-build.json"), payload)
}

func (e cliEntry) hubPrune(builds string, keeps []string) error {
	dirs, err := os.ReadDir(builds)
	if err != nil {
		return err
	}
	failures := 0
	for _, dir := range dirs {
		if !dir.IsDir() || slices.Contains(keeps, dir.Name()) {
			continue
		}
		path := filepath.Join(builds, dir.Name())
		removed, err := base.RemoveUnusedTree(path)
		if err != nil {
			fmt.Fprintln(e.stderr, err)
			failures++
		} else if !removed {
			fmt.Fprintf(e.stderr, "%s is in use; a later update removes it.\n", path)
		}
	}
	if failures > 0 {
		return fmt.Errorf("%d builds could not be removed", failures)
	}
	return nil
}
