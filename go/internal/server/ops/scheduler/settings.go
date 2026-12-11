package scheduler

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	"guildbotics/go/internal/base"
)

type Settings struct {
	StartWithServer bool   `yaml:"start_with_server"`
	KeepAwake       bool   `yaml:"keep_awake"`
	Scheduled       bool   `yaml:"scheduled"`
	Routine         bool   `yaml:"routine"`
	EventQueue      bool   `yaml:"event_queue"`
	RoutineInterval uint16 `yaml:"routine_interval_minutes"`
	ErrorLimit      uint8  `yaml:"max_consecutive_errors"`
	TicketLimit     uint8  `yaml:"max_in_progress_tickets"`
}

func ReadSettings(workspace string) (Settings, error) {
	settings := Settings{Scheduled: true, Routine: true, EventQueue: true, RoutineInterval: 3, ErrorLimit: 3, TicketLimit: 2}
	path := filepath.Join(workspace, ".guildbotics", "local", "service.yml")
	data, exists, err := base.ReadIfPresent(path)
	if err != nil || !exists {
		return settings, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if !utf8.Valid(data) {
		return settings, errors.New("invalid UTF-8 in service settings")
	}
	if err := decoder.Decode(&settings); err != nil {
		return settings, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return settings, errors.New("expected one service settings document")
	}
	if !(settings.Scheduled || settings.Routine || settings.EventQueue) || settings.RoutineInterval < 1 ||
		settings.RoutineInterval > 1440 || settings.ErrorLimit < 1 || settings.ErrorLimit > 20 ||
		settings.TicketLimit < 1 || settings.TicketLimit > 20 {
		return settings, errors.New("invalid service settings values")
	}
	return settings, nil
}
