package ci

import (
	"strings"
	"testing"
)

// The answers of the Rust runner (oci-spec 0.9.0's Reference equality).
func TestSameReferenceComparesRegistryRepositoryTagAndDigest(t *testing.T) {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"alpine", "docker.io/library/alpine:latest", true},
		{"alpine", "alpine:latest", true},
		{"alpine", "index.docker.io/library/alpine", true},
		{"alpine", "library/alpine", true},
		{"index.docker.io/alpine", "docker.io/alpine", true},
		{"user/img", "docker.io/user/img", true},
		{"docker.io/library/alpine", "registry-1.docker.io/library/alpine", false},
		{"alpine:3.20", "alpine", false},
		{"alpine:3.20", "alpine:3.20", true},
		{"img:tag", "img:TAG", false},
		// A digest gets no default tag; a tag named with it counts.
		{"alpine@" + digest, "alpine", false},
		{"alpine@" + digest, "docker.io/library/alpine@" + digest, true},
		{"alpine:latest@" + digest, "alpine@" + digest, false},
		{"alpine:3@" + digest, "alpine:3@" + digest, true},
		{"alpine:3@" + digest, "alpine:4@" + digest, false},
		{"alpine@sha512:" + strings.Repeat("a", 128), "alpine@sha512:" + strings.Repeat("a", 128), true},
		{"ghcr.io/org/img:1", "ghcr.io/org/img:1", true},
		{"ghcr.io/org/img:1", "GHCR.io/org/img:1", false},
		{"Example.com/a", "Example.com/a", true},
		{"my-host:5000/a", "my-host:5000/a", true},
		{"localhost:5000/img", "localhost:5000/img:latest", true},
		{"localhost/img", "localhost/img:latest", true},
		{"localhost/img", "docker.io/localhost/img", false},
		{"a__b", "a__b", true},
		{"a---b", "a---b", true},
		// References that do not parse are never the same.
		{"Alpine", "Alpine", false},
		{"", "", false},
		{"alpine ", "alpine ", false},
		{"example.com/", "example.com/", false},
		{"alpine@sha256:abc", "alpine@sha256:abc", false},
	} {
		if got := SameReference(c.a, c.b); got != c.same {
			t.Errorf("SameReference(%q, %q) = %v, want %v", c.a, c.b, got, c.same)
		}
		if got := SameReference(c.b, c.a); got != c.same {
			t.Errorf("SameReference(%q, %q) = %v, want %v", c.b, c.a, got, c.same)
		}
	}
}
