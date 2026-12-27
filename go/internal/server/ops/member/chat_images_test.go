package member

import (
	"bytes"
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

func imageGuest(t *testing.T) (*environment.GuestProcesses, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	guest := environment.NewGuestProcesses()
	jobs, err := guest.Take()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jobs.Close(); jobs.Done() })
	go func() {
		for {
			select {
			case job, ok := <-jobs.Jobs():
				if !ok {
					return
				}
				output := vm.Output{Stdout: buf.Bytes()}
				switch job.Process.Argv[len(job.Process.Argv)-2] {
				case "bad.png":
					output.Stdout = []byte("invalid")
				case "large.png":
					output = vm.Output{Code: 2}
				}
				job.Reply <- environment.GuestResult{Output: output}
			case <-t.Context().Done():
				return
			}
		}
	}()
	return guest, buf.Bytes()
}

func TestMemberChatImagesLocal(t *testing.T) {
	s := memberFixture(t, false)
	guest, pngData := imageGuest(t)
	inv := host.Invocation{PersonID: "alex", Cwd: "/workspace", RunID: "chat-run", WorkKind: "chat", ChatSubject: &wire.ChatSubject{Service: "local", ChannelID: "general", ThreadID: "thread", EventID: "original", SelfUserID: "local-alex"}}
	startChatBatch(t, s, inv)
	post := func(file string) host.MemberResult {
		return s.Guest(t.Context(), []string{"chat", "post", "--person", "alex", "--channel-id", "general", "--content-stdin", "--file", "dir/a.png", "--file", file}, "pictures", inv, guest)
	}
	for file, key := range map[string]string{"bad.png": "image_format", "large.png": "attachment_upload_size"} {
		result := post(file)
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, base.T("en", "cli.member."+key)) {
			t.Fatal(result)
		}
	}
	if stalled := post("b.png"); stalled.ExitCode == 0 || !strings.Contains(stalled.Stderr, base.T("en", "cli.member.chat_updates.not_checked")) {
		t.Fatal(stalled)
	}
	if checked := s.Guest(t.Context(), []string{"chat", "updates", "--person", "alex"}, "", inv, guest); checked.ExitCode != 0 {
		t.Fatal(checked)
	}
	result := post("b.png")
	posted := memberObject(t, result.ExitCode, result.Stdout, result.Stderr)
	raw, err := os.ReadFile(filepath.Join(s.Workspace, ".guildbotics/local/services/chat/general.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		ID     string                   `json:"message_id"`
		Text   string                   `json:"text"`
		Images []integrations.ChatImage `json:"images"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.ID == "" || record.ID != posted["message_id"] || record.Text != "pictures" || len(record.Images) != 2 ||
		record.Images[0].Name != "a.png" || record.Images[1].Name != "b.png" || !bytes.Equal(record.Images[1].Data, pngData) {
		t.Fatal(record)
	}
}

func TestMemberChatImagesSlack(t *testing.T) {
	s := memberFixture(t, false)
	guest, pngData := imageGuest(t)
	body := strings.Repeat("画", 3000)
	var requests, posts, uploads atomic.Int32
	queue := filepath.Join(s.Workspace, ".guildbotics/state/chat_state/slack/alex/pending_events/C1.json")
	memberFile(t, queue, `{"events":[]}`)
	configureImageSlack(t, &s, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/files.getUploadURLExternal":
			name := r.FormValue("filename")
			if name == "denied.png" {
				fmt.Fprint(w, `{"ok":false,"error":"missing_scope","needed":"files:write","provided":"chat:write"}`)
				return
			}
			if r.FormValue("length") != fmt.Sprint(len(pngData)) {
				t.Error("wrong length")
			}
			fmt.Fprintf(w, `{"ok":true,"upload_url":"http://%s/raw","file_id":"%s"}`, r.Host, name[:1])
		case "/raw":
			data, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(data, pngData) || r.Header.Get("Authorization") != "" {
				t.Error("unexpected upload")
			}
			uploads.Add(1)
		case "/files.completeUploadExternal":
			var files []map[string]string
			if json.Unmarshal([]byte(r.FormValue("files")), &files) != nil || len(files) != 2 ||
				files[0]["id"] != "a" || files[1]["id"] != "b" || r.FormValue("channel_id") != "" || uploads.Load()%2 != 0 {
				t.Error("unexpected completion")
			}
			if uploads.Load() == 2 {
				if err := os.WriteFile(queue, []byte(`{"events":[{"event_id":"later","message_id":"two","thread_id":"1.0","occurred_at":"2026-05-01T00:00:02Z","author_id":"ben","text":"wait"}]}`), 0600); err != nil {
					t.Error(err)
				}
			}
			fmt.Fprint(w, `{"ok":true,"files":[{"id":"a"},{"id":"b"}]}`)
		case "/chat.postMessage":
			posts.Add(1)
			var blocks []map[string]any
			if r.FormValue("channel") != "C1" || r.FormValue("thread_ts") != "1.0" || r.FormValue("text") != body ||
				json.Unmarshal([]byte(r.FormValue("blocks")), &blocks) != nil || len(blocks) != 3 ||
				blocks[0]["type"] != "section" || blocks[1]["type"] != "image" || blocks[2]["type"] != "image" ||
				objectAt(blocks[0], "text")["text"] != body || objectAt(blocks[1], "slack_file")["id"] != "a" || objectAt(blocks[2], "slack_file")["id"] != "b" {
				t.Error("unexpected post")
			}
			fmt.Fprint(w, `{"ok":true,"ts":"2.0"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	inv := host.Invocation{PersonID: "alex", Cwd: "/workspace", RunID: "slack-run", TraceID: "slack-trace", WorkKind: "chat", ChatSubject: &wire.ChatSubject{Service: "slack", ChannelID: "C1", ThreadID: "1.0", EventID: "original", SelfUserID: "U123"}}
	startChatBatch(t, s, inv)
	if err := NewReceiverHeartbeat(s.Workspace).Save("slack", "alex", "C1", "ready", s.Now(), s.Now()); err != nil {
		t.Fatal(err)
	}
	check := func() {
		if checked := s.Guest(t.Context(), []string{"chat", "updates", "--person", "alex"}, "", inv, guest); checked.ExitCode != 0 {
			t.Fatal(checked)
		}
	}
	check()
	reply := func(file, text string) host.MemberResult {
		return s.Guest(t.Context(), []string{"chat", "reply", "--person", "alex", "--channel-id", "C1", "--thread-id", "1.0", "--content-stdin", "--file", file, "--file", "b.png"}, text, inv, guest)
	}
	tooLong := reply("a.png", body+"像")
	if tooLong.ExitCode == 0 || !strings.Contains(tooLong.Stderr, "3000") || requests.Load() != 0 {
		t.Fatalf("requests=%d, error=%s", requests.Load(), tooLong.Stderr)
	}
	s.Recorder = observability.NewRecorder(slog.New(slog.DiscardHandler))
	denied := reply("denied.png", body)
	if denied.ExitCode == 0 || !strings.Contains(denied.Stderr, "files:write") || !strings.Contains(denied.Stderr, "reinstall") || posts.Load() != 0 {
		t.Fatal(denied)
	}
	event, err := s.Recorder.Diagnostics(s.Workspace).Event(inv.TraceID, "member.command.failed")
	if err != nil || !strings.Contains(textAt(objectAt(event, "attributes"), "error.message"), "missing_scope") {
		t.Fatalf("failure event %v: %v", event, err)
	}
	if stale := reply("a.png", body); stale.ExitCode == 0 || !strings.Contains(stale.Stderr, base.T("en", "cli.member.chat_updates.new_messages")) || posts.Load() != 0 {
		t.Fatal(stale)
	}
	check()
	result := reply("a.png", body)
	posted := memberObject(t, result.ExitCode, result.Stdout, result.Stderr)
	if posted["message_id"] != "2.0" || posts.Load() != 1 {
		t.Fatal(posted)
	}
}

// configureImageSlack has serve answer what alex asks of Slack, beside who
// alex is there.
func configureImageSlack(t *testing.T, s *Service, serve http.HandlerFunc) {
	t.Helper()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth.test" {
			fmt.Fprint(w, `{"ok":true,"user_id":"U123"}`)
			return
		}
		serve(w, r)
	}))
	t.Cleanup(web.Close)
	memberFile(t, filepath.Join(s.Workspace, ".guildbotics/config/team/project.yml"), "language: en\nservices: {chat_service: {name: slack, base_url: "+web.URL+"}}\n")
	s.Keychain = &memoryKey{}
	store, err := config.NewSecretStore(base.NewSharedWrites(s.IdentityRoot, s.Workspace), config.IdentityScope, config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: s.Keychain})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(config.PersonSecretName("alex", "SLACK_BOT_TOKEN"), "fixture"); err != nil {
		t.Fatal(err)
	}
}

func TestSlackImageFailureDiagnostics(t *testing.T) {
	paths := []string{"files.getUploadURLExternal", "raw", "files.completeUploadExternal", "chat.postMessage"}
	for _, tc := range []struct {
		command    string
		stage      int
		status     int
		code, want string
	}{
		{"post", 0, 429, "ratelimited", "ratelimited"},
		{"post", 1, 200, "upload_failed", "upload_failed"},
		{"reply", 1, 403, "private-content", ""},
		{"post", 2, 200, "file_not_found", "file_not_found"},
		{"reply", 3, 200, "invalid_blocks", "invalid_blocks"},
		{"reply", 1, 0, "", "no response"},
		{"post", 0, 200, "missing_scope", "missing_scope"},
	} {
		t.Run(fmt.Sprintf("%s-%d", paths[tc.stage], tc.status), func(t *testing.T) {
			s := memberFixture(t, false)
			s.Recorder = observability.NewRecorder(slog.New(slog.DiscardHandler))
			_, data := imageGuest(t)
			var calls atomic.Int32
			configureImageSlack(t, &s, func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				if i > tc.stage || r.URL.Path != "/"+paths[i] {
					t.Error("unexpected request")
					return
				}
				if i == tc.stage {
					if tc.status == 0 {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"ok":false,"error":%q,"needed":"files:write","detail":"private-content xoxb-fixture"}`, tc.code)
					return
				}
				switch i {
				case 0:
					fmt.Fprintf(w, `{"ok":true,"upload_url":"http://%s/raw?signature=private-url","file_id":"a"}`, r.Host)
				case 1:
					fmt.Fprint(w, "OK")
				case 2:
					fmt.Fprint(w, `{"ok":true,"files":[{"id":"a"}]}`)
				}
			})
			args := []string{"chat", tc.command, "--person", "alex", "--channel-id", "C1", "--content-stdin", "--file", "a.png"}
			if tc.command == "reply" {
				args = append(args, "--thread-id", "1.0")
			}
			incoming := bytes.NewReader(append(binary.BigEndian.AppendUint32(nil, uint32(len(data))), data...))
			result := s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, InteractiveHost: "codex", InteractiveThreadKey: "images", Stdin: "private-body"}, false, incoming, nil).Result
			if result.ExitCode != 1 || calls.Load() != int32(tc.stage+1) {
				t.Fatalf("%+v calls=%d", result, calls.Load())
			}
			logs, err := os.ReadFile(filepath.Join(s.Workspace, ".guildbotics/local/run/diagnostics.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var failed string
			for line := range strings.Lines(string(logs)) {
				if decoded(t, line)["type"] == "member.command.failed" {
					failed = line
				}
			}
			stage := paths[tc.stage]
			if stage == "raw" {
				stage = "image upload"
			}
			for _, out := range []string{result.Stderr, failed} {
				if !strings.Contains(out, stage) || !strings.Contains(out, tc.want) ||
					(tc.status != 0 && !strings.Contains(out, fmt.Sprintf("HTTP %d", tc.status))) ||
					(tc.status == 0 && strings.Contains(out, "HTTP ")) ||
					strings.Contains(out, "private-") || strings.Contains(out, "xoxb-") || strings.Contains(out, "iVBOR") {
					t.Errorf("unexpected diagnostic %q", out)
				}
			}
		})
	}
}
