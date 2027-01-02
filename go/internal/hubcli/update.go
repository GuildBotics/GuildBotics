//lint:file-ignore ST1005 Preserve operator-facing errors from the existing Hub update command.

package hubcli

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/hubtask"
)

const schemaSource = "go/internal/branvil/store/schema.go"

var agentSettings = []string{"GUILDBOTICS_HOME", "GUILDBOTICS_CODE_HOST_DATA_DIR", "GUILDBOTICS_SERVER_PORT", "GUILDBOTICS_IDENTITY_ROOT"}

type updateState struct {
	Finished string                `json:"finished_request,omitzero"`
	Request  string                `json:"request,omitzero"`
	Check    *base.HubCheck        `json:"check,omitzero"`
	Attempt  string                `json:"attempt,omitzero"`
	Result   string                `json:"result,omitzero"`
	Status   *base.HubUpdateStatus `json:"status,omitzero"`
	Failure  *base.HubUpdateStatus `json:"update_failure,omitzero"`
	Cleanup  *updateCleanup        `json:"snapshotCleanup,omitzero"`
	Pending  map[string]string     `json:"pendingNotices,omitempty"`
	// Asked are the pending notices that the Hub may have sent already.
	Asked map[string]bool `json:"askedNotices,omitempty"`
	// Unstored are the notices that were delivered while no Hub ran to keep them.
	Unstored map[string]string  `json:"unstoredNotices,omitempty"`
	Notified []string           `json:"notified,omitempty"`
	Blockers map[string]episode `json:"blockers,omitempty"`
}

type updateCleanup struct {
	SHA       string `json:"sha"`
	Workspace string `json:"workspace"`
}

type episode struct {
	Identity string `json:"identity"`
	Key      string `json:"key"`
	Since    int64  `json:"since"`
}

type hubUpdater struct {
	required map[string]bool
	cliEntry
	checkout, instance, dir, current, marker string
	shell, gitExe                            string
	wait                                     time.Duration
	settings                                 map[string]*string
	state                                    updateState
}

func updateSeconds(variable string, fallback uint64) (time.Duration, error) {
	seconds := fallback
	if raw, found := os.LookupEnv(variable); found {
		var err error
		seconds, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, err
		}
	}
	if seconds == 0 {
		return 0, errors.New("Update intervals must be positive.")
	}
	return time.Duration(min(seconds, uint64((1<<63-1)/time.Second))) * time.Second, nil
}

func (e cliEntry) hubAutoUpdate(ctx context.Context, checkout string, once bool) error {
	interval, err := updateSeconds("GUILDBOTICS_HUB_UPDATE_INTERVAL", 300)
	if err != nil {
		return err
	}
	wait, err := updateSeconds("GUILDBOTICS_HUB_WAIT_NOTICE", 3600)
	if err != nil {
		return err
	}
	home := base.UserHome(os.LookupEnv)
	if home == "" {
		return errors.New(base.UserHomeEnv() + " is not set")
	}
	home, err = base.Canonicalize(home)
	if err != nil {
		return err
	}
	checkout, err = base.Canonicalize(checkout)
	if err != nil {
		return err
	}
	instance := os.Getenv("GUILDBOTICS_HUB_INSTANCE")
	// Task Scheduler need not have Git Bash on PATH.
	platform := "Windows"
	if runtime.GOOS != "windows" {
		out, err := exec.CommandContext(ctx, "uname", "-s").Output()
		if err != nil {
			return err
		}
		platform = strings.TrimSpace(string(out))
	}
	if strings.HasPrefix(platform, "MINGW") || strings.HasPrefix(platform, "MSYS") {
		platform = "Windows"
	}
	if platform == "Windows" {
		home = os.Getenv("USERPROFILE")
		checkout = base.DisplayPath(checkout)
	}
	dir, current, marker := base.HubBuilds(strings.ToLower(platform), home, os.Getenv("XDG_STATE_HOME"), instance)
	updater := &hubUpdater{cliEntry: e, checkout: checkout, instance: instance, dir: dir,
		current: current, marker: marker,
		shell: "sh", gitExe: "git", wait: wait, settings: make(map[string]*string)}
	content, found, err := base.ReadHostFileIfPresent(filepath.Join(dir, base.HubUpdateStateFile))
	if err != nil {
		return err
	}
	if found {
		if err := json.Unmarshal(content, &updater.state); err != nil {
			return err
		}
	}
	if updater.state.Pending == nil {
		updater.state.Pending = make(map[string]string)
	}
	if updater.state.Blockers == nil {
		updater.state.Blockers = make(map[string]episode)
	}
	// The server starting alongside refuses Git requests until Branvil is
	// ready, so the preflight wait counts from this start.
	if current, found := updater.state.Blockers["preflight"]; found {
		current.Since = time.Now().UnixMilli()
		updater.state.Blockers["preflight"] = current
	}
	label := "local.guildbotics"
	if instance != "" {
		label += "." + instance
	}
	if platform == "Windows" {
		settings, err := hubtask.Read(dir)
		if err != nil {
			return err
		}
		updater.shell, updater.gitExe = settings.Shell, settings.Git
		for name, value := range settings.Env {
			if value == "" {
				updater.settings[name] = nil
			} else {
				updater.settings[name] = &value
			}
		}
	} else if platform == "Linux" {
		config := cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"))
		if err := updater.readUnit(filepath.Join(config, "systemd", "user", label+".service")); err != nil {
			return err
		}
	} else {
		plist := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
		for i, name := range agentSettings {
			value, err := updater.command(ctx, "plutil", "", "", "-extract", "EnvironmentVariables."+name, "raw", "-o", "-", plist)
			if err != nil {
				if i < 2 {
					return err
				}
				updater.settings[name] = nil
			} else {
				updater.settings[name] = &value
			}
		}
	}
	for {
		before, _ := base.ReadHubPreferences(dir)
		updater.tick(ctx)
		if once {
			return nil
		}
		source, err := updater.activeSource(ctx)
		if err == nil && filepath.Base(source) != filepath.Base(base.SourceRoot()) {
			return nil
		}
		// Notice owner requests promptly without polling GitHub more often.
		deadline := time.Now().Add(interval)
		for {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(remaining, 2*time.Second)):
			}
			if current, err := base.ReadHubPreferences(dir); err == nil && current != before {
				break
			}
		}
	}
}

// Read just the quoted assignments emitted by hub-server.sh.
func (h *hubUpdater) readUnit(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	values := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		quoted, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment=")
		if !ok {
			continue
		}
		pair, err := strconv.Unquote(quoted)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		name, value, _ := strings.Cut(pair, "=")
		values[name] = strings.ReplaceAll(value, "%%", "%")
	}
	for _, name := range slices.Concat(agentSettings, []string{"LANG", "PATH", "GUILDBOTICS_HUB_STORAGE"}) {
		value := values[name]
		if value == "" {
			switch name {
			case "GUILDBOTICS_SERVER_PORT", "GUILDBOTICS_IDENTITY_ROOT", "GUILDBOTICS_HUB_STORAGE":
				h.settings[name] = nil
			default:
				return errors.New(base.T(h.language, "cli.server.hub_unit_missing", "path", path, "name", name))
			}
		} else {
			h.settings[name] = &value
		}
	}
	return nil
}

func (h *hubUpdater) command(ctx context.Context, program, input, waiting string, args ...string) (string, error) {
	exe := program
	if program == "git" {
		exe = h.gitExe
	}
	command := exec.CommandContext(ctx, exe, args...)
	command.Dir = h.checkout
	command.Env = slices.DeleteFunc(os.Environ(), func(value string) bool {
		name, _, _ := strings.Cut(value, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		_, found := h.settings[name]
		return found
	})
	for name, value := range h.settings {
		if value != nil {
			command.Env = append(command.Env, name+"="+*value)
		}
	}
	command.Stdin = strings.NewReader(input)
	if program != "git" && program != "plutil" {
		// Windows opens the log for appending only, which Git Bash cannot
		// write to. Hide the file, so that the output goes through a pipe.
		command.Stderr = struct{ io.Writer }{h.stderr}
	}
	var result []byte
	var err error
	if waiting == "" {
		result, err = command.Output()
	} else {
		done := make(chan struct{})
		go func() {
			result, err = command.Output()
			close(done)
		}()
		timer := time.NewTimer(h.wait)
		select {
		case <-done:
		case <-timer.C:
			h.notice(ctx, waiting, "waiting", base.T(h.language, "cli.server.update_waiting"), base.T(h.language, "cli.server.update_waiting_next"), "")
			<-done
		}
		timer.Stop()
	}
	if failure, ok := errors.AsType[*exec.ExitError](err); ok {
		key := "cli.server.update_exited"
		if failure.ExitCode() < 0 {
			key = "cli.server.update_killed"
		}
		err = errors.New(base.T(h.language, key, "command", filepath.Base(program)+" "+args[0], "code", strconv.Itoa(failure.ExitCode())))
	}
	return strings.TrimSpace(string(result)), err
}

func (h *hubUpdater) git(ctx context.Context, args ...string) (string, error) {
	return h.command(ctx, "git", "", "", args...)
}

func (h *hubUpdater) cli(ctx context.Context, value any, args ...string) error {
	result, err := h.command(ctx, h.current, "", "", args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(result), value); err != nil {
		return base.ResponseDecodeError("", "GuildBotics "+strings.Join(args, " "), err)
	}
	return nil
}

func (h *hubUpdater) activeSource(ctx context.Context) (string, error) {
	return h.command(ctx, h.current, "", "", "server", "hub-probe", "--source")
}

func (h *hubUpdater) save(state updateState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return base.AtomicWriteMode(filepath.Join(h.dir, base.HubUpdateStateFile), raw, 0o600)
}

func (h *hubUpdater) persist() {
	if err := h.save(h.state); err != nil {
		fmt.Fprintln(h.stderr, err)
	}
}

func (h *hubUpdater) setState(state updateState) error {
	if err := h.save(state); err != nil {
		return err
	}
	h.state = state
	return nil
}

// ownerLanguage is the language the owner chose on the screens of the Hub this
// updater maintains.
func (h *hubUpdater) ownerLanguage() (string, error) {
	env := func(name string) (string, bool) {
		if value, set := h.settings[name]; set {
			if value == nil {
				return "", false
			}
			return *value, true
		}
		return os.LookupEnv(name)
	}
	data, err := base.DataDir(env)
	if err != nil {
		return "en", err
	}
	dir, err := codeHostDirectory(env, data)
	if err != nil {
		return "en", err
	}
	return branvil.Layout(dir).OwnerLanguage()
}

func (h *hubUpdater) notice(ctx context.Context, sha, stage, reason, next, key string) {
	if key == "" {
		key = sha + ":" + stage
	}
	if slices.Contains(h.state.Notified, key) {
		return
	}
	label := ""
	if h.instance != "" {
		label = fmt.Sprintf(" copy %[1]s (GUILDBOTICS_HUB_INSTANCE=%[1]s)", h.instance)
	}
	if sha != "" {
		label += " " + sha
	}
	title := "cli.server.update_title_stopped"
	switch {
	case stage == "waiting":
		title = "cli.server.update_title_waiting"
	case stage == "snapshot":
		title = "cli.server.update_title_snapshot"
	case h.state.Status != nil && h.state.Status.Kind == "manual":
		title = "cli.server.update_title_manual"
	}
	message := base.T(h.language, title) + "\n" + base.T(h.language, "cli.server.update_notice", "label", label, "stage", stage, "reason", reason, "next", next)
	fmt.Fprintf(h.stderr, "%s %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), message)
	// The Hub may have kept the waiting one already.
	if _, waiting := h.state.Pending[key]; !waiting {
		h.state.Pending[key] = message
		h.persist()
	}
	h.deliver(ctx, key, h.state.Pending[key])
}

func (h *hubUpdater) deliver(ctx context.Context, key, message string) {
	var options []string
	if h.state.Asked[key] {
		options = []string{"--asked"}
	} else {
		// Recorded first, in case this process ends before the answer.
		if h.state.Asked == nil {
			h.state.Asked = make(map[string]bool)
		}
		h.state.Asked[key] = true
		h.persist()
	}
	result, err := h.hubNotify(ctx, key, message, options...)
	if !result.Asked {
		delete(h.state.Asked, key)
	}
	if err != nil {
		fmt.Fprintln(h.stderr, err)
		h.persist()
		return
	}
	h.state.Notified = append(h.state.Notified, key)
	delete(h.state.Pending, key)
	if !result.Stored {
		if h.state.Unstored == nil {
			h.state.Unstored = make(map[string]string)
		}
		h.state.Unstored[key] = message
	}
	h.persist()
}

// hubNotify reports what became of the notice. Of a command that ended without
// saying so, the Hub may have sent it.
func (h *hubUpdater) hubNotify(ctx context.Context, key, message string, options ...string) (hubNotifyResult, error) {
	output, err := h.command(ctx, h.current, message, "", append([]string{"server", "hub-notify", "--key", key}, options...)...)
	var result hubNotifyResult
	if decodeErr := json.Unmarshal([]byte(output), &result); decodeErr != nil {
		if err == nil {
			err = base.ResponseDecodeError("", "GuildBotics server hub-notify", decodeErr)
		}
		return hubNotifyResult{Asked: true}, err
	}
	return result, err
}

// storeDelivered has the Hub, once it runs, keep what the webhook has already.
func (h *hubUpdater) storeDelivered(ctx context.Context) {
	for key, message := range maps.Clone(h.state.Unstored) {
		if _, err := h.hubNotify(ctx, key, message, "--sent"); err != nil {
			fmt.Fprintln(h.stderr, err)
			return
		}
		delete(h.state.Unstored, key)
		h.persist()
	}
}

func (h *hubUpdater) fail(ctx context.Context, sha, stage, reason, next, key string) {
	state := h.state
	display := stage
	if stage == "migration" {
		display = "requirements"
	}
	failure := &base.HubUpdateStatus{Kind: "failed", Failure: &base.HubUpdateFailure{
		SHA: sha, Stage: display, Reason: reason, Next: next,
	}}
	if stage == "update" {
		state.Finished = state.Request
		state.Failure, state.Status = failure, nil
	} else {
		state.Status = failure
	}
	if err := h.setState(state); err != nil {
		fmt.Fprintln(h.stderr, err)
	}
	h.notice(ctx, sha, stage, reason, next, key)
}

func (h *hubUpdater) clearBlocker(stage string) {
	if _, found := h.state.Blockers[stage]; found {
		delete(h.state.Blockers, stage)
		h.persist()
	}
}

func (h *hubUpdater) blocker(ctx context.Context, sha, stage, reason, next, identity string, delay time.Duration) {
	if identity == "" {
		identity = reason
	}
	current := h.state.Blockers[stage]
	now := time.Now()
	if current.Identity != identity {
		current = episode{Identity: identity, Key: stage + "-" + strconv.FormatInt(now.UnixMilli(), 10), Since: now.UnixMilli()}
		h.state.Blockers[stage] = current
		h.persist()
	}
	if now.Sub(time.UnixMilli(current.Since)) >= delay {
		if stage == "snapshot" {
			h.notice(ctx, sha, stage, reason, next, current.Key)
		} else {
			h.fail(ctx, sha, stage, reason, next, current.Key)
		}
	}
}

func (h *hubUpdater) guildbotics() string {
	words := []string{"env"}
	for _, name := range agentSettings {
		if h.settings[name] == nil {
			words = append(words, "-u", name)
		}
	}
	for _, name := range agentSettings {
		if value := h.settings[name]; value != nil {
			words = append(words, name+"="+base.ShellJoin(base.GitPath(*value)))
		}
	}
	return strings.Join(append(words, base.ShellJoin(base.GitPath(h.current))), " ")
}

func (h *hubUpdater) script() string {
	setting := "-u GUILDBOTICS_HUB_INSTANCE"
	if h.instance != "" {
		setting = "GUILDBOTICS_HUB_INSTANCE=" + base.ShellJoin(h.instance)
	}
	return "env " + setting + " " + base.ShellJoin(base.GitPath(filepath.Join(h.checkout, "scripts", "hub-server.sh")))
}

type serviceState struct {
	Server  bool  `json:"server_running"`
	Running *bool `json:"running"`
}

func (h *hubUpdater) restoreService(ctx context.Context) error {
	path := filepath.Join(h.dir, "service-before")
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return err
	}
	var before struct {
		Running *bool `json:"service_running"`
	}
	if err := base.DecodeJSON(raw, &before); err != nil {
		return base.RecordDecodeError("", path, err)
	}
	if before.Running == nil {
		return errors.New("Invalid previous service state")
	}
	var active serviceState
	if err := h.cli(ctx, &active, "service", "status"); err != nil {
		return err
	}
	if !active.Server || active.Running == nil {
		return errors.New(base.T(h.language, "cli.server.update_resume"))
	}
	if *before.Running != *active.Running {
		action := "stop"
		if *before.Running {
			action = "start"
		}
		if _, err := h.command(ctx, h.current, "", "", "service", action); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

func schemaVersion(source, name string) (uint64, error) {
	prefix := "const " + name + " = "
	var version uint64
	found := false
	for line := range strings.SplitSeq(source, "\n") {
		if text, ok := strings.CutPrefix(line, prefix); ok {
			if found {
				return 0, errors.New("Storage schema version is declared more than once")
			}
			var err error
			version, err = strconv.ParseUint(text, 10, 64)
			if err != nil {
				return 0, err
			}
			found = true
		}
	}
	if !found {
		return 0, errors.New("Storage schema version missing")
	}
	return version, nil
}

func (h *hubUpdater) declarationAt(ctx context.Context, sha string) (migrationDeclaration, error) {
	names, err := h.git(ctx, "ls-tree", "--name-only", sha, "--", "hub-update.json")
	if err != nil || names == "" {
		return migrationDeclaration{}, err
	}
	text, err := h.git(ctx, "show", sha+":hub-update.json")
	if err != nil {
		return migrationDeclaration{}, err
	}
	return parseMigration([]byte(text))
}

func (h *hubUpdater) manualUpdate(ctx context.Context, running string, installed uint64, release branvil.HubRelease) (*base.HubManualUpdate, error) {
	required, err := h.declarationAt(ctx, release.SHA)
	if err != nil || required.Version <= installed {
		return nil, err
	}
	if applies, err := h.includes(ctx, release.SHA, running); err != nil || !applies {
		if err == nil {
			err = errors.New("Running build is outside the release history")
		}
		return nil, err
	}
	commits, err := h.git(ctx, "log", "--first-parent", "--reverse", "--format=%H", running+".."+release.SHA, "--", "hub-update.json")
	if err != nil {
		return nil, err
	}
	manual := &base.HubManualUpdate{SHA: release.SHA, Release: release.Name}
	for _, commit := range strings.Fields(commits) {
		declaration, err := h.declarationAt(ctx, commit)
		if err != nil {
			return nil, err
		}
		if declaration.Version > installed {
			step := base.HubManualStep{Version: declaration.Version, Ticket: *declaration.Ticket}
			if h.state.Check != nil || strings.Contains(step.Ticket, "/hub-updates/") {
				step.Document, err = h.git(ctx, "show", fmt.Sprintf("%s:hub-updates/%d.md", release.SHA, step.Version))
				if err != nil || step.Document == "" {
					return nil, errInvalidRelease
				}
			}
			manual.Steps = append(manual.Steps, step)
			installed = declaration.Version
		}
	}
	if installed != required.Version {
		return nil, errors.New("Inconsistent manual update version history")
	}
	return manual, nil
}

func validCommit(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 40 && err == nil
}

func (h *hubUpdater) includes(ctx context.Context, revision, commit string) (bool, error) {
	if !validCommit(revision) || !validCommit(commit) {
		return false, errors.New("Invalid build revision")
	}
	result, err := h.git(ctx, "rev-list", "--max-count=1", commit, "--not", revision)
	return result == "", err
}

func (h *hubUpdater) reconcile(ctx context.Context, running string) (string, error) {
	state := h.state
	if state.Attempt == "" || state.Result != "updating" && state.Result != "failed" {
		return "", nil
	}
	if !validCommit(state.Attempt) {
		return "", errors.New("Invalid recorded attempt")
	}
	objectType, err := h.command(ctx, "git", state.Attempt+"\n", "", "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return "", err
	}
	if objectType == "commit" {
		applied, err := h.includes(ctx, running, state.Attempt)
		if err != nil {
			return "", err
		}
		if !applied {
			if state.Result == "updating" {
				return state.Attempt, nil
			}
			return "", nil
		}
		state.Result, state.Attempt = "", ""
	}
	state.Failure = nil
	return "", h.setState(state)
}

func (h *hubUpdater) tick(ctx context.Context) {
	sha, stage := "", "preflight"
	// Every sentence of the updater is for the owner.
	language, err := h.ownerLanguage()
	if err != nil {
		fmt.Fprintln(h.stderr, err)
	}
	h.language = language
	for key, message := range maps.Clone(h.state.Pending) {
		h.deliver(ctx, key, message)
	}
	h.storeDelivered(ctx)
	if err := h.inspect(ctx, &sha, &stage); err != nil {
		// The check records connectivity separately. Keep downloaded
		// instructions readable and confirmable during an outage.
		if stage == "releases" && h.state.Check != nil && h.state.Status != nil && h.state.Status.Manual != nil {
			return
		}
		// The running build keeps serving, so a preflight failure is
		// reported only once it outlasts transient refusals.
		delay := time.Duration(0)
		if stage == "preflight" || (stage == "releases" && h.state.Check != nil) {
			delay = h.wait
		}
		h.blocker(ctx, sha, stage, err.Error(), base.T(h.language, "cli.server.update_inspect"), "", delay)
	}
}

func (h *hubUpdater) blockedFile(ctx context.Context, sha, stage, pathname, reason, next string, delay time.Duration) (bool, error) {
	info, err := os.Stat(pathname)
	if errors.Is(err, fs.ErrNotExist) {
		h.clearBlocker(stage)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	h.blocker(ctx, sha, stage, reason, next, fileEpisode(info), delay)
	return true, nil
}

func (h *hubUpdater) reportInterrupted(ctx context.Context, sha string) {
	h.state.Result = "failed"
	h.fail(ctx, sha, "update", base.T(h.language, "cli.server.update_unfinished"),
		base.T(h.language, "cli.server.update_unfinished_next", "command", h.script()+" recover"), "")
}
