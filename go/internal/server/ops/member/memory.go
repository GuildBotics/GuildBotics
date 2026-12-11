package member

import (
	"path/filepath"
	"strconv"
	"strings"

	"guildbotics/go/internal/config"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/workspace"
)

func (s *session) memoryStore() (capability.Memory, error) {
	device, err := workspace.EnsureDeviceIdentity(s.service.Data, s.service.MachineName, s.service.Now())
	if err != nil {
		return capability.Memory{}, err
	}
	return capability.Memory{
		DecodeMetadata: config.ParseYAML, Writes: s.writes, Root: filepath.Join(s.service.Workspace, ".guildbotics", "state", "documents"),
		Person: s.person.PersonID, Device: device.DeviceID, Autonomous: s.invocation != nil && s.invocation.RunID != "",
		Mask: s.memoryMask, Now: s.service.Now,
		Audit: func(item map[string]any) {
			item["source"] = "member"
			if s.invocation != nil {
				item["run_id"], item["trace_id"] = s.invocation.RunID, s.invocation.TraceID
			}
			if recorder := s.service.Recorder; recorder != nil {
				recorder.Diagnostics(s.service.Workspace).Record(item)
			}
		},
	}, nil
}

func (s *session) memory() (answer, error) {
	m, err := s.memoryStore()
	if err != nil {
		return answer{}, err
	}
	p := s.command
	id := p.Text("id")
	scope := ""
	if p.Has("team") {
		scope = "team"
	}
	switch p.Name {
	case "memory record", "memory update":
		edit, err := s.memoryEdit()
		if err != nil {
			return answer{}, err
		}
		if p.Name == "memory record" {
			return plain(m.Record(p.Text("scope"), edit, p.Flag("policy-approved")))
		}
		return plain(m.Update(id, scope, edit, p.Flag("policy-approved")))
	case "memory get":
		return plain(m.Get(id, scope))
	case "memory touch":
		return plain(m.Touch(id, scope))
	case "memory archive", "memory promote":
		return plain(m.Move(id, scope, p.Name == "memory promote", p.Flag("policy-approved")))
	case "memory recall":
		return plain(m.Recall(p.List("query"), p.Flag("meta-only"), int(p.Integer("limit"))))
	default:
		return answer{}, capability.Refusal("cli.member.unknown_command")
	}
}

func (s *session) memoryEdit() (capability.MemoryEdit, error) {
	p := s.command
	var edit capability.MemoryEdit
	params := map[string]any{}
	for _, pair := range p.List("set") {
		key, value, ok := strings.Cut(pair, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" {
			return edit, capability.Refusal("cli.member.set_invalid")
		}
		switch strings.ToLower(value) {
		case "true", "false":
			params[key] = strings.EqualFold(value, "true")
		default:
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				params[key] = n
			} else {
				params[key] = value
			}
		}
	}
	title, err := optionalTitle(p.Optional("title"))
	if err != nil {
		return edit, err
	}
	edit = capability.MemoryEdit{
		Title: title, Summary: p.Optional("summary"), Body: s.body,
		AddKeywords: p.List("add-keyword"), RemoveKeywords: p.List("remove-keyword"),
		Kind: p.Optional("kind"), Params: params,
	}
	if p.Has("keyword") {
		words := p.List("keyword")
		edit.Keywords = &words
	}
	if p.Has("unpin") || p.Has("pin") {
		pin := p.Flag("pin") && !p.Has("unpin")
		edit.Pinned = &pin
	}
	for _, kind := range []string{"ticket", "pr", "channel", "thread"} {
		for _, url := range clean(p.List(kind)) {
			edit.Source = append(edit.Source, map[string]any{"type": kind, "url": url})
		}
	}
	return edit, nil
}
