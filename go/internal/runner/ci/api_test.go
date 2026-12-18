package ci

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

// roundTrip checks that text reads into a T that writes text again.
func roundTrip[T any](t *testing.T, text string) T {
	t.Helper()
	var value T
	if err := base.DecodeJSON([]byte(text), &value); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	written, err := base.EncodeJSON(value, json.Deterministic(true))
	if err != nil || string(written) != text {
		t.Fatalf("%s was written %s, %v", text, written, err)
	}
	return value
}

func TestTaggedEnumsAreWrittenAsRustWritesThem(t *testing.T) {
	decisions := roundTrip[map[string]CacheDecision](t, `{"a":"keep","b":"discard","c":{"publish":"2026-12-11T01:02:03.500Z"}}`)
	if at := decisions["c"].At; !at.Equal(time.Date(2026, 12, 11, 1, 2, 3, 500_000_000, time.UTC)) {
		t.Fatalf("published at %v", at)
	}
	roundTrip[[]PreparationState](t, `[{"state":"preparing"},{"state":"ready"},{"state":"failed","reason":"image_missing"}]`)
	roundTrip[[]ClaimedWork](t, `[{"work":"member","claim":{"id":"run_1","lease":"l","lease_secs":60},"keep":["c"]},{"work":"idle","keep":[]}]`)
	for _, text := range []string{`{"state":"failed"}`, `{"state":"stuck"}`} {
		var state PreparationState
		if err := base.DecodeJSON([]byte(text), &state); err == nil {
			t.Errorf("%s was read as %+v", text, state)
		}
	}
	var work ClaimedWork
	if err := base.DecodeJSON([]byte(`{"work":"member","keep":[]}`), &work); err == nil {
		t.Errorf("a member run without its claim was read")
	}
}

func TestMembersAreRefusedOnlyWhereRustRefusesThem(t *testing.T) {
	report := `{"version":"v","max_jobs":1,"architecture":"arm64","executor":"microsandbox","executor_state":"ready",` +
		`"executor_detail":null,"images":[{"reference":"alpine","architecture":"arm64","digest":"d","later":1}],` +
		`"accept":true,"running_jobs":0,"machine":null%s}`
	var read RunnerReport
	// A reader refusing every unknown member still reads the image's.
	if err := base.DecodeJSON([]byte(strings.Replace(report, "%s", "", 1)), &read, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	if err := base.DecodeJSON([]byte(strings.Replace(report, "%s", `,"later":1`, 1)), &read); err == nil ||
		!strings.Contains(err.Error(), "unknown field `later`") {
		t.Fatalf("an unknown member of the report: %v", err)
	}
	limits := roundTrip[ExecutionLimits](t, `{"limits":{"max_cpus":4,"max_memory_mib":4096,"work_quota_mib":1,"max_timeout_secs":60,`+
		`"cache_max_mib":1,"max_jobs":1,"memory_reserve_percent":0,"max_member_runs":2,"member_cpus":2,"member_memory_mib":4096},"artifacts_max_mib":64}`)
	if limits.Limits.MemoryReservePercent != 0 {
		t.Fatalf("limits %+v", limits)
	}
	var defaulted JobLimits
	if err := base.DecodeJSON([]byte(`{"max_cpus":4,"max_memory_mib":4096,"work_quota_mib":1,"max_timeout_secs":60,"cache_max_mib":1,"max_jobs":1,"max_member_runs":1,"member_cpus":2,"member_memory_mib":4096}`), &defaulted); err != nil ||
		defaulted.MemoryReservePercent != 10 {
		t.Fatalf("limits without a reserve: %+v, %v", defaulted, err)
	}
	// A job recorded before `tmpfs_mib` existed is refused, null is not.
	job := `{"verified_sha":false,"name":"test","image":"alpine","commands":["true"],"paths":[],"timeout_secs":null,%s"ram_workspace":null,"artifacts":[],"cache":null}`
	roundTrip[JobDef](t, strings.Replace(job, "%s", `"tmpfs_mib":null,`, 1))
	var old JobDef
	if err := base.DecodeJSON([]byte(strings.Replace(job, "%s", "", 1)), &old); err == nil || !strings.Contains(err.Error(), "missing field `tmpfs_mib`") {
		t.Fatalf("a job without tmpfs_mib: %v", err)
	}
}

// The fingerprint of this owner as the Rust runner computed it.
func TestCacheOwnerFingerprintHashesRustsBytes(t *testing.T) {
	owner := CacheOwner{Repo: "ws/app", Job: "test \"q\" \b\f\x01\x7f<&> é", User: JobUserID, Paths: []string{"target", "a\\b\n\t\r"}}
	if got := owner.Fingerprint(); got != "80eef4d7460257096f02a08c7db0ae5d2a8eb3751d79f5547b60acf8c0bce8f3" {
		t.Fatalf("fingerprint %s", got)
	}
}
