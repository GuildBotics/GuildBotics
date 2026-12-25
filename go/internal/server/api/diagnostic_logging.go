package api

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
)

// diagnosticLog keeps the ordinary logger and records message-only copies.
// The recorder itself uses the ordinary logger so a record error cannot
// re-enter this handler.
type diagnosticLog struct {
	a      *API
	output slog.Handler
}

func (l diagnosticLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= l.a.logFilter.minimum(slog.Level(l.a.diagnosticLevel.Load()))
}

func (l diagnosticLog) Handle(ctx context.Context, record slog.Record) error {
	if !l.a.logFilter.permits(record, slog.Level(l.a.diagnosticLevel.Load())) {
		return nil
	}
	if root := l.a.Selected().Workspace; root != "" {
		level := record.Level.String()
		switch record.Level {
		case slog.LevelWarn:
			level = "WARNING"
		case diagnosticTraceLevel:
			level = "TRACE"
		}
		origin, _ := observability.TraceFromContext(ctx)
		execution.EventBus{Diagnostics: l.a.recorder.Diagnostics(root), Now: l.a.now}.Log(level, record.Message, execution.Origin{Trace: origin})
	}
	if l.output.Enabled(ctx, record.Level) {
		return l.output.Handle(ctx, record)
	}
	return nil
}

func (l diagnosticLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	l.output = l.output.WithAttrs(attrs)
	return l
}

func (l diagnosticLog) WithGroup(name string) slog.Handler {
	l.output = l.output.WithGroup(name)
	return l
}

func (a *API) debugSettings(root string) config.DebugSettings {
	lookup := func(string) (string, bool) { return "", false }
	if a.commands != nil && a.commands.Inherited != nil {
		lookup = a.commands.Inherited
	}
	return config.ReadDebug(root, lookup)
}

const diagnosticTraceLevel = slog.LevelDebug - 4

type diagnosticFilter struct {
	fallback *slog.Level
	targets  map[string]slog.Level
}

func parseDiagnosticLevel(text string) (slog.Level, bool) {
	switch strings.ToUpper(strings.TrimSpace(text)) {
	case "TRACE":
		return diagnosticTraceLevel, true
	case "DEBUG":
		return slog.LevelDebug, true
	case "INFO":
		return slog.LevelInfo, true
	case "WARN", "WARNING":
		return slog.LevelWarn, true
	case "ERROR", "FATAL", "CRITICAL":
		return slog.LevelError, true
	case "OFF":
		return slog.Level(127), true
	default:
		return slog.LevelInfo, false
	}
}

func parseDiagnosticFilter(input string) diagnosticFilter {
	filter := diagnosticFilter{targets: map[string]slog.Level{}}
	for directive := range strings.SplitSeq(input, ",") {
		target, value, specific := strings.Cut(directive, "=")
		if !specific {
			value = target
		}
		level, valid := parseDiagnosticLevel(value)
		if !valid {
			return diagnosticFilter{}
		}
		if specific {
			filter.targets[strings.TrimSpace(target)] = level
		} else {
			filter.fallback = &level
		}
	}
	return filter
}

func (f diagnosticFilter) defaultLevel(workspace slog.Level) slog.Level {
	if f.fallback != nil {
		return *f.fallback
	}
	if len(f.targets) > 0 {
		return slog.Level(127)
	}
	return workspace
}

func (f diagnosticFilter) minimum(workspace slog.Level) slog.Level {
	level := f.defaultLevel(workspace)
	for _, target := range f.targets {
		level = min(level, target)
	}
	return level
}

func (f diagnosticFilter) permits(record slog.Record, workspace slog.Level) bool {
	level, length := f.defaultLevel(workspace), 0
	if function := runtime.FuncForPC(record.PC); function != nil {
		name := function.Name()
		for target, threshold := range f.targets {
			if len(target) > length && (strings.HasPrefix(name, target+".") || strings.HasPrefix(name, target+"/")) {
				level, length = threshold, len(target)
			}
		}
	}
	return record.Level >= level
}

func (a *API) setDiagnosticLevel(settings config.DebugSettings) {
	level, _ := parseDiagnosticLevel(settings.LogLevel)
	a.diagnosticLevel.Store(int64(level))
}

func (a *API) runtimeDebug(w http.ResponseWriter, r *http.Request) {
	root, valid := a.requestedWorkspace(w, r)
	if !valid {
		return
	}
	if r.Method == http.MethodGet {
		reply(w, 200, a.debugSettings(root))
		return
	}
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &request) {
		return
	}
	if request.Enabled == nil {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	release, ok := a.Admit()
	if !ok {
		fail(w, r, 409, "command_workspace_changing", nil)
		return
	}
	defer release()
	if root == "" {
		refuse(w, r, &commands.Refusal{Status: 409, Code: "workspace_not_configured", Key: "app_api.errors.workspace_not_configured.plain"})
		return
	}
	a.debugMu.Lock()
	defer a.debugMu.Unlock()
	level := "INFO"
	if *request.Enabled {
		level = "DEBUG"
	}
	path := filepath.Join(root, ".guildbotics", "local", "debug.env")
	if err := base.AtomicWrite(path, []byte("LOG_LEVEL="+level+"\nAGNO_DEBUG="+strconv.FormatBool(*request.Enabled)+"\n")); err != nil {
		refuse(w, r, commands.Defect(a.log, err, "OSError"))
		return
	}
	settings := a.debugSettings(root)
	if root == a.Selected().Workspace {
		a.setDiagnosticLevel(settings)
	}
	reply(w, 200, settings)
}

func (a *API) pruneDiagnostics(root string) {
	stored, err := config.ReadMapping(configDir(root), transcriptFile)
	if err == nil && stored == nil {
		err = config.CheckAbsent(filepath.Join(configDir(root), transcriptFile))
	}
	if err != nil {
		// Transcripts kept for longer than the default must not go.
		a.log.Warn("cannot read how long transcripts are kept; none are removed", "error", err)
		return
	}
	const day = 24 * time.Hour
	retention := time.Duration(min(transcriptRetention(stored["retention_days"]), int64((1<<63-1)/day))) * day
	if _, err := a.recorder.Diagnostics(root).PruneTranscripts(a.now(), retention); err != nil {
		a.log.Warn("cannot prune transcripts", "error", err)
	}
}

// MaintainDiagnostics runs periodic retention while the listener is serving.
func (a *API) MaintainDiagnostics(ctx context.Context) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		if root := a.Selected().Workspace; root != "" {
			a.pruneDiagnostics(root)
		}
		a.pruneDeviceArtifacts()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) pruneDeviceArtifacts() {
	if err := environment.PruneRunFiles(a.data); err != nil {
		a.log.Warn("cannot prune run files", "error", err)
	}
	if err := commands.InputsOf(a.data).Prune(); err != nil {
		a.log.Warn("cannot prune uploads", "error", err)
	}
}
