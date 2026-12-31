package runner

import (
	"context"
	"runtime"

	"guildbotics/go/internal/base"
)

// HubGitCommand sets long paths before Git reads even the global config.
// The Hub's empty config can itself be beyond MAX_PATH.
func HubGitCommand(ctx context.Context, program, dir, global string, args, env []string) *base.Cmd {
	if runtime.GOOS == "windows" {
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
