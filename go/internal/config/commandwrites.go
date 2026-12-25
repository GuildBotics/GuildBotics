package config

import (
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
)

// Changes to the shared command files, as the Python version's
// CommandFileService makes them (app_api/command_files.py): only the
// effective shared files are changed, a change names the revision it read,
// and a new file must be what its name runs. A draft is saved whether it is
// a valid command or not; a change an AI proposed must be one.

// MaxCommandFileBytes is the most a command file may hold.
const MaxCommandFileBytes = 1_048_576

// Refused is a change refused, as the screens are told it: the status, the
// code, the sentence (app_api.errors.<Key> with Params, name and value in
// turn, unless Reason is already written) and its context.
type Refused struct {
	Status  int
	Code    string
	Key     string
	Params  []string
	Reason  string
	Context map[string]any
}

func (r *Refused) Error() string { return r.Code }

func refusedChange(status int, code, key string, params ...string) *Refused {
	return &Refused{Status: status, Code: code, Key: key, Params: params, Context: map[string]any{}}
}

func (r *Refused) with(context map[string]any) *Refused {
	r.Context = context
	return r
}

// TooLarge is a file over MaxCommandFileBytes, refused before anything is
// written.
func TooLarge() *Refused {
	return refusedChange(413, "command_file_too_large", "command_file_too_large").
		with(map[string]any{"max_bytes": strconv.Itoa(MaxCommandFileBytes)})
}

// CommandFormat is a format a command file is written in.
type CommandFormat string

const (
	FormatMarkdown CommandFormat = "markdown"
	FormatPython   CommandFormat = "python"
	FormatShell    CommandFormat = "shell"
	FormatYAML     CommandFormat = "yaml"
)

// UnmarshalText accepts only the formats.
func (f *CommandFormat) UnmarshalText(text []byte) error {
	if _, ok := CommandFormat(text).Extension(); !ok {
		return fmt.Errorf("unknown format %q", text)
	}
	*f = CommandFormat(text)
	return nil
}

// Extension is the extension a file of the format has, with its dot.
func (f CommandFormat) Extension() (string, bool) {
	switch f {
	case FormatMarkdown:
		return ".md", true
	case FormatPython:
		return ".py", true
	case FormatShell:
		return ".sh", true
	case FormatYAML:
		return ".yaml", true
	}
	return "", false
}

func (f CommandFormat) extension() string {
	extension, _ := f.Extension()
	return extension
}

// initial is what a new file of the format starts with.
func (f CommandFormat) initial() string {
	switch f {
	case FormatMarkdown:
		return "---\nname: New command\nbrain: none\ninputs:\n  message: hidden\n---\nTODO\n"
	case FormatPython:
		return "COMMAND_METADATA = {\"inputs\": {\"message\": \"hidden\"}}\n\n\ndef main(context) -> str:\n    return \"\"\n"
	case FormatShell:
		return "#!/usr/bin/env bash\nset -euo pipefail\n"
	}
	return "commands: []\n"
}

// ChangeOperation is what a change does.
type ChangeOperation string

const (
	OperationCreate ChangeOperation = "create"
	OperationUpdate ChangeOperation = "update"
)

// UnmarshalText accepts only the operations.
func (o *ChangeOperation) UnmarshalText(text []byte) error {
	if operation := ChangeOperation(text); operation != OperationCreate && operation != OperationUpdate {
		return fmt.Errorf("unknown operation %q", text)
	}
	*o = ChangeOperation(text)
	return nil
}

// Change is a change an AI proposed, as the screen sends it back reviewed.
type Change struct {
	Operation        ChangeOperation `json:"operation"`
	Command          string          `json:"command"`
	Format           CommandFormat   `json:"format"`
	RelativePath     string          `json:"relative_path"`
	Content          string          `json:"content"`
	FileID           string          `json:"file_id,omitzero"`
	ExpectedRevision string          `json:"expected_revision,omitzero"`
}

// ShadowSource is where the file the command runs comes from, beside the
// shared one it was meant to be: a template, a member's own, or the
// workspace's ("" for none).
func (r CommandRoots) ShadowSource(path string) string {
	switch {
	case path != "" && pathWithin(path, r.Templates):
		return "template"
	case path != "" && !pathWithin(path, r.shared()):
		return "member"
	}
	return "workspace"
}

// CreateFile creates the shared command command in format, with content
// (nil for what a new file of the format starts with).
func (r CommandRoots) CreateFile(w *base.Writer, command string, format CommandFormat, content *string, language string) (map[string]any, error) {
	target, err := r.prospective(command, format, language)
	if err != nil {
		return nil, err
	}
	text := format.initial()
	if content != nil {
		text = *content
	}
	if err := checkCommandContent(text); err != nil {
		return nil, err
	}
	if err := w.WriteMode(target, []byte(text), newCommandMode(format)); err != nil {
		return nil, err
	}
	return r.FileDetail(target, language)
}

// UpdateFile replaces the shared file id, if it is still the revision
// expected.
func (r CommandRoots) UpdateFile(w *base.Writer, id, content, expected, language string) (map[string]any, error) {
	path, err := r.existing(id, language)
	if err != nil {
		return nil, err
	}
	if err := checkCommandContent(content); err != nil {
		return nil, err
	}
	if err := currentRevision(path, expected, "command_file_changed.reloaded"); err != nil {
		return nil, err
	}
	if err := w.WriteMode(path, []byte(content), commandMode(path)); err != nil {
		return nil, err
	}
	return r.FileDetail(path, language)
}

// DeleteFile deletes the shared file id, if it is still the revision
// expected, and lists the shared files left.
func (r CommandRoots) DeleteFile(w *base.Writer, id, expected, language string) (map[string]any, error) {
	path, err := r.existing(id, language)
	if err != nil {
		return nil, err
	}
	if err := currentRevision(path, expected, "command_file_changed.reloaded"); err != nil {
		return nil, err
	}
	if err := w.Delete(path); err != nil {
		return nil, err
	}
	return r.SharedFiles(language)
}

// ApplyChanges applies every one of the reviewed changes, or none: each is
// checked before any is written, and a write that fails puts back the ones
// written before it.
func (r CommandRoots) ApplyChanges(w *base.Writer, changes []Change, language string) (map[string]any, error) {
	commands := map[string]bool{}
	for _, change := range changes {
		command := strings.TrimSpace(change.Command)
		if commands[command] {
			return nil, refusedChange(409, "command_file_exists", "command_file_exists.duplicate", "command", change.Command)
		}
		commands[command] = true
	}
	type target struct {
		path    string
		content string
		mode    fs.FileMode
	}
	var targets []target
	destinations := map[string]bool{}
	for _, change := range changes {
		relative, err := validCommandName(change.Command)
		if err != nil {
			return nil, err
		}
		if change.RelativePath != relative+change.Format.extension() {
			return nil, refusedChange(400, "command_file_invalid_name", "command_file_invalid_name.path").
				with(map[string]any{"relative_path": change.RelativePath})
		}
		if err := checkCommandContent(change.Content); err != nil {
			return nil, err
		}
		if invalid := ValidateGeneratedSource(change.Format.extension(), change.Content); invalid != nil {
			return nil, &Refused{Status: 400, Code: invalid.Code, Key: invalid.Code, Reason: invalid.Message, Context: invalid.Context}
		}
		var t target
		if change.Operation == OperationUpdate {
			if t.path, err = r.existing(change.FileID, language); err != nil {
				return nil, err
			}
			if relative, err := relativeTo(t.path, r.shared()); err != nil {
				return nil, err
			} else if relative != change.RelativePath {
				return nil, refusedChange(409, "command_file_changed", "command_file_changed.retargeted")
			}
			if err := currentRevision(t.path, change.ExpectedRevision, "command_file_changed.proposal"); err != nil {
				return nil, err
			}
			t.mode = commandMode(t.path)
		} else {
			if t.path, err = r.prospective(change.Command, change.Format, language); err != nil {
				return nil, err
			}
			t.mode = newCommandMode(change.Format)
		}
		// The command it writes, through any link on the way: two names may
		// reach one command, in one file or in two formats of it.
		destination, err := base.ResolvedPath(t.path)
		if err != nil {
			return nil, err
		}
		if extension, has := pathExtension(destination); has {
			destination = strings.TrimSuffix(destination, "."+extension)
		}
		if destinations[destination] {
			return nil, refusedChange(409, "command_file_exists", "command_file_exists.duplicate", "command", change.Command)
		}
		destinations[destination] = true
		t.content = change.Content
		targets = append(targets, t)
	}
	type before struct {
		path    string
		data    []byte
		mode    fs.FileMode
		existed bool
	}
	var written []before
	for _, t := range targets {
		data, err := os.ReadFile(t.path)
		previous := before{path: t.path, data: data, mode: t.mode, existed: err == nil}
		if err := w.WriteMode(t.path, []byte(t.content), t.mode); err != nil {
			for i := len(written) - 1; i >= 0; i-- {
				if b := written[i]; b.existed {
					_ = w.WriteMode(b.path, b.data, b.mode)
				} else {
					_ = w.Delete(b.path)
				}
			}
			return nil, err
		}
		written = append(written, previous)
	}
	files := []any{}
	for _, t := range targets {
		detail, err := r.FileDetail(t.path, language)
		if err != nil {
			return nil, err
		}
		files = append(files, detail)
	}
	return map[string]any{"files": files}, nil
}

// existing is the effective shared file id names.
func (r CommandRoots) existing(id, language string) (string, error) {
	path, ok := r.SelectedFile(id, language)
	if !ok {
		return "", refusedChange(404, "command_file_not_found", "command_file_not_found.unknown", "file_id", id)
	}
	return path, nil
}

// prospective is where a new shared command in format is written: inside the
// shared commands of the configuration, beside no file of the same name, and
// the file the name will run.
func (r CommandRoots) prospective(command string, format CommandFormat, language string) (string, error) {
	name, err := validCommandName(command)
	if err != nil {
		return "", err
	}
	relative := name + format.extension()
	root := r.shared()
	target := under(root, relative)
	resolvedTarget, targetErr := base.ResolvedPath(target)
	resolvedRoot, rootErr := base.ResolvedPath(root)
	resolvedConfig, configErr := base.ResolvedPath(r.Config)
	if targetErr != nil || rootErr != nil || configErr != nil ||
		!pathWithin(resolvedTarget, resolvedRoot) || !pathWithin(resolvedRoot, resolvedConfig) {
		return "", refusedChange(404, "command_file_not_found", "command_file_not_found.escapes", "relative", relative)
	}
	for _, extension := range commandExtensions {
		sibling := under(root, name+extension)
		if _, err := os.Lstat(sibling); err == nil {
			found, err := relativeTo(sibling, root)
			if err != nil {
				found = sibling
			}
			return "", refusedChange(409, "command_file_exists", "command_file_exists.exists", "command", command).
				with(map[string]any{"relative_path": strings.ReplaceAll(found, `\`, "/")})
		}
	}
	runs := ""
	if candidates, err := r.Candidates(name, language, ""); err == nil {
		for _, path := range candidates {
			if path == target || isFile(path) {
				runs = path
				break
			}
		}
	}
	if runs != target {
		return "", refusedChange(409, "command_file_shadowed", "command_file_shadowed", "command", command).
			with(map[string]any{"shadow_source": r.ShadowSource(runs)})
	}
	return target, nil
}

// validCommandName is the relative name a shared command is written under,
// or why it is none: empty, absolute, with a backslash or NUL, or with an
// empty or dotted part.
func validCommandName(command string) (string, error) {
	name := strings.TrimSpace(command)
	invalid := name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00")
	for part := range strings.SplitSeq(name, "/") {
		invalid = invalid || part == "" || strings.Contains(part, ".")
	}
	if invalid {
		return "", refusedChange(400, "command_file_invalid_name", "command_file_invalid_name.value", "command", command).
			with(map[string]any{"command": command})
	}
	return name, nil
}

func checkCommandContent(content string) error {
	if strings.Contains(content, "\x00") {
		return refusedChange(400, "command_file_invalid_source", "command_file_invalid_source").
			with(map[string]any{"reason": "nul_byte"})
	}
	if len(content) > MaxCommandFileBytes {
		return TooLarge()
	}
	return nil
}

// currentRevision refuses a change to path unless it is still the revision
// expected.
func currentRevision(path, expected, key string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if now := CommandFileRevision(data); now != expected {
		return refusedChange(409, "command_file_changed", key).with(map[string]any{"current_revision": now})
	}
	return nil
}

func newCommandMode(format CommandFormat) fs.FileMode {
	if format == FormatShell {
		return 0o755
	}
	return 0o644
}

// commandMode is the mode of the file at path, its special bits included.
func commandMode(path string) fs.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0o644
	}
	return info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}
