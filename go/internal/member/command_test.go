package member

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestContentPlanPreservesOptionLikeValues(t *testing.T) {
	for _, file := range [][]string{{"--content-file=note.md"}, {"--content-file", "note.md"}} {
		args := append([]string{"ticket", "create", "--person", "alex", "--tracker", "o/r", "--title", "--content-file"}, file...)
		parsed, err := Parse(args)
		if err != nil {
			t.Fatal(err)
		}
		plan := parsed.Plan()
		if *plan.ContentFile != "note.md" || plan.Arguments[7] != "--content-file" || plan.Arguments[8] != "--content-stdin" ||
			args[plan.FileSource.Index][plan.FileSource.Offset:] != "note.md" {
			t.Fatalf("plan = %#v", plan)
		}
		if _, err := parsed.Content("body"); err == nil {
			t.Fatal("accepted caller file")
		}
	}
	args := []string{"ticket", "create", "--tracker", "o/r", "--title", "--person", "--person=alex", "--content-stdin"}
	parsed, err := Parse(args)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(args)
	want[6] = "--person=alexa"
	if got := parsed.BoundArguments(args, "alexa"); !slices.Equal(got, want) {
		t.Fatalf("bound = %q, want %q", got, want)
	}
}

func TestGrammarHelpAndDispatchMetadata(t *testing.T) {
	for command, spec := range commands {
		if spec.Help == "" {
			t.Errorf("missing help: %s", command)
		}
		for _, option := range spec.Options {
			if option.description() == "" || !strings.Contains(Usage(command), option.Spelling) {
				t.Errorf("missing help: %s %s", command, option.Spelling)
			}
		}
	}
	for _, path := range []string{"", "ticket", "pr reaction", "memory recall"} {
		args := append(strings.Fields(path), "--help")
		p, err := Parse(args)
		if err != nil || !p.Help || !strings.Contains(Usage(path), "guildbotics member") {
			t.Fatalf("%q = %#v %v", args, p, err)
		}
	}
	if got := Usage("memory recall"); !strings.Contains(got, "--limit <VALUE> [default: 20; 1<=x<=200]") {
		t.Fatal(got)
	}
	p, err := Parse([]string{"git", "push", "--person", "alex", "--workspace-mode=current", "--repo-path", "."})
	if err != nil || p.ReadOnly || (*p.Plan().Git)["operation"] != "push" {
		t.Fatalf("got %#v, %v", p, err)
	}
}

func TestCommandUsageAndContentErrorsHaveExitCodeTwo(t *testing.T) {
	cases := []struct {
		args []string
		key  string
	}{
		{[]string{"ticket", "comment", "--person"}, "option_value"},
		{[]string{"memory", "recall", "--person", "alex", "--limit", "0"}, "option_integer"},
		{[]string{"ticket", "comment", "--person", "alex", "--url", "test", "--content-stdin", "--content-file", "test"}, "content.exclusive"},
		{[]string{"ticket", "comment", "--person", "alex", "--url", "test", "--content-stdin"}, "content.empty"},
		{[]string{"ticket", "comment", "--person", "alex", "--url", "test"}, "content.required"},
		{[]string{"ticket", "comment", "--person", "alex", "--url", "test", "--format", "xml"}, "option_choice"},
	}
	for _, test := range cases {
		p, err := Parse(test.args)
		if err == nil {
			_, err = p.Content(" \t")
		}
		refusal, ok := errors.AsType[*Error](err)
		if !ok || refusal.Key != "cli.member."+test.key || refusal.ExitCode() != 2 {
			t.Errorf("%q: %v", test.args, err)
		}
	}
	if Refusal("cli.member.human_subject").ExitCode() != 1 {
		t.Fatal("human subject is a capability refusal")
	}
	p, err := Parse([]string{"ticket", "update", "--person", "alex", "--url", "test", "--content-stdin"})
	if err != nil {
		t.Fatal(err)
	}
	content, err := p.Content("\n ")
	if err != nil || content == nil || *content != "" {
		t.Fatalf("empty update %v %v", content, err)
	}
}

func TestEveryContentAndPathOptionUsesItsDeclaredTransfer(t *testing.T) {
	paths := map[string]string{}
	required := []string{}
	for command, spec := range commands {
		for _, option := range spec.Options {
			switch option.Path {
			case "content":
				if option.key() != "content-file" {
					t.Fatalf("%s %s", command, option.Spelling)
				}
			case "":
			default:
				paths[command+" "+option.key()] = option.Path
			}
		}
		if spec.ContentRequired {
			required = append(required, command)
			args := strings.Fields(command)
			for _, option := range spec.Options {
				if !option.Required {
					continue
				}
				value := "fixture"
				switch {
				case option.Integer:
					value = "1"
				case len(option.Choices) > 0:
					value = option.Choices[0]
				}
				args = append(args, option.primary(), value)
			}
			p, err := Parse(append(args, "--content-stdin"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Content(""); err == nil || err.Error() != "cli.member.content.empty" {
				t.Errorf("%s: %v", command, err)
			}
		}
	}
	want := map[string]string{"git commit repo-path": "git", "git push repo-path": "git", "git publish repo-path": "git",
		"pr artifact download dest": "download", "ticket attachment download dest": "download", "ticket attachment upload file": "upload", "chat post file": "upload", "chat reply file": "upload"}
	if !maps.Equal(paths, want) {
		t.Fatal(paths)
	}
	slices.Sort(required)
	if !slices.Equal(required, []string{"chat complete", "chat noop", "chat post", "chat reply", "checks await", "git commit", "git publish",
		"memory record", "pr alert judge", "pr comment", "pr create", "pr reply", "pr review", "pr review-comment", "repo-info alert judge", "task complete", "task instruct", "ticket comment", "ticket create"}) {
		t.Fatal(required)
	}
}

func TestCapabilityDiagnosticsResolveInBothProjectLanguages(t *testing.T) {
	for _, language := range []string{"en", "ja"} {
		for _, failure := range []*Error{
			optionError("option_choice", "--format"),
			optionError("option_required", "--person"),
			Approval("cli.member.ticket_create"),
			Refusal("cli.member.content.empty"),
			Refusal("cli.member.person_mismatch"),
			Refusal("cli.member.human_subject"),
			Refusal("cli.member.lease.invalid_delegation"),
			Refusal("cli.member.required_checks_incomplete", "blockers", "test-pr: running"),
		} {
			local := failure.Render(language)
			if local == failure.Key || local == "" || strings.Contains(local, "%{") {
				t.Fatalf("%s %s = %s", language, failure.Key, local)
			}
		}
	}
}
