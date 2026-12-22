package base

import (
	"encoding/json/v2"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

const (
	HubUpdateStateFile        = "auto-update.json"
	hubUpdateConfirmationFile = "auto-update-confirmed.json"
)

type HubManualStep struct {
	Document string `json:"document,omitzero"`
	Version  uint64 `json:"version"`
	Ticket   string `json:"ticket"`
}

type HubManualUpdate struct {
	SHA     string          `json:"sha"`
	Release string          `json:"release"`
	Steps   []HubManualStep `json:"steps"`
}

type HubUpdateFailure struct {
	SHA    string `json:"sha"`
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
	Next   string `json:"next"`
}

type HubUpdateStatus struct {
	Kind    string            `json:"kind"`
	Manual  *HubManualUpdate  `json:"-"`
	Failure *HubUpdateFailure `json:"-"`
}

func (s *HubUpdateStatus) UnmarshalJSON(data []byte) error {
	var tag struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &tag); err != nil {
		return err
	}
	*s = HubUpdateStatus{Kind: tag.Kind}
	switch tag.Kind {
	case "manual":
		var value struct {
			SHA     *string          `json:"sha"`
			Release *string          `json:"release"`
			Steps   *[]HubManualStep `json:"steps"`
		}
		if err := DecodeJSON(data, &value); err != nil {
			return err
		}
		if value.SHA != nil && value.Release != nil && value.Steps != nil {
			s.Manual = &HubManualUpdate{SHA: *value.SHA, Release: *value.Release, Steps: *value.Steps}
			return nil
		}
	case "failed":
		var value struct {
			SHA    *string `json:"sha"`
			Stage  *string `json:"stage"`
			Reason *string `json:"reason"`
			Next   *string `json:"next"`
		}
		if err := DecodeJSON(data, &value); err != nil {
			return err
		}
		if value.SHA != nil && value.Stage != nil && value.Reason != nil && value.Next != nil {
			s.Failure = &HubUpdateFailure{SHA: *value.SHA, Stage: *value.Stage, Reason: *value.Reason, Next: *value.Next}
			return nil
		}
	}
	return fmt.Errorf("invalid Hub update status %q", tag.Kind)
}

func ReadHubUpdateStatus(directory string) (*HubUpdateStatus, error) {
	data, found, err := ReadIfPresent(filepath.Join(directory, HubUpdateStateFile))
	if !found || err != nil {
		return nil, err
	}
	var state struct {
		Status  *HubUpdateStatus `json:"status"`
		Failure *HubUpdateStatus `json:"update_failure"`
	}
	if err := DecodeJSON(data, &state); err != nil {
		return nil, err
	}
	if state.Status != nil {
		return state.Status, nil
	}
	return state.Failure, nil
}

// Confirmed binds the complete ordered instructions to the target build.
func (m HubManualUpdate) Confirmed(directory string) (bool, error) {
	data, found, err := ReadIfPresent(filepath.Join(directory, hubUpdateConfirmationFile))
	if !found || err != nil {
		return false, err
	}
	var saved HubManualUpdate
	return DecodeJSON(data, &saved) == nil && saved.SHA == m.SHA && slices.Equal(m.Steps, saved.Steps), nil
}

func (m HubManualUpdate) Confirm(directory string) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return AtomicWriteMode(filepath.Join(directory, hubUpdateConfirmationFile), data, 0o600)
}

func (s HubUpdateStatus) MarshalJSON() ([]byte, error) {
	if s.Manual != nil {
		return json.Marshal(struct {
			Kind string `json:"kind"`
			HubManualUpdate
		}{s.Kind, *s.Manual})
	}
	if s.Failure != nil {
		return json.Marshal(struct {
			Kind string `json:"kind"`
			HubUpdateFailure
		}{s.Kind, *s.Failure})
	}
	return nil, fmt.Errorf("missing Hub update status data")
}

type HubPreferences struct {
	Channel string `json:"channel"`
	Paused  bool   `json:"paused"`
	Until   string `json:"until"`
	Request string `json:"request,omitzero"`
}

type HubCheck struct {
	Channel string `json:"channel"`
	Checked string `json:"checked"`
	State   string `json:"state"`
	Tag     string `json:"tag"`
	SHA     string `json:"sha"`
}

func ReadHubPreferences(dir string) (p HubPreferences, err error) {
	raw, found, err := ReadIfPresent(filepath.Join(dir, "hub-channel.json"))
	if err == nil && found {
		err = json.Unmarshal(raw, &p)
	}
	// Only the API writes preferences. Match a terminal failure to the
	// request that started it, even when it failed at an intermediate build.
	if err == nil && p.Until != "" {
		var state struct {
			Finished string `json:"finished_request"`
			Result   string `json:"result"`
			Attempt  string `json:"attempt"`
		}
		raw, found, err = ReadIfPresent(filepath.Join(dir, HubUpdateStateFile))
		if err == nil && found {
			err = json.Unmarshal(raw, &state)
			if err == nil && (p.Request != "" && state.Finished == p.Request || state.Result == "failed" && state.Attempt == p.Until) {
				p.Until = ""
			}
		}
	}
	return
}

func (p HubPreferences) Save(dir string) error {
	p.Request = ""
	if p.Until != "" {
		p.Request = time.Now().UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return AtomicWriteMode(filepath.Join(dir, "hub-channel.json"), raw, 0600)
}
