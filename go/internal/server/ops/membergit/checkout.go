package membergit

import (
	"encoding/json/v2"
	"fmt"

	"guildbotics/go/internal/base"
)

// checkout is the record of a member's clone: what it was prepared for.
type checkout struct {
	SchemaVersion uint64     `json:"schema_version"`
	Repository    string     `json:"repository"`
	Owner         string     `json:"owner"`
	Target        *[2]string `json:"target"`
	Branch        string     `json:"branch"`
	Discarded     bool       `json:"discarded"`
	Removed       bool       `json:"removed"`
}

func readCheckout(data []byte) (checkout, error) {
	var record checkout
	if err := base.DecodeJSON(data, &record, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if record.SchemaVersion != base.LocalRecordSchemaVersion {
		return record, fmt.Errorf("unsupported checkout schema %d, expected %d", record.SchemaVersion, base.LocalRecordSchemaVersion)
	}
	return record, nil
}

// CheckCheckout reads the saved assignment with the same decoder as prepare.
func CheckCheckout(data []byte) error {
	_, err := readCheckout(data)
	return err
}
