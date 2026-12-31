package accept

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/servertest"
)

func TestWindowsSSHEnrollment(t *testing.T) {
	// Pick a free bridge, then derive its corresponding Hub port.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := (l.Addr().(*net.TCPAddr).Port - 1024 - 32000 + 64512) % 64512
	if port < 1024 {
		port += 64512
	}
	l.Close()
	ssh := auth.SSH{ProgramData: t.TempDir(), Instance: "copy"}
	dir := filepath.Join(ssh.ProgramData, "guildbotics-forward", strconv.Itoa(port))
	blob := []byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("a", 32))
	key := base64.StdEncoding.EncodeToString(blob)
	for name, value := range map[string]string{
		filepath.Join(dir, "keys.exe"):                                    "",
		filepath.Join(dir, "managed"):                                     "copy\nS-1-5-21-1",
		filepath.Join(ssh.ProgramData, "ssh", "ssh_host_ed25519_key.pub"): "ssh-ed25519 " + key + " host",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var now atomic.Int64
	f := servertest.New(t, servertest.Options{SSH: ssh, Now: func() time.Time { return time.Unix(1800000000+now.Load(), 0) }})
	const machines = api.Prefix + "/machines"
	sum := sha256.Sum256(blob)
	if f.Call(t, "GET", machines, nil).JSON(t)["fingerprint"] != "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]) {
		t.Fatal("missing Windows fingerprint")
	}
	start := func(opts auth.SSH) func() {
		stop, err := f.Auth.ForwardListener(port, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		return stop
	}
	other := ssh
	other.Instance = ""
	start(other)
	exe := "C:\\Program Files\\Hub\\keys.exe"
	command := forcedCommand(exe, "cmd.exe")
	if command != "\\\"C:/Program Files/Hub/keys.exe\\\"" || forcedCommand(exe, "pwsh.exe") != "& "+command {
		t.Fatal("shell quoting")
	}
	var approval string
	h := helper{port: port, command: command, startWatch: func(k, a string) bool { approval = a; return k == key }}
	keys := func(options string) {
		t.Helper()
		var out strings.Builder
		ok := h.keys(key, &out)
		want := ""
		if options != "" {
			want = options + ",command=\"" + command + " apply " + key + "\" ssh-ed25519 " + key + "\n"
		}
		if ok != (want != "") || out.String() != want {
			t.Fatalf("wrong permissions for %q", options)
		}
	}
	keys("")
	stop := start(ssh)
	keys("restrict")
	_, code, _ := auth.KeyIdentity(key)
	post := func(action, id string, roles []string) int {
		return f.Call(t, "POST", machines, map[string]any{"action": action, "id": id, "roles": roles}, "Content-Type", "application/json").Status
	}
	join := func(action string, roles ...string) string {
		t.Helper()
		r, w := io.Pipe()
		defer r.Close()
		go func() { defer w.Close(); h.apply(key, "join laptop", w) }()
		lines := bufio.NewScanner(r)
		if !lines.Scan() || lines.Text() != code {
			t.Fatal("no approval code")
		}
		want := 200
		if action == "expire" {
			now.Add(301)
			action = "approve"
			want = 422
		}
		if got := post(action, code, roles); got != want {
			t.Fatalf("%s status %d", action, got)
		}
		if action == "reject" || want == 422 {
			if lines.Scan() {
				t.Fatal("unexpected grant")
			}
			keys("restrict")
			return ""
		}
		if !lines.Scan() {
			t.Fatal("no grant")
		}
		response := f.Do(t, f.Request(t, "POST", machines+"/exchange", map[string]string{"code": lines.Text()}, "Content-Type", "application/json"))
		if response.Status != 201 || lines.Scan() {
			t.Fatal("exchange", response.Status)
		}
		token, _ := response.JSON(t)["token"].(string)
		if token == "" {
			t.Fatal("no credential")
		}
		return token
	}
	join("reject")
	join("expire", "owner")
	owner := join("approve", "owner", "member", "backup")
	approved := fmt.Sprintf("restrict,port-forwarding,permitopen=\"127.0.0.1:%d\"", port)
	keys(approved)
	if approval == "" {
		t.Fatal("no watch")
	}
	old := approval
	join("approve", "member")
	if h.renew(key, old) || f.Do(t, f.Request(t, "GET", machines, nil, "Authorization", "Bearer "+owner)).Status != 401 {
		t.Fatal("owner access survived role removal")
	}
	keys(approved)
	if approval == old {
		t.Fatal("watch generation reused")
	}
	var out strings.Builder
	if !h.apply(key, "leave", &out) || out.String() != "left\n" || h.renew(key, approval) {
		t.Fatal("leave failed")
	}
	keys("")
	// A disconnected machine must rejoin with a new key.
	key = base64.StdEncoding.EncodeToString(append(blob[:19], []byte(strings.Repeat("b", 32))...))
	id, code, _ := auth.KeyIdentity(key)
	join("approve", "member")
	keys(approved)
	if post("disconnect", id, nil) != 200 || h.renew(key, approval) {
		t.Fatal("disconnect failed")
	}
	keys("")
	if h.apply(key, "join again", io.Discard) {
		t.Fatal("detached key accepted")
	}
	stop()
	keys("")
}
