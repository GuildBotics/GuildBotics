package branvil

import (
	"os"
	"strings"
	"testing"
)

// Routes are registered from the classified table only: the one direct
// registration is the API's fallback, which answers not_found.
func TestRoutesAreRegisteredOnlyFromTheCatalog(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	direct := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		source, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		direct += strings.Count(string(source), "mux.Handle(") + strings.Count(string(source), "mux.HandleFunc(")
	}
	if direct != 1 {
		t.Errorf("%d direct registrations: register the route in the classified table", direct)
	}
}
