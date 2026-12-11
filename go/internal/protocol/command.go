package protocol

import (
	"encoding/json/jsontext"
	"time"
)

// HistoryTimeout is how long the server takes to complete the history of a
// client's repository: the code host's calls and the wait for the member's
// Git lock.
const HistoryTimeout = 60 * time.Second

// RunRequest is what a client sends to run a command (POST /commands/run).
// The server reads it with unknown members refused: whether a run copies the
// client's directory is the server's own decision, never the client's.
type RunRequest struct {
	Preflight bool              `json:"preflight,omitzero"`
	Remotes   map[string]string `json:"remotes,omitzero"`
	ClientCwd *string           `json:"client_cwd,omitzero"`
	// Upload is the worktree the client sends with a copied run.
	Upload  *jsontext.Value `json:"upload,omitzero"`
	Command string          `json:"command"`
	Args    []string        `json:"args,omitzero"`
	Person  *string         `json:"person,omitzero"`
	// Message is the input the command reads as piped.
	Message  string   `json:"message,omitzero"`
	Cwd      *string  `json:"cwd,omitzero"`
	InputIDs []string `json:"input_ids,omitzero"`
	// ExpectedWorkspace is the workspace the caller means, which must still
	// be the selected one.
	ExpectedWorkspace           *string `json:"expected_workspace,omitzero"`
	RequestID                   *string `json:"request_id,omitzero"`
	ExpectedCommandFileID       *string `json:"expected_command_file_id,omitzero"`
	ExpectedCommandFileRevision *string `json:"expected_command_file_revision,omitzero"`
}
