package hubcli

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"

	"guildbotics/go/internal/base"
)

type recordEdit struct {
	file string
	data []byte
}

func replaceRecords(edits []recordEdit) error {
	for _, edit := range edits {
		if err := base.AtomicWrite(edit.file, edit.data); err != nil {
			return fmt.Errorf("%s: %w", edit.file, err)
		}
	}
	return nil
}

// upgradeCheckout converts the previous, unversioned format. Older builds
// wrote the two flags with serde defaults, so absence means false.
func upgradeCheckout(raw []byte) ([]byte, error) {
	var record map[string]jsontext.Value
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	if record == nil {
		return nil, errors.New("expected a checkout record object")
	}
	if _, present := record["schema_version"]; present {
		return nil, nil
	}
	for _, field := range []string{"discarded", "removed"} {
		if _, present := record[field]; !present {
			record[field] = jsontext.Value("false")
		}
	}
	version, err := json.Marshal(base.LocalRecordSchemaVersion)
	if err != nil {
		return nil, err
	}
	record["schema_version"] = version
	return json.Marshal(record)
}
