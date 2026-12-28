package member

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json/jsontext"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	chatops "guildbotics/go/internal/server/ops/chat"
)

func (s *session) chatFactory(name string) *integrations.Factory {
	settings := s.serviceConfig("chat_service")
	return integrations.NewFactory(integrations.Config{
		Workspace: s.service.Workspace,
		PersonID:  s.person.PersonID, DisplayName: s.person.Name, ChatProvider: name,
		Identities: s.service.ChatIdentities, Transport: s.service.ChatTransport, SlackBaseURL: textAt(settings, "base_url"),
	}, s.secrets)
}

// inChat reports whether the command is a chat run's.
func (s *session) inChat() bool { return s.invocation != nil && s.invocation.ChatSubject != nil }

func (s *session) chatService() (integrations.ChatService, string, error) {
	if err := s.checkAgentActive(s.person.PersonID); err != nil {
		return nil, "", err
	}
	name := strings.ToLower(textAt(s.serviceConfig("chat_service"), "name"))
	chat, err := s.chatFactory(name).ChatService()
	return chat, name, err
}

func chatImages(files []string, incoming io.Reader) ([]integrations.ChatImage, error) {
	var images []integrations.ChatImage
	for _, file := range files {
		var size uint32
		if incoming == nil || binary.Read(incoming, binary.BigEndian, &size) != nil {
			return nil, capability.Refusal("cli.member.attachment_upload_read")
		}
		if size > protocol.MaxMemberAttachment {
			return nil, capability.Refusal("cli.member.attachment_upload_size")
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(incoming, data); err != nil {
			return nil, capability.Refusal("cli.member.attachment_upload_read")
		}
		_, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || (format != "png" && format != "jpeg" && format != "gif") {
			return nil, capability.Refusal("cli.member.image_format")
		}
		images = append(images, integrations.ChatImage{Name: filepath.Base(strings.ReplaceAll(file, `\`, "/")), Data: data})
	}
	return images, nil
}

func (s *session) chat(incoming io.Reader) (answer, error) {
	p := s.command
	switch p.Name {
	case "chat updates":
		return s.chatUpdates()
	case "chat noop", "chat complete":
		return s.control()
	}
	chat, name, err := s.chatService()
	if err != nil {
		return answer{}, err
	}
	fields := map[string]any{"service": name}
	switch p.Name {
	case "chat identity":
		v, err := chat.BotIdentity(s.ctx)
		fields["user_id"], fields["display_name"], fields["person_id"] = v.UserID, v.DisplayName, s.person.PersonID
		return answer{payload: fields}, err
	case "chat resolve-channel":
		channel, _, err := chat.ResolveChannelID(s.ctx, p.Text("channel-name"))
		fields["channel_id"], fields["channel_name"] = channel, p.Text("channel-name")
		return answer{payload: fields}, err
	}
	resolveChannel := func() (string, error) {
		if channel := p.Text("channel-id"); channel != "" {
			return channel, nil
		}
		name := p.Text("channel-name")
		if name == "" {
			return "", capability.Refusal("cli.member.chat_channel_required")
		}
		id, found, err := chat.ResolveChannelID(s.ctx, name)
		if err == nil && (!found || id == "") {
			err = capability.Refusal("cli.member.chat_channel_missing", "name", name)
		}
		return id, err
	}
	var ref integrations.ChatMessageRef
	switch p.Name {
	case "chat inspect thread", "chat reply", "chat reaction add":
		if url := p.Text("message-url"); url != "" {
			ref, err = chat.ParseMessageURL(url)
		} else {
			id := p.Text("thread-id")
			if p.Name == "chat reaction add" {
				id = p.Text("message-id")
			}
			if id == "" {
				return answer{}, capability.Refusal("cli.member.chat_message_required")
			}
			ref.MessageID, ref.ThreadID = id, id
			ref.ChannelID, err = resolveChannel()
		}
	default:
		ref.ChannelID, err = resolveChannel()
	}
	if err != nil {
		return answer{}, err
	}
	fields["channel_id"] = ref.ChannelID
	switch p.Name {
	case "chat inspect channel", "chat inspect thread":
		var result integrations.ChatEventPage
		fields["channel_name"] = p.Text("channel-name")
		if p.Name == "chat inspect channel" {
			query := integrations.ChannelEventsQuery{Limit: int(p.Integer("limit"))}
			zone := time.UTC
			if s.service.LocalTime != nil {
				zone = s.service.LocalTime()
			}
			if value := p.Optional("since"); value != nil {
				query.Since, err = chatTime(*value, zone)
				if err != nil {
					return answer{}, err
				}
			}
			if value := p.Optional("until"); value != nil {
				query.Until, err = chatTime(*value, zone)
				if err != nil {
					return answer{}, err
				}
			}
			fields["mode"], fields["since"], fields["until"] = "channel", chatStamp(query.Since), chatStamp(query.Until)
			result, err = chat.ListChannelEvents(s.ctx, ref.ChannelID, query)
		} else {
			fields["mode"], fields["thread_id"] = "thread", ref.ThreadID
			result, err = chat.ListThreadEvents(s.ctx, ref.ChannelID, ref.ThreadID, p.Text("cursor"), int(p.Integer("limit")))
		}
		if err != nil {
			return answer{payload: fields}, err
		}
		events := chatEvents(result.Events)
		fields["next_cursor"], fields["messages"] = result.Cursor, events
		if s.inChat() {
			named := make([]map[string]any, len(events))
			for i, event := range events {
				named[i] = chatops.Named(chat, asObject(decodedPayload(event)), s.invocation.ParticipantLabels)
			}
			fields["messages"] = named
		}
		return answer{payload: fields}, nil
	case "chat post", "chat reply":
		images, err := chatImages(p.List("file"), incoming)
		if err != nil {
			return answer{}, err
		}
		people := map[string]string{}
		for _, person := range s.people {
			if account := s.serviceAccount(person, name); account != "" {
				people[account] = textAt(person, "person_id")
			}
		}
		text := *s.body
		if s.inChat() {
			// The numbered names go first and apart: a person who instructs
			// nothing has one besides the name the roster tells.
			numbered := maps.Clone(s.invocation.ParticipantLabels)
			maps.DeleteFunc(numbered, func(_, label string) bool { return !integrations.EphemeralLabel(label) })
			text = chat.RenderParticipantText(text, numbered)
		}
		text = chat.RenderParticipantText(text, people)
		if err := s.guard(); err != nil {
			return answer{}, err
		}
		post, err := chat.PostMessage(s.ctx, ref.ChannelID, text, ref.ThreadID, integrations.ChatPostOptions{Images: images, AfterUpload: s.guard})
		if len(images) > 0 && err != nil {
			s.recordImageFailure(err)
		}
		fields["channel_id"], fields["thread_id"], fields["message_id"] = post.ChannelID, post.ThreadID, post.MessageID
		fields["occurred_at"], fields["text"], fields["posted"] = chatStamp(post.OccurredAt), text, true
		if s.inChat() {
			fields["text"] = *s.body
		}
		return answer{payload: fields}, err
	case "chat reaction add":
		reaction := base.SemanticReaction(p.Text("reaction"))
		if err := s.guard(); err != nil {
			return answer{}, err
		}
		err := chat.AddReaction(s.ctx, ref.ChannelID, ref.MessageID, reaction)
		fields["message_id"], fields["reaction"], fields["reacted"] = ref.MessageID, reaction, true
		return answer{payload: fields}, err
	default:
		return answer{}, capability.Refusal("cli.member.unknown_command")
	}
}

func chatEvents(events []integrations.ChatEvent) []jsontext.Value {
	slices.SortStableFunc(events, func(a, b integrations.ChatEvent) int { return cmp.Compare(a.Position(), b.Position()) })
	out := make([]jsontext.Value, len(events))
	for i, event := range events {
		out[i] = event.Payload()
	}
	return out
}

func chatStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return base.FormatRFC3339Opts(t, base.FractionAuto, false)
}

func chatTime(value string, loc *time.Location) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed.UTC(), nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		wall, err := time.Parse(layout, value)
		if err != nil {
			continue
		}
		sample := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), loc)
		var earliest time.Time
		for _, nearby := range []time.Time{sample.Add(-24 * time.Hour), sample, sample.Add(24 * time.Hour)} {
			_, offset := nearby.Zone()
			candidate := wall.Add(-time.Duration(offset) * time.Second)
			back := candidate.In(loc)
			if back.Format("2006-01-02T15:04:05.999999999") == wall.Format("2006-01-02T15:04:05.999999999") &&
				(earliest.IsZero() || candidate.Before(earliest)) {
				earliest = candidate
			}
		}
		if !earliest.IsZero() {
			return earliest.UTC(), nil
		}
	}
	return time.Time{}, capability.Refusal("cli.member.time_invalid")
}
