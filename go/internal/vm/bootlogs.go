package vm

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
)

const (
	bootLogLines = 8
	bootLogBytes = 8 << 10
)

var bootLogNames = []string{"runtime.log", "kernel.log"}

type bootFailure struct {
	error
	tails map[string]string
}

func (f *bootFailure) Unwrap() error                      { return f.error }
func (f *bootFailure) BootDiagnostics() map[string]string { return f.tails }

// WithBootLogs carries captured boot diagnostics separately from the error text.
func WithBootLogs(err error, tails map[string]string) error {
	if err == nil || len(tails) == 0 {
		return err
	}
	return &bootFailure{error: err, tails: tails}
}

// BootLogs returns the boot log tails carried by err.
func BootLogs(err error) map[string]string {
	if failure, ok := errors.AsType[interface {
		error
		BootDiagnostics() map[string]string
	}](err); ok {
		return failure.BootDiagnostics()
	}
	return nil
}

// BootLogText formats the captured tails, applying redact if supplied.
func BootLogText(err error, redact func(string) string) string {
	logs := BootLogs(err)
	var text strings.Builder
	for _, name := range bootLogNames {
		if tail := logs[name]; tail != "" {
			if redact != nil {
				tail = redact(tail)
			}
			text.WriteString("\n" + name + ":\n")
			text.WriteString(tail)
		}
	}
	return text.String()
}

func (r *Runtime) readBootLogs(name string) map[string]string {
	root, err := os.OpenRoot(r.home)
	if err != nil {
		return nil
	}
	defer root.Close()
	logs := make(map[string]string)
	for _, file := range bootLogNames {
		path := filepath.Join("sandboxes", name, "logs", file)
		if tail := readBootTail(root, path); tail != "" {
			logs[file] = tail
		}
	}
	return logs
}

func readBootTail(root *os.Root, path string) string {
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return ""
	}
	file, err := root.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	start := max(info.Size()-bootLogBytes, 0)
	data := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(data, start); err != nil {
		return ""
	}
	if start > 0 {
		// The first line may contain only part of a secret.
		_, data, _ = bytes.Cut(data, []byte{'\n'})
	}
	data = bytes.TrimRight(data, "\r\n")
	end := len(data)
	for range bootLogLines {
		end = bytes.LastIndexByte(data[:end], '\n')
		if end < 0 {
			return base.UTF8Lossy(data)
		}
	}
	return base.UTF8Lossy(data[end+1:])
}
