// Package clientrelease implements the clients a Hub publishes
// under <data>/clients/<version>/ from CI artifacts, only once verified, and
// serves to the clients and runners that update themselves to its version.
package clientrelease

import (
	"archive/zip"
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
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

// Version is the version of a client built from commit.
func Version(commit string) (string, error) {
	if len(commit) != 40 || strings.ContainsFunc(commit, func(r rune) bool {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F')
	}) {
		return "", errors.New("invalid commit")
	}
	pkg, _, _ := strings.Cut(base.BuildVersion(), "+")
	return pkg + "+" + commit, nil
}

func verify(binary []byte, expected string) error {
	if protocol.ClientDigest(binary) != expected {
		return errors.New("client sha256 mismatch")
	}
	return nil
}

// entry reads at most limit bytes of the archive's entry name.
func entry(archive *zip.Reader, name string, limit int64) ([]byte, error) {
	file, err := archive.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, limit))
}

// unpack reads only the exact entries of the distribution contract.
func unpack(target protocol.ClientTarget, archive []byte, commit string) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	built, err := entry(reader, "client-release/commit", 41)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(built)) != commit {
		return nil, errors.New("client artifact belongs to another commit")
	}
	binary, err := entry(reader, "client-release/"+target.Binary, 128<<20)
	if err != nil {
		return nil, err
	}
	hash, err := entry(reader, "client-release/sha256", 65)
	if err != nil {
		return nil, err
	}
	return binary, verify(binary, strings.TrimSpace(string(hash)))
}

func directory(data, version string) string { return filepath.Join(data, "clients", version) }

// Prepare publishes the clients built from commit, fetching each target's
// CI artifact by name, unless they are published already. Nothing is
// published until every target is verified.
func Prepare(ctx context.Context, data, commit string, fetch func(ctx context.Context, artifact string) ([]byte, error)) error {
	version, err := Version(commit)
	if err != nil {
		return err
	}
	complete := true
	for _, target := range protocol.ClientTargets {
		if _, err := Load(data, version, target); err != nil {
			complete = false
		}
	}
	if complete {
		return nil
	}
	var binaries [len(protocol.ClientTargets)][]byte
	for i, target := range protocol.ClientTargets {
		archive, err := fetch(ctx, target.Artifact)
		if err != nil {
			return err
		}
		if binaries[i], err = unpack(target, archive, commit); err != nil {
			return err
		}
	}
	return Publish(data, version, binaries)
}

// Publish writes the binaries of protocol.ClientTargets, in their order, as
// version's release. The readiness marker is written last, also when it
// replaces a Windows-only release of an older Hub.
func Publish(data, version string, binaries [len(protocol.ClientTargets)][]byte) error {
	dir := directory(data, version)
	for i, target := range protocol.ClientTargets {
		path := filepath.Join(dir, target.Triple)
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
		if err := base.AtomicWrite(filepath.Join(path, "sha256"), []byte(protocol.ClientDigest(binaries[i]))); err != nil {
			return err
		}
		if err := base.AtomicWrite(filepath.Join(path, target.Binary), binaries[i]); err != nil {
			return err
		}
	}
	return base.AtomicWrite(filepath.Join(dir, "ready"), nil)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Load is target's binary of version's release, verified; an error unless
// the release is ready and complete.
func Load(data, version string, target protocol.ClientTarget) ([]byte, error) {
	dir := directory(data, version)
	published := isFile(filepath.Join(dir, "ready"))
	for _, t := range protocol.ClientTargets {
		published = published && isFile(filepath.Join(dir, t.Triple, t.Binary)) && isFile(filepath.Join(dir, t.Triple, "sha256"))
	}
	if !published {
		return nil, errors.New("client release not published")
	}
	binary, err := os.ReadFile(filepath.Join(dir, target.Triple, target.Binary))
	if err != nil {
		return nil, err
	}
	hash, err := os.ReadFile(filepath.Join(dir, target.Triple, "sha256"))
	if err != nil {
		return nil, err
	}
	return binary, verify(binary, string(hash))
}

// Serve answers this build's client for triple, as the CLI's consent and a
// runner's token both reach it: its manifest, or with binary the
// executable. Without a published release it answers 503 with the remedy
// in language.
func Serve(w http.ResponseWriter, data, triple string, binary bool, language, nonce string, vault Vault) {
	version := base.BuildVersion()
	var target protocol.ClientTarget
	var content []byte
	err := errors.New("no such target")
	for _, t := range protocol.ClientTargets {
		if t.Triple == triple {
			target = t
			content, err = Load(data, version, t)
		}
	}
	if err != nil {
		reply(w, http.StatusServiceUnavailable, map[string]string{"message": base.T(language, "cli.server.update_unavailable")})
		return
	}
	if !binary {
		hash := protocol.ClientDigest(content)
		manifest := map[string]string{"version": version, "target": target.Triple, "sha256": hash}
		if nonce != "" && vault != nil {
			if n, err := hex.DecodeString(nonce); err != nil || len(n) != 32 || target != protocol.ClientTargets[0] {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			key, err := readKey(vault, false)
			if err != nil {
				reply(w, http.StatusServiceUnavailable, map[string]string{"message": base.T(language, "cli.server.runner_windows_key")})
				return
			}
			defer clear(key)
			manifest["signature"] = hex.EncodeToString(ed25519.Sign(key, protocol.ClientProof(nonce, version, target.Triple, hash)))
		}
		reply(w, http.StatusOK, manifest)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+target.Binary+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func reply(w http.ResponseWriter, status int, value map[string]string) {
	text, err := base.EncodeJSON(value, json.Deterministic(true))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(text)
}
