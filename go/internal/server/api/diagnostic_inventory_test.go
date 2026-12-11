package api

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

const branvilDiagnostic = "integrations.branvil.api."
const resourceDiagnostic = "integrations.resources."

func diagnosticKeys(file *ast.File, live map[string]bool) {
	literal := func(node ast.Node) string {
		if str, ok := node.(*ast.BasicLit); ok && str.Kind == token.STRING {
			text, _ := strconv.Unquote(str.Value)
			return text
		}
		return ""
	}
	add := func(key string) {
		if key != branvilDiagnostic && key != resourceDiagnostic &&
			(strings.HasPrefix(key, branvilDiagnostic) || strings.HasPrefix(key, resourceDiagnostic)) {
			live[key] = true
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SwitchStmt:
			for _, stmt := range node.Body.List {
				if choice, ok := stmt.(*ast.CaseClause); ok {
					choice.List = nil
				}
			}
		case *ast.CallExpr:
			if fn, ok := node.Fun.(*ast.Ident); ok && len(node.Args) > 1 {
				suffix := literal(node.Args[1])
				if suffix != "" {
					switch fn.Name {
					case "resourceError":
						add(resourceDiagnostic + suffix)
					case "agentDiagnostic":
						add(branvilDiagnostic + suffix)
					}
				}
			}
		case *ast.BasicLit:
			add(literal(node))
		}
		return true
	})
}

func diagnosticProductionFile(dir, name string) (bool, error) {
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return false, nil
	}
	// Include production files on all supported systems and optional builds.
	for _, platform := range []struct{ os, arch string }{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"windows", "amd64"}, {"freebsd", "amd64"}} {
		for _, cgo := range []bool{false, true} {
			ctx := build.Default
			ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = platform.os, platform.arch, cgo
			for _, tags := range [][]string{nil, {"embed_runtime"}} {
				ctx.BuildTags = tags
				match, err := ctx.MatchFile(dir, name)
				if err != nil || match {
					return match, err
				}
			}
		}
	}
	return false, nil
}

func diagnosticExclusions(text string) (map[string]bool, error) {
	excluded := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, reason, ok := strings.Cut(line, "\t")
		if !ok || strings.TrimSpace(reason) == "" || excluded[key] {
			return nil, fmt.Errorf("invalid exclusion for %q", key)
		}
		excluded[key] = true
	}
	return excluded, nil
}

func diagnosticPopulation(locales, live, excluded map[string]bool) error {
	var problems []string
	for _, key := range slices.Sorted(maps.Keys(locales)) {
		switch {
		case live[key] && excluded[key]:
			problems = append(problems, "remove exclusion: "+key)
		case !live[key] && !excluded[key]:
			problems = append(problems, "missing production use or exclusion: "+key)
		}
	}
	for _, set := range []map[string]bool{live, excluded} {
		for _, key := range slices.Sorted(maps.Keys(set)) {
			if !locales[key] {
				problems = append(problems, "missing locale key: "+key)
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return nil
}

var diagnosticPlaceholder = regexp.MustCompile(`%\{([^}]+)\}`)

func diagnosticLocale(t *testing.T, root, namespace, lang string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "guildbotics", "templates", "locales",
		strings.ReplaceAll(namespace, ".", "/")+"."+lang+".yml"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := config.ParseYAML(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	rows := jsonObject(jsonObject(parsed)[lang])
	if len(rows) == 0 {
		t.Fatalf("no %s entries for %s", lang, namespace)
	}
	return rows
}

func placeholders(sentence string) []string {
	fields := map[string]bool{}
	for _, match := range diagnosticPlaceholder.FindAllStringSubmatch(sentence, -1) {
		fields[match[1]] = true
	}
	return slices.Sorted(maps.Keys(fields))
}

func TestProviderDiagnosticLocaleInventory(t *testing.T) {
	root := "../../../.."
	locales := map[string]bool{}
	for _, ns := range []string{strings.TrimSuffix(branvilDiagnostic, "."), strings.TrimSuffix(resourceDiagnostic, ".")} {
		en, ja := diagnosticLocale(t, root, ns, "en"), diagnosticLocale(t, root, ns, "ja")
		if !slices.Equal(slices.Sorted(maps.Keys(en)), slices.Sorted(maps.Keys(ja))) {
			t.Fatalf("%s locale keys differ", ns)
		}
		for key, raw := range en {
			english, _ := raw.(string)
			japanese := jsonTextField(ja, key)
			if strings.TrimSpace(english) == "" || strings.TrimSpace(japanese) == "" || !slices.Equal(placeholders(english), placeholders(japanese)) {
				t.Errorf("%s.%s has empty text or inconsistent placeholders", ns, key)
			}
			locales[ns+"."+key] = true
		}
	}
	live := map[string]bool{}
	if err := filepath.WalkDir(filepath.Join(root, "go"), func(path string, ent fs.DirEntry, walkErr error) error {
		if walkErr != nil || ent.IsDir() {
			return walkErr
		}
		ok, err := diagnosticProductionFile(filepath.Dir(path), ent.Name())
		if err != nil || !ok {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err == nil {
			diagnosticKeys(file, live)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	excluded, err := diagnosticExclusions(`
integrations.branvil.api.not_branvil	The embedded code host has no HTTP identity probe.
integrations.branvil.api.start_failed	The startup path returns the actual service error.
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := diagnosticPopulation(locales, live, excluded); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosticInventoryDistinguishesEmissionsAndExclusions(t *testing.T) {
	dir := t.TempDir()
	for _, sample := range []struct {
		name, source string
	}{
		{"emit.go", `package sample
// "integrations.resources.comment"
func classify(s string) {
	switch s {
	case "integrations.branvil.api.not_found", "integrations.branvil.api.foreign_ticket":
		read("integrations.resources.real")
	}
}`},
		{"emit_linux.go", "package sample\nconst platform = \"integrations.resources.platform\""},
		{"emit_test.go", "package sample\nconst fake = \"integrations.resources.fake\""},
		{"excluded.go", "//go:build never_built\n\npackage sample\nconst fake = \"integrations.resources.excluded\""},
	} {
		path := filepath.Join(dir, sample.name)
		if err := os.WriteFile(path, []byte(sample.source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		ok, err := diagnosticProductionFile(dir, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			diagnosticKeys(file, live)
		}
	}
	const real = resourceDiagnostic + "real"
	const platform = resourceDiagnostic + "platform"
	const timeout = branvilDiagnostic + "timeout"
	if !maps.Equal(live, map[string]bool{real: true, platform: true}) {
		t.Fatal(live)
	}
	if _, err := diagnosticExclusions(timeout + "\t "); err == nil {
		t.Fatal("accepted a reasonless exclusion")
	}
	for _, c := range []struct {
		name, want              string
		locales, live, excluded map[string]bool
	}{
		{"deleted use", "missing production use or exclusion: " + real, map[string]bool{real: true}, nil, nil},
		{"removed exclusion", "missing production use or exclusion: " + timeout, map[string]bool{timeout: true}, nil, nil},
		{"restored use", "remove exclusion: " + timeout, map[string]bool{timeout: true}, map[string]bool{timeout: true}, map[string]bool{timeout: true}},
		{"retained exclusion", "", map[string]bool{timeout: true}, nil, map[string]bool{timeout: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := diagnosticPopulation(c.locales, c.live, c.excluded)
			if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
				t.Fatalf("inventory error %v, want %q", err, c.want)
			}
		})
	}
}

func TestIndexedAndEmittedDiagnosticsHavePresentations(t *testing.T) {
	const root = "../../../../go"
	events := map[string]bool{"system.started": true, "system.finished": true}
	excluded := map[string]bool{
		"review_limit.started": true, "review_limit.finished": true, "review_limit.failed": true,
		"review_limit.deferred": true, "review_limit.drafted": true,
		"work_stop.notified": true, "work_stop.suppressed": true,
	}
	dotted := regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)+$`)
	collect := func(node ast.Node) {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if value, err := strconv.Unquote(literal.Value); err == nil && dotted.MatchString(value) {
				events[value] = true
			}
		}
	}
	scan := func(file *ast.File, includeIndex bool) {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				if method, ok := node.Fun.(*ast.SelectorExpr); ok {
					switch method.Sel.Name {
					case "Event", "EventOnce", "Publish", "RecordWorkflowEvent":
						if len(node.Args) > 0 {
							collect(node.Args[0])
						}
					case "recordEvent":
						if len(node.Args) > 1 {
							collect(node.Args[1])
						}
					}
				}
			case *ast.ValueSpec:
				if includeIndex && len(node.Names) == 1 && node.Names[0].Name == "indexEventTypes" && len(node.Values) == 1 {
					if list, ok := node.Values[0].(*ast.CompositeLit); ok {
						for _, value := range list.Elts {
							collect(value)
						}
					}
				}
			}
			return true
		})
	}
	index := filepath.Join(root, "internal", "observability", "diagnostics.go")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		ok, err := diagnosticProductionFile(filepath.Dir(path), entry.Name())
		if err != nil || !ok {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err == nil {
			scan(file, path == index)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !events["session.pointer"] || !events["verify.completed"] {
		t.Fatal("missing index or emitter events", events)
	}
	for _, event := range slices.Sorted(maps.Keys(events)) {
		if excluded[event] {
			continue
		}
		raw := map[string]any{"kind": "event", "type": event}
		if got := presentRecord(raw, time.UTC); got.LabelKey == diagnosticLabels+"unknown" {
			t.Errorf("%s has no deliberate presentation", event)
		}
	}
	src := `package canary
func emit() {
	trace.Event("plugin.new_event", nil)
	run.RecordWorkflowEvent("plugin.new_workflow_event", nil)
	service.recordEvent(writer, "plugin.new_member_event", nil)
}`
	f, err := parser.ParseFile(token.NewFileSet(), "canary.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	scan(f, false)
	for _, event := range []string{"plugin.new_event", "plugin.new_workflow_event", "plugin.new_member_event"} {
		if !events[event] || presentRecord(map[string]any{"kind": "event", "type": event}, time.UTC).LabelKey != diagnosticLabels+"unknown" {
			t.Fatalf("unknown event %s was not detected", event)
		}
	}
}

func TestResourceDiagnosticRuntimeArguments(t *testing.T) {
	cases := []*base.ServiceError{base.ErrServiceFailed, base.ErrServiceOutOfScope, base.ErrServiceNotFound,
		base.ErrServiceUnavailable, base.ErrServiceUnsupported, base.ErrServiceInvalidResource, base.ErrServiceInvalidParameters,
		base.ErrServiceInvalidContinuation, base.ErrServiceInvalidResult, base.ErrServiceResponseTooLarge,
		base.MissingCredentialError("MEMBER_SERVICE_TOKEN"), base.CredentialPrefixConflictError("test-one", "test_one"),
		base.AttachmentMissingError("local://tickets/test/repo/1", "test-report"), base.AttachmentTooLargeError("report.txt", 123),
		base.ServiceDiagnostic(base.ServiceFailure, resourceDiagnostic+"ticket_placement", nil),
		base.ServiceDiagnostic(base.ServiceUnsupported, resourceDiagnostic+"unsupported", map[string]string{"service": "ticket_service", "name": "unknown-provider"}),
	}
	expectedArgs := map[string]map[string]string{
		"missing_credential":         {"name": "MEMBER_SERVICE_TOKEN"},
		"credential_prefix_conflict": {"member": "test-one", "conflicting_member": "test_one"},
		"attachment_missing":         {"url": "local://tickets/test/repo/1", "id": "test-report"},
		"attachment_too_large":       {"name": "report.txt", "limit": "123"},
		"unsupported":                {"service": "ticket_service", "name": "unknown-provider"},
	}
	for _, lang := range []string{"en", "ja"} {
		locale := diagnosticLocale(t, "../../../..", strings.TrimSuffix(resourceDiagnostic, "."), lang)
		for _, problem := range cases {
			key := strings.TrimPrefix(problem.Key(), resourceDiagnostic)
			sentence := jsonTextField(locale, key)
			delete(locale, key)
			if sentence == "" || !maps.Equal(problem.Args(), expectedArgs[key]) ||
				!slices.Equal(placeholders(sentence), slices.Sorted(maps.Keys(expectedArgs[key]))) {
				t.Errorf("%s %s has mismatched runtime arguments", lang, key)
			}
		}
		if len(locale) > 0 {
			t.Errorf("%s lacks runtime coverage for %v", lang, slices.Sorted(maps.Keys(locale)))
		}
	}
}
