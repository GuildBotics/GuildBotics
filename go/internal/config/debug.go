package config

import (
	"log/slog"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"guildbotics/go/internal/base"
)

// DebugSettings are the device-local, non-secret debug flags the host and
// its commands share.
type DebugSettings struct {
	Enabled   bool   `json:"enabled"`
	LogLevel  string `json:"log_level"`
	AgnoDebug bool   `json:"agno_debug"`
	// Configured is whether a log level was set at all.
	Configured bool `json:"-"`
}

// GuestLogLevel is LogLevel as Python's logging names it: it has no TRACE
// and spells WARN as WARNING.
func (s DebugSettings) GuestLogLevel() string {
	switch s.LogLevel {
	case "TRACE", "DEBUG":
		return "DEBUG"
	case "WARN", "WARNING":
		return "WARNING"
	case "ERROR":
		return "ERROR"
	case "FATAL", "CRITICAL":
		return "CRITICAL"
	}
	return "INFO"
}

// readInside is the device-local file at path, nil when there is none. Links
// may lead only inside the .guildbotics of workspace.
func readInside(workspace, path string) ([]byte, error) {
	if err := base.CheckInside(workspace, path); err != nil {
		return nil, err
	}
	data, _, err := base.ReadIfPresent(path)
	return data, err
}

// ReadDebug reads LOG_LEVEL and AGNO_DEBUG from the workspace's
// .guildbotics/local/debug.env (none when workspace is empty), each falling
// back to inherited, the entry's environment, when the file sets no value or
// cannot be read.
func ReadDebug(workspace string, inherited func(key string) (string, bool)) DebugSettings {
	var text string
	if workspace != "" {
		path := filepath.Join(workspace, ".guildbotics", "local", "debug.env")
		data, err := readInside(workspace, path)
		if err != nil {
			slog.Warn("The debug settings cannot be read; they are left out.", "path", path, "error", err)
		} else if utf8.Valid(data) {
			text = string(data)
		}
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		for strings.HasPrefix(line, "export ") {
			line = line[len("export "):]
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && (value[0] == '\'' || value[0] == '"') {
			value, _, _ = strings.Cut(value[1:], value[:1])
		} else {
			value, _, _ = strings.Cut(value, " #")
			value = strings.TrimSpace(value)
		}
		values[strings.TrimSpace(key)] = value
	}
	get := func(key string) string {
		if value := values[key]; value != "" {
			return value
		}
		value, _ := inherited(key)
		return value
	}
	level := cases.Upper(language.Und).String(strings.TrimSpace(get("LOG_LEVEL")))
	settings := DebugSettings{LogLevel: level, Configured: level != ""}
	if level == "" {
		settings.LogLevel = "INFO"
	}
	agno := []byte(strings.TrimSpace(get("AGNO_DEBUG")))
	for i, c := range agno {
		if 'A' <= c && c <= 'Z' {
			agno[i] = c + 'a' - 'A'
		}
	}
	switch string(agno) {
	case "1", "true", "yes", "on":
		settings.AgnoDebug = true
	}
	settings.Enabled = settings.LogLevel == "DEBUG" || settings.LogLevel == "TRACE" || settings.AgnoDebug
	return settings
}
