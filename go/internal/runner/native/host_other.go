//go:build !(darwin && arm64)

package native

import "log/slog"

// Host is nil: only a Mac with Apple silicon runs macOS VMs.
func Host(root, home, language string, log *slog.Logger) *Tart { return nil }
