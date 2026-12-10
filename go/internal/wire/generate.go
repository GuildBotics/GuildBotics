// Package wire is the wire between GuildBotics' host and a command's isolated
// environment: the types of wire/schema, which the Python version writes from
// its own types, generated from the same roots as the Rust host's gb-wire.
//
// The generated types check required members, enums and constants, and fill
// in defaults. Free-form JSON is json.RawMessage, so a payload the host
// passes through keeps its own text. [Read] adds what the generator leaves out: it refuses members
// a closed schema does not name. [Entry] is the union the generator cannot
// express. Write with encoding/json/v2, which writes nil maps and slices as
// {} and [], as Python reads them.
package wire

//go:generate go tool go-jsonschema --tags json --disable-omitempty --disable-omitzero --capitalization ID --capitalization URL -p wire -o types_gen.go ../../../wire/schema/ResolvedGuest.json ../../../wire/schema/Entry.json ../../../wire/schema/HostTurn.json ../../../wire/schema/EvidenceResult.json ../../../wire/schema/CommandFacts.json ../../../wire/schema/CommandRequest.json ../../../wire/schema/CommandReply.json ../../../wire/schema/CliAgentExecutionResult.json ../../../wire/schema/TroubleshootingResult.json
//go:generate go run rawjson.go -- types_gen.go
