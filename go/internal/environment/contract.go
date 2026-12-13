package environment

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

// The filesystem a command's microVM sees is resolved before any directory
// is created: the directories the workspace grants (shared documents under
// the home, this device's local paths), less what is protected (credential
// stores, every workspace's state, what this device denies).

// GrantsFile is the name of the grant files, under the workspace's
// configuration (intelligences/) and its device-local directory.
const GrantsFile = "cli_agent_filesystem_grants.yml"

// sensitive are the host's credential stores, protected whichever tools
// GuildBotics supports.
var sensitive = []string{
	".ssh", ".gnupg", ".aws", ".kube", ".docker", ".config/gh", ".local/share/keyrings",
	".guildbotics", ".codex", ".claude", ".grok", ".copilot", ".gemini", ".agents",
}

// Access is what a grant allows: "read" or "read_write".
type Access string

const (
	AccessRead      Access = "read"
	AccessReadWrite Access = "read_write"
)

// UnmarshalText refuses another access.
func (a *Access) UnmarshalText(text []byte) error {
	if access := Access(text); access == AccessRead || access == AccessReadWrite {
		*a = access
		return nil
	}
	return errors.New("unknown variant `" + string(text) + "`, expected `read` or `read_write`")
}

// Grant is a directory a grant file names, as written, and its access.
type Grant struct {
	Path   string `json:"path"`
	Access Access `json:"access"`
}

// SharedGrants are the workspace's shared grants: directories under the
// home, named relative to it.
type SharedGrants struct {
	Documents []Grant `json:"documents,omitzero"`
}

// LocalGrants are this device's grants (absolute, or relative to the home)
// and the directories it denies.
type LocalGrants struct {
	Paths []Grant  `json:"paths,omitzero"`
	Deny  []string `json:"deny,omitzero"`
}

// Exposure is what a command's filesystem is resolved for.
type Exposure struct {
	Workspace, Home string
	// Registered are the device's registered workspaces, whose state is
	// protected too; the caller reads them.
	Registered []string
	ReadOnly   bool
	// Create makes the shared grants' directories that are missing.
	Create bool
}

// Resolved is the filesystem a command may see.
type Resolved struct {
	Grants []vm.Mount
	// Links are the grants under the host's home, by their names there, so
	// ~ reaches them inside too: only the outermost of nested ones.
	Links []Link
	// Denied are the protected names, links followed.
	Denied []string
	View   GrantsView
}

// Link is a link from the microVM's home to a granted directory: Name is the
// grant's path under the host's home, Target its guest path.
type Link struct {
	Name, Target string
}

// GrantsView is the resolution the screen shows.
type GrantsView struct {
	Documents []GrantRow  `json:"documents"`
	Paths     []GrantRow  `json:"paths"`
	Denied    []DeniedRow `json:"denied"`
	Problem   string      `json:"problem"`
}

// GrantRow is a grant: where it is, as written, its access, whether the
// directory exists.
type GrantRow struct {
	Path    string `json:"path"`
	Grant   string `json:"grant"`
	Access  Access `json:"access"`
	Present bool   `json:"present"`
	Builtin bool   `json:"builtin"`
}

// DeniedRow is a protected directory, and whether GuildBotics protects it
// itself or the device denies it.
type DeniedRow struct {
	Path    string `json:"path"`
	Builtin bool   `json:"builtin"`
}

const (
	grantKeys      = "intelligences.agent_environment.grants."
	filesystemKeys = "intelligences.agent_environment.filesystem."
)

func refusal(key string, params ...string) error {
	return &vm.Failure{Key: key, Params: params}
}

// rooted is a name that is not relative: rooted, on a drive, or a share.
func rooted(name string) bool {
	return name != "" && os.IsPathSeparator(name[0]) || filepath.VolumeName(name) != "" ||
		strings.HasPrefix(name, `\\`) || len(name) > 2 && name[1] == ':' && (name[2] == '/' || name[2] == '\\')
}

// target is the directory a grant names: relative to home, or with absolute
// as it is when it is absolute.
func target(name, home string, absolute bool) (string, error) {
	invalid := refusal(grantKeys+"path_not_a_directory_name", "path", name)
	segments := strings.Split(strings.Trim(strings.ReplaceAll(name, `\`, "/"), "/"), "/")
	if slices.ContainsFunc(segments, func(s string) bool { return s == "" || s == "." || s == ".." }) ||
		!absolute && (strings.Contains(name, `\`) || rooted(name)) ||
		strings.Contains(name, "//") || strings.IndexByte(name, 0) >= 0 {
		return "", invalid
	}
	path := name
	if !filepath.IsAbs(name) {
		path = filepath.Join(home, name)
	}
	normalized, err := base.NormalizePath(path, "")
	if err != nil {
		return "", invalid
	}
	return normalized, nil
}

// proposedTarget is target, refusing a shared grant that is not relative.
func proposedTarget(name, home string, absolute bool) (string, error) {
	if !absolute && rooted(name) {
		return "", refusal(grantKeys+"path_not_relative", "path", name)
	}
	return target(name, home, absolute)
}

// ValidateNames checks how the grant files name their directories, without
// requiring any of them to exist.
func ValidateNames(shared SharedGrants, local LocalGrants, home string) error {
	for _, grant := range shared.Documents {
		if _, err := proposedTarget(grant.Path, home, false); err != nil {
			return err
		}
	}
	for _, grant := range local.Paths {
		if _, err := proposedTarget(grant.Path, home, true); err != nil {
			return err
		}
	}
	for _, name := range local.Deny {
		if _, err := proposedTarget(name, home, true); err != nil {
			return err
		}
	}
	return nil
}

// grantFiles are the workspace's shared and local grant files.
func grantFiles(workspace string) (string, string) {
	return filepath.Join(workspace, ".guildbotics", "config", "intelligences", GrantsFile),
		filepath.Join(workspace, ".guildbotics", "local", GrantsFile)
}

// loadGrants reads the grant file at path into grants; a missing or empty
// file grants nothing.
func loadGrants(path string, grants any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return decodeGrants(path, data, grants)
}

// CheckGrantFile decodes a saved grant file without probing its device paths.
func CheckGrantFile(path string, data []byte, local bool) error {
	var err error
	if local {
		err = decodeGrants(path, data, &LocalGrants{})
	} else {
		err = decodeGrants(path, data, &SharedGrants{})
	}
	if problem, ok := errors.AsType[*vm.Failure](err); ok && problem.Cause != nil {
		return problem.Cause
	}
	return err
}

func decodeGrants(path string, data []byte, grants any) error {
	invalid := func(err error) error {
		return &vm.Failure{Key: grantKeys + "invalid", Params: []string{"where", path}, Cause: err}
	}
	if !utf8.Valid(data) {
		return invalid(errors.New("stream did not contain valid UTF-8"))
	}
	value, err := config.ParseYAML(string(data))
	if err != nil {
		return invalid(err)
	}
	if value == nil {
		return nil
	}
	if _, ok := value.(map[string]any); !ok {
		return refusal(grantKeys+"not_a_mapping", "where", path)
	}
	text, err := base.EncodeJSON(value)
	if err == nil {
		err = base.DecodeJSON(text, grants, json.RejectUnknownMembers(true))
	}
	if err != nil {
		return invalid(err)
	}
	return nil
}

// WorkspaceLocation is the workspace at path, refused inside a directory its
// grant files would grant its commands; a workspace whose grant files are
// invalid may still be selected to repair them.
func WorkspaceLocation(path, home string) (string, error) {
	return location(path, home, false)
}

// NewWorkspaceLocation is WorkspaceLocation for a workspace about to be
// created: its name may end in directories that do not exist yet.
func NewWorkspaceLocation(path, home string) (string, error) {
	return location(path, home, true)
}

func location(path, home string, missing bool) (string, error) {
	home, err := base.NormalizePath(home, "")
	if err != nil {
		return "", err
	}
	workspace, err := base.HostDirectory(path, missing)
	if problem, ok := errors.AsType[*base.PathProblem](err); ok && errors.Is(problem.Err, fs.ErrPermission) {
		if runtime.GOOS == "darwin" && within(problem.Path, filepath.Join(home, "Documents")) {
			return "", refusal(filesystemKeys+"macos_documents", "path", problem.Path, "app", "")
		}
		return "", refusal(filesystemKeys+"permission_denied", "path", problem.Path)
	}
	if err != nil {
		return "", err
	}
	sharedFile, localFile := grantFiles(workspace)
	var shared SharedGrants
	var local LocalGrants
	if loadGrants(sharedFile, &shared) != nil {
		shared = SharedGrants{}
	}
	if loadGrants(localFile, &local) != nil {
		local = LocalGrants{}
	}
	var granted []string
	for _, grant := range shared.Documents {
		if path, err := target(grant.Path, home, false); err == nil {
			granted = append(granted, path)
		}
	}
	for _, grant := range local.Paths {
		if path, err := target(grant.Path, home, true); err == nil {
			granted = append(granted, path)
		}
	}
	for _, grant := range granted {
		if workspaceInGrant(workspace, grant) {
			return "", refusal("safe_paths.workspace_granted", "path", workspace, "granted", grant)
		}
	}
	return workspace, nil
}

// workspaceInGrant compares at each level before inspecting the next of the
// grant's components, so a case-insensitive volume matches without opening
// unrelated grants.
func workspaceInGrant(workspace, grant string) bool {
	if runtime.GOOS == "windows" {
		return foldedWithin(workspace, grant)
	}
	grantRoot, grantNames := pathParts(grant)
	workspaceRoot, workspaceNames := pathParts(workspace)
	if grantRoot != workspaceRoot {
		return false
	}
	for i := range min(len(grantNames), len(workspaceNames)) {
		prefix, ancestor := spell(grantRoot, grantNames[:i+1]), spell(workspaceRoot, workspaceNames[:i+1])
		if prefix != ancestor && !sameFile(prefix, ancestor) {
			return false
		}
	}
	return len(grantNames) <= len(workspaceNames)
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// exposes refuses source, which overlaps protected.
func exposes(source, protected string) error {
	return refusal("safe_paths.protected", "path", source, "protected", protected)
}

// ValidateSource is the directory at path, refused when it contains a
// protected name or, for a user's grant, is inside one. With missing, its
// name may end in directories that do not exist yet.
func ValidateSource(path string, denied []string, user, missing bool) (string, error) {
	source, err := base.HostDirectory(path, missing)
	if err != nil {
		return "", err
	}
	for _, protected := range denied {
		if within(protected, source) || user && within(source, protected) {
			return "", exposes(source, protected)
		}
	}
	return source, nil
}

// ValidateMountSource is the runtime's own file or directory at path,
// reached through directories without following a link. It may be under a
// protected directory, as a precise piece of state the runtime mounts, but
// may contain none.
func ValidateMountSource(path string, access *Resolved) (string, error) {
	source, err := base.NormalizePath(path, "")
	if err != nil {
		return "", err
	}
	for _, protected := range access.Denied {
		if within(protected, source) {
			return "", exposes(source, protected)
		}
	}
	parent, leaf := filepath.Dir(source), filepath.Base(source)
	if parent == source {
		return "", refusal(runtimeKeys+"root_mount", "path", source)
	}
	unavailable := func(err error) error {
		return refusal("safe_paths.unavailable", "path", source, "reason", err.Error())
	}
	dir, err := base.OpenHostDirectory(parent, false)
	if err != nil {
		return "", unavailable(err)
	}
	defer dir.Close()
	mode, err := dir.Lstat(leaf)
	if err != nil {
		return "", unavailable(err)
	}
	switch {
	case mode.IsDir():
		opened, err := dir.OpenDir(leaf)
		if err != nil {
			return "", unavailable(err)
		}
		_ = opened.Close()
	case mode.IsRegular():
		file, err := dir.OpenFile(leaf, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", unavailable(err)
		}
		info, err := file.Stat()
		_ = file.Close()
		if err != nil {
			return "", unavailable(err)
		}
		if !info.Mode().IsRegular() {
			return "", refusal(runtimeKeys+"not_file_or_directory", "path", source)
		}
	default:
		return "", refusal(runtimeKeys+"not_file_or_directory", "path", source)
	}
	return source, nil
}

// Resolve resolves the workspace's grant files for e.
func Resolve(e Exposure) (*Resolved, error) { return resolveWith(e, nil) }

// resolveWith is Resolve with probe, as ResolveValues takes it.
func resolveWith(e Exposure, probe func(string) error) (*Resolved, error) {
	sharedFile, localFile := grantFiles(e.Workspace)
	var shared SharedGrants
	if err := loadGrants(sharedFile, &shared); err != nil {
		return nil, err
	}
	var local LocalGrants
	if err := loadGrants(localFile, &local); err != nil {
		return nil, err
	}
	return ResolveValues(e, shared, local, probe)
}

// listDirectory reads the whole directory, as a command would.
func listDirectory(path string) error {
	_, err := os.ReadDir(path)
	return err
}

type planned struct {
	path, grant string
	access      Access
	document    bool
}

// ResolveValues resolves grants as written, proposed or saved, with the same
// validation a command gets: the whole population before any directory is
// created. Probe opens each granted directory that exists, or a document's
// nearest existing parent; nil lists it.
func ResolveValues(e Exposure, shared SharedGrants, local LocalGrants, probe func(string) error) (*Resolved, error) {
	if probe == nil {
		probe = listDirectory
	}
	home, err := base.HostDirectory(e.Home, false)
	if err != nil {
		return nil, err
	}
	var denied []string
	for _, name := range sensitive {
		denied = append(denied, filepath.Join(home, name))
	}
	denied = append(denied, filepath.Join(e.Workspace, ".guildbotics"))
	for _, registered := range e.Registered {
		denied = append(denied, filepath.Join(registered, ".guildbotics"))
	}
	builtin := len(denied)
	for _, name := range local.Deny {
		path, err := proposedTarget(name, home, true)
		if err != nil {
			return nil, err
		}
		if _, names := pathParts(path); path == home || len(names) == 0 || canonicalIs(path, home) {
			return nil, refusal(grantKeys+"deny_too_broad", "path", name)
		}
		denied = append(denied, path)
	}
	var plan []planned
	for _, grant := range shared.Documents {
		path, err := proposedTarget(grant.Path, home, false)
		if err != nil {
			return nil, err
		}
		plan = append(plan, planned{path, grant.Path, grant.Access, true})
	}
	for _, grant := range local.Paths {
		path, err := proposedTarget(grant.Path, home, true)
		if err != nil {
			return nil, err
		}
		if _, names := pathParts(path); path == home || len(names) == 0 {
			return nil, refusal(grantKeys+"local_path_too_broad", "path", grant.Path)
		}
		plan = append(plan, planned{path, grant.Path, grant.Access, false})
	}
	view := GrantsView{Documents: []GrantRow{}, Paths: []GrantRow{}}
	for i, path := range denied {
		view.Denied = append(view.Denied, DeniedRow{Path: path, Builtin: i < builtin})
	}
	var names []string
	for _, path := range denied {
		names = append(names, protectedNames(path)...)
	}
	denied = names
	// The whole population is validated before any directory is created.
	for _, p := range plan {
		source, err := base.HostDirectory(p.path, p.document || !e.Create)
		if err != nil {
			return nil, err
		}
		for _, protected := range denied {
			if within(protected, source) || within(source, protected) {
				return nil, refusal(protectedKey(e, home, protected), "path", source, "protected", protected)
			}
		}
	}
	for _, p := range plan {
		present := p.path
		for !exists(present) && p.document && filepath.Dir(present) != present {
			present = filepath.Dir(present)
		}
		if exists(present) {
			if err := probe(present); err != nil {
				return nil, err
			}
		}
	}
	resolved := &Resolved{Denied: denied}
	for _, p := range plan {
		if e.Create && p.document {
			if err := os.MkdirAll(p.path, 0o777); err != nil {
				return nil, err
			}
		}
		present := exists(p.path)
		row := GrantRow{Path: p.path, Grant: p.grant, Access: p.access, Present: present}
		if p.document {
			view.Documents = append(view.Documents, row)
		} else {
			view.Paths = append(view.Paths, row)
		}
		if !present {
			continue
		}
		checked, err := ValidateSource(p.path, denied, true, false)
		if err != nil {
			return nil, err
		}
		guest, err := GuestPath(checked)
		if err != nil {
			return nil, err
		}
		if inner, ok := below(checked, home); ok {
			resolved.Links = append(resolved.Links, Link{Name: strings.Join(inner, "/"), Target: guest})
		}
		resolved.Grants = append(resolved.Grants, vm.Mount{
			Guest: guest, Host: checked, Readonly: e.ReadOnly || p.access == AccessRead,
		})
	}
	// A link inside another would be made in the host's directory.
	links := resolved.Links
	resolved.Links = slices.DeleteFunc(slices.Clone(links), func(link Link) bool {
		return slices.ContainsFunc(links, func(outer Link) bool { return strings.HasPrefix(link.Name, outer.Name+"/") })
	})
	slices.SortStableFunc(resolved.Links, func(a, b Link) int { return strings.Compare(a.Name, b.Name) })
	resolved.Links = slices.CompactFunc(resolved.Links, func(a, b Link) bool { return a.Name == b.Name })
	resolved.View = view
	return resolved, nil
}

// protectedKey is the sentence of a grant overlapping protected: a
// workspace's state, a credential store, or what this device denies.
func protectedKey(e Exposure, home, protected string) string {
	workspaces := append([]string{e.Workspace}, e.Registered...)
	if slices.ContainsFunc(workspaces, func(w string) bool { return within(protected, filepath.Join(w, ".guildbotics")) }) {
		return "safe_paths.protected_workspace"
	}
	if slices.ContainsFunc(sensitive, func(name string) bool { return within(protected, filepath.Join(home, name)) }) {
		return "safe_paths.protected_credentials"
	}
	return "safe_paths.protected_local"
}

// canonicalIs is whether path, its links resolved, is home.
func canonicalIs(path, home string) bool {
	canonical, err := base.Canonicalize(path)
	return err == nil && canonical == home
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
