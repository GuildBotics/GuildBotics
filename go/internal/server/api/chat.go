package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/chat"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/server/ops/scheduler"
)

func (a *API) resetChatReceive(w http.ResponseWriter, r *http.Request) {
	release, ok := a.Admit()
	if !ok {
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	workspace := a.Selected().Workspace
	if workspace == "" {
		release()
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	type result struct {
		members, channels int
		err               error
	}
	done := make(chan result, 1)
	if !a.Work.Go(func(context.Context) {
		defer release()
		var res result
		res.err = a.scheduler.WhileStopped(func() error {
			provider, people, err := chatSubscribers(workspace, a.identityRoot)
			if err != nil {
				return err
			}
			res.members = len(people)
			store := chat.Store{Writes: base.NewSharedWrites(a.identityRoot, workspace)}
			res.channels, err = store.ResetReceive(provider, people, base.FormatRFC3339(a.now().UTC()))
			return err
		})
		if res.err == nil {
			events := execution.EventBus{Diagnostics: a.recorder.Diagnostics(workspace), Now: a.now}
			events.Publish("chat.receive_state_reset", map[string]any{"members": res.members, "channels": res.channels}, execution.Origin{})
		}
		done <- res
	}) {
		release()
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	res := <-done
	switch {
	case res.err == nil:
		reply(w, http.StatusOK, map[string]int{"members_reset": res.members, "channels_reset": res.channels})
	case errors.Is(res.err, scheduler.ErrRunning):
		fail(w, r, http.StatusConflict, "runtime_running", nil)
	default:
		if _, busy := errors.AsType[*base.SharedWriteBusyError](res.err); busy {
			fail(w, r, http.StatusServiceUnavailable, "config_busy", nil)
			return
		}
		a.log.Error("cannot reset chat receive state", "error", res.err)
		fail(w, r, http.StatusInternalServerError, "internal_error", nil)
	}
}

func chatSubscribers(workspace, identities string) (string, []string, error) {
	root := filepath.Join(workspace, ".guildbotics", "config")
	team, err := config.LoadTeam(root, identities)
	if err != nil {
		return "", nil, err
	}
	chatConfig, err := chatConfiguration(root)
	if err != nil {
		return "", nil, err
	}
	name, _ := chatConfig["name"].(string)
	provider := strings.ToLower(name)
	var people []string
	if provider != "slack" && provider != "local" {
		return provider, people, nil
	}
	for _, person := range team.Members {
		if !person.IsActive {
			continue
		}
		metadata, err := config.GuestMember(config.CommandRoots{Config: root}, identities, person.PersonID)
		if err != nil {
			return "", nil, err
		}
		if chat.HasSubscriptions(metadata) {
			people = append(people, person.PersonID)
		}
	}
	return provider, people, nil
}

type serviceChat struct {
	boundary     *execution.Boundary
	setting      commands.Setting
	keychain     config.Keychain
	templates    string
	heartbeat    *member.ReceiverHeartbeat
	reception    sync.Map
	connections  chat.Connections
	transport    http.RoundTripper
	attemptLimit int
}

func (a *API) serviceChat(setting commands.Setting) *serviceChat {
	if a.commands == nil {
		return nil
	}
	return &serviceChat{boundary: a.commands.Boundary, attemptLimit: a.chatAttemptLimit, setting: setting, keychain: a.keychain, transport: a.chatTransport, templates: filepath.Join(a.commands.Package, "templates"), heartbeat: member.NewReceiverHeartbeat(setting.Workspace)}
}

func (s *serviceChat) member(person string) (string, map[string]any, *integrations.Factory, error) {
	root := filepath.Join(s.setting.Workspace, ".guildbotics", "config")
	settings, err := chatConfiguration(root)
	if err != nil {
		return "", nil, nil, err
	}
	name, _ := settings["name"].(string)
	provider := strings.ToLower(name)
	if provider != "local" && provider != "slack" {
		return "", nil, nil, nil
	}
	metadata, err := config.GuestMember(config.CommandRoots{Config: root, Templates: s.templates}, s.setting.IdentityRoot, person)
	if err != nil || !chat.HasSubscriptions(metadata) {
		return "", nil, nil, err
	}
	secrets, err := config.NewSecretStore(base.NewSharedWrites(s.setting.IdentityRoot, s.setting.Workspace), config.IdentityScope,
		config.DeviceKey{MachineRoot: filepath.Dir(s.setting.Data), Keychain: s.keychain})
	if err != nil {
		return "", nil, nil, err
	}
	slackURL, _ := settings["base_url"].(string)
	display, _ := metadata["name"].(string)
	factory := integrations.NewFactory(integrations.Config{PersonID: person, DisplayName: display, ChatProvider: provider,
		LocalRoot: filepath.Join(s.setting.Workspace, ".guildbotics", "local", "services"), SlackBaseURL: slackURL, Transport: s.transport}, secrets)
	return provider, metadata, factory, nil
}

func (s *serviceChat) Receive(ctx context.Context, person string) error {
	provider, metadata, factory, err := s.member(person)
	if factory == nil || err != nil {
		return err
	}
	writes := base.NewSharedWrites(s.setting.IdentityRoot, s.setting.Workspace)
	writes.Timeout = 0
	return s.connections.Receive(ctx, chat.Store{Writes: writes}, provider, person, metadata, factory, s.setting.Now, func(channel, state string) error {
		at := s.setting.Now()
		return s.heartbeat.Save(provider, person, channel, state, at, at)
	}, func(status chat.Reception) { s.reception.Store(person, status) })
}

func (s *serviceChat) Next(ctx context.Context, person string) (*scheduler.ChatWork, error) {
	provider, _, factory, err := s.member(person)
	if factory == nil || err != nil {
		return nil, err
	}
	client, err := factory.ChatService()
	if err != nil {
		return nil, err
	}
	people, language, err := s.roster(provider, client)
	if err != nil {
		return nil, err
	}
	dispatch := chat.Dispatcher{AttemptLimit: s.attemptLimit, People: people, Language: language, Store: chat.Store{Writes: base.NewSharedWrites(s.setting.IdentityRoot, s.setting.Workspace)},
		Service: provider, Person: person, Client: client, Recorder: chatRecorder{s.setting, person}, ThreadBusy: func(channel, thread string) bool {
			if s.boundary == nil {
				return false
			}
			key := execution.Thread(s.setting.Workspace, provider, channel, thread)
			busy, err := s.boundary.ThreadBusy(key)
			return err != nil || busy
		}, Ready: func(channel string) bool {
			return s.heartbeat.State(provider, person, channel, s.setting.Now()) == "ready"
		}}
	batch, err := dispatch.Next(ctx, s.setting.Now())
	if err != nil || batch == nil {
		return nil, err
	}
	inv := &batch.Invocation
	subject := inv.Work.Chat
	store := observability.OpenRunStore(s.setting.Workspace)
	settle := func(ctx context.Context, refusal *commands.Refusal) error {
		record, err := store.Read(inv.RunID)
		if err != nil {
			return err
		}
		var ids []string
		if record != nil && record.Result != nil {
			ids = member.CompletedChatEvents(record.ProviderEvidence, record.Result.Status)
		}
		var failure chat.Failure
		if refusal != nil {
			failure = chat.Failure{Deferred: refusal.Code == "execution_deferred" || refusal.Code == "execution_interrupted",
				Category: refusal.FailureCategory, At: refusal.RetryAt, Hint: refusal.RetryText}
			if refusal.FailureCategory == commands.RunnerCapacity {
				failure.Notice = refusal.Reason
			}
		}
		return dispatch.Complete(ctx, batch, record, ids, failure, s.setting.Now())
	}
	if record, err := store.Read(inv.RunID); err != nil {
		return nil, err
	} else if record != nil && record.Result != nil {
		return nil, settle(ctx, nil)
	}
	return &scheduler.ChatWork{Request: protocol.RunRequest{Command: chat.Command, Person: &person}, EventIDs: batch.IDs, Settle: settle,
		Work: commands.Work{RunID: inv.RunID, Kind: "chat", Subject: subject.ThreadID, Invocation: inv, Attributes: batch.Attributes,
			Identity: observability.WorkIdentity{"service": provider, "channel_id": subject.ChannelID, "thread_id": subject.ThreadID, "event_id": subject.EventID}}}, nil
}

// chatRecorder records what became of a chat attempt in its run's trace and,
// for an event, in the activity history.
type chatRecorder struct {
	setting commands.Setting
	person  string
}

func (c chatRecorder) trace(run string, attributes map[string]string) (observability.Trace, error) {
	trace, err := observability.ResumeTrace(c.setting.Recorder.Diagnostics(c.setting.Workspace), "event_queue", run)
	trace = trace.Person(c.person).Command(chat.Command)
	for key, value := range attributes {
		trace = trace.Attribute(key, value)
	}
	return trace, err
}

func (c chatRecorder) Event(run string, attributes map[string]string, kind string, payload map[string]any) {
	trace, err := c.trace(run, attributes)
	if err != nil {
		return
	}
	trace.Event(kind, payload)
	record := trace.Correlation()
	record["type"], record["payload"], record["timestamp"] = kind, payload, base.FormatRFC3339(c.setting.Now().UTC())
	if err := base.NewSharedWrites(c.setting.IdentityRoot, c.setting.Workspace).Transaction(func(w *base.Writer) error {
		_, err := observability.OpenActivityEvents(c.setting.Workspace).Record(w, record, observability.Redactor{})
		return err
	}); err != nil {
		c.setting.Log.Warn("cannot record chat activity", "error", err)
	}
}

func (c chatRecorder) Failed(run string, attributes map[string]string, failure error) {
	if trace, err := c.trace(run, attributes); err == nil {
		_, _ = observability.RunCommand(context.Background(), trace, chat.Command, c.person, func(context.Context) (struct{}, error) {
			return struct{}{}, failure
		})
	}
}

func chatConfiguration(root string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(root, "team", "project.yml"))
	if err != nil {
		return nil, err
	}
	value, err := config.ParseYAML(string(raw))
	if err != nil {
		return nil, err
	}
	project, _ := value.(map[string]any)
	services, _ := project["services"].(map[string]any)
	chatConfig, _ := services["chat_service"].(map[string]any)
	return chatConfig, nil
}

func (s *serviceChat) roster(provider string, client integrations.ChatService) ([]chat.Person, string, error) {
	root := filepath.Join(s.setting.Workspace, ".guildbotics", "config")
	team, err := config.LoadTeam(root, s.setting.IdentityRoot)
	if err != nil {
		return nil, "", err
	}
	var people []chat.Person
	for _, person := range team.Members {
		metadata, err := config.GuestMember(config.CommandRoots{Config: root, Templates: s.templates}, s.setting.IdentityRoot, person.PersonID)
		if err != nil {
			return nil, "", err
		}
		roles, _ := metadata["roles"].(map[string]any)
		account := chatAccount(provider, person.PersonID, metadata)
		if account != "" {
			people = append(people, chat.Person{ID: person.PersonID, Name: person.Name, Account: client.SelfUserID(base.ActorName(account)), Roles: roles})
		}
	}
	return people, team.Language, nil
}

func (s *serviceChat) Status(status map[string]any) {
	auth, credentials, channels := []string{}, []string{}, []string{}
	provider := ""
	subscriptions, events, failures := 0, 0, 0
	listeners := map[any]bool{}
	s.reception.Range(func(key, value any) bool {
		person, health := key.(string), value.(chat.Reception)
		provider = health.Provider
		subscriptions += health.Subscriptions
		events += health.Events
		failures += health.Errors
		if health.Listener {
			listeners[health.Connection] = true
		}
		if health.AuthFailed {
			auth = append(auth, person)
		}
		if health.MissingCredential {
			credentials = append(credentials, person)
		}
		if health.MissingChannel {
			channels = append(channels, person)
		}
		return true
	})
	slices.Sort(auth)
	slices.Sort(credentials)
	slices.Sort(channels)
	status["events_chat_provider"], status["subscription_count"], status["listener_count"] = provider, subscriptions, len(listeners)
	status["events_drained_count"], status["events_error_count"] = events, failures
	status["events_auth_failed_count"], status["events_auth_failed_persons"] = len(auth), auth
	status["events_missing_credential_count"], status["events_missing_credential_persons"] = len(credentials), credentials
	status["events_missing_channel_count"], status["events_missing_channel_persons"] = len(channels), channels
}

func (s *serviceChat) ReplyInstruction(ctx context.Context, i execution.Instruction, text string) error {
	provider, _, factory, err := s.member(i.Receiver)
	if err != nil {
		return err
	}
	if factory == nil || provider != i.Service {
		return base.ErrServiceUnsupported
	}
	client, err := factory.ChatService()
	if err != nil {
		return err
	}
	if _, err := client.ListThreadEvents(ctx, i.Channel, i.Thread, "", 1); err != nil {
		return err
	}
	_, err = client.PostMessage(ctx, i.Channel, text, i.Thread, integrations.ChatPostOptions{})
	return err
}

func chatAccount(provider, person string, metadata map[string]any) string {
	account := "local-" + person
	if provider == "slack" {
		fields, _ := metadata["account_info"].(map[string]any)
		account, _ = fields["slack_user_id"].(string)
		account = strings.TrimSpace(account)
	}
	return account
}

type threadWait struct {
	Person  string `json:"person_id"`
	Owner   string `json:"owner"`
	Channel string `json:"channel"`
	Thread  string `json:"thread"`
	Paused  bool   `json:"paused"`
}

func (a *API) threadWaits(root string, paused, active []execution.Active) ([]threadWait, error) {
	waits := []threadWait{}
	works := slices.Concat(paused, active)
	if !slices.ContainsFunc(works, func(w execution.Active) bool { return w.Target["kind"] == "chat" }) {
		return waits, nil
	}
	configRoot := filepath.Join(root, ".guildbotics", "config")
	settings, err := chatConfiguration(configRoot)
	if err != nil {
		return nil, err
	}
	provider := strings.ToLower(jsonTextField(settings, "name"))
	if provider != "local" && provider != "slack" {
		return waits, nil
	}
	team, err := config.LoadTeam(configRoot, a.identityRoot)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, m := range team.Members {
		names[m.PersonID] = m.Name
	}
	store := chat.Store{Writes: base.NewSharedWrites(a.identityRoot, root)}
	for _, m := range team.Members {
		if !m.IsActive || m.PersonType == "human" {
			continue
		}
		metadata, err := config.GuestMember(config.CommandRoots{Config: configRoot}, a.identityRoot, m.PersonID)
		if err != nil {
			return nil, err
		}
		account := chatAccount(provider, m.PersonID, metadata)
		if account == "" || !chat.HasSubscriptions(metadata) {
			continue
		}
		pending := map[string]map[string]bool{}
		for _, w := range works {
			if w.Person == m.PersonID || w.Target["kind"] != "chat" {
				continue
			}
			channel, thread := jsonTextField(w.Target, "channel"), jsonTextField(w.Target, "thread")
			if pending[channel] == nil {
				pending[channel], err = store.PendingMentions(provider, m.PersonID, account, channel)
				if err != nil {
					return nil, err
				}
			}
			if !pending[channel][thread] {
				continue
			}
			busy, err := a.boundary.ThreadBusy(execution.Thread(root, provider, channel, thread))
			if err != nil {
				return nil, err
			}
			if busy {
				waits = append(waits, threadWait{m.PersonID, names[w.Person], channel, thread, w.Paused})
				delete(pending[channel], thread)
			}
		}
	}
	return waits, nil
}
