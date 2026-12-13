package protocol

// RunRequest is what a client sends to run a command (POST /commands/run).
type RunRequest struct {
	Preflight bool     `json:"preflight,omitzero"`
	Command   string   `json:"command"`
	Args      []string `json:"args,omitzero"`
	Person    *string  `json:"person,omitzero"`
	// Message is the input the command reads as piped.
	Message string `json:"message,omitzero"`

	InputIDs []string `json:"input_ids,omitzero"`
	// ExpectedWorkspace is the workspace the caller means, which must still
	// be the selected one.
	ExpectedWorkspace           *string `json:"expected_workspace,omitzero"`
	RequestID                   *string `json:"request_id,omitzero"`
	ExpectedCommandFileID       *string `json:"expected_command_file_id,omitzero"`
	ExpectedCommandFileRevision *string `json:"expected_command_file_revision,omitzero"`
}
