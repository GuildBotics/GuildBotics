package api_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/servertest"
)

func TestConfigBundledSampleCommandDeclarations(t *testing.T) {
	t.Parallel()
	brains := configValue(t, "../../../../guildbotics/templates/intelligences/brain_mapping.yml")
	for language, defaultLanguage := range map[string]string{"en": "English", "ja": "日本語"} {
		t.Run(language, func(t *testing.T) {
			f := newSetupFixture(t, servertest.Options{})
			f.init(t, map[string]any{"language": language})
			dir := filepath.Join(f.config(), "commands")
			declaration := func(name string) map[string]any {
				t.Helper()
				path := filepath.Join(dir, name)
				if !strings.HasSuffix(name, ".md") {
					return configValue(t, path)
				}
				raw := string(fileBytes(t, path))
				front, _, closed := strings.Cut(strings.TrimPrefix(raw, "---\n"), "\n---")
				if !strings.HasPrefix(raw, "---\n") || !closed {
					t.Fatalf("%s: missing command front matter", name)
				}
				value, err := config.ParseYAML(front)
				if err != nil {
					t.Fatal(err)
				}
				return value.(map[string]any)
			}
			for file, input := range map[string]string{"context-info.md": "hidden", "summarize.md": "hidden", "translate.md": "required"} {
				if got := declaration(file)["inputs"]; !reflect.DeepEqual(got, map[string]any{"message": input}) {
					t.Errorf("%s inputs = %v", file, got)
				}
			}
			for _, entry := range must(os.ReadDir(dir)) {
				name := entry.Name()
				if !strings.HasSuffix(name, ".md") {
					continue
				}
				brain, explicit := declaration(name)["brain"].(string)
				if !explicit {
					brain = "default"
				}
				switch brain {
				case "none", "-", "null":
				default:
					if _, ok := brains[brain]; !ok {
						t.Errorf("%s names unknown brain %q", name, brain)
					}
				}
			}
			translate := declaration("translate.md")
			wantCommand := []any{map[string]any{"name": "os_ui_language", "command": "functions/get_os_ui_language"}}
			if translate["brain"] != "default" || !reflect.DeepEqual(translate["commands"], wantCommand) {
				t.Fatalf("translate: %v", translate)
			}
			source := string(fileBytes(t, filepath.Join(dir, "translate.md")))
			for _, removed := range []string{"${1}", "${2}", "context.language_code", "context.language_name"} {
				if strings.Contains(source, removed) {
					t.Errorf("translate uses obsolete input %s", removed)
				}
			}
			currentTime := declaration("get-time-of-day.yml")
			if got := currentTime["inputs"]; !reflect.DeepEqual(got, map[string]any{"message": "hidden"}) {
				t.Fatalf("get-time-of-day inputs = %v", got)
			}
			commands := currentTime["commands"].([]any)
			last := commands[len(commands)-1].(map[string]any)
			if last["template_engine"] != "jinja2" {
				t.Fatalf("time prompt engine = %v", last["template_engine"])
			}
			for _, part := range []string{"{{ context.person.name }}", "{{ context.person.speaking_style }}", "{{ current_time }}", "{{ time_of_day.label }}"} {
				if !strings.Contains(last["prompt"].(string), part) {
					t.Errorf("time prompt is missing %s", part)
				}
			}
			if args := declaration("summarize.md")["args"]; !reflect.DeepEqual(args, map[string]any{
				"file": map[string]any{"required": true}, "language": map[string]any{"default": defaultLanguage},
			}) {
				t.Fatalf("summarize args = %v", args)
			}
		})
	}
}
