package environment

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

func TestLocalContentDeterminesReadinessAndDeclarationDifferencesOnlyWarn(t *testing.T) {
	t.Parallel()
	declared, other := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	image := &config.BaseImage{Reference: "local/agent:1", Digests: map[string]string{"arm64": declared}}
	key := func(err error) (string, []string) {
		failure, ok := errors.AsType[*vm.Failure](err)
		if !ok {
			t.Fatalf("not a failure a person reads: %v", err)
		}
		return failure.Key[len(imageKeys):], failure.Params
	}

	missing := CheckImage(image, "arm64", "", "load instruction")
	if name, params := key(missing.Refusal); name != "missing" || missing.Warning != nil ||
		!slices.Equal(params, []string{"reference", "local/agent:1", "architecture", "arm64", "command", "load instruction"}) {
		t.Fatalf("%s %v %v", name, params, missing.Warning)
	}
	if matched := CheckImage(image, "arm64", declared, "load instruction"); matched != (ImageStatus{Held: declared}) {
		t.Fatalf("%+v", matched)
	}
	cases := []struct {
		architecture, warning string
		params                []string
	}{
		{"arm64", "mismatch", []string{"held", "sha256:bbbbbbbbbbbb", "digest", "sha256:aaaaaaaaaaaa"}},
		{"amd64", "undeclared", []string{"architecture", "amd64", "declared", "arm64"}},
	}
	for _, c := range cases {
		status := CheckImage(image, c.architecture, other, "load instruction")
		name, params := key(status.Warning)
		if status.Held != other || status.Refusal != nil || name != c.warning {
			t.Fatalf("%s: %+v", c.warning, status)
		}
		for pair := range slices.Chunk(c.params, 2) {
			if i := slices.Index(params, pair[0]); i < 0 || params[i+1] != pair[1] {
				t.Errorf("%s: %v lacks %v", c.warning, params, pair)
			}
		}
	}
}

func TestEveryInvalidImageValueCarriesItsSpecificDiagnostic(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, selected := range []string{"config", "templates"} {
		configDir, templates := t.TempDir(), t.TempDir()
		path := filepath.Join(map[string]string{"config": configDir, "templates": templates}[selected],
			config.AgentEnvironmentPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			value, key string
			params     []string
		}{
			{`{reference: "-bad", digests: {arm64: "` + digest + `"}}`, "not_an_image", []string{"reference", "-bad"}},
			{`{reference: local/agent:1, digests: {}}`, "no_digests", nil},
			{`{reference: local/agent:1, digests: {ARM: "` + digest + `"}}`, "not_an_architecture", []string{"architecture", "ARM"}},
			{`{reference: local/agent:1, digests: {arm64: bad-digest}}`, "not_a_digest", []string{"digest", "bad-digest"}},
		}
		for _, c := range cases {
			if err := os.WriteFile(path, []byte("image: "+c.value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := config.ReadBaseImage(configDir, templates)
			problem, ok := errors.AsType[*config.DeclarationProblem](err)
			if !ok {
				t.Fatalf("%s: %v", c.key, err)
			}
			failure := DeclarationFailure(problem)
			reason, _ := failure.Cause.(*vm.Failure)
			if failure.Key != environmentKeys+"at_path" || !slices.Equal(failure.Params, []string{"path", path}) ||
				reason == nil || reason.Key != declarationKeys+c.key || !slices.Equal(reason.Params, c.params) {
				t.Fatalf("%s: %+v %+v", c.key, failure, reason)
			}
			if text := failure.Text("en"); !strings.HasPrefix(text, path+": ") || strings.Contains(text, "%{") {
				t.Errorf("%s: %q", c.key, text)
			}
		}
		if err := os.WriteFile(path, []byte("image: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := config.ReadBaseImage(configDir, templates)
		problem, ok := errors.AsType[*config.DeclarationProblem](err)
		if !ok {
			t.Fatal(err)
		}
		if failure := DeclarationFailure(problem); failure.Key != declarationKeys+"invalid_image" ||
			!slices.Equal(failure.Params, []string{"path", path}) {
			t.Fatalf("%+v", failure)
		}
	}
}
