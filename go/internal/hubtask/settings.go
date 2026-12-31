// Package hubtask locates installed Hub builds and reads Windows task settings.
package hubtask

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// StateDir holds Windows Hub instances under the user's profile.
const StateDir = ".guildbotics-hub"

// Builds locates the active build and the copy kept during a switch.
// Both stay in the service directory even with external build storage.
func Builds(platform, home, stateHome, instance string) (dir, current, previous string) {
	root := filepath.Join(home, "Library", "Application Support", "GuildBotics")
	ext := ""
	switch platform {
	case "windows":
		root = filepath.Join(home, StateDir)
		ext = ".exe"
	case "linux":
		root = filepath.Join(cmp.Or(stateHome, filepath.Join(home, ".local", "state")), "guildbotics")
	}
	if instance != "" {
		instance = "-" + instance
	}
	dir = filepath.Join(root, "Hub"+instance)
	return dir, filepath.Join(dir, "builds", "current"+ext), filepath.Join(dir, "builds", "update-from"+ext)
}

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
