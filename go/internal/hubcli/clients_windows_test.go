package hubcli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsClientBuildCancellation(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(home, "machine-running")
	t.Setenv("GB_TEST_ROLE", "client-build")
	t.Setenv("GUILDBOTICS_HOME", home)
	t.Setenv("GB_TEST_BLOCK_BUILD", marker)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runHubClients(ctx, exe, "windows") }()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("build ended before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled build succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("build did not stop")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("build descendant still holds file: %v", err)
	}
}
