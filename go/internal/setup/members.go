package setup

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

const AvatarLimit = 4 << 20
const membersDir = "team/members"
const SlackBotToken = "SLACK_BOT_TOKEN"
const SlackAppToken = "SLACK_APP_TOKEN"

var avatarSuffixes = []string{".png", ".jpg", ".jpeg", ".gif", ".webp"}
var slackChannel = regexp.MustCompile("^[CGD][A-Z0-9]{8,}$")

func IsSlackChannelID(name string) bool { return slackChannel.MatchString(name) }

func memberPath(id, file string) string { return membersDir + "/" + id + "/" + file + ".yml" }
func personNotFound() error             { return &Refusal{Code: "person_not_found", Key: "setup.person_not_found"} }

type MemberForm struct {
	ID            string                    `json:"person_id"`
	Name          string                    `json:"person_name"`
	Type          *string                   `json:"person_type"`
	Active        *bool                     `json:"is_active"`
	GitEmail      string                    `json:"git_email,omitzero"`
	SpeakingStyle string                    `json:"speaking_style,omitzero"`
	Accounts      map[string]map[string]any `json:"accounts,omitzero"`
	Channels      []string                  `json:"chat_channels,omitzero"`
	Policies      map[string]string         `json:"chat_channel_participation,omitzero"`
	Routine       []string                  `json:"routine_commands,omitzero"`
	Schedules     []TaskSchedule            `json:"task_schedules,omitzero"`
}

type TaskSchedule struct {
	Command   string   `json:"command"`
	Schedules []string `json:"schedules,omitzero"`
}

func trimList(list []string) []string {
	result := []string{}
	for _, value := range list {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

func (s TaskSchedule) checked() (TaskSchedule, error) {
	s.Command = strings.TrimSpace(s.Command)
	s.Schedules = trimList(s.Schedules)
	if s.Command == "" {
		return s, &InvalidInput{"command is required"}
	}
	for _, entry := range s.Schedules {
		if len(strings.Fields(entry)) != 5 {
			return s, &InvalidInput{"schedule must be a five-field cron expression"}
		}
	}
	return s, nil
}

func channelName(ref string) string { return strings.TrimLeft(strings.TrimSpace(ref), "#") }

func participationPolicy(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "social":
		return "social"
	case "muted":
		return "muted"
	default:
		return "strict"
	}
}

func memberID(id string) error {
	if !config.ValidPersonID(id) {
		return &InvalidInput{"person_id is not a member ID"}
	}
	return nil
}

func directoryName(id string) error {
	if !config.ValidMemberDirectoryName(id) {
		return &InvalidInput{"not a stored member directory name"}
	}
	return nil
}

func memberDirs(view config.View, file string) ([]string, error) {
	entries, err := view.ReadDir(membersDir)
	if err != nil {
		return nil, err
	}
	found := []string{}
	for _, entry := range entries {
		if entry.IsDir() && config.ValidMemberDirectoryName(entry.Name()) {
			snapshot, err := view.ReadConfig(memberPath(entry.Name(), file))
			if err != nil {
				return nil, err
			}
			if snapshot != nil {
				found = append(found, entry.Name())
			}
		}
	}
	return found, nil
}

func lenientMapping(snapshot *config.Snapshot) map[string]any {
	m, _ := strictMapping(snapshot)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (s Setup) ListIdentities() ([]map[string]any, error) {
	identityView := s.Repository.IdentityView()
	names, err := memberDirs(identityView, "identity")
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	for _, id := range names {
		if !config.ValidPersonID(id) {
			continue
		}
		identity, err := identityView.ReadConfig(memberPath(id, "identity"))
		if err != nil {
			return nil, err
		}
		participation, err := s.Repository.ReadConfig(memberPath(id, "member"))
		if err != nil {
			return nil, err
		}
		m := lenientMapping(identity)
		rows = append(rows, map[string]any{"person_id": id, "name": textAt(m, "name", ""), "person_type": textAt(m, "person_type", ""), "participating": participation != nil})
	}
	return rows, nil
}

func (s Setup) ListMembers() ([]map[string]any, error) {
	view := s.Repository.View()
	names, err := memberDirs(view, "member")
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	for _, id := range names {
		identity, err := s.Repository.IdentityView().ReadConfig(memberPath(id, "identity"))
		if err != nil {
			return nil, err
		}
		member, err := view.ReadConfig(memberPath(id, "member"))
		if err != nil {
			return nil, err
		}
		profile := lenientMapping(identity)
		participation := lenientMapping(member)
		rows = append(rows, map[string]any{"person_id": id, "name": textAt(profile, "name", ""), "person_type": textAt(profile, "person_type", ""), "is_active": participation["is_active"] == true, "identity": identity != nil})
	}
	return rows, nil
}

func (s Setup) ReadMember(id string) (map[string]any, error) {
	if err := directoryName(id); err != nil {
		return nil, err
	}
	identityPath, participationPath := memberPath(id, "identity"), memberPath(id, "member")
	identity, err := s.Repository.IdentityView().ReadConfig(identityPath)
	if err != nil {
		return nil, err
	}
	member, err := s.Repository.ReadConfig(participationPath)
	if err != nil {
		return nil, err
	}
	if member == nil && identity == nil {
		return nil, personNotFound()
	}
	profile := lenientMapping(identity)
	participation := lenientMapping(member)
	account := mappingValue(profile["account_info"])
	credentials, err := s.MemberSecrets(id)
	if err != nil {
		return nil, err
	}
	channels, routine, schedules := []string{}, []string{}, []TaskSchedule{}
	policies := map[string]string{}
	if stored, ok := participation["message_channels"].([]any); ok {
		for _, item := range stored {
			channel := mappingValue(item)
			if name := strings.TrimSpace(textAt(channel, "name", "")); name != "" {
				channels = append(channels, name)
				policies[name] = participationPolicy(textAt(mappingValue(channel["chat"]), "participation", ""))
			}
		}
	}
	if stored, ok := participation["routine_commands"].([]any); ok {
		for _, item := range stored {
			if text := strings.TrimSpace(configText(item)); text != "" {
				routine = append(routine, text)
			}
		}
	}
	if stored, ok := participation["task_schedules"].([]any); ok {
		for _, item := range stored {
			raw, err := json.Marshal(item)
			if err != nil {
				continue
			}
			var schedule TaskSchedule
			if json.Unmarshal(raw, &schedule) != nil {
				continue
			}
			if schedule, err = schedule.checked(); err == nil {
				schedules = append(schedules, schedule)
			}
		}
	}
	_, avatar, err := avatarFile(s.Repository.IdentityView(), id)
	if err != nil {
		return nil, err
	}
	revisions := config.Revisions{participationPath: revisionOf(member)}
	if config.ValidPersonID(id) {
		revisions[identityPath] = revisionOf(identity)
	}
	return map[string]any{
		"person_id": id, "person_name": textAt(profile, "name", ""), "person_type": textAt(profile, "person_type", ""),
		"is_active": participation["is_active"] == true, "git_email": textAt(account, "git_email", ""),
		"speaking_style": textAt(profile, "speaking_style", ""),
		"accounts":       map[string]any{"slack": map[string]any{"user_id": textAt(account, "slack_user_id", ""), "has_bot_token": credentials[SlackBotToken] != "", "has_app_token": credentials[SlackAppToken] != ""}},
		"chat_channels":  channels, "chat_channel_participation": policies, "routine_commands": routine, "task_schedules": schedules,
		"avatar_timestamp": avatar, "participating": member != nil, "revisions": revisions,
	}, nil
}

func revisionOf(snapshot *config.Snapshot) string {
	if snapshot == nil {
		return ""
	}
	return snapshot.BlobID
}

func (s Setup) MemberSecrets(id string) (map[string]string, error) {
	if !config.ValidPersonID(id) {
		return nil, nil
	}
	prefix, err := config.PersonSecretPrefix(s.Repository.IdentityRoot(), id)
	if _, ok := errors.AsType[*config.PrefixConflict](err); ok {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	values, err := s.Repository.Secrets(config.IdentityScope, s.Device).Values()
	if err != nil {
		return nil, &SecretsUnavailable{err}
	}
	return map[string]string{SlackBotToken: values[prefix+SlackBotToken], SlackAppToken: values[prefix+SlackAppToken]}, nil
}

func (s Setup) SaveMember(id string, f MemberForm, expected config.Revisions, create bool) (config.Revisions, error) {
	if f.ID != id {
		return nil, &Refusal{Code: "person_id_mismatch"}
	}
	if err := memberID(id); err != nil {
		return nil, err
	}
	if f.Name == "" {
		return nil, &InvalidInput{"person_name is required"}
	}
	if f.Active == nil || f.Type == nil {
		return nil, &InvalidInput{"person_type and is_active are required"}
	}
	for i, item := range f.Schedules {
		schedule, err := item.checked()
		if err != nil {
			return nil, err
		}
		f.Schedules[i] = schedule
	}
	var slack *slackAccount
	for provider, form := range f.Accounts {
		if provider != "slack" {
			return nil, &InvalidInput{"'" + provider + "' has no member account"}
		}
		if form == nil {
			return nil, &InvalidInput{"expected a Slack account mapping"}
		}
		raw, err := json.Marshal(form)
		if err != nil {
			return nil, err
		}
		slack = new(slackAccount)
		if err := json.Unmarshal(raw, slack, json.RejectUnknownMembers(true)); err != nil {
			return nil, &InvalidInput{"invalid Slack account fields"}
		}
	}
	identityPath, participationPath := memberPath(id, "identity"), memberPath(id, "member")
	if create {
		initial := config.Revisions{identityPath: "", participationPath: ""}
		maps.Copy(initial, expected)
		expected = initial
	}
	identities := s.Repository.IdentityView()
	return s.Repository.Write(expected, []string{identityPath}, func(view config.View, w *base.Writer) error {
		prefix, err := config.PersonSecretPrefix(s.Repository.IdentityRoot(), id)
		if c, ok := errors.AsType[*config.PrefixConflict](err); ok {
			return &Refusal{Code: "person_env_prefix_conflict", Key: "member_config.target_prefix_conflict", Params: []string{"person_id", id, "members", strings.Join(c.Conflicting, ", ")}}
		}
		if err != nil {
			return err
		}
		previous, err := identities.ReadConfig(identityPath)
		if err != nil {
			return err
		}
		member, err := view.ReadConfig(participationPath)
		if err != nil {
			return err
		}
		project, err := view.ReadConfig(ProjectFile)
		if err != nil {
			return err
		}
		human := *f.Type == "human"
		if human && (member == nil || textAt(lenientMapping(previous), "person_type", "") != "human") {
			others, err := config.Humans(s.Repository.IdentityRoot(), id)
			if err != nil {
				return err
			}
			if len(others) > 0 {
				return &Refusal{Code: "person_human_registered", Key: "setup.person_human_registered", Params: []string{"members", strings.Join(others, ", ")}}
			}
		}
		account := mappingValue(lenientMapping(previous)["account_info"])
		account["git_user"], account["git_email"] = f.Name, f.GitEmail
		keys := map[string]string{}
		if slack != nil {
			delete(account, "slack_user_id")
			if human {
				account["slack_user_id"] = strings.TrimSpace(slack.User)
			} else {
				for name, secret := range map[string]string{SlackBotToken: slack.Bot, SlackAppToken: slack.App} {
					if secret = strings.TrimSpace(secret); secret != "" {
						keys[prefix+name] = secret
					}
				}
			}
		}
		identity := map[string]any{"person_id": id, "name": f.Name, "person_type": *f.Type, "account_info": account}
		if !human {
			identity["speaking_style"] = f.SpeakingStyle
		}
		participation := f.participation(human, member == nil, mappingValue(lenientMapping(project)["services"]))
		identityFile, err := identities.Path(identityPath)
		if err != nil {
			return err
		}
		memberFile, err := view.Path(participationPath)
		if err != nil {
			return err
		}
		for _, file := range []string{identityFile, memberFile} {
			if err := w.Check(file); err != nil {
				return err
			}
		}
		if len(keys) > 0 {
			if err := s.Repository.Secrets(config.IdentityScope, s.Device).UpdateWith(w, func(current map[string]string) { maps.Copy(current, keys) }); err != nil {
				return &SecretsUnavailable{err}
			}
		}
		if err := w.WriteJSON(identityFile, cleanMapping(identity)); err != nil {
			return err
		}
		return w.WriteJSON(memberFile, participation)
	}, func(view config.View) (config.Revisions, error) {
		revisions, err := identities.Revisions(identityPath)
		if err != nil {
			return nil, err
		}
		member, err := view.Revisions(participationPath)
		maps.Copy(revisions, member)
		return revisions, err
	})
}

type slackAccount struct {
	User string `json:"user_id,omitzero"`
	Bot  string `json:"bot_token,omitzero"`
	App  string `json:"app_token,omitzero"`
}

func (f MemberForm) participation(human, joining bool, services map[string]any) map[string]any {
	stored := map[string]any{"is_active": !human && *f.Active}
	if human {
		return stored
	}
	policies := map[string]string{}
	for ref, policy := range f.Policies {
		policies[channelName(ref)] = participationPolicy(policy)
	}
	var channels []any
	for _, ref := range f.Channels {
		name := channelName(ref)
		if name == "" {
			continue
		}
		chat := map[string]any{"enabled": true, "participation": participationPolicy(policies[name])}
		info := map[string]any{}
		if mappingValue(services["chat_service"])["name"] == "slack" && IsSlackChannelID(name) {
			info["channel_id"], chat["channel_id"] = name, name
		} else {
			chat["channel_name"] = name
		}
		channels = append(channels, map[string]any{"name": name, "used_as": []string{"internal_communication"}, "used_by": []string{f.ID}, "channel_info": info, "chat": chat})
	}
	if len(channels) > 0 {
		stored["message_channels"] = channels
	}
	routine := trimList(f.Routine)
	if _, hasTickets := services["ticket_service"]; joining && len(routine) == 0 && hasTickets {
		routine = append(routine, "workflows/ticket_driven_workflow")
	}
	if len(routine) > 0 {
		stored["routine_commands"] = routine
	}
	var schedules []TaskSchedule
	for _, schedule := range f.Schedules {
		if len(schedule.Schedules) > 0 {
			schedules = append(schedules, schedule)
		}
	}
	if len(schedules) > 0 {
		stored["task_schedules"] = schedules
	}
	return stored
}

func (s Setup) RemoveMember(id string) (config.Revisions, error) {
	if err := directoryName(id); err != nil {
		return nil, err
	}
	memberFile := memberPath(id, "member")
	return s.Repository.Write(nil, nil, func(view config.View, w *base.Writer) error {
		member, err := view.ReadConfig(memberFile)
		if err != nil {
			return err
		}
		if member == nil {
			return personNotFound()
		}
		return removeParticipation(view, w, id)
	}, func(view config.View) (config.Revisions, error) { return view.Revisions(memberFile) })
}

func removeParticipation(view config.View, w *base.Writer, id string) error {
	directory, err := view.Path(membersDir + "/" + id)
	if err != nil {
		return err
	}
	project, err := view.ReadConfig(ProjectFile)
	if err != nil {
		return err
	}
	if err := w.RemoveTree(directory); err != nil {
		return err
	}
	if lenientMapping(project)["default_person_id"] == id {
		return writeDefault(view, w, "")
	}
	return nil
}

func (s Setup) DeleteIdentity(id string) (config.Revisions, error) {
	if err := memberID(id); err != nil {
		return nil, err
	}
	identityPath, memberFile := memberPath(id, "identity"), memberPath(id, "member")
	identities := s.Repository.IdentityView()
	removed := false
	return s.Repository.Write(nil, []string{identityPath}, func(view config.View, w *base.Writer) error {
		identity, err := identities.ReadConfig(identityPath)
		if err != nil {
			return err
		}
		if identity == nil {
			return personNotFound()
		}
		directory, err := identities.Path(membersDir + "/" + id)
		if err != nil {
			return err
		}
		if err := w.Check(directory); err != nil {
			return err
		}
		member, err := view.ReadConfig(memberFile)
		if err != nil {
			return err
		}
		if member != nil {
			participation, err := view.Path(membersDir + "/" + id)
			if err != nil {
				return err
			}
			if err := w.Check(participation); err != nil {
				return err
			}
		}
		prefix, err := config.PersonSecretPrefix(s.Repository.IdentityRoot(), id)
		if _, conflict := errors.AsType[*config.PrefixConflict](err); !conflict {
			if err != nil {
				return err
			}
			keys := []string{prefix + SlackBotToken, prefix + SlackAppToken}
			if err := s.Repository.Secrets(config.IdentityScope, s.Device).DeleteManyWith(w, keys); err != nil {
				return &SecretsUnavailable{err}
			}
		}
		if member != nil {
			if err := removeParticipation(view, w, id); err != nil {
				return err
			}
			removed = true
		}
		return w.RemoveTree(directory)
	}, func(view config.View) (config.Revisions, error) {
		revisions, err := identities.Revisions(identityPath)
		if err != nil || !removed {
			return revisions, err
		}
		member, err := view.Revisions(memberFile)
		maps.Copy(revisions, member)
		return revisions, err
	})
}

// avatarFile is the picture of member id in the identity root's config, and
// when it was saved; "" for none.
func avatarFile(identities config.View, id string) (string, int64, error) {
	if !config.ValidMemberDirectoryName(id) {
		return "", 0, nil
	}
	for _, suffix := range avatarSuffixes {
		name := membersDir + "/" + id + "/avatar" + suffix
		info, err := identities.Stat(name)
		if err != nil {
			return "", 0, err
		}
		if info != nil && info.Mode().IsRegular() {
			return name, info.ModTime().Unix(), nil
		}
	}
	return "", 0, nil
}

// ReadAvatar is the picture of member id and its file's extension; nil for
// none.
func ReadAvatar(identityRoot, id string) ([]byte, string, error) {
	area := base.WorkspaceArea(identityRoot)
	identities := config.ViewOf(filepath.Join(string(area), "config"))
	name, _, err := avatarFile(identities, id)
	if err != nil || name == "" {
		return nil, "", err
	}
	path, err := identities.Path(name)
	if err != nil {
		return nil, "", err
	}
	data, err := area.Read(path)
	return data, filepath.Ext(name), err
}

func (s Setup) ChangeAvatar(id, filename string, data []byte) (int64, error) {
	if err := memberID(id); err != nil {
		return 0, err
	}
	if len(data) > AvatarLimit {
		return 0, &Refusal{Code: "avatar_invalid", Key: "setup.avatar_too_large"}
	}
	suffix := ".png"
	for _, ext := range avatarSuffixes {
		if strings.HasSuffix(strings.ToLower(filename), ext) {
			suffix = ext
			break
		}
	}
	var timestamp int64
	_, err := s.Repository.Write(nil, []string{memberPath(id, "identity")}, func(_ config.View, w *base.Writer) error {
		identities := s.Repository.IdentityView()
		dir, err := identities.Path(membersDir + "/" + id)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, "avatar"+suffix)
		if err := w.WriteBytes(target, data); err != nil {
			return err
		}
		// Only remove names that still exist after the atomic replacement.
		entries, err := identities.ReadDir(membersDir + "/" + id)
		if err != nil {
			return err
		}
		keep := filepath.Base(target)
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), keep) {
				keep = entry.Name()
				if keep == filepath.Base(target) {
					break
				}
			}
		}
		for _, entry := range entries {
			name := strings.ToLower(entry.Name())
			if entry.Name() != keep && strings.HasPrefix(name, "avatar") && slices.Contains(avatarSuffixes, strings.TrimPrefix(name, "avatar")) {
				if err := w.Delete(filepath.Join(dir, entry.Name())); err != nil {
					return err
				}
			}
		}
		_, timestamp, err = avatarFile(identities, id)
		return err
	}, func(config.View) (config.Revisions, error) { return nil, nil })
	return timestamp, err
}

// SlackMember is the identity and participation used for setup checks. Its
// credentials stay server-side.
type SlackMember struct {
	ID       string
	Human    bool
	User     string
	Secrets  map[string]string
	Channels []SlackSubscription
}

type SlackSubscription struct{ ID, Name string }

// SlackMembers validates the same documents that running a member reads.
func (s Setup) SlackMembers() ([]SlackMember, error) {
	rows, err := s.ListMembers()
	if err != nil {
		return nil, err
	}
	members := make([]SlackMember, 0, len(rows))
	for _, row := range rows {
		member, err := s.SlackMember(row["person_id"].(string))
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, nil
}

// SlackMember reads the identity and enabled subscriptions of one member.
func (s Setup) SlackMember(id string) (SlackMember, error) {
	identity, err := s.checkedMemberFile(s.Repository.IdentityView(), memberPath(id, "identity"))
	if err != nil {
		return SlackMember{}, err
	}
	member, err := s.checkedMemberFile(s.Repository.View(), memberPath(id, "member"))
	if err != nil {
		return SlackMember{}, err
	}
	if _, err := config.PersonSecretPrefix(s.Repository.IdentityRoot(), id); err != nil {
		path, pathErr := s.Repository.IdentityView().Path(memberPath(id, "identity"))
		if pathErr != nil {
			return SlackMember{}, pathErr
		}
		return SlackMember{}, &config.FileError{Path: path, Err: err}
	}
	var channels []SlackSubscription
	if values, ok := member["message_channels"].([]any); ok {
		for _, value := range values {
			item := mappingValue(value)
			chat := mappingValue(item["chat"])
			if chat["enabled"] == false {
				continue
			}
			name := textAt(chat, "channel_name", textAt(item, "name", ""))
			channelID := textAt(chat, "channel_id", textAt(mappingValue(item["channel_info"]), "channel_id", ""))
			if name != "" || channelID != "" {
				channels = append(channels, SlackSubscription{channelID, name})
			}
		}
	}
	return SlackMember{ID: id, Human: identity["person_type"] == "human",
		User: textAt(mappingValue(identity["account_info"]), "slack_user_id", ""), Channels: channels}, nil
}

func (s Setup) checkedMemberFile(view config.View, name string) (map[string]any, error) {
	path, err := view.Path(name)
	if err != nil {
		return nil, err
	}
	snapshot, err := view.ReadConfig(name)
	if err == nil {
		mapping, readErr := strictMapping(snapshot)
		if readErr == nil {
			return mapping, nil
		}
		err = readErr
	}
	return nil, &config.FileError{Path: path, Err: err}
}
