package member

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/protocol"
)

// A Hub request reads the default branch through the host's own repository:
// it runs for no work and opens no clone.
func TestGitShowAsAHubRequestOpensNoClone(t *testing.T) {
	e := newGitEntry(t)
	args := []string{"git", "show", "--person", "alex", "--repo", gitRepo, "--path", "readme"}
	shown := responseObject(t, e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: args}, false, nil, nil).Result)
	items, _ := shown["items"].([]any)
	if len(items) != 1 || asObject(items[0])["content"] != "first\n" {
		t.Fatal(shown)
	}
	if entries, _ := os.ReadDir(e.clones); len(entries) != 0 {
		t.Fatalf("a clone was opened: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(e.s.Workspace, ".guildbotics/local/member_git/alex/checkouts")); !os.IsNotExist(err) {
		t.Fatalf("a checkout was recorded: %v", err)
	}
}
