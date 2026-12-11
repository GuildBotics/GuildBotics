package branvil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAMissingFileMeansDefaultsAndUnknownKeysAreRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, err := LoadConfig("", dir)
	if err != nil || c.Storage.ReadConcurrency != 8 || c.Limits.WebhookTimeoutSecs != 10 {
		t.Fatalf("defaults %+v, %v", c, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("listen = \"127.0.0.1:7878\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig("", dir); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("an unknown key: %v", err)
	}
}
