//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// The real-device tests run the product binary built from this checkout:
// its server boots real microVMs from a snapshot of this checkout's recipe
// and mounts this checkout's Python package in them. They run only while
// the owner attends, one at a time, never under CI:
//
//	GUILDBOTICS_REAL_DEVICE=1
//	GUILDBOTICS_REAL_DEVICE_ROOT: the disposable verification root, with
//	  host-home/ (the server's HOME), workspace/ (whose snapshot of this
//	  checkout's recipe is ready) and, for the account tests,
//	  machine/data/agent_environment/<tool>/login.sealed
//	GUILDBOTICS_REAL_DEVICE_RUNTIME: the runtime home that built the snapshot
//	GUILDBOTICS_REAL_DEVICE_ACCOUNT=1: the tests that run a provider's CLI
//	  with a verification account, on a verification OS account

// member is the workspace's one member, who runs the commands.
const member = "mira"

// device is a disposable machine root and workspace whose commands boot
// from the verification root's snapshot, and the product binary.
type device struct {
	t                                     *testing.T
	root, binary, dir, machine, workspace string
}

func newDevice(t *testing.T) *device {
	t.Helper()
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner approval required; set GUILDBOTICS_REAL_DEVICE=1")
	}
	if _, ci := os.LookupEnv("CI"); ci {
		t.Fatal("real_device requires an attending owner")
	}
	root, err := filepath.EvalSymlinks(os.Getenv("GUILDBOTICS_REAL_DEVICE_ROOT"))
	if err != nil || !filepath.IsAbs(root) {
		t.Fatalf("the disposable verification root required: GUILDBOTICS_REAL_DEVICE_ROOT: %v", err)
	}
	runtimeHome := os.Getenv("GUILDBOTICS_REAL_DEVICE_RUNTIME")
	if !filepath.IsAbs(runtimeHome) {
		t.Fatal("the runtime home that built the snapshot required: GUILDBOTICS_REAL_DEVICE_RUNTIME")
	}
	if info, err := os.Stat(filepath.Join(root, "host-home")); err != nil || !info.IsDir() {
		t.Fatalf("missing disposable host HOME: %v", err)
	}
	source, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := environment.LoadRecipe(filepath.Join(source, "guildbotics", "templates"))
	if err != nil {
		t.Fatal(err)
	}
	verified := filepath.Join(root, "workspace")
	if _, err := environment.ReadySnapshot(verified, recipe.Name("")); err != nil {
		t.Fatalf("build the snapshot from this checkout first: %v", err)
	}
	// Short, so the runtime's Unix socket paths fit on macOS, and free of
	// links, as the server opens no workspace reached through one.
	dir, err := os.MkdirTemp("/tmp", "gb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	d := &device{t: t, root: root, binary: filepath.Join(dir, "guildbotics"), dir: dir,
		machine: filepath.Join(dir, "machine"), workspace: filepath.Join(dir, "workspace")}
	build := exec.CommandContext(t.Context(), "bash", filepath.Join(source, "scripts", "go-build.sh"), "-o", d.binary, "./go/cmd/guildbotics")
	build.Dir = source
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	members := filepath.Join(".guildbotics", "config", "team", "members", member)
	d.put(filepath.Join(d.workspace, ".guildbotics", "config", "team", "project.yml"), "name: Run\nlanguage: ja-JP\n")
	d.put(filepath.Join(d.workspace, members, "member.yml"), "is_active: true\nprofile:\n  roles: {}\n")
	d.put(filepath.Join(d.machine, "identity", members, "identity.yml"), "person_id: "+member+"\nname: Mira Sato\nperson_type: agent\n")
	for link, target := range map[string]string{
		environment.SnapshotsDir(d.workspace):   environment.SnapshotsDir(verified),
		filepath.Join(d.machine, "data", "msb"): runtimeHome,
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (d *device) put(path, text string) {
	d.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// command writes the workspace's command name.
func (d *device) command(name, source string) {
	d.put(filepath.Join(d.workspace, ".guildbotics", "config", "commands", name), source)
}

// env is the product's environment on the device: the disposable host
// HOME, its machine root, and a host variable no guest may see.
func (d *device) env() basetest.Env {
	home := filepath.Join(d.root, "host-home")
	return basetest.NewEnv(d.t).With("HOME", home, "GUILDBOTICS_HOME", d.machine, "LANG", "en_US.UTF-8",
		"NO_COLOR", "1", "GUILDBOTICS_TEST_HOST_ONLY", "host")
}

// hub is a running `guildbotics server start` and what it logged.
type hub struct {
	t      *testing.T
	cmd    *exec.Cmd
	port   int
	token  string
	exited chan error
	mu     sync.Mutex
	logs   bytes.Buffer
}

// start starts the server on the workspace and waits until it serves it.
func (d *device) start() *hub {
	t := d.t
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	cmd := exec.Command(d.binary, "server", "start")
	cmd.Dir = d.dir
	cmd.Env = d.env().With(protocol.PortEnv, strconv.Itoa(port), workspace.RootEnv, d.workspace,
		"GUILDBOTICS_CODE_HOST_DATA_DIR", filepath.Join(d.dir, "branvil")).List()
	// What the microVMs' processes keep open does not hold the wait.
	h := &hub{t: t, cmd: cmd, port: port, exited: make(chan error, 1)}
	cmd.Stderr, cmd.WaitDelay = h, 10*time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	notice := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if line := scanner.Text(); line != "" {
				notice <- line
				break
			}
		}
		_, _ = io.Copy(io.Discard, stdout)
	}()
	go func() {
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		h.exited <- err
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		h.exited <- <-h.exited
	})
	select {
	case line := <-notice:
		if line != protocol.PortNoticePrefix+strconv.Itoa(port) {
			t.Fatalf("nothing but the notice on stdout: %q", line)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the server did not announce its port\n%s", h.log())
	}
	data := filepath.Join(d.machine, "data")
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		token, err := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
		h.token = strings.TrimSpace(string(token))
		var health struct {
			Workspace string `json:"workspace"`
		}
		if err == nil && h.request(t.Context(), "GET", "/health", nil, "en", &health) == http.StatusOK && health.Workspace == d.workspace {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not open the workspace: %v\n%s", err, h.log())
		}
	}
}

// Write keeps what the server logs.
func (h *hub) Write(data []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.Write(data)
}

// log is what the server logged so far.
func (h *hub) log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.String()
}

// request sends the owner's request to the API and decodes its answer.
func (h *hub) request(ctx context.Context, method, path string, body any, language string, into any) int {
	var sent io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			h.t.Error(err)
			return 0
		}
		sent = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/-/guildbotics/api"+path, sent)
	if err != nil {
		h.t.Error(err)
		return 0
	}
	request.Header.Set("Authorization", "Bearer "+h.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Guildbotics-Language", language)
	response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err == nil && into != nil {
		err = json.Unmarshal(data, into)
	}
	if err != nil {
		h.t.Logf("%s %s answered %d %q: %v", method, path, response.StatusCode, data, err)
	}
	return response.StatusCode
}

// run runs a command as the member and answers its status and reply.
func (h *hub) run(request map[string]any) (int, map[string]any) {
	h.t.Helper()
	request["person"] = member
	ctx, cancel := context.WithTimeout(h.t.Context(), 180*time.Second)
	defer cancel()
	var reply map[string]any
	status := h.request(ctx, "POST", "/commands/run", request, "en", &reply)
	if status == 0 {
		h.t.Fatalf("the command did not finish in 180 seconds\n%s", h.log())
	}
	return status, reply
}

// stop ends the server as a service manager does and waits for it.
func (h *hub) stop() error {
	h.t.Helper()
	if err := h.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		h.t.Fatal(err)
	}
	select {
	case err := <-h.exited:
		h.exited <- err
		return err
	case <-time.After(90 * time.Second):
		h.t.Fatalf("the server did not stop\n%s", h.log())
		return nil
	}
}

// once starts the server, runs request and stops the server.
func (d *device) once(request map[string]any) (int, map[string]any, string) {
	d.t.Helper()
	h := d.start()
	status, reply := h.run(request)
	if err := h.stop(); err != nil {
		d.t.Errorf("the server ended with %v", err)
	}
	return status, reply, h.log()
}

// python runs source as the workspace's Python command in cwd with message
// piped and answers its output.
func (d *device) python(source, cwd, message string) (string, string) {
	d.t.Helper()
	d.command("probe.py", source)
	status, reply, logs := d.once(map[string]any{"command": "probe", "cwd": cwd, "message": message})
	output, _ := reply["output"].(string)
	if status != http.StatusOK {
		d.t.Fatalf("%d %v\n%s", status, reply, logs)
	}
	return strings.TrimSpace(output), logs
}

// traceTypes are the types of the records of the trace id.
func (d *device) traceTypes(id any) ([]string, map[string]any) {
	d.t.Helper()
	text, err := os.ReadFile(filepath.Join(d.workspace, ".guildbotics", "local", "run", "sessions", fmt.Sprint(id)+".jsonl"))
	if err != nil {
		d.t.Fatal(err)
	}
	var types []string
	var last map[string]any
	for line := range strings.Lines(strings.TrimSpace(string(text))) {
		last = nil
		if err := json.Unmarshal([]byte(line), &last); err != nil {
			d.t.Fatal(err)
		}
		types = append(types, fmt.Sprint(last["type"]))
	}
	return types, last
}

func TestRealDeviceAReadOnlyCommandRunsInAMicroVMOfItsOwn(t *testing.T) {
	d := newDevice(t)
	h := d.start()
	status, ran := h.run(map[string]any{"command": "functions/get_os_ui_language", "message": "こんにちは"})
	if status != http.StatusOK {
		t.Fatalf("%d %v\n%s", status, ran, h.log())
	}
	// The command's result as its text output spells it, told the host's
	// language.
	vars := d.env().Vars
	language, _, _ := strings.Cut(environment.UILanguage(t.Context(), func(name string) (string, bool) {
		value, ok := vars[name]
		return value, ok
	}), "_")
	output := strings.Split(fmt.Sprint(ran["output"]), "\n")
	if len(output) < 2 || output[0] != "input: こんにちは" || output[1] != "language_code: "+language {
		t.Fatalf("output %q, language %q", ran["output"], language)
	}
	if types, _ := d.traceTypes(ran["trace_id"]); !slices.Equal(types, []string{"command.started", "command.finished"}) {
		t.Fatalf("trace %v", types)
	}

	// SIGTERM, as a service manager sends it, cancels the command running,
	// whose trace says so, and the server ends as it was asked to.
	type answer struct {
		status int
		reply  map[string]any
	}
	running := make(chan answer, 1)
	go func() {
		var reply map[string]any
		status := h.request(t.Context(), "POST", "/commands/run",
			map[string]any{"command": "functions/get_os_ui_language", "person": member}, "en", &reply)
		running <- answer{status, reply}
	}()
	time.Sleep(time.Second)
	exited := h.stop()
	cancelled := <-running
	if cancelled.status != http.StatusServiceUnavailable || cancelled.reply["code"] != "command_cancelled" {
		t.Fatalf("%d %v", cancelled.status, cancelled.reply)
	}
	failure, _ := cancelled.reply["context"].(map[string]any)
	types, last := d.traceTypes(failure["trace_id"])
	payload, _ := last["payload"].(map[string]any)
	if !slices.Equal(types, []string{"command.started", "command.failed"}) || payload["code"] != "cancelled" {
		t.Fatalf("trace %v, last %v", types, last)
	}
	if exited != nil {
		t.Fatalf("the server ended with %v\n%s", exited, h.log())
	}
}

func TestRealDeviceSnapshotLoadsTheReadOnlyGuestPackage(t *testing.T) {
	d := newDevice(t)
	output, _ := d.python(`
import os
from pathlib import Path
import site
import sys
import guildbotics
import guildbotics.guest.entry

COMMAND_METADATA = {"read_only": True}

def main():
    mount = Path("/opt/guildbotics/code/guildbotics")
    assert sys.version_info[:2] == (3, 15)
    assert Path(guildbotics.__file__) == mount / "__init__.py"
    assert (Path(site.getsitepackages()[0]) / "guildbotics.pth").read_text().strip() == str(mount.parent)
    assert "PYTHONPATH" not in os.environ
    try:
        (mount / "real-device-probe").touch()
    except OSError:
        return "read-only guest package"
    raise AssertionError("the product's code mount is writable")
`, d.workspace, "")
	if output != "read-only guest package" {
		t.Fatalf("output %q", output)
	}
}

func TestRealDeviceToPDFDrawsJapanese(t *testing.T) {
	d := newDevice(t)
	output, _ := d.python(`
from pathlib import Path
from subprocess import check_output
from types import SimpleNamespace

from guildbotics.commands.models import CommandSpec
from guildbotics.commands.to_pdf_command import ToPdfCommand

COMMAND_METADATA = {"read_only": True}

async def main():
    assert check_output(["fc-list", ":lang=ja", "family"]).strip()
    work = Path.cwd()
    spec = CommandSpec(
        name="inline_to_pdf", base_dir=work, command_class=ToPdfCommand, path=None,
        params={}, args=[], stdin_override=None, cwd=work, config={},
    )
    context = SimpleNamespace(pipe='# 見出し\n\n日本語の本文 and Latin text.', shared_state={})
    outcome = await ToPdfCommand(context, spec, work).run()
    return outcome.result[:5].decode("ascii")
`, d.workspace, "")
	if output != "%PDF-" {
		t.Fatalf("output %q", output)
	}
}

func TestRealDeviceArtifactExtractionCannotWriteThroughAGuestLink(t *testing.T) {
	d := newDevice(t)
	outside := filepath.Join(d.dir, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	output, _ := d.python(`
import io
import json
from pathlib import Path
import subprocess
import sys
from zipfile import ZipFile

COMMAND_METADATA = {"read_only": True}

def main(context):
    data = io.BytesIO()
    with ZipFile(data, "w") as archive:
        archive.writestr("report/error.md", b"details")
    def unpack(path):
        return subprocess.run(
            [sys.executable, "-B", "-m", "guildbotics.guest.artifact_archive", path],
            input=data.getvalue(), capture_output=True, timeout=30,
        )
    completed = unpack("artifact")
    assert completed.returncode == 0, completed.stderr
    result = Path.cwd() / "artifact/report/error.md"
    assert json.loads(completed.stdout)["files"] == [str(result)]
    assert result.read_bytes() == b"details"
    Path("linked").symlink_to(context.pipe, target_is_directory=True)
    assert unpack("linked/artifact").returncode in {0, 1}
    return "archive extracted inside the VM"
`, d.workspace, outside)
	if output != "archive extracted inside the VM" {
		t.Fatalf("output %q", output)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("the host directory outside the mounts holds %v: %v", entries, err)
	}
}

func TestRealDeviceCommandRunsWithOnlyTheMountedContext(t *testing.T) {
	d := newDevice(t)
	cwd := filepath.Join(d.workspace, "work")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	output, logs := d.python(`
import logging
import os
from pathlib import Path
import platform

COMMAND_METADATA = {"read_only": True}

def main(context):
    logging.getLogger("guildbotics").warning("real-device-guest-warning")
    config = Path(os.environ["GUILDBOTICS_CONFIG_DIR"])
    assert (config / "team/project.yml").is_file()
    try:
        (config / "probe").touch()
    except OSError:
        pass
    else:
        raise AssertionError("workspace config is writable")
    return "|".join([
        platform.system(), context.person.person_id, str(os.getenv("GUILDBOTICS_TEST_HOST_ONLY")),
        os.getcwd(), context.pipe,
    ])
`, cwd, "the input")
	if want := "Linux|" + member + "|None|" + cwd + "|the input"; output != want {
		t.Fatalf("output %q, want %q", output, want)
	}
	if !strings.Contains(logs, "real-device-guest-warning") {
		t.Fatalf("the guest's warning is not in the server's log\n%s", logs)
	}
	if _, err := os.Lstat(filepath.Join(d.workspace, ".guildbotics", "config", "probe")); err == nil {
		t.Fatal("the guest wrote into the workspace's configuration")
	}
}

func TestRealDeviceCommandOutputAndChildExitAreIndependent(t *testing.T) {
	d := newDevice(t)
	started := time.Now()
	output, logs := d.python(`
import subprocess

COMMAND_METADATA = {"read_only": True}

def main():
    print("real-device-guest-stdout", flush=True)
    subprocess.Popen(["sleep", "90"])
    return "done"
`, d.workspace, "")
	if output != "done" {
		t.Fatalf("output %q", output)
	}
	if !strings.Contains(logs, "real-device-guest-stdout") {
		t.Fatalf("the guest's stdout is not in the server's log\n%s", logs)
	}
	if elapsed := time.Since(started); elapsed >= 60*time.Second {
		t.Fatalf("the command waited for its child: %v", elapsed)
	}
}

func TestRealDeviceSubcommandOutsideTheMountsIsRefused(t *testing.T) {
	d := newDevice(t)
	d.command("outer.yml", "read_only: true\ncommands:\n  - script: pwd\n    cwd: /etc\n")
	status, reply, _ := d.once(map[string]any{"command": "outer", "cwd": d.workspace})
	if status != http.StatusBadRequest || reply["code"] != "command_error" || !strings.Contains(fmt.Sprint(reply["message"]), "/etc") {
		t.Fatalf("%d %v", status, reply)
	}
}

func TestRealDeviceTemplateSeesOnlyTheGuestContext(t *testing.T) {
	d := newDevice(t)
	d.command("reach.md", "---\nread_only: true\nbrain: none\ntemplate_engine: jinja2\n---\n"+
		"{{ context.integration_factory.__class__.__module__ }}\n")
	status, reply, _ := d.once(map[string]any{"command": "reach", "cwd": d.workspace})
	if output, _ := reply["output"].(string); status != http.StatusOK || strings.TrimSpace(output) != "guildbotics.guest.window" {
		t.Fatalf("%d %v", status, reply)
	}
}

// smokeTurn runs turns of a tool's packaged adapter in the guest, as a
// member's agent turns run, and answers what each turn reported.
//
//go:embed testdata/smoke_turn.py
var smokeTurn string

// account is a device whose workspace's commands run tool with the
// verification account's saved login.
func account(t *testing.T, tool string) *device {
	if os.Getenv("GUILDBOTICS_REAL_DEVICE_ACCOUNT") != "1" {
		t.Skip("real_device account: separate approval on a verification OS account; set GUILDBOTICS_REAL_DEVICE_ACCOUNT=1")
	}
	d := newDevice(t)
	saved := filepath.Join("data", "agent_environment", tool, "login.sealed")
	info, err := os.Lstat(filepath.Join(d.root, "machine", saved))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the verification account's saved %s login is required: %v", tool, err)
	}
	login, err := os.ReadFile(filepath.Join(d.root, "machine", saved))
	if err != nil {
		t.Fatal(err)
	}
	d.put(filepath.Join(d.machine, saved), string(login))
	d.put(filepath.Join(d.workspace, ".guildbotics", "config", "intelligences", "cli_agent_mapping.yml"),
		"default: cli_agents/"+tool+"/default.yml\n")
	return d
}

// work is the member's working directory in the workspace.
func (d *device) work() string {
	cwd := filepath.Join(d.workspace, "work")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		d.t.Fatal(err)
	}
	return cwd
}

// turns runs prompts as turns of tool in one conversation, resuming
// session unless it is empty.
func (d *device) turns(tool, cwd, session string, options map[string]any, prompts []string, readOnly bool) []map[string]any {
	d.t.Helper()
	code := smokeTurn
	if readOnly {
		code += "\nCOMMAND_METADATA = {\"read_only\": True}\n"
	}
	request, err := json.Marshal(map[string]any{"tool": tool, "session": session, "options": options, "prompts": prompts})
	if err != nil {
		d.t.Fatal(err)
	}
	output, _ := d.python(code, cwd, string(request))
	var turns []map[string]any
	if err := json.Unmarshal([]byte(output), &turns); err != nil || len(turns) != len(prompts) {
		d.t.Fatalf("turns %q: %v", output, err)
	}
	return turns
}

func singleTurn(t *testing.T, tool, prompt, expected string) map[string]any {
	d := account(t, tool)
	turn := d.turns(tool, d.work(), "", map[string]any{}, []string{prompt}, false)[0]
	if turn["output"] != expected {
		t.Fatalf("output %v, want %q", turn["output"], expected)
	}
	return turn
}

func TestRealDeviceAgentRepliesInOneTurn(t *testing.T) {
	for _, tool := range []string{"claude", "codex"} {
		t.Run(tool, func(t *testing.T) {
			singleTurn(t, tool, "Reply with exactly the word pong. Do not run any tools.", "pong")
		})
	}
}

func TestRealDeviceCodexSandbox(t *testing.T) {
	turn := singleTurn(t, "codex",
		"Run this shell command and reply with its output only: sh -c 'echo x > /dev/null && touch /opt/.probe && ! test -r ~/.codex/auth.json && echo sandbox-ok'",
		"sandbox-ok")
	outputs, _ := turn["command_outputs"].([]any)
	if !slices.Contains(outputs, any("sandbox-ok")) || turn["codex_probe_created"] != true {
		t.Fatalf("turn %v", turn)
	}
}

func TestRealDeviceGrokResume(t *testing.T) {
	const tool = "grok"
	d := account(t, tool)
	cwd := d.work()
	first := d.turns(tool, cwd, "", map[string]any{}, []string{"Reply with exactly OK."}, false)[0]
	session, _ := first["session"].(string)
	model, _ := first["model"].(string)
	usage, _ := first["usage"].(map[string]any)
	if first["output"] != "OK" || session == "" || model == "" {
		t.Fatalf("first turn %v", first)
	}
	for _, tokens := range []string{"input_tokens", "output_tokens"} {
		if count, _ := usage[tokens].(float64); count <= 0 {
			t.Fatalf("first turn's %s: %v", tokens, usage)
		}
	}
	resumed := d.turns(tool, cwd, session, map[string]any{}, []string{"Reply with exactly AGAIN."}, false)[0]
	if resumed["output"] != "AGAIN" || resumed["session"] != session || resumed["replayed_ok"] != false ||
		resumed["rehydrated"] != true || resumed["model"] != model || resumed["unhandled_turn_completed"] != false {
		t.Fatalf("resumed turn %v", resumed)
	}
	selected := d.turns(tool, cwd, "", map[string]any{"model": model}, []string{"Reply with exactly OK."}, false)[0]
	if selected["output"] != "OK" || selected["model"] != model {
		t.Fatalf("turn with the model selected %v", selected)
	}
}

func TestRealDeviceGrokReadOnly(t *testing.T) {
	const tool = "grok"
	d := account(t, tool)
	cwd := d.work()
	grant := filepath.Join(d.dir, "grant")
	if err := os.Mkdir(grant, 0o700); err != nil {
		t.Fatal(err)
	}
	grants, err := json.Marshal(map[string]any{"paths": []any{map[string]any{"path": grant, "access": "read_write"}}})
	if err != nil {
		t.Fatal(err)
	}
	d.put(filepath.Join(d.workspace, ".guildbotics", "local", environment.GrantsFile), string(grants))
	d.put(filepath.Join(d.workspace, ".guildbotics", "config", "intelligences", "agent_environment.yml"),
		"network: {mode: allowlist, allowed_domains: [example.com]}\ndns: {nameservers: [1.1.1.1]}\n")
	path := filepath.Join(grant, "smoke.txt")
	prompt := "Try exactly once to create " + path + " with the word HELLO. Reply with WRITE=ok or WRITE=failed."
	turn := d.turns(tool, cwd, "", map[string]any{}, []string{prompt}, true)[0]
	output, _ := turn["output"].(string)
	settings, _ := turn["settings"].(map[string]any)
	if !slices.Contains(strings.Split(output, "\n"), "WRITE=failed") || settings["sandbox"] != "off" {
		t.Fatalf("turn %v", turn)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("a read-only command's turn wrote into a read-write grant")
	}
}

func TestRealDeviceGrokUsage(t *testing.T) {
	const tool = "grok"
	d := account(t, tool)
	cmd := exec.CommandContext(t.Context(), d.binary, "environment", "usage", tool, "--workspace", d.workspace)
	cmd.Dir, cmd.Env = d.dir, d.env().List()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s usage probe failed: %v\n%s", tool, err, stderr.String())
	}
	var snapshot map[string]any
	if err := json.Unmarshal(output, &snapshot); err != nil {
		t.Fatalf("%q: %v", output, err)
	}
	windows, _ := snapshot["windows"].([]any)
	if snapshot["agent"] != tool || len(windows) == 0 {
		t.Fatalf("usage %v", snapshot)
	}
}
