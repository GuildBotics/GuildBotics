package commands

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
)

type withSyntheticKey struct{}

func (withSyntheticKey) Read() (string, bool, error) {
	return base64.StdEncoding.EncodeToString(make([]byte, 32)), true, nil
}

func (withSyntheticKey) Create(string) error { return errors.New("fixture already has a key") }

func TestHostTurnsWaitForReleaseAndRejectDirectoriesOutsideTheWorkMount(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	service := &toollogin.Service{Data: filepath.Join(root, "data"), Keychain: withSyntheticKey{}, Log: slog.New(slog.DiscardHandler)}
	tool, _ := toollogin.Find("claude")
	doc, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "synthetic-access", "refreshToken": "synthetic-refresh", "expiresAt": time.Now().Add(time.Hour).UnixMilli(),
	}})
	err := config.SealCredentials(config.DeviceKey{MachineRoot: root, Keychain: withSyntheticKey{}},
		filepath.Join(service.Data, "agent_environment", "claude", "login.sealed"), "claude:default:claude-oauth",
		config.CredentialFiles{tool.Provision.Auth: doc})
	if err != nil {
		t.Fatal(err)
	}
	loan, err := service.OpenLoan(root, tool, "en")
	if err != nil {
		t.Fatal(err)
	}
	defer loan.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	broker := host.NewNativeBroker(ctx, host.Invocation{PersonID: "probe"},
		func(context.Context, []string, string, host.Invocation) host.MemberResult { return host.MemberResult{} }, nil)
	defer broker.Close()
	tasks := &turns{ctx: ctx, workspace: root, lang: "en", loans: map[string]*toollogin.Loan{"claude": loan},
		broker: broker, released: make(chan struct{})}
	w, err := host.OpenWindow(tasks.call, broker)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); w.Close() }()
	tasks.window = w
	tasks.prepare(&environment.Shape{
		WorkMounts: map[string]bool{"/work": true, "/work/secret": false},
		Mounts:     []vm.Mount{{Guest: "/work"}, {Guest: "/work/secret", Readonly: true}},
	})
	type answer struct {
		code int
		turn string
		err  error
	}
	call := func(ctx context.Context, op, data string) answer {
		req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/host/%s", w.Guest().Port, op), strings.NewReader(data))
		if err != nil {
			return answer{err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+w.Guest().Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return answer{err: err}
		}
		defer res.Body.Close()
		var body struct {
			Result struct {
				Grant string `json:"turn_grant"`
			}
		}
		if data, err := io.ReadAll(res.Body); err == nil {
			_ = json.Unmarshal(data, &body, json.MatchCaseInsensitiveNames(true))
		}
		return answer{code: res.StatusCode, turn: body.Result.Grant}
	}
	for _, cwd := range []string{"/workspace", "/work/secret", "/work/../elsewhere", "//work", "relative"} {
		value := call(ctx, "begin_turn", fmt.Sprintf(`{"tool":"claude","cwd":%q}`, cwd))
		if value.code != 403 {
			t.Fatalf("the turn accepted %q: %#v", cwd, value)
		}
	}
	const begin = `{"tool":"claude","cwd":"/work/sub/./dir"}`
	first := call(ctx, "begin_turn", begin)
	if first.code != 200 || first.turn == "" {
		t.Fatalf("first turn: %#v", first)
	}
	waiting, stopWaiting := context.WithCancel(ctx)
	waited := make(chan answer, 1)
	go func() { waited <- call(waiting, "begin_turn", begin) }()
	stopWaiting()
	if err := (<-waited).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter: %v", err)
	}
	next := make(chan answer, 1)
	go func() { next <- call(ctx, "begin_turn", begin) }()
	if reply := call(ctx, "end_turn", `{"turn_grant":"incorrect"}`); reply.code != 403 {
		t.Fatalf("an invalid grant ended the current turn: %#v", reply)
	}
	if ended := call(ctx, "end_turn", fmt.Sprintf(`{"turn_grant":%q}`, first.turn)); ended.code != 200 {
		t.Fatalf("end: %#v", ended)
	}
	second := <-next
	if second.code != 200 || second.turn == first.turn || second.turn == "" {
		t.Fatalf("next turn: %#v", second)
	}
	if ended := call(ctx, "end_turn", fmt.Sprintf(`{"turn_grant":%q}`, second.turn)); ended.code != 200 {
		t.Fatalf("second end: %#v", ended)
	}
}

func TestInferenceAcquisitionWaitsForTheOldestRequestInTheModelWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		windows := rateWindows{calls: make(map[string][]time.Time)}
		before := time.Now()
		if !windows.acquire(t.Context(), "fixture-model", 1) || !windows.acquire(t.Context(), "different-model", 1) ||
			time.Since(before) != 0 {
			t.Fatal("first calls were throttled")
		}
		if !windows.acquire(t.Context(), "fixture-model", 1) || time.Since(before) != time.Minute {
			t.Fatal("the next request did not wait one sliding window")
		}
	})
}
