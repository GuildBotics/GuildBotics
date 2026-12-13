package environment

import (
	"strconv"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Settle takes the command's reply, or why there is none, while the
// microVM still runs the host's processes, and is what the run answers.
type Settle func(wire.CommandReplyJson, error) (wire.CommandReplyJson, error)

func finishCommand(ended vm.Ended, err error) (wire.CommandReplyJson, error) {
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	var reply wire.CommandReplyJson
	if err := wire.Read(ended.Reply, &reply); err != nil {
		code := strconv.Itoa(ended.Code)
		if len(ended.Reply) != 0 {
			return wire.CommandReplyJson{}, &vm.Failure{Key: base.ResponseDecodeKey,
				Params: []string{"source", "command guest (exit " + code + ")", "reason", base.DecodeReason("", err)}}
		}
		return wire.CommandReplyJson{}, &vm.Failure{
			Key: "intelligences.agent_environment.runtime.no_reply", Params: []string{"code", code},
		}
	}
	return reply, nil
}

// settleBeforeStopping settles ran's reply while serve runs the host's
// processes, and only then closes stopped, which ends serve: a write the
// member window accepted before the entry ended still finishes in the
// microVM.
func settleBeforeStopping(ran func() (wire.CommandReplyJson, error), settle Settle, serve func(stopped <-chan struct{})) (wire.CommandReplyJson, error) {
	stopped, served := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		serve(stopped)
	}()
	reply, err := settle(ran())
	close(stopped)
	<-served
	return reply, err
}
