//go:build unix

package toollogin

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/vm"
)

const recorderHost = "host.microsandbox.internal"

type recordedRequest struct {
	kind, host, method, path, auth string
	headers                        http.Header
}

type recorder struct {
	http *httptest.Server
	tls  *httptest.Server
	ca   []byte
	mu   sync.Mutex
	seen []recordedRequest
}

func (r *recorder) record(kind, name string, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, recordedRequest{kind, name, req.Method, req.URL.Path, req.Header.Get("Authorization"), req.Header.Clone()})
}

func (r *recorder) requests() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

func testCertificate(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		Subject: pkix.Name{CommonName: "GuildBotics provider test"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{recorderHost, "provider.invalid", "*.anthropic.com", "*.openai.com",
			"claude.ai", "*.claude.ai", "chatgpt.com", "*.chatgpt.com", "x.ai", "*.x.ai", "grok.com", "*.grok.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	data, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{data}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: data})
}

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	cert, ca := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{cert}}
	r := &recorder{ca: ca}
	answer := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/backend-api/wham/accounts/check" {
			fmt.Fprint(w, `{"accounts":[{"id":"account-459","name":null,"plan_type":"plus","structure":"personal","workspace_backend_origin":"NO_CONSTRAINT","account_routing_override":"NO_CONSTRAINT","profile_picture_url":null}],"default_account_id":"account-459","account_ordering":["account-459"]}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"message":"SYNTHETIC_UPSTREAM_REACHED"}}`)
	})
	r.tls = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.record("tls", req.TLS.ServerName, req)
		answer.ServeHTTP(w, req)
	}))
	r.tls.TLS = config
	r.tls.StartTLS()
	r.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		destination := req.Host
		if req.URL.Host != "" {
			destination = req.URL.Host
		}
		if name, _, err := net.SplitHostPort(destination); err == nil {
			destination = name
		}
		if req.Method != http.MethodConnect {
			r.record("http", destination, req)
			answer.ServeHTTP(w, req)
			return
		}
		r.record("connect", destination, req)
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprint(rw, "HTTP/1.1 200 Connection established\r\n\r\n")
		if rw.Flush() != nil {
			return
		}
		stream := tls.Server(conn, config)
		read := bufio.NewReader(stream)
		for {
			request, err := http.ReadRequest(read)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, request.Body)
			_ = request.Body.Close()
			r.record("tls", destination, request)
			out := httptest.NewRecorder()
			answer.ServeHTTP(out, request)
			result := out.Result()
			err = result.Write(stream)
			result.Body.Close()
			if err != nil || request.Close {
				return
			}
		}
	}))
	t.Cleanup(r.tls.Close)
	t.Cleanup(r.http.Close)
	return r
}

func (r *recorder) guest(secure bool) (string, uint16) {
	address := r.http.URL
	if secure {
		address = r.tls.URL
	}
	parsed, _ := url.Parse(address)
	n, _ := strconv.ParseUint(parsed.Port(), 10, 16)
	return parsed.Scheme + "://" + recorderHost + ":" + parsed.Port(), uint16(n)
}

func TestRecorderTerminatesConnectOnLoopback(t *testing.T) {
	t.Parallel()
	r := newRecorder(t)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(r.ca)
	proxy, _ := url.Parse(r.http.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://provider.invalid/quiet", nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	requests := r.requests()
	if res.StatusCode != 403 || len(requests) != 2 || requests[0].kind != "connect" || requests[1].host != "provider.invalid" ||
		requests[1].path != "/quiet" {
		t.Fatalf("unexpected recorder response: %d %#v", res.StatusCode, requests)
	}
	client.CloseIdleConnections()
}

func TestRealDevicePinnedCLIProviderContracts(t *testing.T) {
	service, boot, runtime := deviceLogin(t)
	script, err := os.ReadFile(filepath.Join(service.Package, "..", "crates", "gb-server", "src",
		"tool_login", "tests", "real_device", "run_cli.py"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude", "grok", "codex"} {
		t.Run(name, func(t *testing.T) {
			tool, _ := Find(name)
			files := syntheticFiles(tool, time.Now())
			if name == "codex" {
				doc, _ := credentialDocument(files[tool.Provision.Auth])
				claims, _ := json.Marshal(map[string]any{
					"email": "synthetic@example.com", "exp": time.Now().Add(time.Hour).Unix(),
					"https://api.openai.com/auth": map[string]string{"chatgpt_plan_type": "plus", "chatgpt_account_id": "account-459"},
				})
				putField(doc, []string{"tokens", "id_token"}, "fixture."+base64.RawURLEncoding.EncodeToString(claims)+".synthetic")
				putField(doc, []string{"tokens", "account_id"}, "account-459")
				files[tool.Provision.Auth], _ = json.Marshal(doc)
			} else if name == "claude" {
				doc, _ := credentialDocument(files[tool.Provision.Auth])
				putField(doc, []string{"claudeAiOauth", "scopes"}, []string{"user:inference", "user:profile"})
				files[tool.Provision.Auth], _ = json.Marshal(doc)
			}
			r := newRecorder(t)
			doc, token, err := tool.standIn(files, tool.Provision.Broker.StandInPrefix+"53594e544845544943343539", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			plain, httpPort := r.guest(false)
			_, tlsPort := r.guest(true)
			gateway, _ := r.guest(tool.Provision.Broker.TLS)
			provision := tool.Provision
			broker := provision.Broker
			root := tool.guestRoot(environment.GuestHome)
			ca := environment.GuestHome + "/contract-ca.pem"
			injection := map[string][]byte{ca: r.ca}
			env := map[string]string{
				"HOME": environment.GuestHome, "PYTHONPATH": environment.CodeRoot,
				"NODE_EXTRA_CA_CERTS": ca, "SSL_CERT_FILE": ca,
				"CONTRACT_HTTP_URL": plain, "CONTRACT_TLS_PORT": strconv.Itoa(int(tlsPort)),
				"HTTP_PROXY": plain, "HTTPS_PROXY": plain, "http_proxy": plain, "https_proxy": plain,
				"NO_PROXY": recorderHost, "no_proxy": recorderHost,
				provision.RootEnv: root,
			}
			delete(env, "")
			if provision.AuthEnv != "" {
				env[provision.AuthEnv] = root + "/" + provision.Auth
			}
			if broker.StandInCommand == "" {
				injection[root+"/"+provision.Auth] = doc
			} else {
				injection[root+"/stand-in.json"], _ = json.Marshal(map[string]any{"access_token": token, "expires_in": 31536000})
				env[broker.StandInCommand] = "cat " + root + "/stand-in.json"
			}
			for _, name := range broker.BaseURLEnv {
				env[name] = gateway + broker.BaseURLPath
			}
			for _, name := range broker.StandInEnv {
				env[name] = token
			}
			for _, pair := range broker.TurnEnv {
				env[pair[0]] = pair[1]
			}
			plan := boot
			plan.Mounts = []vm.Mount{{Guest: environment.GuestHome}, {Guest: root},
				{Guest: environment.CodeRoot, Host: service.Package, Readonly: true}}
			plan.Network.HostPorts = []uint16{httpPort, tlsPort}
			ctx, cancel := context.WithTimeout(t.Context(), 160*time.Second)
			defer cancel()
			result, err := runtime.Private(ctx, plan, vm.Process{
				Argv: []string{"/opt/guildbotics/venv/bin/python", "-B", "-c", string(script), name}, Cwd: environment.GuestHome, Env: env,
			}, injection, nil, vm.Dialogue{Output: func([]byte) {}})
			if err != nil || result.EndedErr != nil || result.Ended.Code != 0 {
				t.Fatalf("provider probe %s failed: %v %v (exit %d)", name, err, result.EndedErr, result.Ended.Code)
			}
			var reply map[string]any
			if err := json.Unmarshal(result.Ended.Reply, &reply); err != nil {
				t.Fatal(err)
			}
			verifyProviderContract(t, tool, r.requests(), token, reply)
		})
	}
}

func verifyProviderContract(t *testing.T, tool Tool, seen []recordedRequest, token string, reply map[string]any) {
	t.Helper()
	bearer := "Bearer " + token
	expect := func(method, path string) {
		t.Helper()
		found := false
		for _, request := range seen {
			if request.method == method && request.path == path {
				found = true
				if request.auth != bearer {
					t.Errorf("missing stand-in: %s %s", method, path)
				}
			}
		}
		if !found {
			t.Errorf("missing %s %s", method, path)
		}
	}
	switch tool.Name {
	case "claude":
		expect("POST", "/v1/messages")
		var profile, usage bool
		for _, req := range seen {
			if req.path == "/fixture-usage" {
				usage = true
			}
			if req.kind != "connect" && req.host != recorderHost && !usage {
				if req.host != "api.anthropic.com" || req.method != "GET" || req.path != "/api/oauth/profile" {
					t.Errorf("unexpected inference side request: %s %s %s", req.host, req.method, req.path)
				}
			}
			if usage && req.host == "api.anthropic.com" && req.auth == bearer {
				profile = true
			}
		}
		if !usage || !profile {
			t.Error("the account probe did not go to the provider")
		}
	case "grok":
		if reply["billing"] != "Authentication required" {
			t.Error("Grok billing did not refuse external authentication")
		}
		for _, route := range []string{"/v1/user", "/v1/settings", "/v1/models"} {
			expect("GET", route)
		}
		for _, request := range seen {
			if strings.HasPrefix(request.path, "/v1/") && request.path != "/v1/login-config" && request.auth != bearer {
				t.Errorf("missing stand-in: %s", request.path)
			}
		}
	case "codex":
		account, _ := reply["account"].(map[string]any)
		if account["email"] != "synthetic@example.com" || account["planType"] != "plus" {
			t.Error("Codex did not use the account claims in its stand-in")
		}
		expect("POST", "/backend-api/codex/responses")
		expect("GET", "/backend-api/wham/usage")
		expect("GET", "/backend-api/wham/accounts/check")
		broker := tool.Provision.Broker
		policy := host.Policy{Origin: broker.Upstream}
		for _, item := range broker.Routes {
			method, path, _ := strings.Cut(item, " ")
			policy.Routes = append(policy.Routes, host.Route{Method: method, Path: path})
		}
		for _, request := range seen {
			if request.path == "/oauth/token" || request.kind == "connect" && request.host == "auth.openai.com" {
				t.Error("Codex refreshed a stand-in")
			}
			if strings.HasPrefix(request.path, "/backend-api/") && request.kind != "tls" {
				t.Errorf("Codex did not use TLS: %s", request.path)
			}
			if request.path == "/backend-api/codex/responses" && request.headers.Get("Chatgpt-Account-Id") == "" {
				t.Error("Codex omitted the account header")
			}
			if strings.HasPrefix(request.path, "/backend-api/codex/") || strings.HasPrefix(request.path, "/backend-api/wham/accounts/") ||
				request.path == "/backend-api/wham/usage" {
				if _, ok := policy.Target(request.method, request.path); !ok && !strings.Contains(request.path, "analytics") {
					t.Errorf("Codex requires a path outside its allowlist: %s", request.path)
				}
			}
		}
	}
	if tool.Name != "claude" {
		hosts := map[string]bool{}
		for _, request := range seen {
			if request.auth == bearer {
				hosts[request.host] = true
			}
		}
		if !maps.Equal(hosts, map[string]bool{recorderHost: true}) {
			t.Errorf("the CLI sent the stand-in to %v", hosts)
		}
	}
}
