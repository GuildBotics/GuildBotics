package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

func TestTicketAttachmentRoundTripAndMemoryRedaction(t *testing.T) {
	const name = "集計 1.ps1"
	content := []byte("\xef\xbb\xbfWrite-Output '集計'\r\n")
	root := t.TempDir()
	source := filepath.Join(root, "input", name)
	dest := filepath.Join(root, "downloads")
	if err := base.AtomicWrite(source, content); err != nil {
		t.Fatal(err)
	}

	// Stand in for the Hub only. Return the name and bytes received on the wire.
	var mu sync.Mutex
	var uploaded string
	var payload []byte
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/-/guildbotics/api") {
		case "/local-api/proof":
			var ask map[string]string
			if err := json.UnmarshalRead(r.Body, &ask); err != nil {
				t.Error(err)
				return
			}
			sum := sha256.Sum256([]byte("fixture"))
			_ = json.MarshalWrite(w, map[string]string{"proof": protocol.Proof(hex.EncodeToString(sum[:]), ask["token_id"], ask["nonce"])})
		case "/member/redaction-keys":
			io.WriteString(w, `["FIXTURE_VALUE"]`)
		case "/member/plan", "/member/run":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			line, data, _ := bytes.Cut(body, []byte{'\n'})
			req, err := protocol.ReadMemberRequest(line)
			if err != nil {
				t.Error(err)
				return
			}
			if bytes.Contains(line, []byte("fixture-redaction-value")) {
				t.Error("unmasked value on the wire")
			}
			cmd, err := member.Parse(req.Arguments)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			result := protocol.MemberResult{Stdout: "{}", Metadata: map[string]any{}}
			switch {
			case strings.HasSuffix(r.URL.Path, "/plan"):
				result.Metadata["plan"] = cmd.Plan()
			case cmd.Name == "memory record":
				if cmd.Text("title") != "title ***" || req.Stdin != "body ***" {
					t.Error("missing masked title or input")
				}
			case cmd.Name == "ticket attachment upload":
				uploaded, _ = req.Data["attachment_name"].(string)
				payload = data
				if uploaded != name || !bytes.Equal(payload, content) || r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Errorf("upload: %q %q", uploaded, payload)
				}
			case cmd.Name == "ticket attachment download":
				result.Metadata["download"] = map[string]any{"destination": cmd.Text("dest"), "attachment": []string{uploaded, cmd.Text("id")}}
				result.Metadata["size"] = len(payload)
			default:
				t.Errorf("unexpected command %q", cmd.Name)
			}
			if err := protocol.WriteMemberLine(w, result); err != nil {
				t.Error(err)
			}
			if result.Metadata["download"] != nil {
				_, _ = w.Write(payload)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer hub.Close()

	port := originPort(t, hub.URL)
	data := filepath.Join(root, "data")
	lock, err := protocol.HoldLock(data, port, "en")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := base.AtomicWrite(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile), []byte("gbt_0123456789abcdef_fixture")); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.EnsureWorkspaceIdentity(t.TempDir(), root, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{base.HomeEnv: root, base.UserHomeEnv(): root, "LANG": "en"}
	env := Environment{Cwd: root, Lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok }}
	vars["FIXTURE_VALUE"] = "fixture-redaction-value"
	if code := RunMember(t.Context(), []string{"--workspace", root, "memory", "record", "--person", "alex", "--title", "title " + vars["FIXTURE_VALUE"], "--content-stdin"}, strings.NewReader("body "+vars["FIXTURE_VALUE"]), io.Discard, io.Discard, env); code != 0 {
		t.Fatalf("memory record exit %d", code)
	}
	run := func(args ...string) {
		t.Helper()
		var stderr bytes.Buffer
		args = append([]string{"--workspace", root, "ticket", "attachment"}, args...)
		if code := RunMember(t.Context(), args, nil, io.Discard, &stderr, env); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
	}
	run("upload", "--person", "alex", "--repo", "acme/demo", "--file", source)
	run("download", "--person", "ben", "--url", hub.URL+"/workspaces/acme/repos/demo/tickets/1", "--id", "atc_1", "--dest", dest)
	// Opening by name alone would miss a case change on Windows.
	files, err := os.ReadDir(dest)
	if err != nil || len(files) != 1 || files[0].Name() != name {
		t.Fatalf("downloaded files: %v %v", files, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("download: %q %v", got, err)
	}
}
