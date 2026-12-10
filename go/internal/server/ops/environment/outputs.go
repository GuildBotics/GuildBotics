// Package environment is the server's operations on the agent environment:
// the device's preflight as the screens and the CLI see it, snapshot builds
// and their upkeep, and the shared image declaration.
package environment

import (
	"strings"
	"sync"

	"guildbotics/go/internal/base"
)

const (
	outputLines    = 200
	outputLineRune = 4096
)

// Outputs are the latest build's output lines of each workspace, for the
// screens: the last 200, each cut to 4096 characters.
type Outputs struct {
	mu    sync.Mutex
	lines map[string][]string
}

func outputKey(workspace string) string {
	if normalized, err := base.NormalizePath(workspace, ""); err == nil {
		return normalized
	}
	return workspace
}

// Begin starts workspace's output afresh, as a build starts.
func (o *Outputs) Begin(workspace string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lines == nil {
		o.lines = map[string][]string{}
	}
	o.lines[outputKey(workspace)] = []string{}
}

// Add adds chunk's lines to workspace's output.
func (o *Outputs) Add(workspace, chunk string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lines == nil {
		o.lines = map[string][]string{}
	}
	key := outputKey(workspace)
	lines := o.lines[key]
	for line := range strings.Lines(chunk) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if runes := []rune(line); len(runes) > outputLineRune {
			line = string(runes[:outputLineRune])
		}
		lines = append(lines, line)
	}
	if len(lines) > outputLines {
		lines = append([]string(nil), lines[len(lines)-outputLines:]...)
	}
	o.lines[key] = lines
}

// Lines are workspace's output lines.
func (o *Outputs) Lines(workspace string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string{}, o.lines[outputKey(workspace)]...)
}
