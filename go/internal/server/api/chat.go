package api

import (
	"context"
	"errors"
	"net/http"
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
	workspace, valid := a.requestedWorkspace(w, r)
	if !valid {
		release()
		return
	}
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
		metadata, err := team.MemberSettings(root, identities, person.PersonID)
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
	identities   *integrations.ChatIdentities
	boundary     *execution.Boundary
	setting      commands.Setting
	keychain     config.Keychain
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
	return &serviceChat{identities: &a.chatIdentities, boundary: a.commands.Boundary, attemptLimit: a.chatAttemptLimit, setting: setting, keychain: a.keychain, transport: a.chatTransport, heartbeat: member.NewReceiverHeartbeat(setting.Workspace)}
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
	team, err := config.LoadTeam(root, s.setting.IdentityRoot)
	if err != nil {
		return "", nil, nil, err
	}
	metadata, err := team.MemberSettings(root, s.setting.IdentityRoot, person)
	if err != nil || metadata["is_active"] != true || !chat.HasSubscriptions(metadata) {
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
		Workspace: s.setting.Workspace, SlackBaseURL: slackURL, Identities: s.identities, Transport: s.transport}, secrets)
	return provider, metadata, factory, nil
}

func (s *serviceChat) Receive(ctx context.Context, person string) error {
	provider, metadata, factory, err := s.member(person)
	if factory == nil && err == nil {
		<-ctx.Done()
		return nil
	}
	if err != nil {
		return err
	}
	writes := base.NewSharedWrites(s.setting.IdentityRoot, s.setting.Workspace)
	writes.Timeout = 0
	return s.connections.Receive(ctx, chat.Store{Writes: writes}, provider, person, metadata, factory, s.setting.Now, func(channel, state string) {
		at := s.setting.Now()
		if err := s.heartbeat.Save(provider, person, channel, state, at, at); err != nil {
			s.setting.Log.Warn("cannot save chat receiver heartbeat", "person", person, "error", err)
		}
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
	people, unidentified, language, err := s.roster(ctx, factory)
	if err != nil {
		return nil, err
	}
	dispatch := chat.Dispatcher{AttemptLimit: s.attemptLimit, People: people, Unidentified: unidentified, Language: language, Store: chat.Store{Writes: base.NewSharedWrites(s.setting.IdentityRoot, s.setting.Workspace)},
		Service: provider, Person: person, Client: client, Recorder: chatRecorder{s.setting, person}, Log: s.setting.Log, ThreadBusy: func(channel, thread string) bool {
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
			switch refusal.FailureCategory {
			case commands.RunnerCapacity:
				failure.Notice = refusal.Reason
			case commands.ToolNotAllowed:
				failure.Final = true
				failure.Notice = base.T(language, "commands.workflows.chat_conversation_workflow.tool_not_allowed", "reason", refusal.Reason)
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
		Work: commands.Work{RunID: inv.RunID, Kind: "chat", Subject: subject.ThreadID, Invocation: inv, ParticipantLabels: batch.Labels, Attributes: batch.Attributes,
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
	project, err := config.ReadProject(root)
	if err != nil {
		return nil, err
	}
	services, _ := project["services"].(map[string]any)
	chatConfig, _ := services["chat_service"].(map[string]any)
	return chatConfig, nil
}

// roster is who instructs the team in the chat, and the accounts of the people
// who do not as long as the Hub has several.
func (s *serviceChat) roster(ctx context.Context, factory *integrations.Factory) (people []chat.Person, unidentified []string, language string, err error) {
	root := filepath.Join(s.setting.Workspace, ".guildbotics", "config")
	team, err := config.LoadTeam(root, s.setting.IdentityRoot)
	if err != nil {
		return nil, nil, "", err
	}
	humans, err := config.Humans(s.setting.IdentityRoot, "")
	if err != nil {
		return nil, nil, "", err
	}
	for _, person := range team.Members {
		if !person.IsActive && person.PersonType == "agent" {
			continue
		}
		metadata, err := team.MemberSettings(root, s.setting.IdentityRoot, person.PersonID)
		if err != nil {
			return nil, nil, "", err
		}
		account, err := factory.ChatAccount(ctx, metadata, chat.HasSubscriptions(metadata))
		if err != nil {
			// Who of the team wrote is not known: the messages wait.
			return nil, nil, "", err
		}
		if account == "" {
			continue
		}
		if config.Instructs(person.PersonType, humans) {
			people = append(people, chat.Person{ID: person.PersonID, Account: account})
		} else if person.PersonType == "human" {
			unidentified = append(unidentified, account)
		}
	}
	return people, unidentified, team.Language, nil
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

type threadWait struct {
	Person  string `json:"person_id"`
	Owner   string `json:"owner"`
	Channel string `json:"channel"`
	Thread  string `json:"thread"`
	Paused  bool   `json:"paused"`
}

func (a *API) threadWaits(ctx context.Context, root string, paused, active []execution.Active) ([]threadWait, error) {
	waits := []threadWait{}
	works := slices.Concat(paused, active)
	if !slices.ContainsFunc(works, func(w execution.Active) bool { return w.Target["kind"] == "chat" }) {
		return waits, nil
	}
	configRoot := filepath.Join(root, ".guildbotics", "config")
	setting := a.commandSetting()
	setting.Workspace = root
	service := a.serviceChat(setting)
	if service == nil {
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
		provider, metadata, factory, err := service.member(m.PersonID)
		if err != nil {
			return nil, err
		}
		if factory == nil {
			continue
		}
		account := sync.OnceValue(func() string {
			account, _ := factory.ChatAccount(ctx, metadata, true)
			return account
		})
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
