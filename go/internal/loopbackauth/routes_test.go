package loopbackauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRoutesAreRegisteredWithTheirClassification(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	routes := []Route{
		{"GET", "/members/{id}", OwnerSession, ok},
		{"", "/git/{rest...}", Basic, ok},
	}
	mux := http.NewServeMux()
	var seen []RouteAuth
	Handle(mux, "/api", routes, func(route Route, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, route.Auth)
			next.ServeHTTP(w, r)
		})
	})
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"HEAD", "/api/members/a", 200},
		{"PUT", "/api/git/a/b", 200},
		{"POST", "/api/members/a", 405},
		{"GET", "/members/a", 404},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
	}
	if len(seen) != 2 || seen[0] != OwnerSession || seen[1] != Basic {
		t.Errorf("wrapped with %v", seen)
	}
	defer func() {
		if recover() == nil {
			t.Error("an unclassified route was registered")
		}
	}()
	Handle(http.NewServeMux(), "", []Route{{Method: "GET", Path: "/x", Handler: ok}}, nil)
}
