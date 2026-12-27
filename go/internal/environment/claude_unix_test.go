//go:build unix

package environment

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/vm"
)

// The setup runs with stand-ins for the guest's tools: a CLI and a sandbox
// that are there, missing, or that the guest's kernel refuses.
func TestClaudeCodesSetupStopsWithoutItsUserOrASandboxThatStarts(t *testing.T) {
	t.Parallel()
	b := vm.Boot{}
	if err := (Claude{Person: "aki", Contract: "claude.ai"}).Apply(&b, &vm.Process{}); err != nil {
		t.Fatal(err)
	}
	const ok = "exit 0"
	for name, test := range map[string]struct {
		change  map[string]string
		started bool
	}{
		"protected":       {nil, true},
		"no such user":    {map[string]string{"id": "exit 1"}, false},
		"root":            {map[string]string{"id": "echo 0"}, false},
		"no CLI":          {map[string]string{"claude": ""}, false},
		"no sandbox":      {map[string]string{"bwrap": ""}, false},
		"refused sandbox": {map[string]string{"bwrap": "exit 1"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			bin, policy := filepath.Join(root, "bin"), filepath.Join(root, "policy")
			tools := map[string]string{
				"id": "echo 990", "chown": ok, "chmod": ok, "claude": ok, "socat": ok, "bwrap": ok,
				"runuser": `shift 3; exec "$@"`,
			}
			for tool, script := range test.change {
				tools[tool] = script
			}
			for _, tool := range []string{"sh", "rm", "mkdir"} {
				tools[tool] = `exec /bin/` + tool + ` "$@"`
			}
			// What the image or a repository left is not merged.
			for _, dir := range []string{bin, filepath.Join(policy, "managed-settings.d")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for tool, script := range tools {
				if script == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			argv := append([]string{}, b.Setup...)
			argv[5] = policy
			command := exec.Command("/bin/sh", argv[1:]...)
			command.Env = []string{"PATH=" + bin}
			output, err := command.CombinedOutput()
			if (err == nil) != test.started {
				t.Fatalf("%v: %s", err, output)
			}
			if !test.started {
				return
			}
			entries, err := os.ReadDir(policy)
			if err != nil || len(entries) != 1 {
				t.Fatal(entries, err)
			}
			written, err := os.ReadFile(filepath.Join(policy, "managed-settings.json"))
			if err != nil || string(written) != b.Setup[6] {
				t.Errorf("%s %v", written, err)
			}
		})
	}
}
