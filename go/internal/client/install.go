package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"guildbotics"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// skillMetadata is the sidecar that marks a skill GuildBotics installed.
const skillMetadata = ".guildbotics-managed.json"

func asset(name string) []byte {
	data, err := guildbotics.Assets.ReadFile(name)
	if err != nil {
		panic(err) // embedded
	}
	return data
}

// machineRoot is the machine root, absolute.
func machineRoot(env Environment) (string, error) {
	root, err := base.MachineRoot(env.Lookup)
	if err != nil || filepath.IsAbs(root) {
		return root, err
	}
	if env.Cwd == "" {
		return "", errors.New("current directory is unavailable")
	}
	return filepath.Join(env.Cwd, root), nil
}

// Install installs the running executable as the machine's managed CLI, the
// GuildBotics skill for every AI CLI tool installed, and the Git credential
// helper for the server's origin. cleanup (the client build) then offers to
// remove the Desktop's copies, reading the confirmation from stdin.
func Install(ctx context.Context, m Machine, stdin io.Reader, cleanup bool) error {
	language := language(ctx, m.Env.Lookup)
	home := base.UserHome(m.Env.Lookup)
	if home == "" {
		return errors.New(base.T(language, "cli.install.home_required"))
	}
	root, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	lock, err := base.HoldLock(filepath.Join(root, "install.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	bin := filepath.Dir(base.ManagedCLI(root))
	if info, err := os.Lstat(bin); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if err := os.Remove(bin); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(bin, 0o777); err != nil {
		return err
	}
	canonical, err := base.Canonicalize(root)
	if err != nil {
		return err
	}
	managed := base.ManagedCLI(canonical)
	if err := m.installBinary(ctx, managed, language); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// Automatic updates skip desktop cleanup but still refresh installed tasks.
		if len(supervisorImage) != 0 {
			if err := windowsTasks(ctx, m, root, 0, "refresh"); err != nil {
				return err
			}
		}
		if err := windowsPath(ctx, m, bin); err != nil {
			return err
		}
	} else {
		if err := base.MarkManagedCLI(managed); err != nil {
			return err
		}
		entry := base.ManagedCLI(filepath.Join(home, ".guildbotics"))
		if !filepath.IsAbs(entry) {
			entry = filepath.Join(m.Env.Cwd, entry)
		}
		if entry != managed {
			if err := installLinkIfVacant(entry, managed); err != nil {
				return err
			}
		}
		if err := installOnPath(filepath.Join(home, ".local", "bin", "guildbotics"), entry); err != nil {
			return err
		}
	}
	say := func(key string, params ...string) error {
		_, err := fmt.Fprintln(m.Stdout, base.T(language, key, params...))
		return err
	}
	if err := say("cli.install.cli", "path", managed); err != nil {
		return err
	}
	if err := installSkills(m.Env, home, say); err != nil {
		return err
	}
	if err := installGit(ctx, m, managed); err != nil {
		return err
	}
	if path, _ := m.Env.Lookup("PATH"); path != "" {
		if shadow := shadowing(path, managed, m.Env.get("PATHEXT")); shadow != "" {
			if err := say("cli.install.shadowed", "path", shadow); err != nil {
				return err
			}
		}
	}
	if !cleanup {
		return nil
	}
	identity, err := base.IdentityRoot(m.Env.Lookup)
	if err != nil {
		return err
	}
	plan, err := discoverCleanup(root, identity, language)
	if err != nil || len(plan.directories) == 0 {
		return err
	}
	if err := say("cli.install.cleanup"); err != nil {
		return err
	}
	for _, path := range plan.directories {
		fmt.Fprintln(m.Stdout, path)
	}
	for _, credential := range plan.credentials {
		fmt.Fprintln(m.Stdout, credential[0]+"/"+credential[1])
	}
	fmt.Fprint(m.Stdout, base.T(language, "cli.install.confirm"))
	answer, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(answer) != "DELETE" {
		return nil
	}
	return plan.apply(func(service, account string) error { return m.Keychain(service, account).Delete() })
}

// installSkills installs the skill where each AI CLI tool of the provision
// catalog reads the user's skills, skipping the tools not installed.
func installSkills(env Environment, home string, say func(key string, params ...string) error) error {
	var tools []struct {
		Name      string `json:"name"`
		Provision struct {
			StateRoot    string `json:"state_root"`
			StateRootEnv string `json:"state_root_env"`
			UserSkills   string `json:"user_skills"`
		} `json:"provision"`
	}
	if err := json.Unmarshal(asset("guildbotics/templates/environment/cli_provision.json"), &tools); err != nil {
		return err
	}
	skill := asset("skills/guildbotics/SKILL.md")
	for _, tool := range tools {
		p := tool.Provision
		root := filepath.Join(home, p.StateRoot)
		if p.StateRootEnv != "" {
			if configured := env.get(p.StateRootEnv); configured != "" {
				root = configured
			}
		}
		if info, err := os.Stat(root); p.UserSkills == "" || err != nil || !info.IsDir() {
			if err := say("cli.install.not_installed", "tool", tool.Name); err != nil {
				return err
			}
			continue
		}
		directory := filepath.Join(home, p.UserSkills)
		if under, ok := underRoot(p.UserSkills, p.StateRoot); ok {
			directory = filepath.Join(root, under)
		}
		directory = filepath.Join(directory, "guildbotics")
		key := "cli.install.kept"
		installed, err := installSkill(directory, skill)
		if err != nil {
			return err
		}
		if installed {
			key = "cli.install.skill"
		}
		if err := say(key, "tool", tool.Name, "path", filepath.Join(directory, "SKILL.md")); err != nil {
			return err
		}
	}
	return nil
}

// underRoot is path below root, compared by component as Rust's
// strip_prefix does.
func underRoot(path, root string) (string, bool) {
	parts, prefix := strings.Split(filepath.ToSlash(path), "/"), strings.Split(filepath.ToSlash(root), "/")
	if len(prefix) > len(parts) || !slices.Equal(parts[:len(prefix)], prefix) {
		return "", false
	}
	return filepath.Join(parts[len(prefix):]...), true
}

// installGit makes the managed CLI Git's only credential helper for the
// server's origin, in the user's global configuration.
func installGit(ctx context.Context, m Machine, managed string) error {
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language(ctx, m.Env.Lookup))
	if err != nil {
		return err
	}
	key := "credential.http://127.0.0.1:" + strconv.Itoa(port) + ".helper"
	if runtime.GOOS == "windows" {
		managed = shellPath(managed)
	}
	helper := "!" + base.ManagedCLICommand(managed, "git-credential")
	git := m.Env.Git
	if git == "" {
		if git, err = m.LookPath("git"); err != nil {
			return err
		}
	}
	dir := m.Env.Cwd
	if !filepath.IsAbs(dir) {
		dir = base.UserHome(m.Env.Lookup)
	}
	// An empty first entry resets inherited helpers for this origin only.
	for _, change := range [][2]string{{"--replace-all", ""}, {"--add", helper}} {
		var stderr bytes.Buffer
		cmd := base.Command(ctx, git, []string{"config", "--global", change[0], key, change[1]},
			append([]string{}, m.Env.Entries...), dir)
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if _, exited := errors.AsType[interface {
				error
				ExitCode() int
			}](err); exited {
				return errors.New(base.UTF8Lossy(stderr.Bytes()))
			}
			return err
		}
	}
	return nil
}

// shellPath is a Windows path as Git's shell takes it: forward slashes,
// without the \\?\ prefix, a UNC path as //server/share.
func shellPath(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	path = strings.TrimPrefix(path, "//?/")
	if unc, ok := strings.CutPrefix(path, "UNC/"); ok {
		return "//" + unc
	}
	return path
}

// shadowing is the first executable named like the managed CLI on PATH,
// unless it is the managed CLI; "" when there is none or it cannot be
// checked. pathext is Windows' PATHEXT.
func shadowing(path, managed, pathext string) string {
	names := []string{filepath.Base(managed)}
	if runtime.GOOS == "windows" {
		if pathext == "" {
			pathext = ".COM;.EXE;.BAT;.CMD"
		}
		names = nil
		for ext := range strings.SplitSeq(pathext, ";") {
			if ext != "" {
				names = append(names, "guildbotics"+ext)
			}
		}
	}
	for _, directory := range filepath.SplitList(path) {
		for _, name := range names {
			candidate := filepath.Join(directory, name)
			info, err := os.Stat(candidate)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
				continue
			}
			if !filepath.IsAbs(candidate) {
				return ""
			}
			resolved, err := base.Canonicalize(candidate)
			if err != nil || resolved == managed {
				return ""
			}
			return candidate
		}
	}
	return ""
}

// installBinary copies source to destination, unless destination is it.
func (m Machine) installBinary(ctx context.Context, destination, lang string) error {
	source := m.Executable
	identity := ""
	if m.target().os == "darwin" {
		identity = m.Env.get("GUILDBOTICS_CLIENT_SIGNING_IDENTITY")
	}
	if info, err := os.Lstat(destination); err == nil && info.Mode().IsRegular() {
		resolved, err := base.Canonicalize(source)
		if err != nil {
			return err
		}
		if resolved == destination && identity == "" {
			return nil
		}
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if m.target().os == "darwin" {
		return m.Env.writeMacCLI(ctx, destination, data, identity, lang)
	}
	return base.AtomicWriteMode(destination, data, 0o755)
}

// installOnPath links path to entry when nothing is there, or replaces the
// script an earlier GuildBotics left there; anything else stays.
func installOnPath(path, entry string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return installLinkIfVacant(path, entry)
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	header := make([]byte, 512)
	n, err := io.ReadFull(file, header)
	file.Close()
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	header = header[:n]
	if !bytes.HasPrefix(header, []byte("#!/bin/sh\n")) || !bytes.Contains(header, []byte("Managed by GuildBotics")) {
		return nil
	}
	pending, err := os.MkdirTemp(filepath.Dir(path), ".guildbotics-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(pending)
	link := filepath.Join(pending, "guildbotics")
	if err := os.Symlink(entry, link); err != nil {
		return err
	}
	return os.Rename(link, path)
}

// installLinkIfVacant links path to target unless something is there.
func installLinkIfVacant(path, target string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if err := os.Symlink(target, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// installSkill writes content as the directory's SKILL.md unless the user
// edited the one there; false when it is kept.
func installSkill(directory string, content []byte) (bool, error) {
	skill, sidecar := filepath.Join(directory, "SKILL.md"), filepath.Join(directory, skillMetadata)
	var previous any
	info, err := os.Lstat(skill)
	switch {
	case err == nil && info.Mode().IsRegular():
		var earlier map[string]any
		if data, err := os.ReadFile(sidecar); err == nil {
			_ = json.Unmarshal(data, &earlier)
		}
		existing, err := os.ReadFile(skill)
		if err != nil {
			return false, err
		}
		current := contentHash(existing)
		if earlier["content_hash"] != current && earlier["pending_content_hash"] != current {
			return false, nil
		}
		previous = current
	case err == nil:
		return false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	metadata := map[string]any{
		"manager":              "GuildBotics",
		"skill":                "guildbotics",
		"content_hash":         previous,
		"pending_content_hash": contentHash(content),
	}
	write := func() error {
		text, err := base.DumpSharedJSON(metadata)
		if err == nil {
			err = base.AtomicWrite(sidecar, []byte(text))
		}
		return err
	}
	// A retry recognizes the managed bytes on either side of the skill write.
	if err := write(); err != nil {
		return false, err
	}
	if err := base.AtomicWrite(skill, content); err != nil {
		return false, err
	}
	metadata["content_hash"] = metadata["pending_content_hash"]
	delete(metadata, "pending_content_hash")
	return true, write()
}

// contentHash is the content's FNV-1a 64 in hex.
func contentHash(content []byte) string {
	hash := fnv.New64a()
	hash.Write(content)
	return hex.EncodeToString(hash.Sum(nil))
}

// userPath is the user's Path with bin appended, or false when it has bin
// in any Windows spelling. The user's entries stay as they are.
func userPath(current, bin string) (string, bool) {
	normalize := func(value string) string {
		value = strings.Trim(strings.TrimSpace(value), `"`)
		return strings.ToLower(strings.TrimRight(strings.ReplaceAll(value, "/", `\`), `\`))
	}
	for entry := range strings.SplitSeq(current, ";") {
		if normalize(entry) == normalize(bin) {
			return "", false
		}
	}
	if current == "" {
		return bin, true
	}
	return strings.TrimRight(current, ";") + ";" + bin, true
}

// windowsPath adds bin to the user's Path once, through PowerShell, and
// tells the running programs.
func windowsPath(ctx context.Context, m Machine, bin string) error {
	shell, err := m.LookPath("powershell.exe")
	if err != nil {
		return err
	}
	run := func(script string, env []string) ([]byte, error) {
		var stdout, stderr bytes.Buffer
		cmd := base.Command(ctx, shell, []string{"-NoProfile", "-NonInteractive", "-Command", script}, env, filepath.Dir(shell))
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			if _, exited := errors.AsType[interface {
				error
				ExitCode() int
			}](err); exited {
				return nil, errors.New(base.UTF8Lossy(stderr.Bytes()))
			}
			return nil, err
		}
		return stdout.Bytes(), nil
	}
	read, err := run("[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false); [Console]::Write([Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment').GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames))",
		append([]string{}, m.Env.Entries...))
	if err != nil {
		return err
	}
	updated, changed := userPath(string(read), bin)
	if !changed {
		return nil
	}
	if _, err := run("$key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment'); $kind = if ($key.GetValueNames() -contains 'Path') { $key.GetValueKind('Path') } else { [Microsoft.Win32.RegistryValueKind]::ExpandString }; $key.SetValue('Path', $env:GUILDBOTICS_INSTALL_PATH, $kind)",
		append(slices.Clone(m.Env.Entries), "GUILDBOTICS_INSTALL_PATH="+updated)); err != nil {
		return err
	}
	// Receivers reread the user's environment for new processes.
	broadcastEnvironment()
	return nil
}

// cleanup is what the client's install removes of the Desktop's records,
// never the user's workspace: directories, and keychain items as service
// and account.
type cleanup struct {
	language    string
	directories []string
	credentials [][2]string
}

// discoverCleanup lists the Desktop's records of the machine root and the
// identity root, refusing any that would take the machine's own CLI or data.
func discoverCleanup(machine, identity, language string) (*cleanup, error) {
	plan := &cleanup{language: language}
	registered, err := workspace.Registered(filepath.Join(machine, "data"))
	if err != nil {
		return nil, err
	}
	for _, root := range registered {
		if err := plan.directory(filepath.Join(root, ".guildbotics")); err != nil {
			return nil, err
		}
	}
	if err := plan.directory(identity); err != nil {
		return nil, err
	}
	// This key encrypts only the Desktop's local secret copies.
	if len(plan.directories) > 0 {
		plan.credentials = append(plan.credentials, [2]string{"GuildBotics", "agent-environment-credentials"})
	}
	machine, err = base.Canonicalize(machine)
	if err != nil {
		return nil, err
	}
	for _, directory := range plan.directories {
		for _, retained := range []string{machine, filepath.Join(machine, "bin"), filepath.Join(machine, "data")} {
			if rel, err := filepath.Rel(directory, retained); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, plan.invalid()
			}
		}
	}
	return plan, nil
}

func (c *cleanup) invalid() error {
	return errors.New(base.T(c.language, "cli.install.cleanup_invalid"))
}

func (c *cleanup) directory(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.IsDir() || info.Mode()&fs.ModeSymlink != 0:
		return c.invalid()
	}
	path, err = base.Canonicalize(path)
	if err != nil || slices.Contains(c.directories, path) {
		return err
	}
	// Legacy Desktop stores names in config and their keychain namespace locally.
	records := path
	if info, err := os.Stat(filepath.Join(path, ".guildbotics")); err == nil && info.IsDir() {
		records = filepath.Join(path, ".guildbotics")
	}
	local := filepath.Join(records, "local", "secrets.json")
	if info, err := os.Stat(local); err == nil && info.Mode().IsRegular() {
		data, err := os.ReadFile(local)
		if err != nil {
			return err
		}
		var stored map[string]any
		if err := json.Unmarshal(data, &stored); err != nil {
			return err
		}
		id, _ := stored["store_id"].(string)
		if _, err := hex.DecodeString(id); err != nil || len(id) != 32 {
			return c.invalid()
		}
		if info, err := os.Stat(filepath.Join(records, "config", "secrets.yml")); err == nil && info.Mode().IsRegular() {
			names, err := config.ReadSecretIndex(filepath.Join(records, "config"))
			if err != nil {
				return err
			}
			for _, name := range names {
				c.credentials = append(c.credentials, [2]string{"GuildBotics/" + id, name})
			}
		}
	}
	c.directories = append(c.directories, path)
	return nil
}

// apply deletes the keychain items, then the directories, deepest first.
// The indexes stay until the keychain deletion succeeds, so a retry has
// the same plan.
func (c *cleanup) apply(remove func(service, account string) error) error {
	for _, credential := range c.credentials {
		if err := remove(credential[0], credential[1]); err != nil {
			return err
		}
	}
	directories := slices.Clone(c.directories)
	depth := func(path string) int { return len(strings.Split(filepath.Clean(path), string(filepath.Separator))) }
	slices.SortStableFunc(directories, func(a, b string) int { return depth(b) - depth(a) })
	for _, directory := range directories {
		info, err := os.Lstat(directory)
		if err != nil {
			return err
		}
		resolved, err := base.Canonicalize(directory)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 || resolved != directory {
			return c.invalid()
		}
		if err := os.RemoveAll(directory); err != nil {
			return err
		}
	}
	return nil
}
