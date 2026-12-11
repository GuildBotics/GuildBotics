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
	file, err := parser.ParseFile(token.NewFileSet(), "sample.go", `package sample
// "integrations.resources.comment"
func classify(s string) {
	switch s { case "integrations.resources.pattern": read("integrations.resources.real") }
}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{}
	diagnosticKeys(file, live)
	const key = resourceDiagnostic + "real"
	if !maps.Equal(live, map[string]bool{key: true}) {
		t.Fatal(live)
	}
	if real, err := diagnosticProductionFile(".", "diagnostic_inventory_test.go"); err != nil || real {
		t.Fatalf("test file counted: %v %v", real, err)
	}
	all := map[string]bool{key: true}
	if diagnosticPopulation(all, nil, nil) == nil || diagnosticPopulation(all, live, all) == nil {
		t.Fatal("accepted a missing use or an obsolete exclusion")
	}
	if _, err := diagnosticExclusions(key + "\t "); err == nil {
		t.Fatal("accepted a reasonless exclusion")
	}
	if err := diagnosticPopulation(all, nil, all); err != nil {
		t.Fatal(err)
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
	for _, lang := range []string{"en", "ja"} {
		locale := diagnosticLocale(t, "../../../..", strings.TrimSuffix(resourceDiagnostic, "."), lang)
		for _, problem := range cases {
			key := strings.TrimPrefix(problem.Key(), resourceDiagnostic)
			sentence := jsonTextField(locale, key)
			delete(locale, key)
			if sentence == "" || !slices.Equal(placeholders(sentence), slices.Sorted(maps.Keys(problem.Args()))) {
				t.Errorf("%s %s has mismatched runtime arguments", lang, key)
			}
		}
		if len(locale) > 0 {
			t.Errorf("%s lacks runtime coverage for %v", lang, slices.Sorted(maps.Keys(locale)))
		}
	}
}
