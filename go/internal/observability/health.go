package observability

// Durable device health, folded from recorded facts rather than current
// settings.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// InferenceKey is the service and provider of an inference call's end.
func InferenceKey(r any) (service, provider string, ok bool) {
	attributes := get(r, "attributes")
	service = str(attributes, "credential.provider")
	kind := str(r, "type")
	if str(r, "kind") != "event" || kind != "span.finished" && kind != "span.failed" || service != "llm" && service != "jev" {
		return "", "", false
	}
	return service, str(attributes, "llm.provider"), true
}

func healthTimestamp(r any) (time.Time, bool) {
	return recordTime(str(r, "timestamp"))
}

type latestValue struct {
	at    time.Time
	value any
}

// keep records value under key unless a later one is there.
func keep(latest map[[2]string]latestValue, key [2]string, at time.Time, value any) {
	if found, ok := latest[key]; !ok || !at.Before(found.at) {
		latest[key] = latestValue{at, value}
	}
}

func sortedKeys[V any](m map[[2]string]V) [][2]string {
	keys := make([][2]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0] < keys[j][0] || keys[i][0] == keys[j][0] && keys[i][1] < keys[j][1]
	})
	return keys
}

// LastCLIAgentTurns is each member's last finished or failed turn of each
// CLI agent.
func (d Diagnostics) LastCLIAgentTurns() any {
	records, _ := d.recordsAfter(nil)
	latest := map[[2]string]latestValue{}
	for _, r := range records {
		a, p := get(r, "attributes"), get(r, "payload")
		person, tool := str(r, "person_id"), str(a, "agent.adapter")
		when, ok := healthTimestamp(r)
		kind := str(r, "type")
		if !ok || kind != "span.finished" && kind != "span.failed" || !eqStr(get(a, "agent.kind"), "cli_agent") ||
			person == "" || tool == "" {
			continue
		}
		if _, isBool := get(p, "model_specified").(bool); !isBool {
			continue
		}
		keep(latest, [2]string{person, tool}, when, map[string]any{"person_id": person, "agent": tool,
			"model": str(p, "model"), "model_specified": get(p, "model_specified"), "effort": str(p, "effort"),
			"timestamp": get(r, "timestamp")})
	}
	turns := []any{}
	for _, key := range sortedKeys(latest) {
		turns = append(turns, latest[key].value)
	}
	return turns
}

// InferenceFailures is the failure of each inference provider's latest
// call, when it failed for a known reason.
func (d Diagnostics) InferenceFailures() any {
	records, _ := d.recordsAfter(nil)
	latest := map[[2]string]latestValue{}
	for _, r := range records {
		service, provider, ok := InferenceKey(r)
		if !ok {
			continue
		}
		when, ok := healthTimestamp(r)
		if !ok {
			continue
		}
		failed := eqStr(get(r, "type"), "span.failed")
		a := get(r, "attributes")
		if failed && str(a, "error.category") == "" {
			continue
		}
		var failure any
		if failed {
			failure = map[string]any{"category": get(a, "error.category"), "timestamp": get(r, "timestamp"),
				"status_code": get(a, "error.status_code"), "response": str(a, "error.response")}
		}
		keep(latest, [2]string{service, provider}, when, failure)
	}
	llm := map[string]any{}
	var jev any
	for _, key := range sortedKeys(latest) {
		service, provider, failure := key[0], key[1], latest[key].value
		if service == "llm" && provider != "" && failure != nil {
			llm[provider] = failure
		} else if service == "jev" && provider == "" {
			jev = failure
		}
	}
	return map[string]any{"llm": llm, "jev": jev}
}

// SystemAlerts is the alerts the device's recorded facts open.
type SystemAlerts struct {
	alerts    map[string]map[string]any
	dismissed map[string]bool
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

var ErrAlertState = errors.New("invalid system alert state")

func (d Diagnostics) AlertStatePath() string {
	return filepath.Join(filepath.Dir(d.index), "system-alerts.json")
}

// Validate the whole record before using any part of it to update the file.
func (d Diagnostics) readAlerts() (SystemAlerts, any, error) {
	empty := SystemAlerts{alerts: map[string]map[string]any{}, dismissed: map[string]bool{}}
	data, _, err := d.area().ReadIfPresent(d.AlertStatePath())
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return empty, nil, err
	}
	state, err := base.ParseJSON(data)
	if err != nil {
		return empty, nil, err
	}
	alerts, hasAlerts := asArray(get(state, "alerts"))
	dismissed, hasDismissed := asArray(get(state, "dismissed"))
	cursor := get(state, "cursor")
	anchor, ok := asString(get(cursor, "anchor"))
	_, decodeErr := base64.StdEncoding.Strict().DecodeString(anchor)
	if !eqU64(get(state, "version"), 3) || !hasAlerts || !hasDismissed ||
		!ok || decodeErr != nil || !isU64(get(cursor, "offset")) || !isU64(get(cursor, "device")) || !isU64(get(cursor, "inode")) {
		return empty, nil, ErrAlertState
	}
	current := SystemAlerts{alerts: map[string]map[string]any{}, dismissed: map[string]bool{}}
	for _, item := range alerts {
		id := str(item, "id")
		actions, ok := asArray(get(item, "actions"))
		if id == "" || current.alerts[id] != nil || str(item, "code") == "" || !isU64(get(item, "occurrence_count")) ||
			!ok || slices.ContainsFunc(actions, func(action any) bool { return asText(action) == "" }) {
			return empty, nil, ErrAlertState
		}
		current.alerts[id] = cloneObject(item.(map[string]any))
	}
	for _, item := range dismissed {
		id := asText(item)
		if id == "" || current.dismissed[id] {
			return empty, nil, ErrAlertState
		}
		current.dismissed[id] = true
	}
	return current, state, nil
}

// ListSystemAlerts folds the facts recorded since the last call into the
// saved alerts, dismisses dismiss (empty for none), and answers the alerts
// to show. conditions are the alerts of what the caller finds wrong now,
// such as the agent environment's problems: each is shown, unless an alert
// of its id is, while it is given, and is never dismissed nor saved.
// Serialization by the caller covers load, fold, dismiss and save together.
func ListSystemAlerts(store Diagnostics, runtime any, conditions []map[string]any, dismiss string) ([]any, error) {
	this, state, err := store.readAlerts()
	if err != nil && dismiss != "" {
		return nil, err
	}
	records, next := store.recordsAfter(get(state, "cursor"))
	for _, r := range records {
		if eqStr(get(r, "kind"), "event") {
			this.apply(r)
		}
	}
	events := get(runtime, "events")
	provider := str(events, "events_chat_provider")
	type chatAlert struct{ person, code, severity string }
	chatAlerts := map[string]chatAlert{}
	var prefixes []string
	for _, kind := range [][3]string{
		{"events_auth_failed_persons", "credential", "critical"},
		{"events_missing_credential_persons", "credential_missing", "warning"},
	} {
		prefix := kind[1] + ":" + provider + ":"
		persons, _ := asArray(get(events, kind[0]))
		for _, person := range persons {
			if person, ok := person.(string); ok {
				chatAlerts[prefix+person] = chatAlert{person, kind[1], kind[2]}
			}
		}
		prefixes = append(prefixes, prefix)
	}
	failed := func(target string) bool { return eqStr(get(runtime, target, "state"), "failed") }
	for k := range this.dismissed {
		prefixed := false
		for _, prefix := range prefixes {
			prefixed = prefixed || strings.HasPrefix(k, prefix)
		}
		_, chat := chatAlerts[k]
		if k == "runtime:scheduler" && !failed("scheduler") ||
			k == "runtime:events" && !failed("events") || prefixed && !chat {
			delete(this.dismissed, k)
		}
	}
	visible := map[string]map[string]any{}
	for k, a := range this.alerts {
		visible[k] = cloneObject(a)
	}
	open := func(key string, make func() map[string]any) {
		if _, ok := visible[key]; !ok {
			visible[key] = make()
		}
	}
	conditionIDs := map[string]bool{}
	for _, condition := range conditions {
		id := str(condition, "id")
		conditionIDs[id] = true
		open(id, func() map[string]any { return cloneObject(condition) })
	}
	for _, target := range []string{"scheduler", "events"} {
		key := "runtime:" + target
		if failed(target) && !this.dismissed[key] {
			s := get(runtime, target)
			code := "scheduler_failed"
			if target == "events" {
				code = "events_failed"
			}
			open(key, func() map[string]any {
				return alert(key, code, "critical", firstNonEmpty(str(s, "stopped_at"), str(s, "started_at")),
					"", "", "", "", "", "", []any{"service", "diagnostics"})
			})
		}
	}
	for _, key := range sortedNames(chatAlerts) {
		chat := chatAlerts[key]
		if this.dismissed[key] {
			continue
		}
		actions := []any{"diagnostics", "setup"}
		if chat.code == "credential_missing" {
			actions = []any{"setup"}
		}
		open(key, func() map[string]any {
			return alert(key, chat.code, chat.severity, str(events, "started_at"), chat.person, "", provider, "", "", "", actions)
		})
	}
	// A present condition is not dismissed: it reappears while it lasts.
	if _, ok := visible[dismiss]; dismiss != "" && ok && !conditionIDs[dismiss] {
		delete(this.alerts, dismiss)
		this.dismissed[dismiss] = true
		delete(visible, dismiss)
	}
	saved := map[string]any{"version": uint64(3), "cursor": next, "alerts": this.values(), "dismissed": this.dismissedList()}
	if err == nil && !equal(state, saved) {
		err = store.area().Write(store.AlertStatePath(), []byte(compact(saved)))
	}
	alerts := make([]map[string]any, 0, len(visible))
	for _, key := range sortedNames(visible) {
		alerts = append(alerts, visible[key])
	}
	sort.SliceStable(alerts, func(i, j int) bool {
		a, b := alerts[i], alerts[j]
		ac, bc := !eqStr(a["severity"], "critical"), !eqStr(b["severity"], "critical")
		if ac != bc {
			return !ac
		}
		if x, y := str(a, "opened_at"), str(b, "opened_at"); x != y {
			return x < y
		}
		return str(a, "id") < str(b, "id")
	})
	shown := make([]any, len(alerts))
	for i, alert := range alerts {
		alert["dismissible"] = err == nil && !conditionIDs[str(alert, "id")]
		shown[i] = alert
	}
	return shown, err
}

func (s *SystemAlerts) values() []any {
	values := make([]any, 0, len(s.alerts))
	for _, key := range sortedNames(s.alerts) {
		values = append(values, s.alerts[key])
	}
	return values
}

func (s *SystemAlerts) dismissedList() []any {
	list := make([]any, 0, len(s.dismissed))
	for _, id := range sortedNames(s.dismissed) {
		list = append(list, id)
	}
	return list
}

func (s *SystemAlerts) open(key, code, severity string, r any, person, command, provider, trace, reason string, actions []any) {
	delete(s.dismissed, key)
	if a, ok := s.alerts[key]; ok {
		a["updated_at"] = clone(get(r, "timestamp"))
		count, ok := asU64(a["occurrence_count"])
		if !ok {
			count = 1
		}
		a["occurrence_count"] = count + 1
		if trace != "" {
			a["trace_id"] = trace
		}
		a["reason"] = reason
		return
	}
	s.alerts[key] = alert(key, code, severity, str(r, "timestamp"), person, command, provider, trace, reason, "", actions)
}

func (s *SystemAlerts) credential(service, scope string, r any, trace, reason string, actions []any, prefix string) {
	code, person, command, provider := "credential", scope, "", service
	switch service {
	case "llm":
		code, person, command, provider = "credential_llm", "", scope, ""
	case "jev":
		code, person, command, provider = "credential_jev", "", scope, ""
	}
	s.open(prefix+":"+service+":"+scope, code, "critical", r, person, command, provider, trace, reason, actions)
}

func (s *SystemAlerts) removeCause(person, trace string) {
	if trace == "" {
		return
	}
	for k, a := range s.alerts {
		if execution(k) && eqStr(a["person_id"], person) && eqStr(a["trace_id"], trace) {
			delete(s.alerts, k)
		}
	}
}

func (s *SystemAlerts) undismiss(keys ...string) {
	for _, k := range keys {
		delete(s.alerts, k)
		delete(s.dismissed, k)
	}
}

func anyEqStr(v any, s string) bool {
	items, _ := asArray(v)
	for _, item := range items {
		if eqStr(item, s) {
			return true
		}
	}
	return false
}

func (s *SystemAlerts) apply(r any) {
	person, trace := str(r, "person_id"), str(r, "trace_id")
	payload := get(r, "payload")
	command := firstNonEmpty(str(r, "command"), str(payload, "command"))
	switch kind := str(r, "type"); kind {
	case "diagnostics.completed", "verify.completed":
		verify := kind == "verify.completed"
		if !verify && str(payload, "scope_person_id") == "" {
			members, providers := get(payload, "active_members"), get(payload, "providers")
			for key := range s.alerts {
				parts := strings.SplitN(key, ":", 3)
				if len(parts) != 3 || parts[0] != "credential" || parts[1] == "llm" || parts[1] == "jev" {
					continue
				}
				if !((!isArray(members) || parts[2] == "" || anyEqStr(members, parts[2])) &&
					(!isArray(providers) || anyEqStr(providers, parts[1]))) {
					delete(s.alerts, key)
				}
			}
		}
		groups := map[[2]string][]any{}
		checks, _ := asArray(get(payload, "checks"))
		for _, c := range checks {
			if !isObject(c) {
				continue
			}
			var service string
			if verify {
				if !eqStr(get(c, "code"), "llm_api_key") {
					continue
				}
				service = "llm"
			} else {
				if !eqBool(get(c, "credential"), true) {
					continue
				}
				service = str(c, "section")
			}
			scope := str(c, "person_id")
			if service == "llm" || service == "jev" {
				scope = str(get(c, "context"), "provider")
			}
			groups[[2]string{service, scope}] = append(groups[[2]string{service, scope}], c)
		}
		if verify && len(groups) == 0 {
			for k := range s.alerts {
				if strings.HasPrefix(k, "credential:llm:") {
					delete(s.alerts, k)
				}
			}
		}
		for _, key := range sortedKeys(groups) {
			service, scope := key[0], key[1]
			status := func(want string) bool {
				for _, c := range groups[key] {
					if eqStr(get(c, "status"), want) {
						return true
					}
				}
				return false
			}
			if status("error") {
				s.credential(service, scope, r, "", "", []any{"diagnostics", "setup"}, "credential")
			} else if status("ok") {
				delete(s.alerts, "credential:"+service+":"+scope)
			}
		}
	case "command.failed", "workflow.rate_limited":
		rate := kind == "workflow.rate_limited"
		switch str(payload, "code") {
		case "cancelled", "cli_agent_authentication", "person_not_found", "person_selection_required":
			if !rate {
				return
			}
		}
		if trace != "" {
			for k, a := range s.alerts {
				if (strings.HasPrefix(k, "credential:") || strings.HasPrefix(k, "inference:")) &&
					(eqStr(a["person_id"], person) || eqStr(a["person_id"], "")) && eqStr(a["trace_id"], trace) {
					return
				}
			}
		}
		code := "command_failed"
		if rate {
			code = "rate_limited"
			delete(s.alerts, "command_failed:"+person+":"+command)
		} else if _, limited := s.alerts["rate_limited:"+person+":"+command]; limited {
			return
		}
		actions := []any{"trace"}
		if trace == "" {
			actions = []any{"diagnostics"}
		}
		s.open(code+":"+person+":"+command, code, "warning", r, person, command, "", trace, "", actions)
	case "command.finished":
		for k, a := range s.alerts {
			if execution(k) && eqStr(a["person_id"], person) && eqStr(a["command"], command) &&
				!(eqStr(a["code"], "rate_limited") && trace != "" && eqStr(a["trace_id"], trace)) {
				delete(s.alerts, k)
			}
		}
	case "credential.failed":
		provider := str(payload, "provider")
		if !slices.Contains([]string{"github", "slack", "local", "branvil"}, provider) {
			return
		}
		s.removeCause(person, trace)
		actions := []any{"diagnostics", "setup", "trace"}
		if trace == "" {
			actions = []any{"diagnostics", "setup"}
		}
		s.credential(provider, person, r, trace, "", actions, "credential")
	case "credential.verified":
		s.undismiss("credential:" + str(payload, "provider") + ":" + person)
	case "events.failed":
		s.open("runtime:events", "events_failed", "critical", r, "", "", "", "", "", []any{"service", "diagnostics"})
	case "events.running":
		s.undismiss("runtime:events")
	case "scheduler.worker.failed", "scheduler.failed":
		if kind == "scheduler.worker.failed" {
			s.open("runtime:worker:"+person, "worker_stopped", "critical", r, person, "", "", "", "", []any{"service", "diagnostics"})
		} else {
			s.open("runtime:scheduler", "scheduler_failed", "critical", r, "", "", "", "", "", []any{"service", "diagnostics"})
		}
	case "scheduler.running":
		for k := range s.alerts {
			if k == "runtime:scheduler" || strings.HasPrefix(k, "runtime:worker:") {
				s.undismiss(k)
			}
		}
	default:
		service, provider, ok := InferenceKey(r)
		if !ok {
			return
		}
		if kind == "span.finished" {
			s.undismiss("inference:"+service+":"+provider, "credential:"+service+":"+provider)
			return
		}
		category := str(get(r, "attributes"), "error.category")
		if category == "authentication" || category == "credit" {
			s.removeCause(person, trace)
			actions := []any{"setup", "trace"}
			if trace == "" {
				actions = []any{"setup"}
			}
			s.credential(service, provider, r, trace, category, actions, "inference")
		}
	}
}

func execution(k string) bool {
	return strings.HasPrefix(k, "command_failed:") || strings.HasPrefix(k, "rate_limited:")
}

func alert(id, code, severity, timestamp, person, command, provider, trace, reason, setting string, actions []any) map[string]any {
	return map[string]any{"id": id, "code": code, "severity": severity, "opened_at": timestamp,
		"updated_at": timestamp, "occurrence_count": uint64(1), "person_id": person, "command": command,
		"provider": provider, "trace_id": trace, "reason": reason, "setting": setting, "actions": actions}
}
