package base

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What the services a member works through share: how their operations
// fail, the reactions a member adds, the account names they show, and the
// status a run that did not finish leaves where its work came from.

// GitCredential is never printed: every fmt verb writes a placeholder, and
// JSON refuses a struct without exported fields.
type GitCredential struct {
	username, password string
}

func NewGitCredential(username, password string) GitCredential {
	return GitCredential{username, password}
}

func (c GitCredential) Username() string { return c.username }
func (c GitCredential) Password() string { return c.password }

func (GitCredential) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "GitCredential{…}") }

// ActorName is a service's public account name, resolved through the
// member roster.
type ActorName string

// SemanticReaction is a reaction a member adds, whatever emoji a service
// shows for it.
type SemanticReaction string

const (
	ReactionAck       SemanticReaction = "ack"
	ReactionAgree     SemanticReaction = "agree"
	ReactionCelebrate SemanticReaction = "celebrate"
	ReactionSupport   SemanticReaction = "support"
)

func (r *SemanticReaction) UnmarshalText(text []byte) error {
	switch reaction := SemanticReaction(text); reaction {
	case ReactionAck, ReactionAgree, ReactionCelebrate, ReactionSupport:
		*r = reaction
		return nil
	}
	return fmt.Errorf("unknown reaction %q", text)
}

// ServiceErrorClass is what a caller may branch on, whatever key the
// provider chose to explain the failure with.
type ServiceErrorClass int

const (
	ServiceFailure ServiceErrorClass = iota
	ServiceNotFound
	ServiceUnsupported
	ServiceUnavailable
)

// ServiceError is how every service operation fails. Error returns its
// locale key; Args are the only values that may go with it to a person.
type ServiceError struct {
	class ServiceErrorClass
	key   string
	args  map[string]string
}

func (e *ServiceError) Error() string { return e.key }

// Key is the locale key that explains the failure.
func (e *ServiceError) Key() string { return e.key }

// Args are the key's arguments, a copy the caller may change.
func (e *ServiceError) Args() map[string]string { return maps.Clone(e.args) }

func (e *ServiceError) IsNotFound() bool    { return e.class == ServiceNotFound }
func (e *ServiceError) IsUnsupported() bool { return e.class == ServiceUnsupported }

// IsUnavailable is true only when the operation never reached the service.
func (e *ServiceError) IsUnavailable() bool { return e.class == ServiceUnavailable }

func resourceError(class ServiceErrorClass, name string, args ...string) *ServiceError {
	e := &ServiceError{class: class, key: "integrations.resources." + name, args: map[string]string{}}
	for i := 0; i+1 < len(args); i += 2 {
		e.args[args[i]] = args[i+1]
	}
	return e
}

// The failures without arguments; compare with errors.Is.
var (
	ErrServiceFailed              = resourceError(ServiceFailure, "service_failed")
	ErrServiceOutOfScope          = resourceError(ServiceFailure, "out_of_scope")
	ErrServiceNotFound            = resourceError(ServiceNotFound, "not_found")
	ErrServiceUnavailable         = resourceError(ServiceUnavailable, "unavailable")
	ErrServiceUnsupported         = resourceError(ServiceUnsupported, "operation_unsupported")
	ErrServiceInvalidResource     = resourceError(ServiceFailure, "resource")
	ErrServiceInvalidParameters   = resourceError(ServiceFailure, "parameters")
	ErrServiceInvalidContinuation = resourceError(ServiceFailure, "continuation")
	ErrServiceInvalidResult       = resourceError(ServiceFailure, "invalid_result")
	ErrServiceResponseTooLarge    = resourceError(ServiceFailure, "too_large")
)

// ServiceDiagnostic is a failure the provider explains with its own locale
// key and safe arguments, which are passed on without being read.
func ServiceDiagnostic(class ServiceErrorClass, key string, args map[string]string) *ServiceError {
	return &ServiceError{class: class, key: key, args: maps.Clone(args)}
}

func MissingCredentialError(name string) *ServiceError {
	return resourceError(ServiceFailure, "missing_credential", "name", name)
}

func CredentialPrefixConflictError(member, conflictingMember string) *ServiceError {
	return resourceError(ServiceFailure, "credential_prefix_conflict",
		"member", member, "conflicting_member", conflictingMember)
}

func AttachmentMissingError(url, id string) *ServiceError {
	return resourceError(ServiceNotFound, "attachment_missing", "url", url, "id", id)
}

func AttachmentTooLargeError(name string, limit int) *ServiceError {
	return resourceError(ServiceFailure, "attachment_too_large", "name", name, "limit", strconv.Itoa(limit))
}

// WorkflowStatusReason is why a run left a status.
type WorkflowStatusReason string

const (
	ReasonCompleted      WorkflowStatusReason = "completed"
	ReasonWorkRemaining  WorkflowStatusReason = "work_remaining"
	ReasonFailed         WorkflowStatusReason = "failed"
	ReasonRateLimited    WorkflowStatusReason = "rate_limited"
	ReasonReviewLimit    WorkflowStatusReason = "review_limit"
	ReasonAwaitingChecks WorkflowStatusReason = "awaiting_checks"
	ReasonChecksSettled  WorkflowStatusReason = "checks_settled"
	ReasonNotice         WorkflowStatusReason = "notice"
	ReasonAsking         WorkflowStatusReason = "asking"
	ReasonBlocked        WorkflowStatusReason = "blocked"
)

// WorkflowStatusFields are what a status says, in the order its payload
// lists them.
type WorkflowStatusFields struct {
	Reason         WorkflowStatusReason `json:"reason,omitzero"`
	PersonID       string               `json:"person_id,omitzero"`
	RunID          string               `json:"run_id,omitzero"`
	Subject        string               `json:"subject,omitzero"`
	RetryAfterAt   string               `json:"retry_after_at,omitzero"`
	RetryAfterText string               `json:"retry_after_text,omitzero"`
	Head           string               `json:"head,omitzero"`
	WorkKind       string               `json:"work_kind,omitzero"`
	WorkIdentity   string               `json:"work_identity,omitzero"`
}

// WorkflowStatus is the status a run that did not finish leaves where its
// work came from. A status carrier is never work. An awaiting-checks status
// always names the work that the patrol must resume.
type WorkflowStatus struct {
	fields WorkflowStatusFields
}

var (
	errStatusReason = errors.New("unknown workflow status reason")
	errStatusWork   = errors.New("a wait for checks names the work it resumes")
)

func NewWorkflowStatus(fields WorkflowStatusFields) (WorkflowStatus, error) {
	switch fields.Reason {
	case ReasonCompleted, ReasonWorkRemaining, ReasonFailed, ReasonRateLimited, ReasonReviewLimit,
		ReasonAwaitingChecks, ReasonChecksSettled, ReasonNotice, ReasonAsking, ReasonBlocked:
	default:
		return WorkflowStatus{}, errStatusReason
	}
	if fields.Reason == ReasonAwaitingChecks && (fields.WorkKind == "" || fields.WorkIdentity == "") {
		return WorkflowStatus{}, errStatusWork
	}
	return WorkflowStatus{fields}, nil
}

func (s WorkflowStatus) Reason() WorkflowStatusReason { return s.fields.Reason }

// Fields returns the workflow status fields as they were recorded.
func (s WorkflowStatus) Fields() WorkflowStatusFields { return s.fields }

// Payload is the status as the JSON object a carrier holds: its non-empty
// fields, then "kind" and "routing", which keep it from being taken as work.
func (s WorkflowStatus) Payload() jsontext.Value {
	payload, err := json.Marshal(struct {
		WorkflowStatusFields
		Kind    string `json:"kind"`
		Routing string `json:"routing"`
	}{s.fields, "workflow_error", "suppress"})
	if err != nil {
		panic(err)
	}
	return payload
}

// WorkflowStatusFromPayload reads a carrier's payload. Members it does not
// know are ignored; a known member that is not a string, an unknown reason
// or a missing reason or person makes it no status.
func WorkflowStatusFromPayload(payload jsontext.Value) (WorkflowStatus, bool) {
	var object map[string]jsontext.Value
	if json.Unmarshal(payload, &object, jsontext.AllowDuplicateNames(true)) != nil || object == nil {
		return WorkflowStatus{}, false
	}
	text := func(name string, required bool) (string, bool) {
		value, found := object[name]
		if !found {
			return "", !required
		}
		var s string
		return s, value.Kind() == '"' && json.Unmarshal(value, &s) == nil
	}
	if kind, ok := text("kind", true); !ok || kind != "workflow_error" {
		return WorkflowStatus{}, false
	}
	var fields WorkflowStatusFields
	for _, field := range []struct {
		name     string
		to       *string
		required bool
	}{
		{"reason", (*string)(&fields.Reason), true},
		{"person_id", &fields.PersonID, true},
		{"run_id", &fields.RunID, false},
		{"subject", &fields.Subject, false},
		{"retry_after_at", &fields.RetryAfterAt, false},
		{"retry_after_text", &fields.RetryAfterText, false},
		{"head", &fields.Head, false},
		{"work_kind", &fields.WorkKind, false},
		{"work_identity", &fields.WorkIdentity, false},
	} {
		value, ok := text(field.name, field.required)
		if !ok {
			return WorkflowStatus{}, false
		}
		*field.to = value
	}
	status, err := NewWorkflowStatus(fields)
	return status, err == nil
}

// HoldsSelection is whether the work stays held at now: after a failure,
// and after a rate limit until its reset, which must carry a zone; an
// unknown reset keeps the work held.
func (s WorkflowStatus) HoldsSelection(now time.Time) bool {
	switch s.fields.Reason {
	case ReasonFailed:
		return true
	case ReasonRateLimited:
		retry, ok := parseISOTimestamp(s.fields.RetryAfterAt, false)
		return !ok || retry.After(now)
	}
	return false
}

// ParseTimestamp reads the ISO 8601 times the records carry, in UTC: RFC 3339, then calendar and week dates, plain or compact, with an
// optional time after any one separator and an optional offset. A time
// without an offset is UTC.
func ParseTimestamp(value string) (time.Time, bool) {
	return parseISOTimestamp(strings.TrimFunc(value, unicode.IsSpace), true)
}

// isoDates are the date forms, each read from the first width bytes, in
// the order they are tried. A week without its day is the week's Monday.
var isoDates = []struct {
	width  int
	week   bool
	dashes bool
	monday bool
}{
	{10, false, true, false},
	{8, false, false, false},
	{10, true, true, false},
	{8, true, false, false},
	{8, true, true, true},
	{7, true, false, true},
}

// parseISOTimestamp reads as the Rust version, which normalized the text
// for chrono's parsers: the date is read with chrono's strftime rules, the
// rest after one separator character as "%H:%M:%S%.f", "%H:%M",
// "%H%M%S%.f" or "%H%M", each without a zone if allowNaive, then with a
// permissive offset ("%#z").
func parseISOTimestamp(raw string, allowNaive bool) (time.Time, bool) {
	if t, err := ParseRFC3339(raw); err == nil {
		return t.UTC(), true
	}
	for _, form := range isoDates {
		if len(raw) < form.width || len(raw) > form.width && !utf8.RuneStart(raw[form.width]) {
			continue
		}
		part := raw[:form.width]
		if form.monday {
			if strings.Contains(part, "-") {
				part += "-"
			}
			part += "1"
		}
		day, ok := parseISODate(part, form.week, form.dashes)
		if !ok {
			continue
		}
		rest := raw[form.width:]
		if rest == "" {
			if !allowNaive {
				return time.Time{}, false
			}
			return day, true
		}
		_, size := utf8.DecodeRuneInString(rest)
		for _, layout := range []struct{ colons, seconds bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
			c := chronoText{s: rest[size:], ok: true}
			hour := c.number(2, false, 0, 23)
			if layout.colons {
				c.literal(":")
			}
			minute := c.number(2, false, 0, 59)
			second, nano := 0, 0
			if layout.seconds {
				if layout.colons {
					c.literal(":")
				}
				second = c.number(2, false, 0, 60)
				nano = c.fraction()
			}
			if !c.ok {
				continue
			}
			if allowNaive && c.s == "" {
				return clockTime(day.Year(), int(day.Month()), day.Day(), hour, minute, second, nano, time.UTC), true
			}
			rest, offset, ok := scanOffset(trimSpaceStart(c.s), true, func(s string) (string, bool) {
				return strings.TrimLeftFunc(s, func(r rune) bool { return r == ':' || unicode.IsSpace(r) }), true
			})
			if ok && rest == "" && offset > -86400 && offset < 86400 {
				zone := time.FixedZone("", offset)
				return clockTime(day.Year(), int(day.Month()), day.Day(), hour, minute, second, nano, zone).UTC(), true
			}
		}
	}
	return time.Time{}, false
}

// parseISODate reads "%Y-%m-%d", "%Y%m%d", "%G-W%V-%u" or "%GW%V%u".
func parseISODate(s string, week, dashes bool) (time.Time, bool) {
	c := chronoText{s: s, ok: true}
	separator := func(literal string) {
		if dashes {
			c.literal("-")
		}
		c.literal(literal)
	}
	year := c.number(4, true, -1<<31, 1<<31-1)
	if week {
		separator("W")
		number := c.number(2, false, 1, 53)
		separator("")
		weekday := c.number(1, false, 1, 7)
		if !c.ok || c.s != "" {
			return time.Time{}, false
		}
		if _, weeks := time.Date(year, 12, 28, 0, 0, 0, 0, time.UTC).ISOWeek(); number > weeks {
			return time.Time{}, false
		}
		january4 := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC)
		monday := january4.AddDate(0, 0, -(int(january4.Weekday())+6)%7)
		return monday.AddDate(0, 0, (number-1)*7+weekday-1), true
	}
	separator("")
	month := c.number(2, false, 1, 12)
	separator("")
	day := c.number(2, false, 1, 31)
	if !c.ok || c.s != "" || !validDate(year, month, day) {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC), true
}

// chronoText reads text as chrono's strftime parser: once a step fails,
// ok stays false.
type chronoText struct {
	s  string
	ok bool
}

// number is a numeric field: leading whitespace skipped, then 1 to width
// digits, or for a signed field a sign and any number of digits. A value
// outside [low, high] fails, as chrono's setters do.
func (c *chronoText) number(width int, signed bool, low, high int) int {
	s := trimSpaceStart(c.s)
	negative := false
	if signed && s != "" && (s[0] == '-' || s[0] == '+') {
		negative, s, width = s[0] == '-', s[1:], len(s)
	}
	digits := 0
	for digits < width && digits < len(s) && isDigit(s[digits]) {
		digits++
	}
	value, err := strconv.Atoi(s[:digits])
	if negative {
		value = -value
	}
	if err != nil || value < low || value > high {
		c.ok = false
	}
	c.s = s[digits:]
	return value
}

func (c *chronoText) literal(prefix string) {
	var found bool
	if c.s, found = strings.CutPrefix(c.s, prefix); !found {
		c.ok = false
	}
}

// fraction is chrono's "%.f": nothing, or a dot and digits.
func (c *chronoText) fraction() int {
	if !strings.HasPrefix(c.s, ".") {
		return 0
	}
	var nano int
	var ok bool
	if c.s, nano, ok = scanFraction(c.s[1:]); !ok {
		c.ok = false
	}
	return nano
}
