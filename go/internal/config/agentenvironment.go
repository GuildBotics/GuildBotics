package config

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The declaration of the workspace's isolated environment
// (intelligences/agent_environment.yml), as far as booting a command's
// microVM reads it: the memory and virtual CPUs it boots with, and the
// custom base image, as the Python version reads them
// (guildbotics/environment/toolchain.py).

// AgentEnvironmentPath is where the declaration is, under the workspace's
// configuration or else the templates.
const AgentEnvironmentPath = "intelligences/agent_environment.yml"

// Resources are what a microVM boots with.
type Resources struct {
	MemoryMiB uint32
	CPUs      uint8
}

// DefaultResources are what a microVM boots with when nothing is declared.
func DefaultResources() Resources { return Resources{MemoryMiB: 4096, CPUs: 2} }

// DeclarationPart is the part of the declaration that cannot be read.
type DeclarationPart int

const (
	DeclaredResources DeclarationPart = iota
	DeclaredImage
	// DeclaredImageField is a field of the image, which Issue names.
	DeclaredImageField
)

// DeclarationProblem is a declaration that cannot be read, which nothing
// boots from: its part, the file selected, and for an image field what is
// wrong with it.
type DeclarationProblem struct {
	Part  DeclarationPart
	Path  string
	Issue *ImageIssue
}

func (p *DeclarationProblem) Error() string {
	switch p.Part {
	case DeclaredImageField:
		return p.Path + ": " + p.Issue.Error()
	case DeclaredResources:
		return fmt.Sprintf("The resources in %s must be positive integers: memory_mib and cpus.", p.Path)
	}
	return fmt.Sprintf("The base image in %s must declare a reference and SHA256 digests by architecture.", p.Path)
}

// ImageIssueKind is what is wrong with a field of the base image.
type ImageIssueKind int

const (
	IssueReference ImageIssueKind = iota
	IssueNoDigests
	IssueArchitecture
	IssueDigest
)

// ImageIssue is a field of the base image that is not as it must be, and
// its value.
type ImageIssue struct {
	Kind  ImageIssueKind
	Value string
}

func (i *ImageIssue) Error() string {
	switch i.Kind {
	case IssueReference:
		return fmt.Sprintf("'%s' is not an image reference", i.Value)
	case IssueNoDigests:
		return "an image names at least one digest, by architecture"
	case IssueArchitecture:
		return fmt.Sprintf("'%s' is not an architecture name (amd64, arm64)", i.Value)
	}
	return fmt.Sprintf("'%s' is not an image digest (sha256:<64 hex digits>)", i.Value)
}

// BaseImage is the custom base image, whose actual local contents identify
// a snapshot.
type BaseImage struct {
	Reference string
	Digests   map[string]string
}

// declaration is the selected declaration's mapping: the workspace's, or
// else the templates'.
func declaration(config, templates string, part DeclarationPart) (string, map[string]any, error) {
	path := under(config, AgentEnvironmentPath)
	if !exists(path) {
		path = under(templates, AgentEnvironmentPath)
	}
	problem := &DeclarationProblem{Part: part, Path: path}
	data, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(data) {
		return path, nil, problem
	}
	value, err := ParseYAML(string(data))
	declared, ok := value.(map[string]any)
	if err != nil || !ok {
		return path, nil, problem
	}
	return path, declared, nil
}

// ReadBaseImage is the custom base image the declaration names, nil when it
// names none.
func ReadBaseImage(config, templates string) (*BaseImage, error) {
	path, declared, err := declaration(config, templates, DeclaredImage)
	if err != nil {
		return nil, err
	}
	return ParseBaseImage(path, declared)
}

// ParseBaseImage validates the image in an environment declaration.
func ParseBaseImage(path string, declared map[string]any) (*BaseImage, error) {
	value := declared["image"]
	if value == nil {
		return nil, nil
	}
	problem := &DeclarationProblem{Part: DeclaredImage, Path: path}
	fields, ok := value.(map[string]any)
	reference, isText := fields["reference"].(string)
	digests, isMapping := fields["digests"].(map[string]any)
	if !ok || len(fields) != 2 || !isText || !isMapping {
		return nil, problem
	}
	image := &BaseImage{Reference: reference, Digests: map[string]string{}}
	for arch, digest := range digests {
		if image.Digests[arch], ok = digest.(string); !ok {
			return nil, problem
		}
	}
	field := func(kind ImageIssueKind, value string) error {
		return &DeclarationProblem{Part: DeclaredImageField, Path: path, Issue: &ImageIssue{Kind: kind, Value: value}}
	}
	if reference == "" || strings.HasPrefix(reference, "-") || strings.ContainsFunc(reference, unicode.IsSpace) {
		return nil, field(IssueReference, reference)
	}
	if len(image.Digests) == 0 {
		return nil, field(IssueNoDigests, "")
	}
	for _, arch := range slices.Sorted(maps.Keys(image.Digests)) {
		if arch == "" || strings.ContainsFunc(arch, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
			return nil, field(IssueArchitecture, arch)
		}
		digest := image.Digests[arch]
		hex, ok := strings.CutPrefix(digest, "sha256:")
		if !ok || len(hex) != 64 || strings.ContainsFunc(hex, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
			return nil, field(IssueDigest, digest)
		}
	}
	return image, nil
}

// ReadResources are the resources the workspace whose configuration is
// config declares, or the templates' declaration without one of its own.
func ReadResources(config, templates string) (Resources, error) {
	path, declared, err := declaration(config, templates, DeclaredResources)
	if err != nil {
		return Resources{}, err
	}
	return ParseResources(path, declared)
}

// ParseResources validates the resources in an environment declaration.
func ParseResources(path string, declared map[string]any) (Resources, error) {
	resources := DefaultResources()
	value, found := declared["resources"]
	if !found {
		return resources, nil
	}
	problem := &DeclarationProblem{Part: DeclaredResources, Path: path}
	fields, ok := value.(map[string]any)
	if !ok {
		return Resources{}, problem
	}
	for key, value := range fields {
		// Integers only, as pydantic's strict mode has them: not a boolean,
		// a float, or a string of digits.
		number, ok := value.(uint64)
		if !ok || number < 1 {
			return Resources{}, problem
		}
		switch {
		case key == "memory_mib" && number <= 1<<32-1:
			resources.MemoryMiB = uint32(number)
		case key == "cpus" && number <= 1<<8-1:
			resources.CPUs = uint8(number)
		default:
			return Resources{}, problem
		}
	}
	return resources, nil
}
