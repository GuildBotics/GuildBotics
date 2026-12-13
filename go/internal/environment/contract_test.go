package environment

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

const (
	sharedGrants = ".guildbotics/config/intelligences/cli_agent_filesystem_grants.yml"
	localGrants  = ".guildbotics/local/cli_agent_filesystem_grants.yml"
	// member is a fictional member.
	member = "mira"
)

// put writes value at relative under root, making its directories.
func put(t *testing.T, root, relative, value string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// hostRoot is a temporary directory as host paths name it: macOS reaches
// its temporary directory through /var, which host paths spell /private/var.
func hostRoot(t *testing.T) string {
	t.Helper()
	root, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func quoted(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// keyOf is the locale key of the refusal err, "" for another error.
func keyOf(err error) string {
	if failure, ok := errors.AsType[*vm.Failure](err); ok {
		return failure.Key
	}
	return ""
}

func TestLocalViewKeepsWrittenSpellingAndDocumentDriveRelativeNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	mkdirs(t, filepath.Join(home, "cache"))
	workspace := filepath.Join(dir, "workspace")
	for _, path := range []string{filepath.Join(home, "cache"), filepath.Join(home, "missing"), "cache"} {
		put(t, workspace, localGrants, `{"paths":[{"path":`+quoted(t, path)+`,"access":"read"}]}`)
		resolved, err := Resolve(Exposure{Workspace: workspace, Home: home})
		if err != nil {
			t.Fatal(path, err)
		}
		row := resolved.View.Paths[0]
		if row.Grant != path || row.Present != (path != filepath.Join(home, "missing")) {
			t.Errorf("%s: %+v", path, row)
		}
	}
	if runtime.GOOS != "windows" {
		put(t, workspace, sharedGrants, "documents: [{path: 'a:b', access: read}]")
		if _, err := Resolve(Exposure{Workspace: workspace, Home: home}); err != nil {
			t.Error(err)
		}
	}
}

func TestGrantDocumentsLocalPathsOptionalFilesAndInvalidPopulation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	mkdirs(t, home)
	workspace := filepath.Join(dir, "workspace")
	resolve := func(create bool) (*Resolved, error) {
		return Resolve(Exposure{Workspace: workspace, Home: home, Create: create})
	}
	for _, value := range []string{"", "null", "{}"} {
		if value != "" {
			put(t, workspace, sharedGrants, value)
			put(t, workspace, localGrants, value)
		}
		resolved, err := resolve(false)
		if err != nil || len(resolved.View.Documents) != 0 || len(resolved.View.Paths) != 0 {
			t.Errorf("%q: %+v %v", value, resolved, err)
		}
		if view, _ := json.Marshal(resolved.View); !strings.Contains(string(view), `"paths":[]`) {
			t.Errorf("%q: %s", value, view)
		}
	}
	invalid := []string{"/etc", "/etc/", "C:/Users/x", `C:\Users\x`, "", ".", "..", "Documents/../secrets", "a//b", "./a"}
	if runtime.GOOS == "windows" {
		invalid = append(invalid, "C:relative")
	}
	for _, path := range invalid {
		put(t, workspace, sharedGrants, `{"documents":[{"path":`+quoted(t, path)+`,"access":"read"}]}`)
		var shared SharedGrants
		if err := loadGrants(filepath.Join(workspace, sharedGrants), &shared); err != nil {
			t.Fatal(err)
		}
		if err := ValidateNames(shared, LocalGrants{}, home); !refused(err) {
			t.Errorf("%q: %v", path, err)
		}
		if _, err := target(path, home, false); err == nil {
			t.Errorf("%q", path)
		}
		if _, err := resolve(true); err == nil {
			t.Errorf("%q", path)
		}
		if exists(filepath.Join(home, "Documents")) {
			t.Fatalf("%q made Documents", path)
		}
	}
	for _, scope := range []string{sharedGrants, localGrants} {
		put(t, workspace, sharedGrants, "{}")
		put(t, workspace, localGrants, "{}")
		for _, content := range []string{"documents: [", "[]", "unknown: true", "paths: [{path: '..', access: read}]"} {
			put(t, workspace, scope, content)
			if _, err := resolve(false); !refused(err) {
				t.Errorf("%s %q: %v", scope, content, err)
			}
		}
		put(t, workspace, scope, "{}")
		if _, err := resolve(false); err != nil {
			t.Error(err)
		}
	}
	mkdirs(t, filepath.Join(home, "cache"))
	outside := filepath.Join(dir, "tools")
	mkdirs(t, outside)
	put(t, workspace, sharedGrants, "documents: [{path: Documents/shared, access: read}]")
	paths := `"paths":[{"path":"cache","access":"read_write"},{"path":` + quoted(t, outside) + `,"access":"read"}]`
	// A grant containing a deny is refused.
	put(t, workspace, localGrants, `{`+paths+`,"deny":["cache/private"]}`)
	if _, err := resolve(true); !refused(err) {
		t.Error(err)
	}
	put(t, workspace, localGrants, `{`+paths+`}`)
	resolved, err := resolve(true)
	if err != nil {
		t.Fatal(err)
	}
	if v := resolved.View; v.Paths[0].Grant != "cache" || v.Paths[1].Grant != outside || v.Documents[0].Grant != "Documents/shared" {
		t.Errorf("%+v", v)
	}
	put(t, workspace, localGrants, "paths: [{path: absent, access: read}]")
	if _, err := resolve(true); err == nil {
		t.Error("an absent local path was granted")
	}
	if resolved, err := resolve(false); err != nil || resolved.View.Paths[0].Present {
		t.Errorf("%+v %v", resolved, err)
	}
}

func TestPreflightEnumeratesOpenGrantsAndExistingParentsBeforeCreatingAnything(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	home := filepath.Join(root, "home")
	workspace := filepath.Join(root, "workspace")
	mkdirs(t, filepath.Join(home, "Documents"))
	e := Exposure{Workspace: workspace, Home: home, Create: true}
	put(t, workspace, sharedGrants, "documents: [{path: Documents/project, access: read_write}]")
	denied := errors.New("permission denied")
	_, err := resolveWith(e, func(path string) error {
		if path == filepath.Join(home, "Documents") {
			return denied
		}
		return nil
	})
	if !errors.Is(err, denied) || exists(filepath.Join(home, "Documents", "project")) {
		t.Fatal(err)
	}
	put(t, workspace, sharedGrants, "{}")
	e.Create = false
	changed := errors.New("changed into a file during enumeration")
	for _, scope := range []string{sharedGrants, localGrants} {
		mkdirs(t, filepath.Join(home, "extra"))
		put(t, workspace, scope, map[string]string{
			sharedGrants: "documents: [{path: extra, access: read}]",
			localGrants:  "paths: [{path: extra, access: read}]",
		}[scope])
		if _, err := resolveWith(e, func(path string) error {
			if path == filepath.Join(home, "extra") {
				return changed
			}
			return nil
		}); !errors.Is(err, changed) {
			t.Error(scope, err)
		}
		put(t, workspace, scope, "{}")
	}
	put(t, workspace, localGrants, "paths: [{path: absent, access: read}]")
	if _, err := resolveWith(e, func(path string) error {
		if path == filepath.Join(home, "absent") {
			t.Error("an absent grant was probed")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(home, "absent"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(e); err == nil {
		t.Error("a file was granted as a directory")
	}
}

func TestWindowsTempGuardChecksHostSourcesOnlyAndIsPlatformSpecific(t *testing.T) {
	t.Parallel()
	local := filepath.Join(t.TempDir(), "AppData", "Local")
	source := filepath.Join(local, "Temp", "workspace", ".guildbotics", "config")
	mkdirs(t, source)
	mount := func(host string) []vm.Mount { return []vm.Mount{{Host: host, Guest: "/work", Readonly: true}} }
	if err := RejectWindowsTempMounts(mount(source), true, local); keyOf(err) != runtimeKeys+"windows_temp_mount" || !refused(err) {
		t.Error(err)
	}
	for _, spelling := range []string{"TEMP", "temp", "TeMp"} {
		if err := RejectWindowsTempMounts(mount(filepath.Join(local, spelling, "workspace", ".guildbotics", "config")), true, local); err == nil {
			t.Error(spelling)
		}
	}
	if !foldedWithin("/users/É/appdata/local/TEMP/work", "/Users/é/AppData/Local/Temp") {
		t.Error("names are not compared folded and decomposed")
	}
	for _, passes := range []error{
		RejectWindowsTempMounts(mount(""), true, local),
		RejectWindowsTempMounts(mount(source), false, local),
		RejectWindowsTempMounts(mount(filepath.Join(local, "Temporary", "work")), true, local),
	} {
		if passes != nil {
			t.Error(passes)
		}
	}
}

// noResolvers fails a test that reads the device's resolvers.
func noResolvers(t *testing.T) func() []string {
	return func() []string {
		t.Error("explicit DNS must not read the device's resolvers")
		return nil
	}
}

func TestStrictEnvironmentDeclarationsRejectUnknownFieldsAndRequireIPv4DNS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configDir, templates := filepath.Join(dir, "config"), filepath.Join(dir, "templates")
	put(t, templates, config.AgentEnvironmentPath, "dns: {nameservers: [1.1.1.1]}")
	if network, _, err := ReadNetwork(configDir, templates, false, noResolvers(t)); err != nil || !slices.Equal(network.Nameservers, []string{"1.1.1.1"}) {
		t.Error(network, err)
	}
	for _, invalid := range []string{
		"[]", "{}", "dns: {}",
		"dns: {nameservers: [1.1.1.1], search: [corp]}",
		"dns: {nameservers: []}",
		"dns: {nameservers: [host]}",
		"dns: {nameservers: [one.one.one.one]}",
		"dns: {nameservers: [::1]}",
		"dns: {nameservers: system}",
		"dns: {nameservers: [1.1.1.1]}\npackages: {}",
		"dns: {nameservers: [1.1.1.1]}\nresources: {cpus: 0}",
		"dns: {nameservers: [1.1.1.1]}\nresources: {gpu: 1}",
		"dns: {nameservers: [1.1.1.1]}\nnetwork: {mode: allowlist}",
		"dns: {nameservers: [1.1.1.1]}\nimage: {reference: x}",
	} {
		put(t, configDir, config.AgentEnvironmentPath, invalid)
		if _, _, err := ReadNetwork(configDir, templates, false, noResolvers(t)); err == nil {
			t.Errorf("%q", invalid)
		}
	}
	put(t, configDir, config.AgentEnvironmentPath, "dns: {nameservers: [10.0.0.53]}\nnetwork: {mode: unrestricted}")
	network, _, err := ReadNetwork(configDir, templates, false, noResolvers(t))
	if err != nil || !slices.Equal(network.Nameservers, []string{"10.0.0.53"}) || !network.Unrestricted {
		t.Error(network, err)
	}
}

func TestDeviceDNSParsingIgnoresIPv6AndDeduplicatesPreservingOrder(t *testing.T) {
	t.Parallel()
	if !strings.Contains(windowsDNSArguments[3], "IPv4") {
		t.Error(windowsDNSArguments)
	}
	dir := t.TempDir()
	configDir, templates := filepath.Join(dir, "config"), filepath.Join(dir, "templates")
	declaration := filepath.Join(configDir, config.AgentEnvironmentPath)
	none := func() []string { return nil }
	for _, declared := range []string{templates, configDir} {
		put(t, declared, config.AgentEnvironmentPath, "dns: {nameservers: host}")
		_, _, err := ReadNetwork(configDir, templates, false, none)
		if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Key != declarationKeys+"no_device_resolver" ||
			!slices.Equal(failure.Params, []string{"where", config.AgentEnvironmentPath, "host", "host"}) || !refused(err) {
			t.Error(declared, err)
		}
	}
	put(t, configDir, config.AgentEnvironmentPath, "dns: {nameservers: []}")
	_, _, err := ReadNetwork(configDir, templates, false, noResolvers(t))
	if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Key != "intelligences.agent_environment.at_path" ||
		!slices.Equal(failure.Params, []string{"path", declaration}) || keyOf(failure.Cause) != declarationKeys+"no_nameservers" ||
		failure.Text("en") != declaration+": name at least one nameserver, or 'host'" {
		t.Error(err)
	}
	if err := os.Remove(declaration); err != nil {
		t.Fatal(err)
	}
	network, view, err := ReadNetwork(configDir, templates, false, func() []string { return []string{"192.168.3.1"} })
	if err != nil || !slices.Equal(network.Nameservers, []string{"192.168.3.1"}) || view.DNS.Declared != "host" {
		t.Error(network, view, err)
	}
	put(t, templates, config.AgentEnvironmentPath, "dns: {nameservers: [10.0.0.53]}")
	if network, _, err := ReadNetwork(configDir, templates, false, noResolvers(t)); err != nil || !slices.Equal(network.Nameservers, []string{"10.0.0.53"}) {
		t.Error(network, err)
	}
	for _, c := range []struct {
		text       string
		resolvConf bool
		want       []string
	}{
		{"search corp\nnameserver ::1\nnameserver 192.168.3.1\nnameserver 1.1.1.1\nnameserver 192.168.3.1\nnameserver\n", true, []string{"192.168.3.1", "1.1.1.1"}},
		{"10.0.0.53\r\n::1\r\n10.0.0.54\r\n10.0.0.53\r\n", false, []string{"10.0.0.53", "10.0.0.54"}},
		{"", true, nil},
	} {
		if got := resolverAddresses(c.text, c.resolvConf); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v", c.text, got)
		}
	}
}

// credentialRoots are deliberately independent of sensitive: removing a
// protected root must fail a test.
var credentialRoots = []string{
	".ssh", ".gnupg", ".aws", ".kube", ".docker", ".config/gh", ".local/share/keyrings",
	".guildbotics", ".codex", ".claude", ".grok", ".copilot", ".gemini", ".agents",
}

func TestHostCredentialsRemainProtectedIndependentlyOfSupportedTools(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	workspace := filepath.Join(root, "workspace")
	mkdirs(t, home)
	for _, name := range credentialRoots {
		protected := filepath.Join(home, filepath.FromSlash(name))
		for _, cwd := range []string{protected, filepath.Join(protected, "child"), filepath.Dir(protected)} {
			if err := ClientDirectory(cwd, home, nil); !refused(err) {
				t.Errorf("%s: %s %v", name, cwd, err)
			}
		}
		for _, path := range []string{name, name + "/child"} {
			for _, access := range []Access{AccessRead, AccessReadWrite} {
				grant := []Grant{{Path: path, Access: access}}
				for _, files := range []struct {
					shared SharedGrants
					local  LocalGrants
				}{{shared: SharedGrants{Documents: grant}}, {local: LocalGrants{Paths: grant}}} {
					_, err := ResolveValues(Exposure{Workspace: workspace, Home: home}, files.shared, files.local,
						func(string) error { return nil })
					if keyOf(err) != "safe_paths.protected_credentials" || !refused(err) {
						t.Errorf("%s %s: %v", path, access, err)
					}
				}
			}
		}
	}
	if err := ClientDirectory(filepath.Join(home, "work"), home, nil); err != nil {
		t.Error(err)
	}
}

func TestWorkspaceFreeClientProtectsEverySensitiveHomeDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	for _, name := range sensitive {
		protected := filepath.Join(home, filepath.FromSlash(name))
		for _, cwd := range []string{protected, filepath.Join(protected, "child"), filepath.Dir(protected)} {
			if err := ClientDirectory(cwd, home, nil); err == nil {
				t.Error(cwd)
			}
		}
	}
	for _, cwd := range []string{filepath.Join(home, "work"), filepath.Join(root, "other")} {
		if err := ClientDirectory(cwd, home, nil); err != nil {
			t.Error(err)
		}
	}
}

func TestClientProtectsAllRegisteredWorkspaceStatesAndTheirAncestors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	registered := []string{filepath.Join(root, "projects", "one"), filepath.Join(root, "projects", "two")}
	for _, workspace := range registered {
		state := filepath.Join(workspace, ".guildbotics")
		for _, cwd := range []string{state, filepath.Join(state, "local", "clones"), workspace, filepath.Dir(workspace)} {
			if err := ClientDirectory(cwd, home, registered); err == nil {
				t.Error(cwd)
			}
		}
	}
	if err := ClientDirectory(filepath.Join(root, "ordinary"), home, registered); err != nil {
		t.Error(err)
	}
}

func TestRemoteCopyUsesGuestNamesButCannotShadowServerMounts(t *testing.T) {
	t.Parallel()
	cwd := "/c/Users/me/repo"
	access := &Resolved{Denied: []string{cwd}}
	plan := func(cwd string, remote bool, mounts []vm.Mount) error {
		_, err := ReceivedPlan("/hub/workspace", member, cwd, access, mounts, true, remote, nil, &WorktreeReturned{})
		return err
	}
	if err := plan(cwd, true, nil); err != nil {
		t.Error(err)
	}
	if err := plan(cwd, false, nil); err == nil {
		t.Error("a protected local cwd was planned")
	}
	for _, cwd := range []string{"relative", "/opt/guildbotics/home", "/c/../opt/guildbotics", "/"} {
		if err := plan(cwd, true, nil); !refused(err) {
			t.Errorf("%s: %v", cwd, err)
		}
	}
	if err := plan(cwd, true, []vm.Mount{{Guest: "/c/Users", Host: "/hub/code", Readonly: true}}); keyOf(err) != runtimeKeys+"copy_overlaps_mount" || !refused(err) {
		t.Error(err)
	}
	if guest, err := GuestPath(`C:\Users\me\repo`); err != nil || guest != cwd {
		t.Error(guest, err)
	}
}

// A workspace's grants as the tests write them.
func grantsResolved(t *testing.T, workspace, home, grants string) *Resolved {
	t.Helper()
	put(t, workspace, sharedGrants, grants)
	resolved, err := Resolve(Exposure{Workspace: workspace, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestGrantsProtectCredentialsAndAreReadonlyForReadonlyCommands(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	home := filepath.Join(root, "home")
	workspace := filepath.Join(root, "workspace")
	mkdirs(t, home)
	put(t, workspace, sharedGrants, "documents:\n  - path: Documents/GuildBotics\n    access: read_write\n  - path: Documents/project\n    access: read_write\n  - path: Documents/GuildBotics/reference\n    access: read\n")
	exchange := filepath.Join(home, "Documents", "GuildBotics")
	project := filepath.Join(home, "Documents", "project")
	reference := filepath.Join(exchange, "reference")
	guest := func(path string) string {
		spelled, err := GuestPath(path)
		if err != nil {
			t.Fatal(err)
		}
		return spelled
	}
	for _, readOnly := range []bool{true, false} {
		plan, err := Resolve(Exposure{Workspace: workspace, Home: home, ReadOnly: readOnly, Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if !exists(project) {
			t.Fatal("the grant was not made")
		}
		// Every grant is mounted once, at its host path, with its own
		// access; ~ reaches those under the home through links, the
		// outermost of nested ones alone.
		want := []vm.Mount{
			{Guest: guest(exchange), Host: exchange, Readonly: readOnly},
			{Guest: guest(project), Host: project, Readonly: readOnly},
			{Guest: guest(reference), Host: reference, Readonly: true},
		}
		if !slices.Equal(plan.Grants, want) {
			t.Errorf("%v", plan.Grants)
		}
		links := []Link{{"Documents/GuildBotics", guest(exchange)}, {"Documents/project", guest(project)}}
		if !slices.Equal(plan.Links, links) {
			t.Errorf("%v", plan.Links)
		}
	}
	put(t, workspace, sharedGrants, "documents:\n  - path: .ssh\n    access: read\n")
	if _, err := Resolve(Exposure{Workspace: workspace, Home: home, Create: true}); !refused(err) {
		t.Error(err)
	}
}

func TestEveryPlannedGrantIsCheckedBeforeCreatingAny(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	mkdirs(t, home)
	workspace := filepath.Join(dir, "workspace")
	put(t, workspace, sharedGrants, "documents:\n  - path: Documents/new\n    access: read_write\n  - path: .aws\n    access: read\n")
	if _, err := Resolve(Exposure{Workspace: workspace, Home: home, Create: true}); err == nil || exists(filepath.Join(home, "Documents")) {
		t.Error(err)
	}
}

func TestDefaultNetworkForGoModuleDownloads(t *testing.T) {
	t.Parallel()
	templates := filepath.Join("..", "..", "..", "guildbotics", "templates")
	configDir := t.TempDir()
	for _, readOnly := range []bool{false, true} {
		network, _, err := ReadNetwork(configDir, templates, readOnly, noResolvers(t))
		if err != nil {
			t.Fatal(err)
		}
		if network.Unrestricted || network.LocalNetwork || readOnly && len(network.Domains) != 0 {
			t.Fatalf("unexpected access for readOnly=%v: %+v", readOnly, network)
		}
		if readOnly {
			continue
		}
		for _, host := range []string{"proxy.golang.org", "sum.golang.org", "storage.googleapis.com"} {
			if !slices.Contains(network.Domains, host) {
				t.Errorf("Go module downloads cannot reach %s", host)
			}
		}
	}
	put(t, configDir, config.AgentEnvironmentPath, "network: {mode: allowlist, allowed_domains: [example.org]}\ndns: {nameservers: [1.1.1.1]}\n")
	network, _, err := ReadNetwork(configDir, templates, false, noResolvers(t))
	if err != nil || !slices.Equal(network.Domains, []string{"example.org"}) {
		t.Errorf("workspace policy was not preserved: %+v, %v", network, err)
	}
}

func TestNetworkIsClosedForReadonlyAndRejectsInconsistentDeclarations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configDir, templates := filepath.Join(dir, "config"), filepath.Join(dir, "templates")
	put(t, templates, config.AgentEnvironmentPath, "network:\n  mode: allowlist\n  allowed_domains: [example.org]\ndns:\n  nameservers: [1.1.1.1]\n")
	network, view, err := ReadNetwork(configDir, templates, true, noResolvers(t))
	if err != nil || len(network.Domains) != 0 || network.Unrestricted || network.LocalNetwork ||
		!slices.Equal(network.Nameservers, []string{"1.1.1.1"}) {
		t.Error(network, err)
	}
	if text, _ := json.Marshal(view); string(text) != `{"network":{"mode":"allowlist","allowed_domains":["example.org"],"allow_local_network":false},"dns":{"declared":"1.1.1.1","nameservers":["1.1.1.1"],"problem":""}}` {
		t.Error(string(text))
	}
	put(t, templates, config.AgentEnvironmentPath, "network:\n  mode: deny\n  allowed_domains: [example.org]\n")
	if _, _, err := ReadNetwork(configDir, templates, false, noResolvers(t)); err == nil {
		t.Error("an inconsistent declaration was read")
	}
}

func TestNoDirectoryUnderWorkspaceStateIsALocalWorkingDirectory(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	workspace := filepath.Join(root, "workspace")
	denied := []string{filepath.Join(workspace, ".guildbotics")}
	// Member clones live on the microVM's disks; a directory left where
	// they once were on the host is workspace state like any other.
	clones := filepath.Join(workspace, ".guildbotics", "local", "clones", member)
	for _, rejected := range []string{
		filepath.Join(workspace, ".guildbotics"), filepath.Join(workspace, ".guildbotics", "local"),
		clones, filepath.Join(clones, strings.Repeat("a", 64)),
	} {
		mkdirs(t, rejected)
		if _, err := WorkingDirectory(rejected, denied); !refused(err) {
			t.Error(rejected, err)
		}
	}
	project := filepath.Join(root, "project")
	mkdirs(t, project)
	if _, err := WorkingDirectory(project, denied); err != nil {
		t.Error(err)
	}
}

func TestWorktreePlanningPreservesCoveringReadonlyAndNestedMountBoundaries(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	workspace, home := filepath.Join(root, "workspace"), filepath.Join(root, "home")
	cwd := filepath.Join(home, "Documents", "project")
	mkdirs(t, filepath.Join(cwd, "nested"))
	lock := filepath.Join(root, "lock")
	access := grantsResolved(t, workspace, home, "documents:\n  - path: Documents/project\n    access: read\n")
	if _, err := CopyPlan(cwd, access, nil, lock); keyOf(err) != runtimeKeys+"read_only_cwd" {
		t.Error(err)
	}
	access = grantsResolved(t, workspace, home, "documents:\n  - path: Documents/project\n    access: read_write\n")
	nested := filepath.Join(cwd, "nested")
	guest, err := GuestPath(nested)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := CopyPlan(cwd, access, []vm.Mount{{Guest: guest, Host: nested, Readonly: true}}, lock)
	if err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []string{"nested", ".git", ".guildbotics"} {
		if !slices.Contains(plan.Excluded, excluded) {
			t.Error(excluded, plan.Excluded)
		}
	}
}

func TestRuntimeMountsAcceptPreciseFilesUnderDeniedAncestorsButNeverLinks(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	home, workspace := filepath.Join(root, "home"), filepath.Join(root, "workspace")
	state := filepath.Join(workspace, ".guildbotics", "local", "tool-state")
	mkdirs(t, home, state)
	file := filepath.Join(state, ".claude.json")
	if err := os.WriteFile(file, []byte("fake-login-state"), 0o600); err != nil {
		t.Fatal(err)
	}
	access, err := Resolve(Exposure{Workspace: workspace, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, state} {
		if got, err := ValidateMountSource(path, access); err != nil || got != path {
			t.Error(got, err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(file, filepath.Join(state, "file-link")); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateMountSource(filepath.Join(state, "file-link"), access); keyOf(err) != runtimeKeys+"not_file_or_directory" {
			t.Error(err)
		}
		if err := os.Symlink(state, filepath.Join(root, "parent-link")); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateMountSource(filepath.Join(root, "parent-link", ".claude.json"), access); !refused(err) {
			t.Error(err)
		}
	}
	if _, err := ValidateMountSource(string(filepath.Separator), access); err == nil {
		t.Error("a filesystem root was mounted")
	}
	put(t, workspace, localGrants, "deny: ["+quoted(t, filepath.Join(workspace, ".guildbotics", "local"))+"]\n")
	if access, err = Resolve(Exposure{Workspace: workspace, Home: home}); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateMountSource(file, access); err != nil {
		t.Error(err)
	}
}

func TestClientCopiesShadowOnlyTheirCwdInsideGrantsAndMemberClones(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	home, workspace := filepath.Join(root, "home"), filepath.Join(root, "workspace")
	exchange := filepath.Join(home, "Documents", "GuildBotics")
	clones := filepath.Join(workspace, ".guildbotics", "local", "clones", member)
	clone := filepath.Join(clones, strings.Repeat("a", 64))
	child := filepath.Join(exchange, "repo")
	mkdirs(t, clone, child)
	access := grantsResolved(t, workspace, home, "documents: [{path: Documents/GuildBotics, access: read_write}]")
	upload := &WorktreeUpload{}
	clonesGuest, err := GuestPath(clones)
	if err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{exchange, child, clone, filepath.Join(clone, "subdir"), filepath.Join(root, "client-only")} {
		plan, err := ReceivedPlan(workspace, member, cwd, access, access.Grants, false, false, upload, &WorktreeReturned{})
		if err != nil {
			t.Fatal(cwd, err)
		}
		guest, err := GuestPath(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Copy == nil || plan.Copy.Upload == nil || plan.Cwd != guest {
			t.Errorf("%s: %+v", cwd, plan)
		}
		atCwd := slices.DeleteFunc(slices.Clone(plan.Mounts), func(m vm.Mount) bool { return m.Guest != guest })
		if !slices.Equal(atCwd, []vm.Mount{{Guest: guest, QuotaMiB: 16 * 1024}}) {
			t.Errorf("%s: %v", cwd, atCwd)
		}
		// The member's clones are a disk of the microVM, not a host directory.
		disk := vm.Mount{Guest: clonesGuest, QuotaMiB: CloneVolumeMiB, Volume: CloneVolume(VolumeKey(clones))}
		if !slices.Contains(plan.Mounts, disk) {
			t.Errorf("%s: %v", cwd, plan.Mounts)
		}
		if cwd != exchange && !slices.ContainsFunc(plan.Mounts, func(m vm.Mount) bool { return m.Host == exchange }) {
			t.Errorf("%s: %v", cwd, plan.Mounts)
		}
		readOnly, err := ReceivedPlan(workspace, member, cwd, access, access.Grants, true, false, nil, &WorktreeReturned{})
		if err != nil {
			t.Fatal(err)
		}
		// A read-only command changes no clone, so it attaches none.
		if readOnly.Copy != nil || slices.ContainsFunc(readOnly.Mounts, func(m vm.Mount) bool { return m.Volume != "" }) ||
			!slices.Contains(readOnly.Mounts, vm.Mount{Guest: guest}) {
			t.Errorf("%s: %+v", cwd, readOnly)
		}
	}
	readOnlyAccess := *access
	readOnlyAccess.Grants = slices.Clone(access.Grants)
	readOnlyAccess.Grants[0].Readonly = true
	if _, err := ReceivedPlan(workspace, member, child, &readOnlyAccess, readOnlyAccess.Grants, false, false, upload, &WorktreeReturned{}); keyOf(err) != runtimeKeys+"read_only_cwd" {
		t.Error(err)
	}
	if _, err := ReceivedPlan(workspace, "other", clone, access, access.Grants, false, false, upload, &WorktreeReturned{}); !refused(err) {
		t.Error(err)
	}
}

func TestReceivedPlanNeverOpensClientDirectoryAndRejectsProtectedPopulation(t *testing.T) {
	t.Parallel()
	root := hostRoot(t)
	home, workspace, other := filepath.Join(root, "home"), filepath.Join(root, "workspace"), filepath.Join(root, "other")
	mkdirs(t, home)
	put(t, workspace, localGrants, "deny: [private]")
	access, err := Resolve(Exposure{Workspace: workspace, Home: home, Registered: []string{other}})
	if err != nil {
		t.Fatal(err)
	}
	plan := func(cwd string, readOnly bool, upload *WorktreeUpload) (*Plan, error) {
		return ReceivedPlan(workspace, member, cwd, access, nil, readOnly, false, upload, &WorktreeReturned{})
	}
	absent := filepath.Join(root, "client-only", "work")
	result, err := plan(absent, false, &WorktreeUpload{})
	if err != nil || exists(absent) || result.Copy.Host != "" ||
		slices.ContainsFunc(result.Mounts, func(m vm.Mount) bool { return m.Host != "" }) {
		t.Fatal(result, err)
	}
	if result, err := plan(absent, true, nil); err != nil || result.Copy != nil {
		t.Error(result, err)
	}
	if _, err := plan(absent, true, &WorktreeUpload{}); keyOf(err) != runtimeKeys+"read_only_upload" || !refused(err) {
		t.Error(err)
	}
	if _, err := plan(absent, false, nil); keyOf(err) != runtimeKeys+"missing_worktree" || !refused(err) {
		t.Error(err)
	}
	for _, protected := range []string{
		filepath.Join(home, ".ssh"), filepath.Join(home, ".aws"), filepath.Join(home, "private"),
		filepath.Join(workspace, ".guildbotics"), filepath.Join(other, ".guildbotics"),
	} {
		for _, cwd := range []string{protected, filepath.Join(protected, "child"), filepath.Dir(protected)} {
			if _, err := plan(cwd, false, &WorktreeUpload{}); !refused(err) {
				t.Errorf("%s: %v", cwd, err)
			}
		}
	}
}
