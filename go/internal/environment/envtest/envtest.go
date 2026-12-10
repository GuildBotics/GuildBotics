// Package envtest stands in for the guest entry's microVM, as gb-environment's
// runtime::double does: a test is given what the entry would be and replies
// for it.
package envtest

import (
	"context"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/wire"
)

// Guest stands in for the microVM: it is given the entry and replies as the
// guest entry would.
type Guest func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error)

// Run calls g.
func (g Guest) Run(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
	return g(ctx, entry)
}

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
