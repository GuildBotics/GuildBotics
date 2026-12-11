package environment

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

func TestOnlySuccessfulCommandRepliesWriteBack(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "host-file")
	type ended struct {
		ended vm.Ended
		err   error
	}
	for i, c := range []ended{
		{vm.Ended{Reply: []byte(`{"result":"ok","text_output":"done","failure":null}`)}, nil},
		{vm.Ended{Reply: []byte(`{"failure":{"command":true,"type":"CommandError","message":"failed"}}`)}, nil},
		{vm.Ended{Reply: []byte("not JSON"), Code: 1}, nil},
		{vm.Ended{Code: 1}, nil},
		{vm.Ended{}, &vm.Failure{Key: "intelligences.agent_environment.runtime.exec_failed"}},
		{vm.Ended{}, &vm.Failure{Key: "intelligences.agent_environment.runtime.reply_too_large"}},
	} {
		if err := os.WriteFile(file, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		reply, err := finishCommand(c.ended, c.err, func() error { return os.WriteFile(file, []byte("changed"), 0o600) })
		got, _ := os.ReadFile(file)
		if want := map[bool]string{true: "changed", false: "original"}[i == 0]; string(got) != want {
			t.Errorf("%d: %s", i, got)
		}
		switch i {
		case 0:
			if err != nil || reply.TextOutput != "done" {
				t.Errorf("%+v %v", reply, err)
			}
		case 1:
			if err != nil || reply.Failure.Message != "failed" {
				t.Errorf("%+v %v", reply, err)
			}
		default:
			if err == nil {
				t.Errorf("%d answered", i)
			}
		}
	}
}

func TestVMRunsHostProcessesUntilCancelledAndTimedOutRunsHaveSettled(t *testing.T) {
	t.Parallel()
	interrupted := &vm.Failure{Key: "cli.server.member_runner_interrupted"}
	timedOut := wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "AgentRuntimeError", Message: "timed out"}}
	for _, ran := range []struct {
		reply wire.CommandReplyJson
		err   error
	}{{err: interrupted}, {reply: timedOut}} {
		jobs := make(chan string)
		sent := false
		settled := errors.New("fixture settlement failure")
		_, err := settleBeforeStopping(
			func() (wire.CommandReplyJson, error) { return ran.reply, ran.err },
			func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
				if (err == nil) == (ran.err != nil) || (err == nil && reply.Failure == nil) {
					t.Errorf("%+v %v", reply, err)
				}
				// A write the member window accepted runs in the microVM
				// while the reply settles.
				jobs <- "git push"
				sent = true
				return wire.CommandReplyJson{}, settled
			},
			func(stopped <-chan struct{}) {
				for {
					select {
					case job := <-jobs:
						if job != "git push" {
							t.Errorf("%q", job)
						}
					case <-stopped:
						if !sent {
							t.Error("the guest ended before the reply settled")
						}
						return
					}
				}
			})
		if err != settled {
			t.Errorf("%v", err)
		}
	}
}
