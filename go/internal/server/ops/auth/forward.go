package auth

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SSH locates the machine-wide OpenSSH installation. Only Windows uses
// ProgramData and records the owning Hub instance in each port directory.
type SSH struct{ ProgramData, Instance string }

// ForwardListener is reachable only on the Hub itself. In particular sshd
// never permits forwarding to this port. The helper's private HTTP header
// also prevents browser forms from submitting enrollment requests.
func (a *Auth) ForwardListener(port int, ssh SSH) (func(), error) {
	dir := "/etc/guildbotics-forward/" + strconv.Itoa(port)
	keys, command := dir+"/keys", dir+"/apply"
	if ssh.ProgramData != "" {
		dir = filepath.Join(ssh.ProgramData, "guildbotics-forward", strconv.Itoa(port))
		marker, err := os.ReadFile(filepath.Join(dir, "managed"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		instance, _, ok := strings.Cut(string(marker), "\n")
		if !ok || instance != ssh.Instance {
			return func() {}, nil
		}
		// The Windows helper supplies its own executable path and shell quoting.
		keys, command = filepath.Join(dir, "keys.exe"), "apply"
	}
	if _, err := os.Stat(keys); os.IsNotExist(err) {
		return func() {}, nil
	} else if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(1024+(port+32000)%64512))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: a.forward(strconv.Itoa(port), command), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: approvalLifetime + 10*time.Second, MaxHeaderBytes: 4096}
	go func() { _ = srv.Serve(listener) }()
	return func() { _ = srv.Close() }, nil
}

func (a *Auth) forward(port, command string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || r.Header.Get("X-GuildBotics-SSH") != "1" || r.Header.Get("Origin") != "" || r.URL.RawQuery != "" {
			w.WriteHeader(403)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 210))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		key, arg, _ := strings.Cut(string(data), " ")
		id, _, ok := KeyIdentity(key)
		if !ok {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/keys":
			if len(data) != len(key) {
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, a.AuthorizedKey(key, command, port))
		case "/watch":
			ch := a.watchForward(id, arg)
			if ch == nil {
				return
			}
			fmt.Fprintln(w, "active")
			if http.NewResponseController(w).Flush() != nil {
				return
			}
			select {
			case <-ch:
				fmt.Fprintln(w, "stop")
			case <-time.After(30 * time.Second):
				fmt.Fprintln(w, "renew")
			case <-r.Context().Done():
			}
		case "/apply":
			if arg == "leave" {
				if err := a.Detach(id); err != nil {
					w.WriteHeader(403)
					return
				}
				fmt.Fprintln(w, "left")
				return
			}
			name, ok := strings.CutPrefix(arg, "join ")
			if !ok {
				w.WriteHeader(400)
				return
			}
			code, result, err := a.Apply(key, name)
			if err != nil {
				w.WriteHeader(403)
				return
			}
			defer a.cancelRequest(code, result)
			fmt.Fprintln(w, code)
			if http.NewResponseController(w).Flush() != nil {
				return
			}
			select {
			case grant, ok := <-result:
				if ok {
					fmt.Fprintln(w, grant)
				}
			case <-r.Context().Done():
			case <-time.After(approvalLifetime):
			}
		default:
			w.WriteHeader(404)
		}
	})
}
func (a *Auth) cancelRequest(code string, result <-chan string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if req := a.requests[code]; req != nil && req.result == result {
		delete(a.requests, code)
		close(req.result)
	}
}

// Check and subscribe under the same lock as revocation, including on renewal.
func (a *Auth) watchForward(id, approval string) <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.records.Machines[id]
	if !ok || m.Detached || m.PausedAt != "" || approval != m.forwardID() {
		return nil
	}
	if a.forwards == nil {
		a.forwards = make(map[string]chan struct{})
	}
	if a.forwards[id] == nil {
		a.forwards[id] = make(chan struct{})
	}
	return a.forwards[id]
}
