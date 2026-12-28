package toollogin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/vm"
)

// standInPrefix is how what a turn holds in place of a login's token begins.
const standInPrefix = "guildbotics-stand-in-"

// Loan holds one tool's mounted stand-ins and its per-command gateway.
type Loan struct {
	service *Service
	tool    Tool
	machine string
	root    string
	gateway *host.Gateway

	mu        sync.Mutex
	files     config.CredentialFiles
	signIn    []byte // of the login the turn began with, kept after its end
	deletion  string // the last one when the turn began, kept likewise
	refused   error
	refreshed bool
	group     *activeLoans
}

// OpenLoan prepares the command's gateway before the microVM opens its
// network. No credential is lent until Begin, and none while the person does
// not allow the tool on machine, which runs it.
func (s *Service) OpenLoan(workspace string, t Tool, lang, machine string, onDenied func(host.Route)) (*Loan, error) {
	if err := t.kept(); err != nil {
		return nil, err
	}
	broker := t.Provision.Broker
	var routes []host.Route
	for _, route := range broker.Routes {
		method, target, ok := strings.Cut(route, " ")
		if !ok {
			return nil, errLogin
		}
		routes = append(routes, host.Route{Method: method, Path: target})
	}
	var names []string
	if broker.TLS {
		names = []string{"host.microsandbox.internal"}
	}
	run := filepath.Join(s.Data, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp(run, "turn-")
	if err != nil {
		return nil, err
	}
	loan := &Loan{service: s, tool: t, machine: machine, root: root}
	gateway, err := host.OpenGateway(host.Policy{
		Provider: host.OpenAI, Origin: broker.Upstream, Routes: routes,
	}, func(ctx context.Context, rejected string) (string, error) {
		loan.mu.Lock()
		defer loan.mu.Unlock()
		return loan.access(ctx, workspace, lang, rejected)
	}, names, onDenied)
	if err != nil {
		os.RemoveAll(root)
		return nil, err
	}
	loan.gateway = gateway
	return loan, nil
}

// Port is the gateway port the command's VM reaches.
func (l *Loan) Port() uint16 { return l.gateway.Port }

// Mounts gives the runtime the stand-in directory and separate persisted
// tool files. The guest gets no mount of the encrypted vault or its parent.
func (l *Loan) Mounts(readOnly bool) ([]vm.Mount, error) {
	t := l.tool
	root := t.guestRoot(environment.GuestHome)
	mounts := []vm.Mount{{Host: l.root, Guest: root}}
	for _, entry := range t.Provision.Persisted {
		name := strings.TrimSuffix(entry, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
			return nil, errLogin
		}
		shared := filepath.Join(l.service.toolDir(t), t.Provision.Root, filepath.FromSlash(name))
		local := shared
		if readOnly {
			local = filepath.Join(l.service.toolDir(t), "read-only", t.Provision.Root, filepath.FromSlash(name))
		}
		if strings.HasSuffix(entry, "/") {
			if _, err := base.HostDirectory(local, true); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(local, 0o700); err != nil {
				return nil, err
			}
		} else {
			if _, err := base.HostDirectory(filepath.Dir(local), true); err != nil {
				return nil, err
			}
			data, exists, err := base.ReadHostFileIfPresent(shared)
			if err != nil {
				return nil, err
			}
			if !exists {
				if readOnly {
					if err := os.Remove(local); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return nil, err
					}
				}
				continue
			}
			if readOnly {
				if _, _, err := base.ReadHostFileIfPresent(local); err != nil {
					return nil, err
				}
				if err := base.AtomicWriteMode(local, data, 0o600); err != nil {
					return nil, err
				}
			}
		}
		mounts = append(mounts, vm.Mount{Host: local, Guest: path.Join(root, name)})
	}
	return mounts, nil
}

// Begin lends the tool's stand-in to the current turn and returns only
// that turn's environment, using a mounted file for the local Hub.
func (l *Loan) Begin(ctx context.Context, workspace, lang string) (map[string]string, error) {
	env, _, err := l.begin(ctx, workspace, lang, false)
	return env, err
}

// BeginRemote begins a turn of a microVM on another machine, which mounts
// none of the loan's files: they are answered, by their path in the
// microVM, for the turn to write there.
func (l *Loan) BeginRemote(ctx context.Context, workspace, lang string) (map[string]string, map[string]string, error) {
	return l.begin(ctx, workspace, lang, true)
}

func (l *Loan) begin(ctx context.Context, workspace, lang string, remote bool) (map[string]string, map[string]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.files != nil {
		return nil, nil, errLogin
	}
	if err := l.allowed(lang); err != nil {
		return nil, nil, err
	}
	t, p := l.tool, l.tool.Provision
	// Read before the login: one deleted meanwhile is then told by access.
	deletion, err := l.service.deletion(t)
	if err != nil {
		return nil, nil, l.service.problem(t, lang, "credentials_unavailable")
	}
	l.group = l.service.join(t)
	files, err := l.service.open(t)
	if err != nil {
		l.clear()
		status := l.service.Status(t)
		return nil, nil, l.service.problem(t, lang, "credentials_"+status.Credentials)
	}
	l.files, l.signIn, l.deletion = files, bytes.Clone(files[signIn]), deletion
	l.group.mu.Lock()
	l.refreshed = l.group.fresh == sha256.Sum256(files[p.Auth])
	l.group.mu.Unlock()
	if _, err := l.access(ctx, workspace, lang, ""); err != nil {
		l.clear()
		return nil, nil, err
	}
	document, standIn, err := t.standIn(l.files, standInPrefix+rand.Text(), time.Now())
	if err != nil {
		l.clear()
		return nil, nil, l.service.problem(t, lang, "credentials_corrupt")
	}
	env, turnFiles, err := l.writeTurn(document, standIn, remote)
	if err != nil || ctx.Err() != nil {
		l.clear()
		return nil, nil, l.service.problem(t, lang, "credentials_unavailable")
	}
	l.gateway.Lend(standIn)
	return env, turnFiles, nil
}

// writeTurn writes the turn's files in the loan's directory, or, for a
// microVM on another machine, answers them by their path in the microVM.
func (l *Loan) writeTurn(document []byte, standIn string, remote bool) (map[string]string, map[string]string, error) {
	p := l.tool.Provision
	b := p.Broker
	root := l.tool.guestRoot(environment.GuestHome)
	var files map[string]string
	var dir *base.Dir
	if remote {
		files = map[string]string{}
	} else {
		opened, err := base.OpenHostDirectory(l.root, false)
		if err != nil {
			return nil, nil, err
		}
		defer opened.Close()
		dir = opened
	}
	write := func(name string, data []byte) error {
		if remote {
			if !utf8.Valid(data) {
				return errLogin
			}
			files[path.Join(root, name)] = string(data)
			return nil
		}
		// The mount caches the file's inode. Open without following links
		// or blocking on a guest-created pipe, then check before truncating.
		file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|syscall.O_NONBLOCK, 0o600)
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return errLogin
		}
		if err := file.Chmod(0o600); err != nil {
			return err
		}
		if err := file.Truncate(0); err != nil {
			return err
		}
		_, err = file.Write(data)
		return err
	}
	env := map[string]string{}
	if p.RootEnv != "" {
		env[p.RootEnv] = root
	}
	if p.AuthEnv != "" {
		env[p.AuthEnv] = path.Join(root, p.Auth)
	}
	if b.StandInCommand == "" {
		if err := write(p.Auth, document); err != nil {
			return nil, nil, err
		}
	} else {
		data, err := json.Marshal(map[string]any{"access_token": standIn, "expires_in": 31536000})
		if err != nil {
			return nil, nil, err
		}
		if err := write("stand-in.json", data); err != nil {
			return nil, nil, err
		}
		env[b.StandInCommand] = base.ManagedCLICommand("cat", path.Join(root, "stand-in.json"))
	}
	for _, name := range b.BaseURLEnv {
		env[name] = l.gateway.URL() + b.BaseURLPath
	}
	for _, name := range b.StandInEnv {
		env[name] = standIn
	}
	if len(l.gateway.CA) > 0 {
		if err := write("ca.pem", l.gateway.CA); err != nil {
			return nil, nil, err
		}
		for _, name := range []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE"} {
			env[name] = path.Join(root, "ca.pem")
		}
	}
	return env, files, nil
}

// allowed is why the person no longer allows the loan's tool. Each request
// asks again: a choice withdrawn, or terms that changed, end a turn under way.
func (l *Loan) allowed(lang string) error {
	if err := l.service.Allowed(l.machine, l.tool); err != nil {
		return host.LoginRefusal(environment.Spoken(err, lang))
	}
	return nil
}

func (l *Loan) access(ctx context.Context, workspace, lang, rejected string) (string, error) {
	if l.refused != nil {
		return "", l.refused
	}
	if l.files == nil || ctx.Err() != nil {
		return "", l.service.problem(l.tool, lang, "credentials_missing")
	}
	if l.refused = l.allowed(lang); l.refused != nil {
		return "", l.refused
	}
	if deletion, err := l.service.deletion(l.tool); err != nil || deletion != l.deletion {
		l.refused = l.service.problem(l.tool, lang, "login_changed")
		return "", l.refused
	}
	token, expiry, err := l.tool.access(l.files)
	if err != nil {
		l.refused = l.service.problem(l.tool, lang, "credentials_corrupt")
		return "", l.refused
	}
	if rejected != "" && rejected != token || rejected == "" && recentlyValid(expiry, time.Now()) {
		return token, nil
	}
	if rejected != "" && (l.refreshed || len(l.tool.Provision.Broker.Refresh) == 0) {
		key := "refresh_failed"
		if !l.refreshed {
			key = "login_refused"
		}
		if changed, _ := l.outcome(true); changed {
			key = "login_changed"
		}
		l.refused = l.service.problem(l.tool, lang, key)
		return "", l.refused
	}
	l.refreshed = true
	files, err := l.service.refresh(ctx, workspace, l.tool, token, l.signIn, l.group)
	if err != nil {
		key := "refresh_failed"
		if errors.Is(err, errChanged) {
			key = "login_changed"
		}
		l.refused = l.service.problem(l.tool, lang, key)
		return "", l.refused
	}
	eraseFiles(l.files)
	l.files = files
	token, _, err = l.tool.access(files)
	return token, err
}

func (l *Loan) clear() {
	if l.group != nil {
		l.service.leave(l.tool)
		l.group = nil
	}
	eraseFiles(l.files)
	l.files, l.refused, l.refreshed = nil, nil, false
}

// End revokes the turn and reports any refusal the provider held for it.
func (l *Loan) End() string {
	l.gateway.Revoke()
	l.mu.Lock()
	defer l.mu.Unlock()
	message := ""
	if l.refused != nil {
		message = l.refused.Error()
	}
	l.clear()
	return message
}

// Outcome updates the authentication result of the login this loan lent. It
// says nothing of another one: changed is whether that login was deleted or
// another was saved since, and none can be until this is recorded. Of a login
// that cannot be read now nothing is recorded either, as the result only guides.
func (l *Loan) Outcome(failed bool) (changed bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.outcome(failed)
}

func (l *Loan) outcome(failed bool) (changed bool, err error) {
	file, label := l.service.vault(l.tool)
	login, err := config.OpenLogin(l.service.device(), file, label, lockTimeout)
	if err != nil {
		return false, nil
	}
	defer login.Close()
	deletion, err := l.service.deletion(l.tool)
	if err != nil {
		return false, nil
	}
	if deletion != l.deletion || !bytes.Equal(login.Files[signIn], l.signIn) {
		return true, nil
	}
	return false, l.service.Outcome(l.tool, failed)
}

// Close ends any turn and removes the mounted stand-ins.
func (l *Loan) Close() {
	l.End()
	_ = l.gateway.Close()
	_ = os.RemoveAll(l.root)
}
