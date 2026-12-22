package clientrelease

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/clientartifact"
	"guildbotics/go/internal/protocol"
)

var windows, linux = protocol.ClientTargets[0], protocol.ClientTargets[1]

// fixtureArchive is a CI artifact of target as the client jobs pack it.
func fixtureArchive(t *testing.T, target protocol.ClientTarget, commit string, binary []byte, hash string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, file := range []struct {
		name    string
		content []byte
	}{{target.Binary, binary}, {"sha256", []byte(hash)}, {"commit", []byte(commit)}} {
		w, err := archive.Create("client-release/" + file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(file.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestArchiveVerificationRejectsWrongTargetCommitAndChecksum(t *testing.T) {
	t.Parallel()
	for _, target := range protocol.ClientTargets {
		archive := fixtureArchive(t, target, "fixture", []byte("client"), protocol.ClientDigest([]byte("client")))
		if binary, err := clientartifact.Unpack(target, archive, "fixture"); err != nil || string(binary) != "client" {
			t.Errorf("%s: %q %v", target.Triple, binary, err)
		}
		if _, err := clientartifact.Unpack(target, archive, "other"); err == nil {
			t.Errorf("%s: another commit's artifact was accepted", target.Triple)
		}
		corrupt := fixtureArchive(t, target, "fixture", []byte("tampered"), protocol.ClientDigest([]byte("client")))
		if _, err := clientartifact.Unpack(target, corrupt, "fixture"); err == nil {
			t.Errorf("%s: a binary of another checksum was accepted", target.Triple)
		}
		if _, err := clientartifact.Unpack(target, []byte("not a zip"), "fixture"); err == nil {
			t.Errorf("%s: not a zip was accepted", target.Triple)
		}
	}
	archive := fixtureArchive(t, linux, "fixture", []byte("client"), protocol.ClientDigest([]byte("client")))
	if _, err := clientartifact.Unpack(windows, archive, "fixture"); err == nil {
		t.Error("the Linux artifact was accepted for Windows")
	}
}

func TestAVersionIsPublishedOnlyWithAllVerifiedTargets(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	commit := strings.Repeat("a", 40)
	version, err := Version(commit)
	if err != nil || version != "0.1.0+"+commit {
		t.Fatalf("version %q %v", version, err)
	}
	byName := map[string]protocol.ClientTarget{}
	for _, target := range protocol.ClientTargets {
		byName[target.Artifact] = target
	}
	for _, missing := range protocol.ClientTargets {
		err := Prepare(t.Context(), data, commit, func(_ context.Context, artifact string) ([]byte, error) {
			if artifact == missing.Artifact {
				return nil, errors.New("artifact missing")
			}
			target := byName[artifact]
			return fixtureArchive(t, target, commit, []byte("client"), protocol.ClientDigest([]byte("client"))), nil
		})
		if err == nil {
			t.Fatalf("published without %s", missing.Artifact)
		}
	}
	if _, err := os.Stat(directory(data, version)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an incomplete release was written: %v", err)
	}

	fetched := 0
	err = Prepare(t.Context(), data, commit, func(_ context.Context, artifact string) ([]byte, error) {
		fetched++
		target := byName[artifact]
		return fixtureArchive(t, target, commit, []byte(artifact), protocol.ClientDigest([]byte(artifact))), nil
	})
	if err != nil || fetched != len(protocol.ClientTargets) {
		t.Fatalf("prepare: %v after %d fetches", err, fetched)
	}
	for _, target := range protocol.ClientTargets {
		if binary, err := Load(data, version, target); err != nil || string(binary) != target.Artifact {
			t.Errorf("%s: %q %v", target.Triple, binary, err)
		}
	}
	if err := Prepare(t.Context(), data, commit, func(context.Context, string) ([]byte, error) {
		t.Fatal("a complete release needs no fetch")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(directory(data, version), linux.Triple, linux.Binary)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(data, version, windows); err == nil {
		t.Error("a release missing the Linux client still serves Windows")
	}
	if _, err := Version("not-a-commit"); err == nil {
		t.Error("a version of no commit")
	}
}
