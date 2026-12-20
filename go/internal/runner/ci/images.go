package ci

import (
	"runtime"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

// Image is an image the runner's cache holds.
type Image struct {
	Reference string `json:"reference"`
	// OS is "" for a Linux image, or the OS of the machines it was built on.
	OS           string `json:"os,omitzero"`
	Architecture string `json:"architecture"`
	Digest       string `json:"digest"`
	// PublicNetwork is advertised only by Windows hosts with verified isolation.
	PublicNetwork bool `json:"public_network,omitzero"`
}

// Architecture is this machine's CPU architecture as images name it.
func Architecture() string { return runtime.GOARCH }

// imageReference is what makes two image references the same image.
type imageReference struct{ registry, repository, tag, digest string }

// parseReference reads an image reference. A reference with neither tag
// nor digest is tagged `latest`; one with a digest keeps only the tag it
// names.
func parseReference(text string) (imageReference, bool) {
	parsed, err := name.ParseReference(text)
	if err != nil {
		return imageReference{}, false
	}
	ref := imageReference{registry: parsed.Context().RegistryStr(), repository: parsed.Context().RepositoryStr()}
	switch parsed := parsed.(type) {
	case name.Tag:
		ref.tag = parsed.TagStr()
	case name.Digest:
		ref.digest = parsed.DigestStr()
		// name.Digest drops a tag named with the digest; it was validated.
		before, _, _ := strings.Cut(text, "@")
		if i := strings.LastIndexByte(before, ':'); i >= 0 && !strings.Contains(before[i+1:], "/") {
			ref.tag = before[i+1:]
		}
	}
	return ref, true
}

// SameReference is whether a and b name the same image: the same
// registry, repository, tag and digest once read (`alpine` is
// `docker.io/library/alpine:latest`). A reference that does not parse is
// the same as none.
func SameReference(a, b string) bool {
	refA, okA := parseReference(a)
	refB, okB := parseReference(b)
	return okA && okB && refA == refB
}

// MacOS is the OS of the jobs and images that run in macOS VMs.
const MacOS = "macos"

// Windows jobs use Hyper-V isolated Windows containers.
const Windows = "windows"

// Supports is whether the image can run the Linux jobs that name reference.
func (i Image) Supports(reference string) bool { return i.Runs(&JobDef{Image: reference}) }

// Runs is whether the image can run job.
func (i Image) Runs(job *JobDef) bool {
	return i.OS == job.OS && SameReference(i.Reference, job.Image) && i.Digest != "" &&
		(i.Architecture == "arm64" || i.Architecture == "amd64")
}

// Archive is a set of images the Hub hands out as one archive.
type Archive struct {
	Images []Image `json:"images"`
	ID     string  `json:"id"`
}
