package hubcli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// A candidate binary with synthetic post-baseline converters. Exercise the
// actual upgrade CLI against identical rehearsal and stopped snapshots.
func fixtureUpgrade() int {
	root := os.Getenv("FAKE_ROOT")
	raw, _ := os.ReadFile(filepath.Join(root, "steps"))
	count, _ := strconv.Atoi(string(raw))
	for i := range count {
		for _, key := range []string{"branvil", "shared", "local"} {
			upgradePath = append(upgradePath, upgradeStep{key, uint64(i + 1), func(roots dataRoots, host string, stage func(string) (string, error)) error {
				path, err := stage(filepath.Join(roots.Files[0], key))
				if err != nil {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if data[0] != byte('0'+i) {
					return fmt.Errorf("unexpected input version")
				}
				if _, err := os.Stat(filepath.Join(root, "fail-middle")); err == nil && i == 1 && key == "shared" && filepath.Dir(host) == filepath.Join(root, "live") {
					return fmt.Errorf("live conversion failed")
				}
				data[0]++
				return os.WriteFile(path, data, 0600)
			}})
		}
	}
	return Run(os.Args[1:], os.Stdout, os.Stderr)
}
