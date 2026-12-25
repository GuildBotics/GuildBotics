package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
)

// One request of the command editor's assistant (POST /commands/author), as
// the Python version answers it (AppRuntime.author_command). The bundled
// assistants/author_command answers it, read-only, as the work of the
// editor's conversation: the request holds the editor's file and the shared
// commands, and the answer is an answer or changes to review.

const authoringCommand = "assistants/author_command"

// authoringMode is what the editor asks of the assistant.
type authoringMode string

// UnmarshalText accepts only the modes.
func (m *authoringMode) UnmarshalText(text []byte) error {
	if mode := authoringMode(text); mode != "create" && mode != "edit" {
		return fmt.Errorf("unknown mode %q", text)
	}
	*m = authoringMode(text)
	return nil
}

// authoringRequest is the editor's request.
type authoringRequest struct {
	ConversationID string                `json:"conversation_id"`
	Message        string                `json:"message"`
	Person         *string               `json:"person"`
	Mode           authoringMode         `json:"mode"`
	Command        string                `json:"command,omitzero"`
	Format         *config.CommandFormat `json:"format"`
	Content        string                `json:"content,omitzero"`
	FileID         string                `json:"file_id,omitzero"`
	Revision       string                `json:"revision,omitzero"`
}

// valid is whether the request is one: an edit names the file it edits, a
// creation names nothing yet.
func (q authoringRequest) valid() bool {
	sized := utf8.RuneCountInString(q.ConversationID) >= 1 && utf8.RuneCountInString(q.ConversationID) <= 128 && q.Message != ""
	names := []bool{strings.TrimSpace(q.Command) != "", q.Format != nil, q.FileID != "", q.Revision != ""}
	named := func(n bool) bool { return n }
	switch q.Mode {
	case "edit":
		return sized && !slices.ContainsFunc(names, func(n bool) bool { return !n })
	case "create":
		return sized && !slices.ContainsFunc(names, named) && q.Content == ""
	}
	return false
}

func (a *API) authorCommand(w http.ResponseWriter, r *http.Request) {
	var request authoringRequest
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	if !request.valid() {
		invalid(w, r, "an edit names its command, format, file and revision; a creation none")
		return
	}
	release, ok := a.Admit()
	if !ok {
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	c, ok := a.commandWorkspace(w, r)
	if !ok {
		release()
		return
	}
	if c.dir != a.Selected().Workspace {
		release()
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	available, err := availableCommands(c.roots, c.team.Language)
	if err != nil {
		release()
		refuse(w, r, commands.Defect(a.log, err, "OSError"))
		return
	}
	label := request.Command
	if label == "" {
		label = "new-command"
	}
	pipe, err := json.Marshal(authoringPipe(request, available))
	if err != nil {
		release()
		refuse(w, r, commands.Defect(a.log, err, "RuntimeError"))
		return
	}
	started, refusal := a.commands.StartWork(a.commandSetting(), protocol.RunRequest{
		Command: authoringCommand, Person: request.Person, Message: string(pipe),
	}, language(r), commands.Work{
		Source: "manual", Kind: "manual", Label: "author:" + label,
		Attributes: map[string]string{"command_authoring.conversation_id": request.ConversationID},
		PartOf:     [2]string{"command_authoring", request.ConversationID},
		Cwd:        filepath.Join(c.dir, ".guildbotics", "local", "work", "command-authoring"),
		// What the assistant says is relayed from beyond this server.
		FailedStatus: http.StatusBadGateway, FailedCode: "command_authoring_failed",
		Result: &commands.ResultType{Name: "CommandAuthoringResult", Valid: authoringResult},
	})
	if refusal != nil {
		release()
		refuse(w, r, refusal)
		return
	}
	// The turn is the server's work, as a run is: a stop that does not wait
	// refuses it, and the caller going away does not stop it.
	select {
	case <-a.Work.Cancelled():
		release()
		fail(w, r, http.StatusServiceUnavailable, "command_cancelled", nil)
		return
	default:
	}
	done := make(chan func(), 1)
	if !a.Work.Go(func(ctx context.Context) {
		defer release()
		defer func() {
			if p := recover(); p != nil {
				refusal := commands.Defect(a.log, panicked{p}, "RuntimeError")
				done <- func() { refuse(w, r, refusal) }
			}
		}()
		ran, refusal := started.Run(ctx)
		if refusal != nil {
			done <- func() { refuse(w, r, refusal) }
			return
		}
		done <- func() { reply(w, http.StatusOK, authoringAnswer(request, ran.TraceID, ran.Result)) }
	}) {
		release()
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	(<-done)()
}

// authoringChange is a change the assistant proposes.
type authoringChange struct {
	Operation string `json:"operation"`
	Command   string `json:"command"`
	Format    string `json:"format"`
	Content   string `json:"content"`
}

// authoringAnswer is the assistant's result as the editor reads it: each
// change names the file it writes, and an update the file and revision the
// editor read.
func authoringAnswer(request authoringRequest, traceID string, raw jsontext.Value) map[string]any {
	var result struct {
		Action  string            `json:"action"`
		Message string            `json:"message"`
		Changes []authoringChange `json:"changes"`
	}
	_ = json.Unmarshal(raw, &result)
	changes := []any{}
	for _, change := range result.Changes {
		extension, _ := config.CommandFormat(change.Format).Extension()
		file, revision := "", ""
		if request.Mode == "edit" && change.Operation == "update" {
			file, revision = request.FileID, request.Revision
		}
		changes = append(changes, map[string]any{"operation": change.Operation, "command": change.Command,
			"format": change.Format, "relative_path": change.Command + extension, "content": change.Content,
			"file_id": file, "expected_revision": revision})
	}
	return map[string]any{"trace_id": traceID, "message": result.Message, "action": result.Action, "changes": changes}
}

// authoringPipe is what the assistant reads: the editor's state, the
// instruction and the shared commands it may use.
func authoringPipe(request authoringRequest, available []any) map[string]any {
	var format any
	if request.Format != nil {
		format = string(*request.Format)
	}
	return map[string]any{"mode": string(request.Mode), "command": request.Command, "format": format,
		"current_content": request.Content, "instruction": request.Message, "available_commands": available}
}

// availableCommands are the shared commands as the assistant reads them:
// name, format, file and content.
func availableCommands(roots config.CommandRoots, language string) ([]any, error) {
	listed, err := roots.SharedFiles(language)
	if err != nil {
		return nil, err
	}
	available := []any{}
	for _, file := range listed["files"].([]any) {
		id, _ := file.(map[string]any)["id"].(string)
		path, err := roots.SelectedFile(id, language)
		if err != nil {
			return nil, err
		}
		if path == "" {
			continue
		}
		detail, err := roots.FileDetail(path, language)
		if err != nil {
			return nil, err
		}
		available = append(available, map[string]any{"command": detail["command"], "format": detail["format"],
			"relative_path": detail["relative_path"], "content": detail["content"]})
	}
	return available, nil
}

// authoringResult is whether value is what the assistant answers: an
// answer without changes, or one to ten changes to review.
func authoringResult(value jsontext.Value) bool {
	var result map[string]jsontext.Value
	if json.Unmarshal(value, &result) != nil || result == nil {
		return false
	}
	for key := range result {
		if key != "action" && key != "message" && key != "changes" {
			return false
		}
	}
	var message string
	if json.Unmarshal(result["message"], &message) != nil {
		return false
	}
	var changes []map[string]jsontext.Value
	if raw, ok := result["changes"]; ok && json.Unmarshal(raw, &changes) != nil {
		return false
	}
	if len(changes) > 10 {
		return false
	}
	for _, change := range changes {
		if !validChange(change) {
			return false
		}
	}
	var action string
	if json.Unmarshal(result["action"], &action) != nil {
		return false
	}
	switch action {
	case "answer":
		return len(changes) == 0
	case "propose_changes":
		return len(changes) > 0
	}
	return false
}

// validChange is whether a proposed change creates or updates a command,
// named, in a format, with content, and holds nothing else.
func validChange(change map[string]jsontext.Value) bool {
	fields := map[string]string{}
	for key, raw := range change {
		var text string
		if !slices.Contains([]string{"operation", "command", "format", "content"}, key) || json.Unmarshal(raw, &text) != nil {
			return false
		}
		fields[key] = text
	}
	_, format := config.CommandFormat(fields["format"]).Extension()
	return (fields["operation"] == "create" || fields["operation"] == "update") && fields["command"] != "" && format && fields["content"] != ""
}
