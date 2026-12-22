// Package clientrelease implements the clients a Hub builds and publishes
// under <data>/clients/<version>/, and serves to the clients and runners that
// update themselves to its version.
package clientrelease

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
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

func directory(data, version string) string { return filepath.Join(data, "clients", version) }

// Publish writes binary as target's client of version. Its digest, which
// marks it published, is written last.
func Publish(data, version string, target protocol.ClientTarget, binary []byte) error {
	path := filepath.Join(directory(data, version), target.Triple)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if err := base.AtomicWrite(filepath.Join(path, target.Binary), binary); err != nil {
		return err
	}
	return base.AtomicWrite(filepath.Join(path, "sha256"), []byte(protocol.ClientDigest(binary)))
}

// Withdraw removes target's client of version, if it is published.
func Withdraw(data, version string, target protocol.ClientTarget) error {
	return os.RemoveAll(filepath.Join(directory(data, version), target.Triple))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Published reports whether target's client of version is published.
func Published(data, version string, target protocol.ClientTarget) bool {
	dir := filepath.Join(directory(data, version), target.Triple)
	return isFile(filepath.Join(dir, target.Binary)) && isFile(filepath.Join(dir, "sha256"))
}

// Load is target's binary of version, verified.
func Load(data, version string, target protocol.ClientTarget) ([]byte, error) {
	dir := filepath.Join(directory(data, version), target.Triple)
	binary, err := os.ReadFile(filepath.Join(dir, target.Binary))
	if err != nil {
		return nil, err
	}
	hash, err := os.ReadFile(filepath.Join(dir, "sha256"))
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
