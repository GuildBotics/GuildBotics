package basetest

import (
	"context"
	"log/slog"
	"sync"
)

// Logs captures the messages logged through its Logger, as the code under
// test takes its logger as a value instead of a process-wide one.
type Logs struct {
	mu       sync.Mutex
	messages []string
}

// Logger logs every level into l.
func (l *Logs) Logger() *slog.Logger { return slog.New(logsHandler{l}) }

// Messages are the messages logged so far, in order.
func (l *Logs) Messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.messages...)
}

type logsHandler struct{ logs *Logs }

func (logsHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h logsHandler) Handle(_ context.Context, record slog.Record) error {
	h.logs.mu.Lock()
	defer h.logs.mu.Unlock()
	h.logs.messages = append(h.logs.messages, record.Message)
	return nil
}

func (h logsHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h logsHandler) WithGroup(string) slog.Handler      { return h }
