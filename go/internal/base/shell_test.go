package base

import "testing"

func TestManagedCLIMatchesFrozenShlexForPlainSpacesQuotesAndMetacharacters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, want string }{
		{"/home/me/cli", "/home/me/cli"},
		{"/home/my user/cli", "'/home/my user/cli'"},
		{"/home/o'neil/cli", `'/home/o'"'"'neil/cli'`},
		{"/home/$(cmd)/cli", "'/home/$(cmd)/cli'"},
	} {
		for _, args := range []struct {
			list []string
			text string
		}{
			{[]string{"environment", "login", "codex"}, "environment login codex"},
			{[]string{"git-credential"}, "git-credential"},
			{[]string{"environment", "image", "load"}, "environment image load"},
		} {
			if got, want := ManagedCLICommand(c.path, args.list...), c.want+" "+args.text; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		}
	}
	if got := shellJoin([]string{"", "a b", "ok"}); got != "'' 'a b' ok" {
		t.Errorf("got %s", got)
	}
}
