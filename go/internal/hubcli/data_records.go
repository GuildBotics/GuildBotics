package hubcli

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/server/ops/membergit"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/workspace"
)

type recordReader func(root, file string, data []byte) error

type recordKind struct {
	patterns []string
	read     recordReader
	upgrade  func([]byte) ([]byte, error)
}

// recordKinds describes saved state. Config files can have user-chosen names
// and use the shared config parsers. Durable state has a named reader.
var recordKinds = []recordKind{
	{patterns: []string{"config/team/members/*/identity.yml", "config/team/members/*/member.yml"}, read: func(_, file string, raw []byte) error {
		_, err := memberSettingsV7(file, raw, false)
		return err
	}},
	{patterns: []string{"local/member_git/*/checkouts/*.json", "local/member_git/*/runner-checkouts/*/*.json"},
		read: readBytes(membergit.CheckCheckout), upgrade: upgradeCheckout},
	{patterns: []string{"local/chat-receivers/*.json"}, read: readBytes(member.CheckReceiverHeartbeat)},
	{patterns: []string{"local/agent-runtime/conversations/*/*/*.json"}, read: readBytes(commands.CheckConversation)},
	{patterns: []string{"local/services/chat/*.jsonl"}, read: readBytes(integrations.CheckLocalChat)},
	{patterns: []string{"local/secrets.enc.json"}, read: readBytes(config.CheckSealedSecrets)},
	{patterns: []string{"local/secrets.json"}, read: func(_, file string, _ []byte) error {
		_, _, err := config.ReadStoreID(filepath.Dir(file))
		return err
	}},
	{patterns: []string{"config/secrets.yml"}, read: func(_, file string, _ []byte) error {
		_, err := config.ReadSecretIndex(filepath.Dir(file))
		return err
	}},
	{patterns: []string{"local/schedules/*.json"}, read: readBytes(scheduler.CheckSchedules)},
	{patterns: []string{"local/service.yml"}, read: func(root, _ string, _ []byte) error {
		_, err := scheduler.ReadSettings(root)
		return err
	}},
	{patterns: []string{observability.InteractiveTraceRecord}, read: readBytes(observability.CheckInteractiveState)},
	{patterns: []string{"local/debug.env"}, read: readBytes(checkText)},
	{patterns: []string{"state/workspace.json"}, read: func(root, _ string, _ []byte) error {
		_, _, err := workspace.ReadWorkspaceIdentity(root)
		return err
	}},
	{patterns: []string{"state/task-runs/*/result.json"}, read: func(_, _ string, data []byte) error {
		if _, err := observability.ParseRunRecord(data); err != nil {
			return err
		}
		return checkObject(data)
	}},
	{patterns: []string{"state/schema.json", "state/events/*/*/*.json", "state/sessions/*.json",
		"state/chat_state/*/*/receive_cutoff.json", "state/chat_state/*/*/channels/*.json",
		"state/chat_state/*/*/pending_events/*.json", "state/chat_state/*/*/threads/*/*.json",
		"local/chat-cache/*/*/threads/*/*.json", "state/documents/recency/*.json"}, read: readBytes(checkObject)},
	{patterns: []string{"state/documents/memory_events/*.jsonl"},
		read: readBytes(func(data []byte) error { return checkRecordLines(data, checkObject) })},
}

// Logs, generated caches, locks, work files and Git repositories have their
// own lifecycles. These paths can contain JSON/YAML that the Hub never reads
// as durable state. In particular, provider content can have arbitrary names.
var unvalidatedDirectories = []string{
	"local/agent_environment",
	"local/work", "local/member_git/*/current", "local/member_git/*/repositories", "local/member_git/*/tmp",
}

func readBytes(read func([]byte) error) recordReader {
	return func(_, _ string, data []byte) error { return read(data) }
}

func checkText(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8")
	}
	return nil
}

func matchesRecord(pattern, relative string) bool {
	matched, err := path.Match(pattern, relative)
	if err != nil {
		panic(err)
	}
	return matched
}

func checkRecords(language string, roots []string, upgrading bool) ([]recordEdit, error) {
	var edits []recordEdit
	for _, root := range roots {
		err := walkRecords(root, func(file, relative string, info fs.DirEntry) error {
			for _, pattern := range unvalidatedDirectories {
				if info.IsDir() && matchesRecord(pattern, relative) {
					return fs.SkipDir
				}
			}
			if info.IsDir() {
				return nil
			}
			edit, err := checkRecord(root, file, relative, upgrading)
			if err != nil {
				return base.RecordDecodeError(language, file, err)
			}
			if edit != nil {
				edits = append(edits, recordEdit{file: file, data: edit})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return edits, nil
}

func checkRecord(root, file, relative string, upgrading bool) ([]byte, error) {
	if strings.HasPrefix(relative, "config/roles/") {
		return nil, nil
	}
	switch relative {
	case "config/intelligences/cli_agent_filesystem_grants.yml", "local/cli_agent_filesystem_grants.yml":
		// Older workspaces may retain the files after grants were removed.
		return nil, nil
	}
	for _, kind := range recordKinds {
		for _, pattern := range kind.patterns {
			if !matchesRecord(pattern, relative) {
				continue
			}
			raw, err := readRecordFile(file)
			if err != nil {
				return nil, err
			}
			var edit []byte
			if upgrading && kind.upgrade != nil {
				edit, err = kind.upgrade(raw)
				if err != nil {
					return nil, err
				}
				if edit != nil {
					raw = edit
				}
			}
			return edit, kind.read(root, file, raw)
		}
	}
	ext := path.Ext(relative)
	if strings.HasPrefix(relative, "config/") {
		switch ext {
		case ".json", ".jsonl", ".yml", ".yaml":
			raw, err := readRecordFile(file)
			if err != nil {
				return nil, err
			}
			return nil, checkConfigRecord(raw, ext, false)
		default:
			// Commands and user-supplied resources can use other file types.
			return nil, nil
		}
	}
	name := path.Base(relative)
	switch {
	case strings.HasPrefix(relative, "state/documents/") && (name == "meta.yml" || name == "body.md"):
		raw, err := readRecordFile(file)
		if err != nil {
			return nil, err
		}
		if name == "body.md" {
			return nil, checkText(raw)
		}
		return nil, checkConfigRecord(raw, ext, true)
	case ext == ".lock", ext == ".tmp", name == ".DS_Store", name == ".gitignore", name == ".gitkeep":
		return nil, nil
	default:
		return nil, errors.New("unclassified saved record")
	}
}

func readRecordFile(file string) ([]byte, error) {
	raw, present, err := base.ReadHostFileIfPresent(file)
	if err == nil && !present {
		err = fs.ErrNotExist
	}
	return raw, err
}

func checkObject(raw []byte) error {
	var record map[string]jsontext.Value
	if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	if record == nil {
		return errors.New("expected a record object")
	}
	return checkSharedSchema(record["schema_version"])
}

func checkSharedSchema(raw jsontext.Value) error {
	if raw == nil {
		return nil
	}
	var version uint64
	if err := json.Unmarshal(raw, &version); err != nil {
		return fmt.Errorf("unsupported record schema: %s", base.DecodeReason("", err))
	}
	if version < 1 || version > base.SharedRecordSchemaVersion {
		return fmt.Errorf("unsupported record schema %d", version)
	}
	return nil
}

func checkConfigSchema(fields map[string]any) error {
	version, found := fields["schema_version"]
	if !found {
		return nil
	}
	encoded, err := json.Marshal(version)
	if err != nil {
		return err
	}
	return checkSharedSchema(encoded)
}

func checkConfigRecord(raw []byte, ext string, object bool) error {
	verify := func(line []byte) error {
		if jsontext.Value(line).Kind() == '{' {
			return checkObject(line)
		}
		var value jsontext.Value
		return json.Unmarshal(line, &value)
	}
	switch ext {
	case ".json":
		return verify(raw)
	case ".jsonl":
		return checkRecordLines(raw, verify)
	default:
		if err := checkText(raw); err != nil {
			return err
		}
		doc, err := config.ParseYAML(string(raw))
		if err != nil {
			return err
		}
		if fields, ok := doc.(map[string]any); ok {
			return checkConfigSchema(fields)
		}
		if object {
			return errors.New("expected a record mapping")
		}
		return nil
	}
}

func checkRecordLines(data []byte, read func([]byte) error) error {
	number := 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		number++
		if len(bytes.TrimSpace(line)) != 0 {
			if err := read(line); err != nil {
				return base.LineDecodeError(number, err)
			}
		}
	}
	return nil
}
