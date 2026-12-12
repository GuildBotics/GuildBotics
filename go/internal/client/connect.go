package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// serverService is the keychain service of the CLI's consent token.
const serverService = "guildbotics-server"

const waitForConsent = 600 * time.Second

// Machine is what the connect and runner commands take from the process at
// entry. Keychain opens an item of the OS keychain; LookPath finds a
// program the commands start (systemctl, powershell.exe, ...); Open shows
// an address in the browser.
type Machine struct {
	Env            Environment
	Executable     string
	Keychain       func(service, account string) keychain.Item
	LookPath       func(program string) (string, error)
	Transport      http.RoundTripper
	Open           func(url string)
	Stdout, Stderr io.Writer
}

// Connect connects this machine's CLI to the forwarded Hub through the
// owner's consent, keeping the token in the OS keychain.
func Connect(ctx context.Context, m Machine) error {
	language := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return err
	}
	data, err := base.DataDir(m.Env.Lookup)
	if err != nil {
		return err
	}
	device, err := workspace.EnsureDeviceIdentity(data, workspace.MachineName(m.Env.Lookup), time.Now())
	if err != nil {
		return err
	}
	token, err := consent(ctx, port, clientName(device.DisplayName), language, m.Stdout, m.Open, "")
	if err != nil {
		return err
	}
	if err := m.Keychain(serverService, account(port)).Set(token); err != nil {
		return err
	}
	_, err = fmt.Fprintln(m.Stdout, base.T(language, "cli.server.connected"))
	return err
}

func account(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// connectRunner is the runner token the owner allows the device id.
func connectRunner(ctx context.Context, port int, id, language string, stdout io.Writer, open func(string)) (string, error) {
	return consent(ctx, port, "GuildBotics CI runner", language, stdout, open, id)
}

// consent asks for a token on the Hub's consent screen through PKCE (S256),
// receiving the code on a loopback redirect. A runner id asks for a runner
// token, else the CLI's owner token.
func consent(ctx context.Context, port int, name, language string, stdout io.Writer, open func(string), runner string) (string, error) {
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	redirect := "http://127.0.0.1:" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port) + "/callback"
	verifier := loopbackauth.RandomSecret(48)
	challenge := sha256.Sum256([]byte(verifier))
	state := loopbackauth.RandomSecret(32)
	query := [][2]string{
		{"client", name}, {"redirect_uri", redirect}, {"state", state},
		{"code_challenge", loopbackauth.B64(challenge[:])}, {"code_challenge_method", "S256"},
	}
	if runner != "" {
		query = append(query, [2]string{"runner", runner})
	}
	authorize := origin + "/authorize?" + base.FormURLEncode(query)
	answers := make(chan *string, 1)
	callback := &callback{state: state, language: language, send: answers}
	mux := http.NewServeMux()
	mux.Handle("GET /callback", callback)
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	fmt.Fprintln(stdout, base.T(language, "cli.server.consent", "url", authorize))
	open(authorize)
	var code *string
	answered := false
	select {
	case code = <-answers:
		answered = true
	case <-time.After(waitForConsent):
	case <-ctx.Done():
	}
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), proofTimeout)
	if server.Shutdown(stopping) != nil {
		server.Close()
	}
	cancel()
	switch {
	case !answered:
		return "", errors.New(base.T(language, "cli.server.consent_timeout"))
	case code == nil:
		return "", errors.New(base.T(language, "cli.server.denied"))
	}
	token, err := exchange(ctx, origin, language, *code, redirect, verifier, runner != "")
	if err != nil {
		return "", errors.New(base.T(language, "cli.server.refused", "reason", err.Error()))
	}
	return token, nil
}

// exchange trades the consent's code for the token.
func exchange(ctx context.Context, origin, language, code, redirect, verifier string, runner bool) (string, error) {
	body, err := json.Marshal(struct {
		Code         string `json:"code"`
		RedirectURI  string `json:"redirect_uri"`
		CodeVerifier string `json:"code_verifier"`
	}{code, redirect, verifier})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/-/guildbotics/api/apps/token", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Guildbotics-Language", language)
	res, err := newHTTP().Do(req)
	if err != nil {
		return "", withoutURL(err)
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return "", err
	}
	var reply map[string]any
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &reply); err != nil {
		return "", err
	}
	token, _ := reply["token"].(string)
	valid := false
	if runner {
		valid = strings.HasPrefix(token, "bvt_") && len(token) > 32
	} else {
		_, _, valid = protocol.ParseToken(token)
	}
	if !valid {
		return "", errors.New(base.T(language, "cli.server.invalid_token"))
	}
	return token, nil
}

// withoutURL keeps a request's failure but not the address it went to.
func withoutURL(err error) error {
	if failure, ok := errors.AsType[*url.Error](err); ok {
		return failure.Err
	}
	return err
}

// clientName is the consent screen's name of this machine's CLI: its host
// name up to the first dot, within the characters and length allowed.
func clientName(machine string) string {
	host, _, _ := strings.Cut(machine, ".")
	name := []rune("GuildBotics CLI ")
	for _, c := range host {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" ._-", c) {
			name = append(name, c)
		} else {
			name = append(name, '-')
		}
	}
	return strings.TrimSpace(string(name[:min(len(name), 64)]))
}

// callback receives the consent's answer once, for the state it was sent.
type callback struct {
	state, language string
	once            sync.Once
	send            chan<- *string
}

func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := map[string][]string{}
	if u, err := base.ParseURL("http://127.0.0.1" + r.URL.RequestURI()); err == nil {
		for _, pair := range u.QueryPairs() {
			query[pair[0]] = append(query[pair[0]], pair[1])
		}
	}
	if len(query["state"]) != 1 || len(query["code"]) > 1 {
		http.Error(w, "Failed to deserialize query string", http.StatusBadRequest)
		return
	}
	if !loopbackauth.CSRFMatches(query["state"][0], c.state) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var code *string
	if values := query["code"]; len(values) == 1 {
		code = &values[0]
	}
	sent := false
	c.once.Do(func() { c.send <- code; sent = true })
	if !sent {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, base.T(c.language, "cli.server.callback_received"))
}
