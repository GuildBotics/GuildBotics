package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func debugFile(t *testing.T) (root, path string) {
	t.Helper()
	root = t.TempDir()
	path = filepath.Join(root, ".guildbotics", "local", "debug.env")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestDebugFileWinsOverInheritedValuesAndIgnoresOtherKeys(t *testing.T) {
	t.Parallel()
	root, path := debugFile(t)
	inheritDebug := func(string) (string, bool) { return "DEBUG", true }
	for _, c := range []struct {
		level string
		agno  bool
	}{{"DEBUG", false}, {"INFO", true}, {"WARNING", false}} {
		agno := "false"
		if c.agno {
			agno = "YES"
		}
		text := fmt.Sprintf("export LOG_LEVEL=' %s '\nAGNO_DEBUG=%s # comment\nPRIVATE_KEY=never-read\n", c.level, agno)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		got := ReadDebug(root, inheritDebug)
		if got.LogLevel != c.level || got.AgnoDebug != c.agno || got.Enabled != (c.level == "DEBUG" || c.agno) {
			t.Errorf("%+v: %+v", c, got)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got := ReadDebug(root, func(key string) (string, bool) {
		switch key {
		case "LOG_LEVEL":
			return "debug", true
		case "AGNO_DEBUG":
			return "on", true
		}
		t.Fatalf("only allowlisted keys, not %s", key)
		return "", false
	})
	if got.LogLevel != "DEBUG" || !got.AgnoDebug {
		t.Errorf("%+v", got)
	}
	got = ReadDebug("", func(string) (string, bool) { return "", false })
	if got.LogLevel != "INFO" || got.Enabled || got.Configured {
		t.Errorf("%+v", got)
	}
}

func TestQuotedCommentsAndHostLevelsAreSafeForGuestLogging(t *testing.T) {
	t.Parallel()
	root, path := debugFile(t)
	for _, c := range []struct{ input, host, guest string }{
		{`"DEBUG" # comment`, "DEBUG", "DEBUG"},
		{`'WARNING' # comment`, "WARNING", "WARNING"},
		{"trace", "TRACE", "DEBUG"},
		{"WARN", "WARN", "WARNING"},
		{"FATAL", "FATAL", "CRITICAL"},
		{"ERROR", "ERROR", "ERROR"},
		{"unknown", "UNKNOWN", "INFO"},
	} {
		if err := os.WriteFile(path, []byte("LOG_LEVEL="+c.input+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := ReadDebug(root, func(string) (string, bool) { return "", false })
		if got.LogLevel != c.host || got.GuestLogLevel() != c.guest {
			t.Errorf("%q: %+v, %s", c.input, got, got.GuestLogLevel())
		}
	}
}
