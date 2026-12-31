package runner

import (
	"context"
	"runtime"
	"strings"

	"guildbotics/go/internal/base"
)

// HubGitCommand sets long paths before Git reads even the global config.
// The Hub's empty config can itself be beyond MAX_PATH.
func HubGitCommand(ctx context.Context, program, dir, global string, args, env []string) *base.Cmd {
	if runtime.GOOS == "windows" {
		// Git limits the length of an explicit GIT_DIR even with longpaths.
		// Enter the bare repository first so Git only sees "." as GIT_DIR.
		if len(args) >= 2 && args[0] == "--git-dir" {
			args = append([]string{"-C", args[1], "--git-dir", "."}, args[2:]...)
		}
		global = "/dev/null"
		args = append([]string{"-c", "core.longpaths=true"}, args...)
	}
	return base.Command(ctx, program, args, GitEnv(global, env), dir)
}

// GitEnv is the whole environment of a Git child, followed by extra
// (KEY=VALUE entries for that child only). Nothing of this process's
// environment is passed on, so no GIT_* variable of the host leaks in, and
// globalConfig (an empty file) is the only global configuration. No
// attributes or ignore rules of the machine apply either: none from the
// system, and XDG_CONFIG_HOME is that file, so no
// $XDG_CONFIG_HOME/git/attributes (or ignore) can exist and ~/.config/git is
// not read. Git finds its own helpers in its exec path, and without PATH it
// searches its default one.
func GitEnv(globalConfig string, extra []string) []string {
	return append([]string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + globalConfig,
		"GIT_ATTR_NOSYSTEM=1",
		"XDG_CONFIG_HOME=" + globalConfig,
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	}, extra...)
}

// BundleInput uses already resolved refs. Git bundle can try to open ref
// paths before reading core.longpaths. Give pack-objects only object IDs,
// and advertise the same tips and prerequisites in the bundle header.
func BundleInput(refs map[string]string, names, known []string) (header, tips string) {
	var h, t strings.Builder
	if len(refs[names[0]]) == 64 {
		h.WriteString("# v3 git bundle\n@object-format=sha256\n")
	} else {
		h.WriteString("# v2 git bundle\n")
	}
	for _, id := range known {
		h.WriteString("-" + id + "\n")
		t.WriteString("^" + id + "\n")
	}
	for _, name := range names {
		h.WriteString(refs[name] + " " + name + "\n")
		t.WriteString(refs[name] + "\n")
	}
	h.WriteByte('\n')
	return h.String(), t.String()
}
