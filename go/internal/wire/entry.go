package wire

import (
	"encoding/json/v2"
	"fmt"
)

// Entry is one record entry of a command's turns, one of four kinds told
// apart by its "type". Exactly one field is set.
type Entry struct {
	Event      *EventEntry
	Io         *IoEntry
	Summary    *SummaryEntry
	Credential *CredentialEntry
}

// UnmarshalJSON reads the kind its "type" names. It also reads the nullable
// members the generator types as any as their schemas define them.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var head struct {
		Type string `json:"type"`
		Span *struct {
			ParentID *string `json:"parent_id"`
		} `json:"span"`
		DurationMs      *float64                     `json:"duration_ms"`
		ErrorCategory   *SummaryEntryErrorCategory_0 `json:"error_category"`
		ErrorStatusCode *int                         `json:"error_status_code"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	*e = Entry{}
	switch head.Type {
	case "event":
		e.Event = new(EventEntry)
		return e.Event.UnmarshalJSON(data)
	case "io":
		e.Io = new(IoEntry)
		return e.Io.UnmarshalJSON(data)
	case "summary":
		e.Summary = new(SummaryEntry)
		return e.Summary.UnmarshalJSON(data)
	case "credential":
		e.Credential = new(CredentialEntry)
		return e.Credential.UnmarshalJSON(data)
	}
	return fmt.Errorf("entry type %q is not event, io, summary or credential", head.Type)
}

// MarshalJSON writes the kind that is set, with the "type" that names it.
func (e Entry) MarshalJSON() ([]byte, error) {
	switch {
	case e.Event != nil:
		v := *e.Event
		v.Type = "event"
		return json.Marshal(v)
	case e.Io != nil:
		v := *e.Io
		v.Type = "io"
		return json.Marshal(v)
	case e.Summary != nil:
		v := *e.Summary
		v.Type = "summary"
		return json.Marshal(v)
	case e.Credential != nil:
		v := *e.Credential
		v.Type = "credential"
		return json.Marshal(v)
	}
	return nil, fmt.Errorf("entry has no kind")
}
