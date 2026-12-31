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

func memberTestHub(t *testing.T, root string, run func(member.Command, protocol.MemberRequest, []byte) (protocol.MemberResult, []byte)) (Environment, string) {
	t.Helper()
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
		case "/member/plan", "/member/run", "/member/git":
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
			var result protocol.MemberResult
			var payload []byte
			if strings.HasSuffix(r.URL.Path, "/plan") {
				result.Metadata = map[string]any{"plan": cmd.Plan()}
			} else {
				if len(data) != 0 && r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Error("expected binary transfer")
				}
				result, payload = run(cmd, req, data)
			}
			if err := protocol.WriteMemberLine(w, result); err != nil {
				t.Error(err)
			}
			if len(payload) != 0 {
				_, _ = w.Write(payload)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(hub.Close)

	port := originPort(t, hub.URL)
	data := filepath.Join(root, "data")
	lock, err := protocol.HoldLock(data, port, "en")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	if err := base.AtomicWrite(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile), []byte("gbt_0123456789abcdef_fixture")); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.EnsureWorkspaceIdentity(t.TempDir(), root, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{base.HomeEnv: root, base.UserHomeEnv(): root, "LANG": "en"}
	env := Environment{Cwd: root, Lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok }}
	vars["FIXTURE_VALUE"] = "fixture-redaction-value"
	return env, hub.URL
}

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
	env, url := memberTestHub(t, root, func(cmd member.Command, req protocol.MemberRequest, data []byte) (protocol.MemberResult, []byte) {
		mu.Lock()
		defer mu.Unlock()
		result := protocol.MemberResult{Stdout: "{}", Metadata: map[string]any{}}
		switch cmd.Name {
		case "memory record":
			if cmd.Text("title") != "title ***" || req.Stdin != "body ***" {
				t.Error("missing masked title or input")
			}
		case "ticket attachment upload":
			uploaded, _ = req.Data["attachment_name"].(string)
			payload = data
			if uploaded != name || !bytes.Equal(payload, content) {
				t.Errorf("upload: %q %q", uploaded, payload)
			}
		case "ticket attachment download":
			result.Metadata["download"] = map[string]any{"destination": cmd.Text("dest"), "attachment": []string{uploaded, cmd.Text("id")}}
			result.Metadata["size"] = len(payload)
			return result, payload
		default:
			t.Errorf("unexpected command %q", cmd.Name)
		}
		return result, nil
	})
	if code := RunMember(t.Context(), []string{"--workspace", root, "memory", "record", "--person", "alex", "--title", "title " + env.get("FIXTURE_VALUE"), "--content-stdin"}, strings.NewReader("body "+env.get("FIXTURE_VALUE")), io.Discard, io.Discard, env); code != 0 {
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
	run("download", "--person", "ben", "--url", url+"/workspaces/acme/repos/demo/tickets/1", "--id", "atc_1", "--dest", dest)
	// Opening by name alone would miss a case change on Windows.
	files, err := os.ReadDir(dest)
	if err != nil || len(files) != 1 || files[0].Name() != name {
		t.Fatalf("downloaded files: %v %v", files, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("download: %q %v", got, err)
	}
}

func TestMemberGitReportsCheckoutAndPushRefusal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k := gitCheckout(t, filepath.Join(root, "作業 tree"))
	gitText(t, k, "init", "-q", "-b", "main")
	gitText(t, k, "remote", "add", "origin", "https://example.test/acme/demo")
	gitText(t, k, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", "first")
	head := gitText(t, k, "rev-parse", "HEAD")
	env, _ := memberTestHub(t, root, func(_ member.Command, req protocol.MemberRequest, _ []byte) (protocol.MemberResult, []byte) {
		result := protocol.MemberResult{Stdout: "{}"}
		var err error
		switch *req.Phase {
		case protocol.MemberIdentity:
			result.Stdout = `{"user":"Fixture","email":"fixture@example.test"}`
		case protocol.MemberRecord:
			result.Stdout, err = base.CompactJSON(req.Data)
		case protocol.MemberKnown:
			result.Stdout = `{"known":["` + head + `"]}`
		case protocol.MemberPush:
			if req.Data["repo_path"] != k.root {
				t.Errorf("push checkout: %v", req.Data["repo_path"])
			}
			result = protocol.MemberResult{ExitCode: 1, Stderr: "Error: push refused\n"}
		case protocol.MemberTracking:
			result.Stdout = `{"refs":{}}`
		case protocol.MemberRelease:
		default:
			t.Errorf("unexpected phase %v", *req.Phase)
		}
		if err != nil {
			t.Error(err)
		}
		return result, nil
	})
	env.Cwd, env.Git, env.Entries = k.root, k.env.Git, k.env.Entries
	var stdout, stderr bytes.Buffer
	run := func(op string, options ...string) int {
		stdout.Reset()
		stderr.Reset()
		args := []string{"--workspace", root, "git", op, "--person", "alex", "--workspace-mode", "current", "--repo-path", "."}
		return RunMember(t.Context(), append(args, options...), strings.NewReader("message"), &stdout, &stderr, env)
	}
	if code := run("commit", "--content-stdin"); code != 0 {
		t.Fatalf("commit: %d %s", code, &stderr)
	}
	var receipt map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &receipt); err != nil || receipt["repo_path"] != k.root {
		t.Errorf("commit receipt: %s, %v", &stdout, err)
	}
	if code := run("push"); code != 1 || stderr.String() != "Error: push refused\n" || stdout.Len() != 0 {
		t.Fatalf("push: %d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
}
