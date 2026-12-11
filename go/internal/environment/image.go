package environment

import (
	"maps"
	"runtime"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

// DeviceArchitecture is this device's CPU as image platforms name it.
func DeviceArchitecture() string { return runtime.GOARCH }

// ImageStatus is the declared base image against what this device holds:
// the configuration digest it holds, a refusal to run without the image,
// and a warning when it is not the one declared for this architecture.
type ImageStatus struct {
	Held    string
	Refusal error
	Warning error
}

// CheckImage is image's status on a device of architecture holding held,
// "" for none it may use; command is how a person loads the image.
func CheckImage(image *config.BaseImage, architecture, held, command string) ImageStatus {
	params := []string{"reference", image.Reference, "architecture", architecture, "command", command}
	if held == "" {
		return ImageStatus{Refusal: &vm.Failure{Key: imageKeys + "missing", Params: params}}
	}
	params = append(params, "held", shortDigest(held))
	status := ImageStatus{Held: held}
	expected, declared := image.Digests[architecture]
	switch {
	case !declared:
		params = append(params, "declared", strings.Join(slices.Sorted(maps.Keys(image.Digests)), ", "))
		status.Warning = &vm.Failure{Key: imageKeys + "undeclared", Params: params}
	case expected != held:
		params = append(params, "digest", shortDigest(expected))
		status.Warning = &vm.Failure{Key: imageKeys + "mismatch", Params: params}
	}
	return status
}

// shortDigest is a digest as a person compares it: its first 12 hex digits.
func shortDigest(digest string) string { return digest[:min(len(digest), 19)] }

// DeclarationFailure is problem as a person reads it, under the path of
// the declaration it is in.
func DeclarationFailure(problem *config.DeclarationProblem) *vm.Failure {
	var reason *vm.Failure
	switch problem.Part {
	case config.DeclaredImage:
		return &vm.Failure{Key: declarationKeys + "invalid_image", Params: []string{"path", problem.Path}}
	case config.DeclaredResources:
		reason = &vm.Failure{Key: declarationKeys + "invalid_resources"}
	default:
		issue := problem.Issue
		reason = map[config.ImageIssueKind]*vm.Failure{
			config.IssueReference:    {Key: declarationKeys + "not_an_image", Params: []string{"reference", issue.Value}},
			config.IssueNoDigests:    {Key: declarationKeys + "no_digests"},
			config.IssueArchitecture: {Key: declarationKeys + "not_an_architecture", Params: []string{"architecture", issue.Value}},
			config.IssueDigest:       {Key: declarationKeys + "not_a_digest", Params: []string{"digest", issue.Value}},
		}[issue.Kind]
	}
	return &vm.Failure{Key: environmentKeys + "at_path", Params: []string{"path", problem.Path}, Cause: reason}
}

// ImageLoadCommand is the command, quoted for a shell, that loads an image
// archive into this device's runtime with the CLI installed under the
// absolute machineRoot.
func ImageLoadCommand(machineRoot string) string {
	return base.ManagedCLICommand(base.ManagedCLI(machineRoot), "environment", "image", "load") + " <archive.tar>"
}
