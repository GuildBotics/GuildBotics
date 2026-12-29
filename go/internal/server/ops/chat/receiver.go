package chat

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

const (
	startupBackfillWindow = time.Hour
	threadLookback        = 24 * time.Hour
	backfillInterval      = 5 * time.Minute
	backfillOverlap       = time.Minute
	backfillLimit         = 100
)

type receiver struct {
	startedAt       time.Time
	store           Store
	service, person string
	chat            integrations.ChatService
}

func (r receiver) backfill(ctx context.Context, policy subscription, now time.Time) error {
	root, err := r.store.root(r.service, r.person, false)
	if err != nil {
		return err
	}
	floor, err := r.store.readRecord(filepath.Join(root, "receive_cutoff.json"))
	if err != nil {
		return err
	}
	cutoff, _ := time.Parse(time.RFC3339Nano, recordText(floor, "cutoff"))
	cursorPath, _, err := r.store.channelFiles(r.service, r.person, policy.ID)
	if err != nil {
		return err
	}
	cursor, err := r.store.readRecord(cursorPath)
	if err != nil {
		return err
	}
	previous, _ := time.Parse(time.RFC3339Nano, recordText(cursor, "watermark"))
	// Keep the initial window fixed across failed startup reads.
	since := cmp.Or(r.startedAt, now).Add(-startupBackfillWindow)
	if !previous.IsZero() {
		since = previous.Add(-backfillOverlap)
	}
	if cutoff.After(since) {
		since = cutoff
	}
	query := integrations.ChannelEventsQuery{Since: since.Add(-threadLookback), Limit: backfillLimit}
	seen := map[string]bool{}
	latest := map[string]time.Time{}
	for {
		page, err := r.chat.ListChannelEvents(ctx, policy.ID, query)
		if err != nil {
			return err
		}
		for _, event := range page.Events {
			if !event.IsThreadReply {
				latest[event.ThreadID] = event.LatestReply
			}
			if !event.OccurredAt.Before(since) && event.OccurredAt.After(cutoff) {
				if err := r.store.receive(r.service, r.person, event, policy.Participation); err != nil {
					return err
				}
			}
		}
		if page.Cursor == "" {
			break
		}
		if seen[page.Cursor] {
			return errors.New("repeated channel history cursor")
		}
		seen[page.Cursor] = true
		query.Cursor = page.Cursor
	}
	if err := r.backfillThreads(ctx, root, policy, since, cutoff, latest); err != nil {
		return err
	}
	// Advance only after every read succeeds, including on quiet channels.
	if !now.After(previous) {
		return nil
	}
	return r.store.Writes.Transaction(func(w *base.Writer) error {
		record, err := r.store.readRecord(cursorPath)
		if err != nil {
			return err
		}
		stored, _ := time.Parse(time.RFC3339Nano, recordText(record, "watermark"))
		if !now.After(stored) {
			return nil
		}
		record["watermark"] = base.FormatRFC3339(now.UTC())
		return writeRecord(w, cursorPath, record)
	})
}

func (r receiver) backfillThreads(ctx context.Context, root string, policy subscription, since, cutoff time.Time, latest map[string]time.Time) error {
	channel, err := segment(policy.ID)
	if err != nil {
		return err
	}
	files, err := r.store.entries(filepath.Join(root, "threads", channel))
	if err != nil {
		return err
	}
	threads := map[string]time.Time{}
	for _, file := range files {
		if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		thread := strings.TrimSuffix(file.Name(), ".json")
		state, cached, err := r.store.thread(r.service, r.person, policy.ID, thread)
		if err != nil {
			return err
		}
		if original := recordText(state, "thread_id"); original != "" {
			thread = original
		}
		if recordText(state, "backfill_disabled_reason") != "" {
			delete(latest, thread)
			continue
		}
		start := since
		if len(cached) != 0 {
			at, _ := time.Parse(time.RFC3339Nano, recordText(cached[len(cached)-1], "occurred_at"))
			if overlap := at.Add(-backfillOverlap); overlap.After(start) {
				start = overlap
			}
		}
		threads[thread] = start
	}
	// Tracked threads outside channel history still need a direct read.
	for thread, at := range latest {
		if at.Before(since) || !at.After(cutoff) {
			delete(threads, thread)
		} else if _, tracked := threads[thread]; !tracked {
			threads[thread] = since
		}
	}
	for thread, start := range threads {
		seen := map[string]bool{}
		for cursor := ""; ; {
			page, err := r.chat.ListThreadEvents(ctx, policy.ID, thread, cursor, backfillLimit)
			if service, ok := errors.AsType[*base.ServiceError](err); ok && service.IsNotFound() {
				if err := r.store.saveThread(r.service, r.person, policy.ID, thread, nil, func(row map[string]any) {
					row["backfill_disabled_reason"], row["last_backfill_error"] = "thread_not_found", "thread_not_found"
					row["backfill_error_count"] = recordNumber(row["backfill_error_count"]) + 1
				}); err != nil {
					return err
				}
				break
			}
			if err != nil {
				return err
			}
			for _, event := range page.Events {
				if event.IsThreadReply && !event.OccurredAt.Before(start) && event.OccurredAt.After(cutoff) {
					if err := r.store.receive(r.service, r.person, event, policy.Participation); err != nil {
						return err
					}
				}
			}
			cursor = page.Cursor
			if cursor == "" {
				break
			}
			if seen[cursor] {
				return errors.New("repeated thread history cursor")
			}
			seen[cursor] = true
		}
	}
	return nil
}

type Reception struct {
	Provider                                                string
	Listener, AuthFailed, MissingCredential, MissingChannel bool
	Subscriptions, Events, Errors                           int
	Connection                                              any
}

// Receive runs a member's live subscription and periodic channel history catch-up.
func (c *Connections) Receive(ctx context.Context, store Store, service, person string, metadata map[string]any, factory *integrations.Factory, now func() time.Time, heartbeat func(string, string), report func(Reception)) error {
	policies := subscriptions(metadata)
	if len(policies) == 0 {
		return nil
	}
	health := Reception{Provider: service, Subscriptions: len(policies)}
	defer func() { health.Listener = false; report(health) }()
	client, err := factory.ChatService()
	if err != nil {
		return err
	}
	r := receiver{startedAt: now(), store: store, service: service, person: person, chat: client}
	wake := make(chan struct{}, 1)
	listener, err := c.subscribe(ctx, factory, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	if err != nil {
		if failure, ok := errors.AsType[*base.ServiceError](err); ok && failure.Key() == "integrations.resources.missing_credential" {
			health.MissingCredential = true
			report(health)
			<-ctx.Done()
			return nil
		}
		return err
	}
	health.Listener = true
	health.Connection = listener.group
	defer listener.Stop(context.WithoutCancel(ctx))
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	type catchupResult struct {
		channel string
		err     error
	}
	catchupCtx, cancel := context.WithCancelCause(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(nil); workers.Wait() }()
	defer func() {
		for _, policy := range policies {
			if policy.ID != "" {
				heartbeat(policy.ID, "unavailable")
			}
		}
	}()
	results := make(chan catchupResult)
	last := map[string]time.Time{}
	resolvedAt := map[int]time.Time{}
	catchingUp := map[string]bool{}
	var waiting []integrations.ChatEvent
	for ctx.Err() == nil {
		at := now()
		health.AuthFailed = listener.AuthFailed()
		if listener.Terminated() {
			health.Errors++
			return errors.New("chat listener terminated")
		}
		health.MissingChannel = false
		active := map[string]subscription{}
		for i, policy := range policies {
			if policy.ID == "" && policy.Name != "" {
				if previous := resolvedAt[i]; !previous.IsZero() && at.Sub(previous) < 5*time.Second {
					health.MissingChannel = true
					continue
				}
				resolvedAt[i] = at
				id, found, err := client.ResolveChannelID(ctx, policy.Name)
				if err != nil || !found {
					health.MissingChannel = true
					if err != nil {
						health.Errors++
					}
					continue
				}
				policy.ID = id
				policies[i] = policy
			}
			if policy.ID != "" {
				if _, found := active[policy.ID]; !found {
					active[policy.ID] = policy
				}
			}
		}
		events := listener.DrainEvents()
		health.Events += len(events)
		waiting = append(waiting, events...)
		for len(waiting) > 0 {
			event := waiting[0]
			if policy, ok := active[event.ChannelID]; ok {
				if err := store.receive(service, person, event, policy.Participation); err != nil {
					break
				}
			}
			waiting = waiting[1:]
		}
		for channel, policy := range active {
			state := "unavailable"
			if listener.Connected() {
				state = "ready"
			}
			if state == "ready" && len(waiting) > 0 {
				state = "catching_up"
			}
			previous := last[channel]
			if !catchingUp[channel] && (previous.IsZero() || at.Sub(previous) >= backfillInterval) {
				catchingUp[channel] = true
				workers.Go(func() {
					defer func() {
						if recover() != nil {
							cancel(errors.New("chat backfill panicked"))
						}
					}()
					err := r.backfill(catchupCtx, policy, at)
					select {
					case results <- catchupResult{channel, err}:
					case <-catchupCtx.Done():
					}
				})
			}
			if state == "ready" {
				if catchingUp[channel] {
					state = "catching_up"
				}
			}
			heartbeat(channel, state)
		}
		report(health)
		select {
		case result := <-results:
			delete(catchingUp, result.channel)
			_, busy := errors.AsType[*base.SharedWriteBusyError](result.err)
			if !busy {
				last[result.channel] = now()
				if result.err != nil {
					health.Errors++
				}
			}
		case <-listener.group.failed:
			return errors.New("chat broadcast stopped")
		case <-catchupCtx.Done():
			if ctx.Err() == nil {
				return context.Cause(catchupCtx)
			}
			return nil
		case <-ticker.C:
		case <-wake:
		}
	}
	return nil
}
