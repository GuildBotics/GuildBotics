package member

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/runhistory"
	"guildbotics/go/internal/workspace"
)

var evidenceKinds = map[string]string{
	"checks retry": "checks_retry", "ticket comment": "issue_comment", "ticket create": "issue_create", "ticket update": "issue_update",
	"pr comment": "pr_comment", "pr create": "pr_create", "pr update": "pr_update", "pr review": "pr_review",
	"pr review-comment": "pr_review_comment", "pr reply": "pr_reply", "ticket reaction add": "reaction_add", "pr reaction add": "reaction_add",
	"chat post": "chat_post", "chat reply": "chat_reply", "chat reaction add": "chat_reaction", "chat noop": "chat_noop",
	"git commit": "git_commit", "git push": "git_push", "git publish": "git_publish",
}

func asObject(v any) map[string]any { obj, _ := v.(map[string]any); return obj }

func evidence(item any) (string, map[string]any) {
	kept := asObject(item)
	return textAt(kept, "type"), objectAt(kept, "payload")
}

func (s *session) snapshot() (observability.RunRecord, error) {
	var none observability.RunRecord
	inv := s.invocation
	if inv == nil || inv.RunID == "" {
		return none, capability.Refusal("cli.member.run.required_any")
	}
	record, err := observability.OpenRunStore(s.service.Workspace).Read(inv.RunID)
	if err != nil {
		return none, capability.Refusal("capabilities.task_runs.store_failed")
	}
	if record == nil {
		return none, capability.Refusal("cli.member.run.required_any")
	}
	for key, expected := range map[string]string{"kind": inv.WorkKind, "identity": inv.WorkIdentity} {
		if actual, found := record.WorkIdentity[key]; found && actual != expected {
			return none, capability.Refusal("capabilities.task_runs.identity_changed")
		}
	}
	if record.MemberID != inv.PersonID || record.WorkKind != inv.WorkKind || record.RunID != inv.RunID {
		return none, capability.Refusal("capabilities.task_runs.identity_changed")
	}
	return *record, nil
}

func (s *session) startRun() error {
	inv := s.invocation
	if inv == nil || inv.RunID == "" || inv.Access.ReadOnly {
		return nil
	}
	store := observability.OpenRunStore(s.service.Workspace)
	record, err := store.Read(inv.RunID)
	if err != nil {
		return err
	}
	if record != nil {
		return nil
	}
	device, err := workspace.EnsureDeviceIdentity(s.service.Data, s.service.MachineName, s.service.Now())
	if err != nil {
		return err
	}
	return s.writes.Transaction(func(w *base.Writer) error {
		existing, err := store.Read(inv.RunID)
		if existing != nil || err != nil {
			return err
		}
		_, err = store.Start(w, observability.RunRecord{
			RunID: inv.RunID, WorkKind: inv.WorkKind, WorkIdentity: observability.WorkIdentity{"kind": inv.WorkKind, "identity": inv.WorkIdentity},
			ExecutionMode: observability.Autonomous, Status: observability.Running, MemberID: inv.PersonID, DeviceID: device.DeviceID, Source: "member",
			StartedAt: base.FormatRFC3339(s.service.Now()),
		}, s.mask)
		return err
	})
}

func (s *session) appendEvidence(kind string, payload any) error {
	if s.invocation == nil || s.invocation.RunID == "" {
		return nil
	}
	return s.writes.Transaction(func(w *base.Writer) error {
		current, err := s.snapshot()
		if err != nil {
			return err
		}
		if kind == "chat_reaction" {
			for _, item := range current.ProviderEvidence {
				key, old := evidence(item)
				if key == kind && reflect.DeepEqual(old, s.mask.Redact(payload)) {
					return nil
				}
			}
		}
		return s.appendWith(w, current, kind, payload)
	})
}

func (s *session) appendWith(w *base.Writer, record observability.RunRecord, kind string, payload any) error {
	_, err := observability.OpenRunStore(s.service.Workspace).Append(w, record, map[string]any{
		"kind": "evidence", "evidence_type": kind, "payload": payload,
	}, base.FormatRFC3339(s.service.Now()), s.mask)
	if err != nil {
		return capability.Refusal("capabilities.task_runs.store_failed")
	}
	return nil
}

func (s *session) control() (answer, error) {
	p := s.command
	inv := s.invocation
	inChat := inv != nil && inv.ChatSubject != nil
	if strings.HasPrefix(p.Name, "task ") && inChat {
		return answer{}, capability.Refusal("cli.member.run.chat_event")
	}
	if strings.HasPrefix(p.Name, "chat ") && !inChat {
		return answer{}, capability.Refusal("cli.member.chat_updates.invalid_run")
	}
	if p.Name == "chat noop" {
		subject := inv.ChatSubject
		return answer{payload: map[string]any{"service": subject.Service, "channel_id": subject.ChannelID, "thread_id": subject.ThreadID, "event_id": subject.EventID, "reason": *s.body, "noop": true}}, nil
	}
	record, err := s.snapshot()
	if err != nil {
		return answer{}, err
	}
	if p.Name == "task status" {
		return plain(s.completionStatus(record))
	}
	// Only a comment on the requested item after delivery answers the request.
	pending := map[string]bool{}
	for _, item := range record.ProviderEvidence {
		kind, payload := evidence(item)
		switch kind {
		case "instruction_delivered":
			batch, err := execution.ReadInstructions(asObject(item)["payload"])
			if err != nil {
				return answer{}, err
			}
			for _, i := range batch {
				if i.Service == "member" {
					pending[i.URL] = true
				}
			}
		case "issue_comment", "pr_comment":
			delete(pending, textAt(objectAt(payload, "target"), "url"))
		}
	}
	for url := range pending {
		return answer{}, capability.Refusal("cli.member.instruct_reply", "url", url)
	}
	status := observability.Completion(p.Text("status"))
	if p.Name == "checks await" {
		status = observability.AwaitingChecks
	}
	summary := *s.body
	remains := p.Flag("work-remains")
	ticketWork := inv.WorkKind == "ticket"
	if remains && (!ticketWork || status != observability.Done) {
		return answer{}, capability.Refusal("capabilities.task_runs.work_remains_status")
	}
	var paused bool
	if status != observability.AwaitingChecks {
		paused, err = s.checkCompletion(record, status, summary, remains)
		if err != nil {
			return answer{}, err
		}
	}
	waiting, err := s.waiting(record, status)
	if err != nil {
		return answer{}, err
	}
	subjectType, subjectID, subjectURL := inv.WorkKind, inv.WorkIdentity, ""
	if inChat {
		subjectType, subjectID = "chat", chatSubjectID(inv.ChatSubject)
	} else if inv.WorkKind == "chat" {
		subjectType = "chat_thread"
	} else if slices.Contains([]string{"ticket", "ticket_mention", "pull_request", "pull_request_review"}, inv.WorkKind) {
		subjectURL = inv.WorkIdentity
	}
	readiness := []*branvil.Readiness{}
	var waitPlans []*branvil.Readiness
	if !paused && (status == observability.Done || status == observability.AwaitingChecks) {
		readiness, err = s.readiness(record, remains, status)
		if err != nil {
			return answer{}, err
		}
		var blockers []string
		failed := false
		for _, pr := range readiness {
			if checks := pr.RequiredChecks(); checks != nil && (*checks == branvil.HeadChecksRunning || *checks == branvil.HeadChecksFailed) {
				blockers = append(blockers, pr.Target.URL+": "+string(*checks))
				failed = failed || *checks == branvil.HeadChecksFailed
				waitPlans = append(waitPlans, pr)
			}
		}
		switch {
		case status == observability.Done && len(blockers) > 0:
			return answer{}, capability.Refusal("cli.member.required_checks_incomplete", "blockers", strings.Join(blockers, "; "))
		case status == observability.AwaitingChecks && len(waitPlans) == 0:
			return answer{}, capability.Refusal("cli.member.checks_none")
		case status == observability.AwaitingChecks && failed:
			return answer{}, capability.Refusal("cli.member.checks_not_awaitable", "blockers", strings.Join(blockers, "; "))
		}
	}
	if ticketWork || status == observability.AwaitingChecks {
		if err := s.guard(); err != nil {
			return answer{}, err
		}
	}
	destinations := map[string][2]string{}
	if inChat && len(waitPlans) > 0 && s.holder != "" {
		code, err := s.agent("code_hosting_service")
		if err != nil {
			return answer{}, err
		}
		defer code.Close()
		for _, pr := range waitPlans {
			work, err := s.pullClaim(code, pr.Target.URL, true)
			if err != nil {
				return answer{}, err
			}
			destinations[pr.Target.URL] = work
		}
	}
	err = s.writes.Transaction(func(w *base.Writer) error {
		current, err := s.snapshot()
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(record, current) {
			return capability.Refusal("capabilities.task_runs.identity_changed")
		}
		for _, pr := range waitPlans {
			kind, identity := inv.WorkKind, inv.WorkIdentity
			if dest, ok := destinations[pr.Target.URL]; ok {
				kind, identity = dest[0], dest[1]
			}
			meta, err := base.NewWorkflowStatus(base.WorkflowStatusFields{
				Reason: base.ReasonAwaitingChecks, PersonID: inv.PersonID, RunID: inv.RunID,
				WorkKind: kind, WorkIdentity: identity, Subject: subjectID, Head: pr.Head,
			})
			if err != nil {
				return err
			}
			if err := s.appendWith(w, current, "checks_awaited", map[string]any{"target": targetPayload(&pr.Target), "meta": decodedPayload(meta.Payload())}); err != nil {
				return err
			}
		}
		if ticketWork && !paused {
			reason := base.WorkflowStatusReason(status)
			if status == observability.Done {
				reason = base.ReasonCompleted
				if remains {
					reason = base.ReasonWorkRemaining
				}
			}
			meta, err := base.NewWorkflowStatus(base.WorkflowStatusFields{
				Reason: reason, PersonID: inv.PersonID, RunID: inv.RunID, WorkKind: inv.WorkKind, WorkIdentity: inv.WorkIdentity,
			})
			if err != nil {
				return err
			}
			if err := s.appendWith(w, current, "ticket_work", map[string]any{"status": decodedPayload(meta.Payload())}); err != nil {
				return err
			}
		}
		record, err = observability.OpenRunStore(s.service.Workspace).RecordCompletion(w, inv.RunID, observability.RunCompletion{
			Result:   observability.RunResult{SubjectType: subjectType, SubjectID: subjectID, SubjectURL: subjectURL, Status: status, WaitingFor: waiting},
			MemberID: inv.PersonID, Summary: summary, Now: base.FormatRFC3339(s.service.Now()),
		}, s.mask)
		return err
	})
	if err != nil {
		return answer{}, err
	}
	payload, err := s.completionStatus(record)
	if err != nil {
		return answer{}, err
	}
	if status == observability.Done || status == observability.AwaitingChecks {
		items := []any{}
		for _, pr := range readiness {
			raw, err := base.EncodeJSON(pr)
			if err != nil {
				return answer{}, err
			}
			item := asObject(decodedPayload(raw))
			item["url"] = pr.Target.URL
			items = append(items, item)
		}
		payload["pr_readiness"] = items
	}
	if (status == observability.Asking || status == observability.Blocked) && len(waiting) == 0 {
		payload["notification"] = base.T(s.language, "capabilities.task_runs.owner_notified")
	}
	return answer{payload: payload}, nil
}

func decodedPayload(raw []byte) any { data, _ := base.ParseJSON(raw); return data }

func commentEvidence(kind string) bool {
	return slices.Contains([]string{"issue_comment", "pr_comment", "pr_review", "pr_review_comment", "pr_reply"}, kind)
}

func evidenceTypes(record observability.RunRecord) []string {
	kinds := []string{}
	for _, item := range record.ProviderEvidence {
		if kind, _ := evidence(item); kind != "" {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

func (s *session) checkCompletion(record observability.RunRecord, status observability.Completion, summary string, remains bool) (paused bool, err error) {
	inv := s.invocation
	if inv.ChatSubject == nil && s.service.Boundary != nil && status == observability.Done && !remains {
		paused, err = s.service.Boundary.Instructions.PausedFor(execution.Item(s.service.Workspace, inv.PersonID, inv.WorkKind, inv.WorkIdentity), inv.RunID)
		if err != nil || paused {
			return paused, err
		}
	}
	return false, s.checkEvidence(record, status, summary)
}

func (s *session) checkEvidence(record observability.RunRecord, status observability.Completion, summary string) error {
	inv := s.invocation
	chat := inv.ChatSubject != nil
	kinds := evidenceTypes(record)
	has := func(keys ...string) bool {
		return slices.ContainsFunc(keys, func(key string) bool { return slices.Contains(kinds, key) })
	}
	asking := status == observability.Asking || status == observability.Blocked
	if inv.Repair && asking {
		return capability.Refusal("capabilities.task_runs.repair_required")
	}
	if asking && !chat && !slices.ContainsFunc(kinds, commentEvidence) {
		return capability.Refusal("capabilities.task_runs.comment_required", "run_id", inv.RunID, "status", string(status))
	}
	enough := false
	switch status {
	case observability.AwaitingChecks:
		enough = has("checks_awaited")
	case observability.Blocked:
		enough = strings.TrimSpace(summary) != ""
	case observability.Asking:
		enough = !chat || has("chat_post", "chat_reply")
	case observability.Done:
		if chat {
			enough = has("chat_post", "chat_reply", "chat_reaction", "chat_noop", "work_instruction")
		} else {
			enough = has("checks_retry", "issue_comment", "pr_comment", "pr_review", "pr_review_comment", "pr_reply", "reaction_add", "pr_create", "pr_update", "git_publish", "issue_create")
			if enough && !inv.Repair && !has("pr_create") {
				for _, item := range record.ProviderEvidence {
					kind, payload := evidence(item)
					if kind == "git_publish" && textAt(payload, "commit_sha") != "" {
						enough = false
					}
				}
			}
		}
	}
	if !enough {
		return capability.Refusal("capabilities.task_runs.evidence_required")
	}
	return nil
}

func (s *session) completionStatus(record observability.RunRecord) (map[string]any, error) {
	result := record.Result
	if result == nil || record.FinishedAt == nil || record.Status == observability.Running {
		return nil, capability.Refusal("capabilities.task_runs.not_completed")
	}
	if _, err := s.checkCompletion(record, result.Status, record.SafeSummary, false); err != nil {
		return nil, err
	}
	kinds := evidenceTypes(record)
	return map[string]any{"completed": true, "run_id": record.RunID, "person_id": record.MemberID,
		"subject_type": result.SubjectType, "subject_id": result.SubjectID, "subject_url": result.SubjectURL, "status": result.Status,
		"summary": record.SafeSummary, "completed_at": record.FinishedAt, "waiting_for": result.WaitingFor,
		"evidence_count": len(kinds), "evidence_types": kinds}, nil
}

func (s *session) waiting(record observability.RunRecord, status observability.Completion) ([]string, error) {
	result := []string{}
	for _, id := range s.command.List("waiting-for") {
		if slices.Contains(result, id) {
			continue
		}
		if status != observability.Asking && status != observability.Blocked {
			return nil, capability.Refusal("capabilities.task_runs.waiting_status")
		}
		if err := s.checkAgentActive(id); err != nil {
			return nil, err
		}
		var found map[string]any
		for _, person := range s.people {
			if id != s.person.PersonID && textAt(person, "person_id") == id {
				found = person
				break
			}
		}
		if found == nil {
			return nil, capability.Refusal("capabilities.task_runs.waiting_member", "person", id)
		}
		received := textAt(found, "person_type") == "human"
		routines, _ := found["routine_commands"].([]any)
		if !received && slices.Contains(routines, any("workflows/ticket_driven_workflow")) {
			for _, item := range record.ProviderEvidence {
				kind, payload := evidence(item)
				if url := textAt(objectAt(payload, "target"), "url"); url != "" && commentEvidence(kind) {
					var err error
					received, err = s.receives(found, url)
					if err != nil {
						return nil, err
					}
					if received {
						break
					}
				}
			}
		}
		if !received {
			return nil, capability.Refusal("capabilities.task_runs.waiting_item", "person", id)
		}
		result = append(result, id)
	}
	return result, nil
}

func (s *session) receives(person map[string]any, url string) (bool, error) {
	peer := *s
	peer.person = config.Member{PersonID: textAt(person, "person_id"), Name: textAt(person, "name")}
	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(peer.person.PersonID)
	if err != nil {
		return false, capability.Refusal("capabilities.task_runs.store_failed")
	}
	history := runhistory.Read(peer.person.PersonID, records)
	agent, err := peer.agent("code_hosting_service")
	if err == nil {
		defer agent.Close()
		reaches, e := agent.CanReceivePullWork(s.ctx, url, history)
		err = e
		if err == nil {
			return reaches, nil
		}
	}
	if why, ok := errors.AsType[*base.ServiceError](err); !ok || !why.IsNotFound() && !why.IsUnsupported() {
		return false, err
	}
	tickets, err := peer.agent("ticket_service")
	if err != nil {
		return false, err
	}
	defer tickets.Close()
	candidate, err := tickets.ReceiveTicketCandidate(s.ctx, url, history)
	if why, ok := errors.AsType[*base.ServiceError](err); ok && why.IsNotFound() {
		return false, nil
	}
	return candidate != nil && !runhistory.Mentions(peer.person.PersonID, records).Processed(candidate), err
}

func (s *session) readiness(record observability.RunRecord, remains bool, status observability.Completion) ([]*branvil.Readiness, error) {
	inv := s.invocation
	urls := evidenceURLs(record.ProviderEvidence)
	add := func(url string) {
		if url != "" && !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	needsRepairPull := inv.Repair && inv.WorkKind != "pull_request_review" && status == observability.Done &&
		!slices.Contains(evidenceTypes(record), "checks_retry")
	ticket := inv.WorkKind == "ticket"
	if inv.WorkKind == "pull_request" {
		add(inv.WorkIdentity)
	}
	if len(urls) == 0 && !ticket && !needsRepairPull {
		return []*branvil.Readiness{}, nil
	}
	code, err := s.agent("code_hosting_service")
	if err != nil {
		return nil, err
	}
	defer code.Close()
	openLinked := false
	if ticket {
		var cursor string
		for {
			page, err := code.Read(s.ctx, branvil.TicketPullRequests, inv.WorkIdentity, nil, cursor)
			if err != nil {
				return nil, err
			}
			for _, raw := range page.Items {
				link := asObject(decodedPayload(raw))
				url := textAt(link, "url")
				add(url)
				if link["state"] == "open" {
					openLinked = true
					if status == observability.Done && !remains && !inv.Repair && link["closes"] != true {
						pull, err := code.PullView(s.ctx, url)
						if err != nil {
							return nil, err
						}
						if pull.State == "open" && strings.EqualFold(pull.Author, inv.PersonID) {
							return nil, capability.Refusal("capabilities.task_runs.closing_link_required")
						}
					}
				}
			}
			if page.Continuation == nil || *page.Continuation == "" {
				break
			}
			cursor = *page.Continuation
		}
	}
	if remains && !openLinked {
		return nil, capability.Refusal("capabilities.task_runs.work_remains_open_pr")
	}
	results := []*branvil.Readiness{}
	for _, url := range urls {
		pull, err := code.PullView(s.ctx, url)
		if err != nil {
			return nil, err
		}
		if needsRepairPull && (pull.State == "open" || pull.Merged) {
			repairs, err := s.repairs(code, pull)
			if err != nil {
				return nil, err
			}
			needsRepairPull = !repairs
		}
		if pull.State != "open" || !strings.EqualFold(pull.Author, inv.PersonID) {
			continue
		}
		report, err := code.Readiness(s.ctx, url, false, branvil.MaxAgentLogTail)
		if err != nil {
			return nil, err
		}
		results = append(results, report)
	}
	if needsRepairPull {
		return nil, capability.Refusal("capabilities.task_runs.repair_required")
	}
	return results, nil
}

// repairs reports whether pull is an open repair, or a merged one that no
// failure reported on its ticket includes. A pull request can merge at any time
// around a run. Unlike patrol, completion still counts a repair ticket closed
// by verification during the run.
func (s *session) repairs(code *branvil.Agent, pull *branvil.PullView) (bool, error) {
	tickets, err := s.agent("ticket_service")
	if err != nil {
		return false, err
	}
	defer tickets.Close()
	for _, link := range code.LocalTicketLinks(pull) {
		ticket, err := tickets.TicketView(s.ctx, link.URL)
		if err != nil {
			return false, err
		}
		if !ticket.Repair {
			continue
		}
		if pull.State == "open" {
			return true, nil
		}
		// A finished repair of other work is no evidence for this one.
		if ticket.State != "open" && !slices.Contains([]string{link.URL, pull.URL}, s.invocation.WorkIdentity) {
			continue
		}
		merged, err := code.RepairMerged(s.ctx, pull, link.URL)
		if err != nil || merged {
			return merged, err
		}
	}
	return false, nil
}

func evidenceURLs(items []any) []string {
	var urls []string
	add := func(url string) {
		if url != "" && !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	for _, item := range items {
		_, payload := evidence(item)
		if target := objectAt(payload, "target"); target["kind"] == "pull_request" {
			add(textAt(target, "url"))
		}
		pulls, _ := payload["pull_requests"].([]any)
		for _, raw := range pulls {
			add(textAt(asObject(raw), "url"))
		}
	}
	return urls
}
