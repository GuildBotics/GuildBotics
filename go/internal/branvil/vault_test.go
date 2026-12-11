package branvil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNamesTellDataDirectoriesMembersAndProvidersApart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	aDir, bDir := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, d := range []string{aDir, bDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	vault := &MemoryVault{}
	a, b := NewSecrets(vault, aDir), NewSecrets(vault, bDir)
	// Other spellings of a directory name it the same.
	spellings := []string{aDir + string(filepath.Separator), filepath.Join(bDir, "..", "a")}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(aDir, link); err != nil {
			t.Fatal(err)
		}
		spellings = append(spellings, link)
	}
	for _, spelling := range spellings {
		same := NewSecrets(vault, spelling)
		if same.Webhook() != a.Webhook() || same.Account("fixture-agent", "github") != a.Account("fixture-agent", "github") {
			t.Errorf("%s names other secrets", spelling)
		}
	}
	names := []string{
		a.Account("fixture-agent", "github"), a.Account("Fixture-Agent", "github"), a.Account("other", "github"),
		a.Account("fixture-agent", "gitlab"), a.Webhook(), b.Account("fixture-agent", "github"), b.Webhook(),
	}
	// Member names fold as everywhere else; everything else differs.
	distinct := map[string]bool{}
	for _, name := range names {
		distinct[name] = true
		if len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
			t.Errorf("name %q", name)
		}
	}
	if names[0] != names[1] || len(distinct) != len(names)-1 {
		t.Errorf("names %v", names)
	}
	if !strings.HasPrefix(names[0], "account_github_") || !strings.HasPrefix(names[4], "webhook_") {
		t.Errorf("names %v", names)
	}
}
