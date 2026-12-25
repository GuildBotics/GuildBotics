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

// keyOf is the locale key of the refusal err, "" for another error.
func keyOf(err error) string {
	if failure, ok := errors.AsType[*vm.Failure](err); ok {
		return failure.Key
	}
	return ""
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

func TestDefaultNetworkForGoModuleDownloads(t *testing.T) {
	t.Parallel()
	templates, err := filepath.Abs(filepath.Join("..", "..", "..", "guildbotics", "templates"))
	if err != nil {
		t.Fatal(err)
	}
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
	access := protectedDirectories(home, workspace, nil)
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
}

func TestHostCredentialRootsCannotBeExposedByRuntimeMounts(t *testing.T) {
	home := hostRoot(t)
	denied := protectedDirectories(home, t.TempDir(), nil)
	for _, name := range credentialRoots {
		path := filepath.Join(home, name)
		mkdirs(t, path)
		if _, err := ValidateMountSource(path, denied); !refused(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
