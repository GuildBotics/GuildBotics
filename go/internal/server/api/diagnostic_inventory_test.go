package api

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

const resourceDiagnostic = "integrations.resources."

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

func TestProviderDiagnosticsHaveNonemptyTranslations(t *testing.T) {
	for _, namespace := range []string{"integrations.branvil.api", "integrations.resources"} {
		for _, lang := range []string{"en", "ja"} {
			for key, raw := range diagnosticLocale(t, "../../../..", namespace, lang) {
				if text, ok := raw.(string); !ok || strings.TrimSpace(text) == "" {
					t.Errorf("%s.%s has no %s translation", namespace, key, lang)
				}
			}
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
