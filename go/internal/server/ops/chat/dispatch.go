package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/wire"
)

const Command = "workflows/chat_conversation_workflow"

type Dispatcher struct {
	Store           Store
	Service, Person string
	Client          integrations.ChatService
	Ready           func(channel string) bool
	ThreadBusy      func(channel, thread string) bool
	// People instruct the team by posting. Unidentified are accounts of
	// people registered on the Hub beside others, who therefore do not.
	People       []Person
	Unidentified []string
	Language     string
	AttemptLimit int
	Recorder     Recorder
	Log          *slog.Logger
}

// Recorder records what became of a thread's attempt in its run's trace.
type Recorder interface {
	Event(run string, attributes map[string]string, kind string, payload map[string]any)
	// Failed is an attempt whose input could not be prepared.
	Failed(run string, attributes map[string]string, err error)
}

// unavailable is a thread whose history the provider could not give.
type unavailable struct{ error }

// preparation is an attempt whose input could not be prepared, as its trace
// records it.
type preparation struct{ error }

func (p preparation) ErrorType() string {
	if _, ok := errors.AsType[unavailable](p.error); ok {
		return "ThreadContextUnavailableError"
	}
	service, ok := errors.AsType[*base.ServiceError](p.error)
	switch {
	case !ok:
		return "CommandError"
	case service.IsUnavailable():
		return "ServiceUnavailable"
	case service.IsNotFound():
		return "ServiceNotFound"
	case service.IsUnsupported():
		return "ServiceUnsupported"
	}
	return "ServiceError"
}

func (p preparation) FailureMessage() (string, bool) {
	if service, ok := errors.AsType[*base.ServiceError](p.error); ok {
		var args []string
		for key, value := range service.Args() {
			args = append(args, key, value)
		}
		return base.T("en", service.Key(), args...), true
	}
	return p.Error(), true
}

// Deferred is an outage of the chat service: the attempt waits for it.
func (p preparation) Deferred(source string) bool {
	service, ok := errors.AsType[*base.ServiceError](p.error)
	return source != "manual" && ok && service.IsUnavailable()
}

type Person struct {
	ID, Account string
}

type Batch struct {
	Invocation     wire.CommandRequestJsonInvocation
	IDs            []string
	Attempt, Limit int
	// Attributes name the thread and its first event in the run's trace.
	Attributes map[string]string
	// Labels name the team and the thread's authors by their accounts. They
	// stay on the Hub: the run is told names only.
	Labels map[string]string
}

// Named is a provider's event as a run reads it: its author, "" for one
// without a label, and its mentions by name instead of by account.
func Named(client integrations.ChatService, row map[string]any, labels map[string]string) map[string]any {
	named := map[string]any{"author": labels[recordText(row, "author_id")], "text": client.NormalizeParticipantText(recordText(row, "text"), labels)}
	for _, key := range []string{"event_id", "message_id", "thread_id", "occurred_at", "is_bot_message", "is_thread_reply"} {
		named[key] = row[key]
	}
	return named
}

func (d Dispatcher) Next(ctx context.Context, now time.Time) (*Batch, error) {
	root, err := d.Store.root(d.Service, d.Person, false)
	if err != nil {
		return nil, err
	}
	files, err := d.Store.entries(filepath.Join(root, "pending_events"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		channel := strings.TrimSuffix(file.Name(), ".json")
		if !d.Ready(channel) {
			continue
		}
		cursor, queue, err := d.Store.ReadQueue(d.Service, d.Person, channel)
		if err != nil {
			return nil, err
		}
		rows, err := queuedRows(queue)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, first := range rows {
			id, thread := recordText(first, "event_id"), recordText(first, "thread_id")
			if d.ThreadBusy != nil && d.ThreadBusy(channel, thread) {
				continue
			}
			if slices.Contains(processed(cursor), id) {
				if err := d.Store.settle(d.Service, d.Person, channel, []string{id}, nil); err != nil {
					return nil, err
				}
				continue
			}
			if seen[thread] {
				continue
			}
			seen[thread] = true
			due, _ := time.Parse(time.RFC3339Nano, recordText(first, "next_attempt_at"))
			if due.After(now) && !d.wakeRetry(first, rows) {
				continue
			}
			if owed, ok := first["notice_owed"].(map[string]any); ok {
				// Its last failure could not be told for an outage: tell it
				// now, without another run.
				failure := Failure{Category: recordText(owed, "category"), At: recordText(owed, "retry_after_at"),
					Hint: recordText(owed, "retry_after_text"), Notice: recordText(owed, "notice")}
				batch := d.failed(channel, thread, first)
				if cursor, ok := owed["context_cursor"].(string); ok {
					raw, err := base.EncodeJSON(cursor)
					if err != nil {
						return nil, err
					}
					batch.Invocation.Payload = wire.WorkflowInvocationPayload{"context_cursor": raw}
					batch.Invocation.Work.Chat.SelfUserID = recordText(owed, "self_user_id")
				}
				if err := d.giveUp(ctx, batch, failure, recordText(first, "last_error_category"), now); err != nil {
					return nil, err
				}
				continue
			}
			batch, err := d.prepare(ctx, channel, thread, first, rows, processed(cursor), now)
			if err != nil && ctx.Err() != nil {
				return nil, err
			}
			if err != nil {
				// The thread waits for its retry without holding up the others.
				failed := d.failed(channel, thread, first)
				if d.Recorder != nil {
					d.Recorder.Failed(failed.Invocation.RunID, failed.Attributes, preparation{err})
				}
				if err := d.Complete(ctx, failed, nil, nil, Failure{Unavailable: outage(err)}, now); err != nil {
					return nil, err
				}
				continue
			}
			if batch != nil {
				return batch, nil
			}
		}
	}
	return nil, nil
}

// history is a failed read of a thread's history: its outage, unless the
// service told why the thread cannot be read.
func history(err error) error {
	if service, ok := errors.AsType[*base.ServiceError](err); ok && !service.IsUnavailable() {
		return err
	}
	return unavailable{err}
}

// outage is whether err is the chat service's, or its history's, outage.
func outage(err error) bool {
	_, history := errors.AsType[unavailable](err)
	service, ok := errors.AsType[*base.ServiceError](err)
	return history || ok && service.IsUnavailable()
}

// wakeRetry is whether someone of the team wrote in first's thread since its
// attempt, which is retried at once then.
func (d Dispatcher) wakeRetry(first map[string]any, rows []map[string]any) bool {
	if first["last_error_category"] != "failed" {
		return false
	}
	thread := recordText(first, "thread_id")
	wake := max(recordText(first, "wake_cursor"), position(first))
	return slices.ContainsFunc(rows, func(row map[string]any) bool {
		return recordText(row, "thread_id") == thread && position(row) > wake &&
			slices.ContainsFunc(d.People, func(p Person) bool { return p.Account == recordText(row, "author_id") })
	})
}

func (d Dispatcher) prepare(ctx context.Context, channel, thread string, first map[string]any, rows []map[string]any, handled []string, now time.Time) (*Batch, error) {
	self, err := d.Client.BotIdentity(ctx)
	if err != nil {
		return nil, err
	}
	id := recordText(first, "event_id")
	if recordText(first, "author_id") == self.UserID || first["status"] != nil {
		return nil, d.Store.settle(d.Service, d.Person, channel, []string{id}, nil)
	}
	if original := recordText(first, "channel_id"); original != "" {
		channel = original
	}
	snapshot := map[string]map[string]any{}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		if recordText(row, "thread_id") == thread && position(row) >= position(first) {
			byID[recordText(row, "event_id")] = row
		}
	}
	state, cached, err := d.Store.thread(d.Service, d.Person, channel, thread)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for _, person := range d.People {
		labels[person.Account] = person.ID
	}
	labels[self.UserID] = d.Person
	addressed := func(row map[string]any) bool {
		mentions, _ := row["mentions"].([]any)
		return slices.Contains(mentions, any(self.UserID))
	}
	// Only the team brings the member into a thread, as only it starts a run.
	mentioned, startedThread := false, false
	note := func(row map[string]any) {
		mentioned = mentioned || labels[recordText(row, "author_id")] != "" && addressed(row)
	}
	previous := map[string]map[string]any{}
	for _, row := range cached {
		note(row)
		if position(row) < position(first) {
			previous[position(row)] = row
		}
	}
	var fetched []map[string]any
	visited := map[string]bool{}
	for cursor := ""; ; {
		page, err := d.Client.ListThreadEvents(ctx, channel, thread, cursor, 100)
		if err != nil {
			return nil, history(err)
		}
		for _, event := range page.Events {
			var row map[string]any
			if err := base.DecodeJSON(event.Payload(), &row); err != nil {
				return nil, err
			}
			snapshot[event.Position()] = row
			fetched = append(fetched, row)
			note(row)
			if !event.IsThreadReply && event.AuthorID == self.UserID {
				startedThread = true
			}
			if position(row) >= position(first) && event.Status == nil {
				byID[event.EventID] = row
			} else {
				previous[position(row)] = row
			}
		}
		cursor = page.Cursor
		if cursor == "" {
			break
		}
		if visited[cursor] {
			return nil, unavailable{errors.New("repeated thread history cursor")}
		}
		visited[cursor] = true
	}
	var batch []map[string]any
	for id, row := range byID {
		if !slices.Contains(handled, id) && row["status"] == nil {
			batch = append(batch, row)
		}
	}
	slices.SortFunc(batch, func(a, b map[string]any) int { return strings.Compare(position(a), position(b)) })
	policy := recordText(first, "chat_participation")
	if policy == "" {
		policy = "strict"
	}
	var ids []string
	respond, unidentified := false, false
	var target string
	for _, row := range batch {
		ids = append(ids, recordText(row, "event_id"))
		if recordText(row, "author_id") == self.UserID {
			continue
		}
		if labels[recordText(row, "author_id")] == "" {
			// Nobody outside the team starts a run by posting: what they wrote
			// is only read once someone of the team asks.
			unidentified = unidentified || addressed(row) && slices.Contains(d.Unidentified, recordText(row, "author_id"))
			if addressed(row) && d.Log != nil {
				d.Log.Warn("a chat message by someone outside the team starts no run", "person", d.Person, "channel", channel, "message", recordText(row, "message_id"))
			}
			continue
		}
		target = recordText(row, "message_id")
		mentions, _ := row["mentions"].([]any)
		respond = respond || addressed(row) || policy != "muted" && len(mentions) == 0 && (policy == "social" || mentioned || startedThread)
	}
	if !respond && unidentified {
		batch := d.failed(channel, thread, first)
		batch.IDs = ids
		return nil, d.giveUp(ctx, batch, Failure{Final: true, Notice: base.T(d.Language, "commands.workflows.chat_conversation_workflow.several_people")}, "failed", now)
	}
	if !respond {
		return nil, d.Store.settle(d.Service, d.Person, channel, ids, nil)
	}
	user, agent := 0, 0
	format := func(rows []map[string]any) []map[string]any {
		out := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			author := recordText(row, "author_id")
			label := labels[author]
			if label == "" {
				if row["is_bot_message"] == true {
					agent++
					label = fmt.Sprintf("agent_%d", agent)
				} else {
					user++
					label = fmt.Sprintf("user_%d", user)
				}
				labels[author] = label
			}
			kind := "User"
			if author == self.UserID && row["is_bot_message"] == true {
				kind = "Assistant"
			}
			out = append(out, map[string]any{"content": d.Client.NormalizeParticipantText(recordText(row, "text"), labels), "author": label, "author_type": kind, "timestamp": position(row)})
		}
		return out
	}
	if err := d.Store.saveThread(d.Service, d.Person, channel, thread, append(fetched, batch...), nil); err != nil {
		return nil, err
	}
	for _, row := range batch {
		delete(previous, position(row))
	}
	prior := slices.Collect(maps.Values(previous))
	slices.SortFunc(prior, func(a, b map[string]any) int { return strings.Compare(position(a), position(b)) })
	history := format(prior[max(0, len(prior)-100):])
	// The guest reads the thread again as the same window: the last 100
	// messages before the head and every one after it.
	positions := slices.Sorted(maps.Keys(snapshot))
	earlier, _ := slices.BinarySearch(positions, position(first))
	input := format(batch)
	window := []map[string]any{}
	for _, at := range positions[max(0, earlier-100):] {
		window = append(window, Named(d.Client, snapshot[at], labels))
	}
	subject := &wire.ChatSubject{Service: d.Service, ChannelID: channel, ThreadID: thread, EventID: id, SelfUserID: self.UserID}
	identity := strings.Join([]string{d.Service, self.UserID, channel, thread}, ":")
	runID := runOf(first)
	attempt, limit := d.budget(first)
	prompt := map[string]any{"unprocessed_messages": input, "chat_participation": policy,
		"previous_thread_context": map[string]any{"thread_topic": recordText(state, "thread_topic"), "latest_focus": recordText(state, "latest_focus")}, "thread_context": history, "thread_context_complete": true,
		"source_cursor": position(first), "source_snapshot": window, "event_ids": ids}
	payload := wire.WorkflowInvocationPayload{}
	for key, value := range map[string]any{"attempt": attempt + 1, "subject": subject, "message_id": target, "context_cursor": position(batch[len(batch)-1]), "effort": recordText(state, "effort"), "prompt": prompt} {
		raw, err := base.EncodeJSON(value)
		if err != nil {
			return nil, err
		}
		payload[key] = raw
	}
	if err := d.Store.settle(d.Service, d.Person, channel, []string{id}, map[string]any{"run_id": runID, "wake_cursor": position(batch[len(batch)-1]), "max_attempts": limit}); err != nil {
		return nil, err
	}
	return &Batch{Invocation: wire.CommandRequestJsonInvocation{Command: Command, PersonID: d.Person, RunID: runID, Source: "event_queue", TriggerType: "chat",
		Work: &wire.CommandRequestJsonInvocationWork{Kind: "chat", Identity: identity, Chat: (*wire.CommandRequestJsonInvocationWorkChat)(subject)}, Payload: payload}, IDs: ids, Attempt: attempt, Limit: limit, Attributes: d.attributes(channel, thread, first), Labels: labels}, nil
}

func runOf(first map[string]any) string {
	if run := recordText(first, "run_id"); run != "" {
		return run
	}
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

// budget is the attempts first has spent and the most it may.
func (d Dispatcher) budget(first map[string]any) (attempt, limit int) {
	attempt, limit = recordNumber(first["attempt_count"]), recordNumber(first["max_attempts"])
	if limit == 0 {
		limit = 5
	}
	if attempt == 0 && d.AttemptLimit > 0 {
		limit = d.AttemptLimit
	}
	return attempt, limit
}

func (d Dispatcher) attributes(channel, thread string, first map[string]any) map[string]string {
	return map[string]string{"chat.provider": d.Service, "chat.channel": channel, "chat.thread": thread,
		"chat.message": recordText(first, "message_id"), "event_id": recordText(first, "event_id")}
}

// failed is the attempt of a thread whose input could not be prepared: it
// saw no input.
func (d Dispatcher) failed(channel, thread string, first map[string]any) *Batch {
	if original := recordText(first, "channel_id"); original != "" {
		channel = original
	}
	attempt, limit := d.budget(first)
	subject := &wire.CommandRequestJsonInvocationWorkChat{Service: d.Service, ChannelID: channel, ThreadID: thread, EventID: recordText(first, "event_id")}
	return &Batch{Invocation: wire.CommandRequestJsonInvocation{RunID: runOf(first), Work: &wire.CommandRequestJsonInvocationWork{Chat: subject}},
		Attempt: attempt, Limit: limit, Attributes: d.attributes(channel, thread, first)}
}

func recordNumber(value any) int {
	if value == true {
		return 1
	}
	n, _ := strconv.Atoi(fmt.Sprint(value))
	return max(0, n)
}

type Failure struct {
	// Unavailable is a provider outage: it spends no attempt.
	Deferred, Unavailable bool
	// Final is a failure only the person can mend, and then asks again.
	Final              bool
	Category, At, Hint string
	// Notice is what the source thread is told at once of a failure its
	// retries do not mend by themselves, such as a run no machine is large
	// enough for.
	Notice string
}

func (d Dispatcher) Complete(ctx context.Context, batch *Batch, record *observability.RunRecord, ids []string, failure Failure, now time.Time) error {
	subject := batch.Invocation.Work.Chat
	if record != nil && record.Result != nil {
		if err := d.saveActions(batch, record); err != nil {
			return err
		}
		return d.Store.settle(d.Service, d.Person, subject.ChannelID, append(ids, subject.EventID), nil)
	}
	if ctx.Err() != nil {
		return nil
	}
	unavailable := failure.Deferred || failure.Unavailable
	attempt, category := batch.Attempt+1, "failed"
	switch {
	case unavailable:
		attempt, category = batch.Attempt, "provider_unavailable"
	case failure.Category == "rate_limited":
		category = "rate_limited"
		d.event(batch, attempt, "workflow.rate_limited", map[string]any{"category": category, "retry_after_at": failure.At,
			"retry_after_text": failure.Hint, "subject_id": subject.EventID, "source_event_id": subject.EventID})
	}
	if !unavailable && (failure.Final || attempt >= batch.Limit) {
		return d.giveUp(ctx, batch, failure, category, now)
	}
	if category == "rate_limited" || failure.Notice != "" {
		if _, err := d.notice(ctx, batch, failure, now); err != nil {
			return err
		}
	}
	at := base.FormatRFC3339(now.Add(backoff(attempt)).UTC())
	if category == "rate_limited" && failure.At != "" {
		at = failure.At
	}
	if err := d.Store.settle(d.Service, d.Person, subject.ChannelID, []string{subject.EventID}, map[string]any{
		"attempt_count": attempt, "last_error_category": category, "next_attempt_at": at, "run_id": batch.Invocation.RunID, "max_attempts": batch.Limit,
	}); err != nil {
		return err
	}
	d.event(batch, attempt, "chat_dispatch.retry_scheduled", map[string]any{"error_category": category, "next_attempt_at": at})
	return nil
}

// giveUp tells the thread of batch's last failure and gives its head up.
// A notice an outage held back stays on the head, failure and all, to be
// told at its next retry without another run.
func (d Dispatcher) giveUp(ctx context.Context, batch *Batch, failure Failure, category string, now time.Time) error {
	subject := batch.Invocation.Work.Chat
	owed, err := d.notice(ctx, batch, failure, now)
	if err != nil || ctx.Err() != nil {
		return err
	}
	if owed {
		owing := map[string]any{"category": failure.Category, "retry_after_at": failure.At, "retry_after_text": failure.Hint, "notice": failure.Notice}
		// The retold notice is checked against the input the run saw.
		if cursor, ok := batch.Invocation.Payload["context_cursor"]; ok && !failure.Final {
			owing["context_cursor"], owing["self_user_id"] = cursor, subject.SelfUserID
		}
		return d.Store.settle(d.Service, d.Person, subject.ChannelID, []string{subject.EventID}, map[string]any{
			"attempt_count": batch.Limit, "last_error_category": category, "run_id": batch.Invocation.RunID, "max_attempts": batch.Limit,
			"next_attempt_at": base.FormatRFC3339(now.Add(backoff(batch.Limit)).UTC()), "notice_owed": owing,
		})
	}
	ids := []string{subject.EventID}
	if failure.Final {
		// The notice answers everything the run was given.
		ids = append(ids, batch.IDs...)
	}
	if err := d.Store.settle(d.Service, d.Person, subject.ChannelID, ids, nil); err != nil {
		return err
	}
	d.event(batch, batch.Limit, "chat_dispatch.abandoned", map[string]any{"error_category": category})
	return nil
}

// backoff is how long a head waits after its attempt.
func backoff(attempt int) time.Duration {
	return []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}[min(max(attempt, 1)-1, 3)]
}

func (d Dispatcher) event(batch *Batch, attempt int, kind string, payload map[string]any) {
	if d.Recorder == nil {
		return
	}
	payload["event_id"], payload["run_id"] = batch.Invocation.Work.Chat.EventID, batch.Invocation.RunID
	payload["attempt_count"], payload["max_attempts"] = min(attempt, batch.Limit), batch.Limit
	d.Recorder.Event(batch.Invocation.RunID, batch.Attributes, kind, payload)
}

// notice tells the thread of batch's failure, unless it was told or has
// gone on without the member. Owed is a notice an outage, or a reception not
// ready, held back.
func (d Dispatcher) notice(ctx context.Context, batch *Batch, failure Failure, now time.Time) (owed bool, err error) {
	subject := batch.Invocation.Work.Chat
	channel, thread := subject.ChannelID, subject.ThreadID
	state, _, err := d.Store.thread(d.Service, d.Person, channel, thread)
	if err != nil {
		return false, err
	}
	notices, _ := state["system_notices"].([]any)
	for _, raw := range notices {
		row, _ := raw.(map[string]any)
		if row["kind"] == "workflow_error" && row["source_event_id"] == subject.EventID {
			return false, nil
		}
	}
	if !d.Ready(channel) {
		return true, nil
	}
	// A failed guest may have been overtaken by another participant; an
	// attempt that saw no input cannot have been, and a request given up at
	// once is always told.
	if raw, ok := batch.Invocation.Payload["context_cursor"]; ok && !failure.Final {
		var last string
		if err := base.DecodeJSON(raw, &last); err != nil {
			return false, err
		}
		if overtaken, err := d.overtaken(ctx, channel, thread, subject.SelfUserID, last); err != nil || overtaken {
			return outage(err), nil
		}
	}
	reason := base.ReasonFailed
	body := base.T(d.Language, "commands.workflows.chat_conversation_workflow.incomplete_escalation")
	if failure.Category == "rate_limited" {
		reason = base.ReasonRateLimited
		const key = "commands.workflows.common."
		message, guidance, retry := "rate_limited_escalation", "rate_limited_retry_chat", failure.Hint
		if at, err := time.Parse(time.RFC3339, strings.TrimSpace(failure.At)); err == nil {
			message, guidance, retry = message+"_with_reset", "rate_limited_retry_at", at.Local().Format("2006-01-02 15:04:05-07:00")
		} else if retry != "" {
			message += "_with_hint"
		}
		body = base.T(d.Language, key+message, "retry_after", retry, "retry_guidance", base.T(d.Language, key+guidance))
	} else if failure.Notice != "" {
		body = failure.Notice
	}
	status, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: reason, PersonID: d.Person, RunID: batch.Invocation.RunID,
		Subject: subject.EventID, RetryAfterAt: failure.At, RetryAfterText: failure.Hint})
	if err != nil {
		return false, err
	}
	post, err := d.Client.PostMessage(ctx, channel, body, thread, integrations.ChatPostOptions{Status: &status})
	if err != nil {
		return outage(err), nil
	}
	return false, d.Store.saveThread(d.Service, d.Person, channel, thread, nil, func(state map[string]any) {
		entries, _ := state["system_notices"].([]any)
		state["system_notices"] = append(entries, map[string]any{"kind": "workflow_error", "reason": reason, "person_id": d.Person,
			"source_event_id": subject.EventID, "message_id": post.MessageID, "run_id": batch.Invocation.RunID,
			"retry_after_at": failure.At, "retry_after_text": failure.Hint, "recorded_at": base.FormatRFC3339(now.UTC())})
	})
}

// overtaken is whether another participant wrote in thread after last. A
// thread that cannot be read to tell is its history's outage.
func (d Dispatcher) overtaken(ctx context.Context, channel, thread, self, last string) (bool, error) {
	seen := map[string]bool{}
	for cursor := ""; ; {
		page, err := d.Client.ListThreadEvents(ctx, channel, thread, cursor, 100)
		if err != nil {
			return false, history(err)
		}
		for _, event := range page.Events {
			if event.Status == nil && event.AuthorID != self && event.Position() > last {
				return true, nil
			}
		}
		cursor = page.Cursor
		if cursor == "" {
			return false, nil
		}
		if seen[cursor] {
			return false, unavailable{errors.New("repeated thread history cursor")}
		}
		seen[cursor] = true
	}
}

func (d Dispatcher) saveActions(batch *Batch, record *observability.RunRecord) error {
	subject := batch.Invocation.Work.Chat
	var posted map[string]any
	participated := false
	for _, raw := range record.ProviderEvidence {
		row, _ := raw.(map[string]any)
		switch recordText(row, "type") {
		case "chat_post", "chat_reply":
			posted, _ = row["payload"].(map[string]any)
			participated = true
		case "chat_reaction":
			participated = true
		}
	}
	if !participated {
		return nil
	}
	messageID := recordText(posted, "message_id")
	text := strings.TrimSpace(d.Client.RenderParticipantText(recordText(posted, "text"), batch.Labels))
	var messages []map[string]any
	mentions := d.Client.MentionedUserIDs(text)
	if messageID != "" && text != "" && recordText(posted, "thread_id") == subject.ThreadID {
		occurred := recordText(posted, "occurred_at")
		if _, err := time.Parse(time.RFC3339Nano, occurred); err != nil {
			return err
		}
		messages = append(messages, map[string]any{"channel_id": subject.ChannelID, "thread_id": subject.ThreadID, "message_id": messageID, "occurred_at": occurred, "author_id": subject.SelfUserID, "text": text, "mentions": mentions, "is_bot_message": true})
	}
	return d.Store.saveThread(d.Service, d.Person, subject.ChannelID, subject.ThreadID, messages, func(state map[string]any) {
		participants, _ := state["participants"].([]any)
		if !slices.Contains(participants, any(d.Person)) {
			state["participants"] = append(participants, d.Person)
		}
	})
}
