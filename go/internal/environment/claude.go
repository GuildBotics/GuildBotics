package environment

import (
	"context"
	"encoding/json/v2"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/vm"
)

const (
	// claudeVolumePrefix starts the names of the disks Claude Code keeps its
	// own state on. No sweep of clones, build caches or snapshots takes them.
	claudeVolumePrefix = "gb-claude-"
	claudeVolumeMiB    = 8 * 1024
	// claudeUser runs the CLI and its tools after the privileged setup.
	claudeUser     = "guildbotics-claude"
	claudeLoginDir = "/opt/guildbotics/login"
	claudeRoot     = claudeLoginDir + "/.claude"
	claudePolicy   = "/etc/claude-code"
	// anthropicRoot is where the CLI looks for profiles of other contracts.
	anthropicRoot = GuestHome + "/.anthropic"
	// ClaudeTool is Claude Code's name in the catalog.
	ClaudeTool = "claude"
	// ClaudePerson is whose login a machine keeps: the Hub serves one person.
	ClaudePerson = "owner"
)

// claudeSnapshots is where a runtime home keeps the snapshot of ClaudeRecipe,
// apart from the ones members share: a build of either leaves the other ready.
func claudeSnapshots(home string) string { return filepath.Join(home, "claude") }

// ClaudeSnapshotsDir is the directory of that snapshot, whose image stays.
func ClaudeSnapshotsDir(home string) string { return SnapshotsDir(claudeSnapshots(home)) }

// ClaudeRecipe is the recipe of the environment only Claude Code runs in.
// Its sandbox needs Debian's bubblewrap, which Codex cannot start with.
func ClaudeRecipe(templates string) (Recipe, error) {
	recipe, err := LoadRecipe(templates, []string{ClaudeTool})
	recipe.Steps = append(recipe.Steps, Step{Label: "claude-sandbox", Script: "apt-get update\n" +
		"apt-get install -y --no-install-recommends bubblewrap socat\nrm -rf /var/lib/apt/lists/*\n" +
		"useradd --system --home-dir " + GuestHome + " --shell /bin/sh " + claudeUser + "\n" +
		"chown " + claudeUser + ": " + GuestHome})
	return recipe, err
}

// NewClaude is Claude Code on the contract, with the conversations named: what
// templates' recipe says it reaches is all it does.
func NewClaude(templates, contract, conversations string) (*Claude, error) {
	recipe, err := ClaudeRecipe(templates)
	return &Claude{Person: ClaudePerson, Contract: contract, Conversations: conversations, Domains: recipe.domains[ClaudeTool]}, err
}

// Claude is what a microVM that runs the official Claude Code mounts: the
// state the CLI itself keeps on this device for one person's one contract.
// GuildBotics mounts the disks and never reads what is in them.
type Claude struct {
	// Person is whose login it is, Contract which of their contracts.
	Person, Contract string
	// Conversations names whose conversations the run goes on with, a
	// workspace and member; "" gives it none and keeps none.
	Conversations string
	// Domains are what the CLI itself reaches to sign in and to infer.
	Domains     []string
	Slots       uint32
	LogicalCPUs uint32
	ReadOnly    bool
}

// ClaudeKept is whether runtime keeps a login of Claude Code.
func ClaudeKept(ctx context.Context, runtime interface {
	VolumeKeys(ctx context.Context, prefix string) ([]string, error)
}) (bool, error) {
	keys, err := runtime.VolumeKeys(ctx, claudeVolumePrefix)
	return len(keys) != 0, err
}

// volume is the disk of the contract's login, which starts the names of those
// of its conversations.
func (c Claude) volume() (string, error) {
	key, err := json.Marshal([]string{c.Person, c.Contract})
	return claudeVolumePrefix + VolumeKey(string(key)), err
}

// claudeWithin is what the host's own processes, the member's Git, run under in
// Claude Code's microVM. A hook of the repository runs outside the CLI's
// sandbox there, as the CLI's own user: it finds neither the login, nor a
// process or token of the run, nor a network, which Git itself never needs.
var claudeWithin = []string{
	"bwrap", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net", "--dev-bind", "/", "/", "--proc", "/proc",
	"--tmpfs", claudeLoginDir, "--tmpfs", anthropicRoot, "--tmpfs", resolvedDir,
	"--unsetenv", "GUILDBOTICS_HOST_TOKEN", "--unsetenv", "GUILDBOTICS_MEMBER_BROKER_TOKEN", "--",
}

// claudeEnvironment is what a process in the microVM may be told. Whatever
// else is set could choose another login, provider or endpoint.
var claudeEnvironment = []string{"HOME", "TZ", "LANGUAGE", "LOG_LEVEL", "AGNO_DEBUG", "AGNO_TELEMETRY", "GOCACHE", "GOPATH", "PYTHONPATH"}

// Apply makes b, on a snapshot of ClaudeRecipe, and p, what runs in it,
// Claude Code's own: a login and a turn both run in what it makes. The CLI
// has its state and its provider; the tools it runs have only b's writable
// mounts and the domains b already allows. An unrestricted network has no
// list to hold them to, so there they reach nothing.
func (c Claude) Apply(b *vm.Boot, p *vm.Process) error {
	writable := []string{"/tmp"}
	b.Mounts = slices.Clone(b.Mounts)
	for _, m := range b.Mounts {
		if (m.Host != "" || m.Volume != "" || m.Folder != "") && (m.Guest == claudeLoginDir || strings.HasPrefix(m.Guest, claudeLoginDir+"/") || m.Guest == GuestHome || strings.HasPrefix(m.Guest, GuestHome+"/")) {
			return refusal(runtimeKeys+"claude_shared_path", "path", m.Guest)
		}
		if !m.Readonly {
			writable = append(writable, m.Guest)
		}
	}
	domains := b.Network.Domains
	if c.ReadOnly {
		domains = nil
	}
	managed := claudeSettings(writable, domains)
	settings, err := json.Marshal(managed, json.Deterministic(true))
	if err != nil {
		return err
	}
	// The CLI itself shows that it applied them, by running their hook: the
	// turn stops one that does not, whatever the files say.
	policy := VolumeKey(string(settings))
	managed["hooks"] = map[string]any{"SessionStart": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "command": "echo " + policy}}}}}
	if settings, err = json.Marshal(managed, json.Deterministic(true)); err != nil {
		return err
	}
	state, err := c.volume()
	if err != nil {
		return err
	}
	conversations := vm.Mount{Guest: claudeRoot + "/projects", QuotaMiB: claudeVolumeMiB}
	if c.Conversations != "" {
		conversations.Volume = state + "-" + VolumeKey(c.Conversations)
	}
	b.Mounts = append(b.Mounts, vm.Mount{Guest: claudeRoot, QuotaMiB: claudeVolumeMiB, Volume: state},
		conversations, vm.Mount{Guest: anthropicRoot})
	b.Network.Domains = append(slices.Clip(b.Network.Domains), c.Domains...)
	b.User, b.Within = claudeUser, claudeWithin
	b.Setup = append([]string{"sh", "-ec", claudeSetup, "sh", claudeUser, claudePolicy, string(settings)},
		append(writable[1:], claudeLoginDir, claudeRoot, claudeRoot+"/projects", anthropicRoot)...)
	env := map[string]string{}
	for name, value := range p.Env {
		if strings.HasPrefix(name, "GUILDBOTICS_") || slices.Contains(claudeEnvironment, name) {
			env[name] = value
		}
	}
	maps.Copy(env, map[string]string{
		"HOME": GuestHome, "CLAUDE_CONFIG_DIR": claudeRoot, "ANTHROPIC_CONFIG_DIR": anthropicRoot,
		// The recipe pins the version.
		"DISABLE_AUTOUPDATER": "1", "GUILDBOTICS_CLAUDE_POLICY": policy,
		"GUILDBOTICS_CLAUDE_CONTRACT": c.Contract,
	})
	p.Env = env
	return nil
}

// claudeSettings are the managed settings, which neither a repository nor
// the person's own settings loosen: tools run in the CLI's sandbox or not at
// all, and neither they nor the CLI's file tools reach its state.
func claudeSettings(writable, domains []string) map[string]any {
	// Bash is not among them: only the sandbox allows it, so a CLI without
	// one refuses it.
	private := []string{claudeLoginDir, anthropicRoot, resolvedDir}
	allow := []string{"Read", "Edit", "Write", "Skill", "WebSearch", "mcp__guildbotics_member__*"}
	for _, domain := range domains {
		allow = append(allow, "WebFetch(domain:"+domain+")")
	}
	var deny []string
	for _, path := range private {
		deny = append(deny, "Read(/"+path+"/**)", "Edit(/"+path+"/**)")
	}
	// The CLI's own processes hold the tokens hidden from the tools below.
	deny = append(deny, "Read(//proc/**)")
	hidden := []map[string]string{}
	for _, name := range []string{"GUILDBOTICS_HOST_TOKEN", "GUILDBOTICS_MEMBER_BROKER_TOKEN"} {
		hidden = append(hidden, map[string]string{"name": name, "mode": "deny"})
	}
	return map[string]any{
		"allowManagedHooksOnly": true, "allowManagedPermissionRulesOnly": true,
		"permissions": map[string]any{"disableBypassPermissionsMode": "disable", "allow": allow, "deny": deny},
		"sandbox": map[string]any{
			"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
			"autoAllowBashIfSandboxed": true, "enableWeakerNestedSandbox": false,
			"credentials": map[string]any{"envVars": hidden},
			"filesystem": map[string]any{"allowWrite": writable, "denyRead": private, "denyWrite": private,
				"allowManagedReadPathsOnly": true},
			"network": map[string]any{"allowedDomains": append([]string{}, domains...),
				"allowManagedDomainsOnly": true, "strictAllowlist": true},
		},
	}
}

// claudeSetup readies the microVM as root, given the user, the directory of
// the managed settings, the settings and the directories the user writes. It
// fails where the sandbox cannot start as that user, which the CLI would
// otherwise find out only once it runs.
const claudeSetup = `user=$1 policy=$2 settings=$3
shift 3
[ "$(id -u "$user")" -gt 0 ] || { echo "$user is not an ordinary user" >&2; exit 1; }
rm -rf "$policy"
mkdir -p "$policy"
printf %s "$settings" > "$policy/managed-settings.json"
chmod 1777 /tmp
chown "$user:" "$@"
for tool in claude socat bwrap; do
  command -v "$tool" > /dev/null || { echo "$tool is missing" >&2; exit 1; }
done
runuser -u "$user" -- bwrap --unshare-user --unshare-pid --unshare-net --ro-bind / / --proc /proc --dev /dev true`
