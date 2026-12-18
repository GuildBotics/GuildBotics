package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

var created = time.Date(2026, 11, 2, 1, 2, 3, 123456789, time.UTC)

func TestTheWorkspaceIdentityIsCreatedOnceAndThenRead(t *testing.T) {
	t.Parallel()
	identities, workspace := t.TempDir(), t.TempDir()
	first, err := EnsureWorkspaceIdentity(identities, workspace, created)
	if err != nil {
		t.Fatal(err)
	}
	if first.SchemaVersion != base.SharedRecordSchemaVersion || !isUUID(first.WorkspaceID) || first.WorkspaceID[14] != '7' ||
		first.CreatedAt != "2026-11-02T01:02:03.123456Z" {
		t.Errorf("created %+v", first)
	}
	again, err := EnsureWorkspaceIdentity(identities, workspace, created.Add(time.Hour))
	if err != nil || again != first {
		t.Errorf("again %+v: %v", again, err)
	}
	text, err := os.ReadFile(WorkspaceIdentityPath(workspace))
	want := fmt.Sprintf("{\n  \"created_at\": \"%s\",\n  \"schema_version\": %d,\n  \"workspace_id\": \"%s\"\n}\n",
		first.CreatedAt, base.SharedRecordSchemaVersion, first.WorkspaceID)
	if err != nil || string(text) != want {
		t.Errorf("written %q: %v", text, err)
	}
}

func TestTimestampsAreReadInTheFormsPythonReads(t *testing.T) {
	t.Parallel()
	for _, read := range []string{
		"2026-11-02T01:02:03.123456Z",
		"2026-11-02T01:02:03+09:00",
		"2026-11-02 01:02:03",
		"2026-11-02T01:02",
		"2026-11-02",
		"20261102T010203",
		"2026-11-02T01:02:03+0900",
		"2026-11-02T01:02:03-09",
		"2026-11-02X01:02",
		"2026-11-02T01:02:03+09:00:00",
	} {
		if !isoTimestamp(read) {
			t.Errorf("%q is refused", read)
		}
	}
	for _, refused := range []string{
		"",
		"yesterday",
		"2026-13-02",
		"2026-11-02T25:00",
		"2026-11-02T01:02+9",
		"2026-11-02T01:02+09:0",
	} {
		if isoTimestamp(refused) {
			t.Errorf("%q is read", refused)
		}
	}
}

func TestProcessesStartingTogetherGetTheSameIdentity(t *testing.T) {
	t.Parallel()
	identities, workspace := t.TempDir(), t.TempDir()
	ids := make([]WorkspaceIdentity, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			id, err := EnsureWorkspaceIdentity(identities, workspace, created.Add(time.Duration(i)*time.Millisecond))
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Errorf("identities differ: %+v", ids)
		}
	}
	if read, found, err := ReadWorkspaceIdentity(workspace); err != nil || !found || read != ids[0] {
		t.Errorf("read %+v %v: %v", read, found, err)
	}
}

func TestARecordInAnotherShapeIsRefusedRatherThanReplaced(t *testing.T) {
	t.Parallel()
	identities, workspace := t.TempDir(), t.TempDir()
	path := WorkspaceIdentityPath(workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "01a0951c-4e6e-7747-a845-11a5ec9ff682"
	for _, refused := range []string{
		`{"workspace_id": "` + id + `", "created_at": "2026-01-01T00:00:00Z", "extra": 1}`,
		`{"workspace_id": "x", "created_at": "2026-01-01T00:00:00Z"}`,
		`{"workspace_id": "` + id + `", "created_at": "yesterday"}`,
		fmt.Sprintf(`{"schema_version": %d, "workspace_id": "%s", "created_at": "2026-01-01T00:00:00Z"}`, base.SharedRecordSchemaVersion+1, id),
		"not json",
	} {
		if err := os.WriteFile(path, []byte(refused), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureWorkspaceIdentity(identities, workspace, created); err == nil {
			t.Errorf("%s is read", refused)
		}
		if text, _ := os.ReadFile(path); string(text) != refused {
			t.Errorf("%s became %s", refused, text)
		}
	}
	older := `{"workspace_id": "` + id + `", "created_at": "2026-01-01T00:00:00"}`
	if err := os.WriteFile(path, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := EnsureWorkspaceIdentity(identities, workspace, created)
	if err != nil || read.SchemaVersion != base.SharedRecordSchemaVersion || read.WorkspaceID != id {
		t.Errorf("older %+v: %v", read, err)
	}
}

func TestTheMachineIsNamedAfterItsHostOnce(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	name := MachineName(func(key string) (string, bool) {
		return map[string]string{"COMPUTERNAME": "FERNHILL"}[key], key == "COMPUTERNAME"
	})
	if name == "" || strings.Contains(name, ".") {
		t.Errorf("named %q", name)
	}
	first, err := EnsureDeviceIdentity(data, name, created)
	if err != nil || first.DisplayName != name || first.OS != currentOS() {
		t.Fatalf("created %+v: %v", first, err)
	}
	renamed := first
	renamed.DisplayName = "hub"
	text, err := base.DumpSharedJSON(renamed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "device.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := EnsureDeviceIdentity(data, name, created); err != nil || again != renamed {
		t.Errorf("again %+v: %v", again, err)
	}
}
