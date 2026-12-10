package base

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"
)

func payload(t *testing.T, members map[string]any) jsontext.Value {
	t.Helper()
	value, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRateLimitResetRequiresAnExplicitZoneAndPreservesUnknownHolds(t *testing.T) {
	t.Parallel()
	now, ok := ParseTimestamp("2026-01-02T00:00:00Z")
	if !ok {
		t.Fatal("now")
	}
	for _, c := range []struct {
		at   string
		held bool
	}{
		{"2026-01-02T00:00", true},
		{"20260101T2359", true},
		{" 2026-01-01T23:59+00:00 ", true},
		{"2026-01-01T23:59+00:00", false},
		{"20260102T0000Z", false},
		{"2026-W01-5T00:00+00:00", false},
		{"2026-01-02🦀00:00+00:00", false},
		{"20260102T0001", true},
		{"2026-W01-5T00:01+00:00", true},
		{"invalid", true},
	} {
		status, ok := WorkflowStatusFromPayload(payload(t, map[string]any{
			"kind": "workflow_error", "reason": "rate_limited", "person_id": "member-a", "retry_after_at": c.at}))
		if !ok {
			t.Fatalf("%q: no status", c.at)
		}
		if got := status.HoldsSelection(now); got != c.held {
			t.Errorf("%q: holds %v", c.at, got)
		}
	}
}

func TestStatusesSuppressWorkAndOnlyFailuresAndRateLimitsHoldSelection(t *testing.T) {
	t.Parallel()
	now, err := ParseRFC3339("2026-11-04T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	for _, reason := range []WorkflowStatusReason{"completed", "work_remaining", "failed", "rate_limited",
		"review_limit", "awaiting_checks", "checks_settled", "asking", "blocked"} {
		status, err := NewWorkflowStatus(WorkflowStatusFields{Reason: reason, PersonID: "member",
			RunID: "run", WorkKind: "ticket", WorkIdentity: "url"})
		if err != nil {
			t.Fatalf("%s: %v", reason, err)
		}
		if got := status.HoldsSelection(now); got != (reason == "failed" || reason == "rate_limited") {
			t.Errorf("%s holds %v", reason, got)
		}
		var members map[string]string
		if err := json.Unmarshal(status.Payload(), &members); err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"reason": string(reason), "person_id": "member", "run_id": "run",
			"work_kind": "ticket", "work_identity": "url", "kind": "workflow_error", "routing": "suppress",
		}; !maps.Equal(members, want) {
			t.Errorf("%s payload %v", reason, members)
		}
		if back, ok := WorkflowStatusFromPayload(status.Payload()); !ok || back != status {
			t.Errorf("%s came back as %v, %v", reason, back, ok)
		}
	}
	for _, c := range []struct {
		retry string
		held  bool
	}{
		{"", true},
		{"invalid", true},
		{"2026-11-04T12:00:00", true},
		{"2026-11-04T12:00:00Z", false},
		{"2026-11-04T21:00:01+09:00", true},
		{"2026-11-03T12:00:00Z", false},
	} {
		status, ok := WorkflowStatusFromPayload(payload(t, map[string]any{"kind": "workflow_error",
			"reason": "rate_limited", "person_id": "member", "retry_after_at": c.retry, "unknown": "ignored"}))
		if !ok {
			t.Fatalf("%q: no status", c.retry)
		}
		if got := status.HoldsSelection(now); got != c.held {
			t.Errorf("%q: holds %v", c.retry, got)
		}
	}
	for _, text := range []string{
		`null`,
		`{}`,
		`{"kind":"work"}`,
		`{"kind":"workflow_error","reason":"invalid","person_id":"m"}`,
		`{"kind":"workflow_error","reason":"awaiting_checks","person_id":"m"}`,
		`{"kind":"workflow_error","reason":"awaiting_checks","person_id":"m","work_kind":"ticket"}`,
	} {
		if status, ok := WorkflowStatusFromPayload(jsontext.Value(text)); ok {
			t.Errorf("%s was read as %v", text, status)
		}
	}
}

func TestGitCredentialsAreNeverPrintedOrSerialized(t *testing.T) {
	t.Parallel()
	credential := NewGitCredential("member-user", "secret-value")
	if text, err := json.Marshal(credential); err == nil {
		t.Errorf("serialized as %s", text)
	}
	for _, shown := range []string{fmt.Sprint(credential), fmt.Sprintf("%+v %#v %s %d %x", credential,
		credential, credential, credential, credential), fmt.Sprintf("%v", []GitCredential{credential})} {
		if strings.Contains(shown, "member-user") || strings.Contains(shown, "secret") {
			t.Errorf("shown: %s", shown)
		}
	}
	if credential.Username() != "member-user" || credential.Password() != "secret-value" {
		t.Error("the credential lost its values")
	}
}

func TestOnlyTheKnownReactionsAreRead(t *testing.T) {
	t.Parallel()
	var reactions []SemanticReaction
	if err := json.Unmarshal([]byte(`["ack","agree","celebrate","support"]`), &reactions); err != nil || len(reactions) != 4 {
		t.Errorf("%v, %v", reactions, err)
	}
	var reaction SemanticReaction
	if err := json.Unmarshal([]byte(`"wave"`), &reaction); err == nil {
		t.Errorf("read %q", reaction)
	}
}

func TestDiagnosticCarriesTheProvidersKeyAndSafeArgumentsWithoutInterpretingThem(t *testing.T) {
	t.Parallel()
	err := ServiceDiagnostic(ServiceFailure, "example.credentials.missing", map[string]string{"setting": "MEMBER_KEY"})
	if err.Key() != "example.credentials.missing" || err.Error() != "example.credentials.missing" {
		t.Errorf("key %s, text %s", err.Key(), err.Error())
	}
	if err.Args()["setting"] != "MEMBER_KEY" {
		t.Errorf("args %v", err.Args())
	}
	clear(err.Args())
	if len(err.Args()) != 1 {
		t.Errorf("a caller changed the arguments: %v", err.Args())
	}
	if errors.Unwrap(err) != nil {
		t.Error("a diagnostic has a cause")
	}
}

func TestResourceDiagnosticsPreserveRecoveryArgumentsAndCategories(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err     *ServiceError
		key     string
		args    map[string]string
		missing bool
	}{
		{ErrServiceResponseTooLarge, "too_large", map[string]string{}, false},
		{AttachmentMissingError("local://tickets/acme/1", "report"), "attachment_missing",
			map[string]string{"url": "local://tickets/acme/1", "id": "report"}, true},
		{AttachmentTooLargeError("report.txt", 1024), "attachment_too_large",
			map[string]string{"name": "report.txt", "limit": "1024"}, false},
	} {
		want := "integrations.resources." + c.key
		if c.err.Key() != want || c.err.Error() != want {
			t.Errorf("key %s, text %s, want %s", c.err.Key(), c.err.Error(), want)
		}
		if !maps.Equal(c.err.Args(), c.args) {
			t.Errorf("%s args %v", want, c.err.Args())
		}
		if c.err.IsNotFound() != c.missing || c.err.IsUnsupported() || errors.Unwrap(c.err) != nil {
			t.Errorf("%s classes", want)
		}
	}
}

func TestUnavailableCategoryIsIndependentOfProviderGuidance(t *testing.T) {
	t.Parallel()
	if !ErrServiceUnavailable.IsUnavailable() {
		t.Error("unavailable")
	}
	for _, class := range []ServiceErrorClass{ServiceFailure, ServiceNotFound, ServiceUnsupported, ServiceUnavailable} {
		err := ServiceDiagnostic(class, "example.service.retry", map[string]string{"operation": "read"})
		if err.IsUnavailable() != (class == ServiceUnavailable) || err.IsNotFound() != (class == ServiceNotFound) ||
			err.IsUnsupported() != (class == ServiceUnsupported) {
			t.Errorf("class %d", class)
		}
		if err.Key() != "example.service.retry" || err.Args()["operation"] != "read" {
			t.Errorf("class %d: %s %v", class, err.Key(), err.Args())
		}
	}
	for _, err := range []*ServiceError{ErrServiceFailed, ErrServiceNotFound, ErrServiceUnsupported,
		ErrServiceInvalidResult, ErrServiceOutOfScope} {
		if err.IsUnavailable() {
			t.Errorf("%s is unavailable", err)
		}
	}
}

// The values are what the Rust version, through chrono 0.4.45, read from
// the same texts; "" is no time.
func TestTimestampsAreReadAsTheRustVersionRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ text, naive, zoned string }{
		{"2026-01-02 03:04:05+09:00", "2026-01-01T18:04:05Z", "2026-01-01T18:04:05Z"},
		{"2026-01-02T03:04:05+0900", "2026-01-01T18:04:05Z", "2026-01-01T18:04:05Z"},
		{"2026-01-02T03:04:05", "2026-01-02T03:04:05Z", ""},
		{"2026-01-02T03:04:05.Z", "", ""},
		{"2026-01-02T03:04:05Z ", "2026-01-02T03:04:05Z", ""},
		{"2026-01-02", "2026-01-02T00:00:00Z", ""},
		{"20260102", "2026-01-02T00:00:00Z", ""},
		{"2026-W01-5", "2026-01-02T00:00:00Z", ""},
		{"2026W015", "2026-01-02T00:00:00Z", ""},
		{"2026-W01", "2025-12-29T00:00:00Z", ""},
		{"2026W01", "2025-12-29T00:00:00Z", ""},
		{"2026-W53-1", "2026-12-28T00:00:00Z", ""},
		{"2020-W53-7T10:00:00Z", "2021-01-03T10:00:00Z", "2021-01-03T10:00:00Z"},
		{"20260102T030405.25+0530", "2026-01-01T21:34:05.250Z", "2026-01-01T21:34:05.250Z"},
		{"2026-01-02 03:04", "2026-01-02T03:04:00Z", ""},
		{"2026-01-02T12:00 +09", "2026-01-02T03:00:00Z", "2026-01-02T03:00:00Z"},
		{"2026-01-02T12:00+09:", "2026-01-02T03:00:00Z", "2026-01-02T03:00:00Z"},
		{"2026-01-02T12:00z", "2026-01-02T12:00:00Z", "2026-01-02T12:00:00Z"},
		{"2026-01-02T12", "", ""},
		{"2026-01-02T12:00:00 : ", "", ""},
		{"2026- 1- 2T 3: 4", "2026-01-02T03:04:00Z", ""},
		{"+226-01-02T00:00", "0226-01-02T00:00:00Z", ""},
		{"2026-01-02T1230", "2026-01-02T12:30:00Z", ""},
		{"2026-01-02X12:30:00.5-01:30", "2026-01-02T14:00:00.500Z", "2026-01-02T14:00:00.500Z"},
		{"2026-01-02T12:30:00 + 05 30", "", ""},
		{"2026-01-02T03:04:05+24:00", "", ""},
		{" 2026-01-02T00:00 ", "2026-01-02T00:00:00Z", ""},
		{"　2026-01-02　", "2026-01-02T00:00:00Z", ""},
	} {
		check := func(name string, got time.Time, ok bool, want string) {
			if ok != (want != "") || ok && FormatRFC3339Opts(got, FractionAuto, true) != want {
				t.Errorf("%s %q: got %v, %v, want %q", name, c.text, got, ok, want)
			}
		}
		got, ok := ParseTimestamp(c.text)
		check("timestamp", got, ok, c.naive)
		got, ok = parseISOTimestamp(c.text, false)
		check("reset", got, ok, c.zoned)
	}
}
