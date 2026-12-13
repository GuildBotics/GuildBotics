package environment

import (
	"errors"
	"testing"

	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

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
