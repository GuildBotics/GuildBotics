package hubcli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

func TestChatQueueUsesTheServerEnvironment(t *testing.T) {
	for _, budget := range []string{"10", ""} {
		t.Run("budget="+budget, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, "workspace")
			identity := filepath.Join(home, "identity")
			t.Setenv(base.UserHomeEnv(), home)
			t.Setenv(base.HomeEnv, filepath.Join(home, "machine"))
			t.Setenv(base.IdentityRootEnv, identity)
			t.Setenv(protocol.PortEnv, strconv.Itoa(freePort(t)))
			t.Setenv(workspace.RootEnv, root)
			t.Setenv("GUILDBOTICS_CHAT_MAX_ATTEMPTS", budget)
			if budget == "" {
				if err := os.Unsetenv("GUILDBOTICS_CHAT_MAX_ATTEMPTS"); err != nil {
					t.Fatal(err)
				}
			}
			opts, err := ServerOptions("en")
			if err != nil {
				t.Fatal(err)
			}
			opts.CodeHost = nil
			opts.Keychain = &relocationKeys{}
			opts.Announce = nil
			opts.StartServices = true
			opts.Environment = nil
			opts.Commands.HoldAwake = func() func() { return func() {} }
			opts.Commands.Guest = func(context.Context) (environment.Guest, error) {
				return envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
					return wire.CommandReplyJson{}, errors.New("fixture")
				}), nil
			}
			opts.Commands.Package, err = filepath.Abs("../../../guildbotics")
			if err != nil {
				t.Fatal(err)
			}
			choicetest.Choose(t, opts.Data, opts.Commands.Package, "codex")
			recipe := choicetest.Recipe(t, opts.Data, opts.Commands.Package)
			if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(root), recipe.Name("")), 0700); err != nil {
				t.Fatal(err)
			}
			for id, kind := range map[string]string{"owner": "human", "mira": "agent"} {
				writeFixture(t, filepath.Join(identity, ".guildbotics/config/team/members", id, "identity.yml"), "person_id: "+id+"\nname: "+id+"\nperson_type: "+kind+"\nspeaking_style: calm\n", 0600)
			}
			dir := filepath.Join(root, ".guildbotics")
			writeFixture(t, filepath.Join(root, workspaceProject), "name: Fixture\nlanguage: en\nservices: {chat_service: {name: local}}\n", 0600)
			writeFixture(t, filepath.Join(dir, "config/team/members/owner/member.yml"), "is_active: false\n", 0600)
			writeFixture(t, filepath.Join(dir, "config/team/members/mira/member.yml"), "is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C1}\n", 0600)
			writeFixture(t, filepath.Join(dir, "local/service.yml"), "scheduled: false\nroutine: false\nevent_queue: true\n", 0600)
			writeFixture(t, filepath.Join(dir, "local/services/chat/C1.jsonl"), fmt.Sprintf(`{"message_id":"M1","thread_id":"M1","author":"local-owner","text":"@local-mira hello","occurred_at":%q}`+"\n", base.FormatRFC3339(time.Now().UTC())), 0600)
			hub, err := server.Start(opts)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { held, err := hub.Serve(); held.Release(); done <- err }()
			defer func() {
				hub.Stop(true)
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			path := filepath.Join(dir, "state/chat_state/local/mira/pending_events/C1.json")
			var queue struct {
				Events []struct {
					Limit int `json:"max_attempts"`
					Count int `json:"attempt_count"`
				} `json:"events"`
			}
			branviltest.Eventually(t, "chat attempt", func() bool {
				data, err := os.ReadFile(path)
				return err == nil && json.Unmarshal(data, &queue) == nil && len(queue.Events) == 1 && queue.Events[0].Count > 0
			})
			want := 10
			if budget == "" {
				want = 5
			}
			if queue.Events[0].Limit != want {
				t.Fatalf("limit %d", queue.Events[0].Limit)
			}
		})
	}
}
