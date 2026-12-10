package base

import (
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"guildbotics"

	"go.yaml.in/yaml/v3"
)

func TestSentencesComeFromTheLocaleFilesInTheLanguageAsked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ language, key, want string }{
		{"en", "app_api.errors.origin_mismatch", "Requests from another site are refused."},
		{"ja", "app_api.errors.origin_mismatch", "別のサイトからのリクエストは受け付けません。"},
		{"en", "app_api.errors.no_such_key", "app_api.errors.no_such_key"},
		{"fr", "app_api.errors.invalid", T("en", "app_api.errors.invalid")},
	} {
		if got := T(c.language, c.key); got != c.want {
			t.Errorf("T(%q, %q) = %q, want %q", c.language, c.key, got, c.want)
		}
	}
	want := "サーバーのロックは保持されていますが、プロセス 42 は実行されていません。"
	if got := T("ja", "runtime.service_lock.missing_process", "pid", "42"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLanguagesAreJapaneseOrEnglish(t *testing.T) {
	t.Parallel()
	for asked, want := range map[string]string{"ja-JP": "ja", " JA": "ja", "en-US": "en", "": "en"} {
		if got := Language(asked); got != want {
			t.Errorf("Language(%q) = %q, want %q", asked, got, want)
		}
	}
}

func TestServiceErrorsAreTranslatedWithSafeActionableParameters(t *testing.T) {
	t.Parallel()
	for _, language := range []string{"en", "ja"} {
		for _, key := range []string{"out_of_scope", "service_failed", "not_found", "unavailable", "operation_unsupported", "invalid_result"} {
			full := "integrations.resources." + key
			if T(language, full) == full {
				t.Errorf("%s: %s is missing", language, full)
			}
		}
		missing := T(language, "integrations.resources.missing_credential", "name", "MIRA_SLACK_BOT_TOKEN")
		if !strings.Contains(missing, "MIRA_SLACK_BOT_TOKEN") {
			t.Errorf("%s: %q does not name the credential", language, missing)
		}
		scope := T(language, "integrations.slack.chat_service.missing_scope", "needed", "channels:history", "provided", "identify")
		if !strings.Contains(scope, "channels:history") || !strings.Contains(scope, "identify") {
			t.Errorf("%s: %q does not name both scopes", language, scope)
		}
	}
	if T("en", "integrations.resources.out_of_scope") == T("ja", "integrations.resources.out_of_scope") {
		t.Error("the languages give the same sentence")
	}
}

func TestAPIErrorsHaveTheSameKeysAndPlaceholdersInBothLanguages(t *testing.T) {
	t.Parallel()
	placeholder := regexp.MustCompile(`\{([^}]+)\}`)
	var flatten func(prefix string, node *yaml.Node, out map[string][]string)
	flatten = func(prefix string, node *yaml.Node, out map[string][]string) {
		switch node.Kind {
		case yaml.ScalarNode:
			var names []string
			for _, m := range placeholder.FindAllStringSubmatch(node.Value, -1) {
				names = append(names, m[1])
			}
			slices.Sort(names)
			out[prefix] = slices.Compact(names)
		case yaml.MappingNode:
			for i := 0; i+1 < len(node.Content); i += 2 {
				flatten(prefix+"."+node.Content[i].Value, node.Content[i+1], out)
			}
		}
	}
	var languages []map[string][]string
	for _, language := range []string{"en", "ja"} {
		data, err := fs.ReadFile(guildbotics.Assets, localeRoot+"/app_api/errors."+language+".yml")
		if err != nil {
			t.Fatal(err)
		}
		var document yaml.Node
		if err := yaml.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		keys := map[string][]string{}
		flatten("", child(document.Content[0], language), keys)
		languages = append(languages, keys)
	}
	if !maps.EqualFunc(languages[0], languages[1], slices.Equal) {
		t.Errorf("en and ja differ:\nen: %v\nja: %v", languages[0], languages[1])
	}
}
