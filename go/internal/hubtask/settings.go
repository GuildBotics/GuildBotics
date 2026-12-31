// Package hubtask reads the Windows Hub's installation settings. Only the
// installer writes this file. No shell or PowerShell evaluation is involved.
package hubtask

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// StateDir holds Windows Hub instances under the user's profile.
const StateDir = ".guildbotics-hub"

type Settings struct {
	Env        map[string]string
	Shell, Git string
}

func Read(dir string) (Settings, error) {
	path := filepath.Join(dir, "task.env")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	values := make(map[string]string)
	for line := range strings.Lines(string(raw)) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		values[key] = value
	}
	for _, key := range []string{"PATH", "GUILDBOTICS_HOME", "GUILDBOTICS_CODE_HOST_DATA_DIR", "SH", "GIT"} {
		if values[key] == "" || key != "PATH" && !filepath.IsAbs(values[key]) {
			return Settings{}, fmt.Errorf("%s: invalid %s", path, key)
		}
	}
	s := Settings{Shell: values["SH"], Git: values["GIT"], Env: map[string]string{}}
	for _, key := range []string{"PATH", "GUILDBOTICS_HOME", "GUILDBOTICS_CODE_HOST_DATA_DIR", "GUILDBOTICS_SERVER_PORT", "GUILDBOTICS_IDENTITY_ROOT", "GUILDBOTICS_HUB_STORAGE", "GUILDBOTICS_HUB_INSTANCE"} {
		s.Env[key] = values[key]
	}
	return s, nil
}
