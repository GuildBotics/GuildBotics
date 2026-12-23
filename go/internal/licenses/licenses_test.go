package licenses

import (
	"io/fs"
	"strings"
	"testing"
)

// Each system's client shows the notices of its own components.
func TestEveryClientShowsTheTextsOfItsComponents(t *testing.T) {
	t.Parallel()
	inventory, err := Load(Files())
	if err != nil {
		t.Fatal(err)
	}
	for system, wants := range map[string][2]string{
		"linux":   {"libdbus-sys 0.2.7", "github.com/Microsoft/go-winio"},
		"macos":   {"github.com/zalando/go-keyring", "MinGW-w64 runtime"},
		"windows": {"MinGW-w64 runtime", "GNU C Library"},
	} {
		var out strings.Builder
		if err := Write(&out, Files(), system); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "\n"+wants[0]) || strings.Contains(out.String(), "\n"+wants[1]) {
			t.Errorf("%s: want %s and not %s", system, wants[0], wants[1])
		}
		for _, c := range inventory.In(system) {
			if !strings.Contains(out.String(), "\n"+c.Name+" "+c.Version+"\n  License: "+c.License+"\n") {
				t.Errorf("%s does not name %s %s", system, c.Name, c.Version)
			}
			for _, name := range c.Texts {
				text, err := fs.ReadFile(Files(), "texts/"+name)
				if err != nil || !strings.Contains(out.String(), string(text)) {
					t.Errorf("%s does not show texts/%s of %s: %v", system, name, c.Name, err)
				}
			}
		}
	}
}
