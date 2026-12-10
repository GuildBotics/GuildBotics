// Package envtest stands in for the guest entry's microVM, as gb-environment's
// runtime::double does: a test is given what the entry would be and replies
// for it.
package envtest

import (
	"context"
	"errors"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/wire"
)

// Guest stands in for the microVM: it is given the entry and replies as the
// guest entry would.
type Guest func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error)

// Run calls g as a microVM runs the entry: it runs none of the host's
// processes, returns the worktree it was not given, and settles g's reply.
func (g Guest) Run(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
	if entry.Processes != nil {
		if jobs, err := entry.Processes.Take(); err == nil {
			for _, job := range jobs.Close() {
				job.Reply <- environment.GuestResult{Err: errors.New("the stand-in runs no host process")}
			}
			jobs.Done()
		}
	}
	reply, err := g(ctx, entry)
	if entry.BeginWriteBack != nil {
		entry.BeginWriteBack()
	}
	if entry.Settle != nil {
		return entry.Settle(reply, err)
	}
	return reply, err
}

// Machine is a runtime that is ready and holds the workspace's snapshot.
func (g Guest) Machine() environment.Machine { return environment.Machine{StandIn: true} }

// Request is the request the entry reads on its standard input.
func Request(entry environment.Entry) (wire.CommandRequestJson, error) {
	var request wire.CommandRequestJson
	return request, wire.Read(entry.Process.Stdin, &request)
}

// Facts are the command's facts the entry is given in GUILDBOTICS_COMMAND.
func Facts(entry environment.Entry) (wire.CommandFactsJson, error) {
	var facts wire.CommandFactsJson
	return facts, wire.Read([]byte(entry.Process.Env["GUILDBOTICS_COMMAND"]), &facts)
}
