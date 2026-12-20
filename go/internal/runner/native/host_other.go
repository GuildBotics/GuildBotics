//go:build !(darwin && arm64) && !(windows && amd64)

package native

import "log/slog"

// Host is nil on machines without a native executor.
func Host(root, home, language string, log *slog.Logger) Executor { return nil }
