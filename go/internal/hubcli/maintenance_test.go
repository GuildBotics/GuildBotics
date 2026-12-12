package hubcli

import "testing"

func TestMigrationDeclarationDefaultsToZeroAndRequiresATicketForManualSteps(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		json    string
		version uint64
		ok      bool
	}{
		{`{}`, 0, true},
		{`{"manual_update_version":0,"instructions":null}`, 0, true},
		{`{"manual_update_version":1,"instructions":"https://example.test/ticket/1"}`, 1, true},
		{`{"manual_update_version":null}`, 0, false},
		{`{"manual_update_version":"1"}`, 0, false},
		{`{"manual_update_version":1}`, 0, false},
		{`{"manual_update_version":1,"instructions":"https://foo@example.test/ticket/1"}`, 0, false},
		{`{"manual_update_version":1,"instructions":"https://example.test/ticket/1?foo=1"}`, 0, false},
		{`{"manual_update_version":1,"instructions":"https://example.test/ticket/1#foo"}`, 0, false},
	} {
		got, err := parseMigration([]byte(row.json))
		if row.ok != (err == nil) || row.ok && got.Version != row.version {
			t.Errorf("%s: %+v %v", row.json, got, err)
		}
	}
}
