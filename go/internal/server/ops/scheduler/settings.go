package scheduler

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"path/filepath"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

type Settings struct {
	StartWithServer bool   `yaml:"start_with_server" json:"start_with_server"`
	KeepAwake       bool   `yaml:"keep_awake" json:"keep_awake"`
	Scheduled       bool   `yaml:"scheduled" json:"scheduled"`
	Routine         bool   `yaml:"routine" json:"routine"`
	EventQueue      bool   `yaml:"event_queue" json:"event_queue"`
	RoutineInterval uint16 `yaml:"routine_interval_minutes" json:"routine_interval_minutes"`
	ErrorLimit      uint8  `yaml:"max_consecutive_errors" json:"max_consecutive_errors"`
	TicketLimit     uint8  `yaml:"max_in_progress_tickets" json:"max_in_progress_tickets"`
}

func ReadSettings(workspace string) (Settings, error) {
	settings := Settings{Scheduled: true, Routine: true, EventQueue: true, RoutineInterval: 3, ErrorLimit: 3, TicketLimit: 2}
	path := SettingsPath(workspace)
	data, exists, err := base.WorkspaceArea(workspace).ReadIfPresent(path)
	if err != nil || !exists {
		return settings, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if !utf8.Valid(data) {
		reason := errors.New(base.T("", "runtime.decode.invalid_utf8"))
		return settings, base.RecordDecodeError("", path, reason)
	}
	if err := decoder.Decode(&settings); err != nil {
		return settings, base.RecordDecodeError("", path, config.YAMLDecodeError(string(data), err))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return settings, base.RecordDecodeError("", path, config.YAMLDecodeError(string(data), err))
		}
		return settings, errors.New("expected one service settings document")
	}
	return settings, settings.validate()
}

func SettingsPath(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "service.yml")
}

var ErrInvalidSettings = errors.New("invalid service settings values")

func (s Settings) validate() error {
	if !(s.Scheduled || s.Routine || s.EventQueue) || s.RoutineInterval < 1 ||
		s.RoutineInterval > 1440 || s.ErrorLimit < 1 || s.ErrorLimit > 20 ||
		s.TicketLimit < 1 || s.TicketLimit > 20 {
		return ErrInvalidSettings
	}
	return nil
}

// UpdateSettings merges changes while holding the device-local settings lock.
func UpdateSettings(workspace string, patch []byte) (Settings, error) {
	lock, err := base.WorkspaceArea(workspace).HoldLock(filepath.Join(workspace, ".guildbotics", "local", "run", "service-settings.lock"), 30*time.Second)
	if err != nil {
		return Settings{}, err
	}
	defer lock.Release()
	settings, err := ReadSettings(workspace)
	if err != nil {
		return settings, &UnreadableSettings{err}
	}
	// Optional fields set to null have the same meaning as omitted fields.
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(patch, &fields); err != nil {
		return settings, &InvalidChange{err}
	}
	if fields == nil {
		return settings, &InvalidChange{errors.New("service settings change must be an object")}
	}
	for name, value := range fields {
		if value.Kind() == 'n' && knownSetting(name) {
			delete(fields, name)
		}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return settings, &InvalidChange{err}
	}
	if err := json.Unmarshal(data, &settings, json.RejectUnknownMembers(true)); err != nil {
		return settings, &InvalidChange{err}
	}
	if err := settings.validate(); err != nil {
		return settings, &InvalidChange{err}
	}
	data, err = yaml.Marshal(settings)
	if err != nil {
		return settings, err
	}
	return settings, base.WorkspaceArea(workspace).Write(SettingsPath(workspace), data)
}

type UnreadableSettings struct{ Err error }

func (e *UnreadableSettings) Error() string { return e.Err.Error() }

type InvalidChange struct{ Err error }

func (e *InvalidChange) Error() string { return e.Err.Error() }

func knownSetting(name string) bool {
	switch name {
	case "start_with_server", "keep_awake", "scheduled", "routine", "event_queue", "routine_interval_minutes", "max_consecutive_errors", "max_in_progress_tickets":
		return true
	default:
		return false
	}
}
