package host

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
)

// TokenSource returns an upstream credential. A nonempty rejected value
// identifies the credential the upstream just rejected.
type TokenSource func(ctx context.Context, rejected string) (string, error)

// LoginRefusal is a localized, credential-free authentication message the
// host may relay to the guest.
type LoginRefusal string

func (e LoginRefusal) Error() string { return string(e) }

// Gateway forwards a command's inference requests using their active lease.
type Gateway struct {
	Port uint16
	CA   []byte

	server *http.Server
	client *http.Transport
	leases Leases
}

// OpenGateway serves HTTP on loopback. With names, it serves TLS for those
// names and returns only the public CA certificate to give to the guest.
func OpenGateway(policy Policy, source TokenSource, names []string, log *slog.Logger) (*Gateway, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	g := &Gateway{Port: uint16(listener.Addr().(*net.TCPAddr).Port)}
	if len(names) > 0 {
		var cert tls.Certificate
		cert, g.CA, err = gatewayCertificate(names, time.Now())
		if err != nil {
			listener.Close()
			return nil, err
		}
		listener = tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	g.client = &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, DisableCompression: true,
		ForceAttemptHTTP2: true, IdleConnTimeout: 90 * time.Second,
	}
	g.server = &http.Server{
		Handler:           &relay{gateway: g, policy: policy, source: source, log: log},
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), slog.LevelError),
	}
	go func() { _ = g.server.Serve(listener) }()
	return g, nil
}

func gatewayCertificate(names []string, now time.Time) (tls.Certificate, []byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "GuildBotics turn gateway"}, IsCA: true,
		BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(48 * time.Hour),
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	issuer, err := x509.ParseCertificate(caDER)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf := &x509.Certificate{
		Subject: pkix.Name{CommonName: names[0]}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, name := range names {
		if ip := net.ParseIP(name); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, issuer, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), nil
}

// URL is the gateway's origin as reached from a microVM.
func (g *Gateway) URL() string {
	scheme := "http"
	if len(g.CA) > 0 {
		scheme = "https"
	}
	return scheme + "://host.microsandbox.internal:" + strconv.Itoa(int(g.Port))
}

// Lend admits the stand-in that belongs to the turn.
func (g *Gateway) Lend(standIn string) *Lease { return g.leases.LendToken(standIn) }

// Revoke ends the current turn and cancels its provider connections.
func (g *Gateway) Revoke() { g.leases.Revoke() }

// Close revokes the lease and closes all of the connections it served.
func (g *Gateway) Close() error {
	g.leases.Revoke()
	g.client.CloseIdleConnections()
	return g.server.Close()
}

type refusalKey struct{ method, path string }

type relay struct {
	gateway *Gateway
	policy  Policy
	source  TokenSource
	log     *slog.Logger

	mu         sync.Mutex
	generation uint64
	denied     map[refusalKey]struct{}
}

func (g *relay) deniedRoute(generation uint64, method, path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if generation < g.generation {
		return
	}
	if generation != g.generation {
		g.generation, g.denied = generation, make(map[refusalKey]struct{})
	}
	key := refusalKey{method, path}
	if _, seen := g.denied[key]; !seen {
		g.denied[key] = struct{}{}
		g.log.Warn("Gateway refused a route", "method", method, "path", path)
	}
}

const relayLimit = 64 << 20

var errCredential = errors.New("invalid gateway credential")

func (g *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := g.policy.Provider.CredentialHeader()
	token := r.Header.Get(header)
	if header == "Authorization" {
		var ok bool
		if token, ok = strings.CutPrefix(token, "Bearer "); !ok {
			token = ""
		}
	}
	generation, leaseContext := g.gateway.leases.request(token)
	if token == "" || leaseContext == nil {
		gatewayFailure(w, http.StatusUnauthorized, "")
		return
	}
	destination, permitted := g.policy.Target(r.Method, r.URL.RequestURI())
	if !permitted {
		g.deniedRoute(generation, r.Method, r.URL.EscapedPath())
		w.WriteHeader(http.StatusForbidden)
		return
	}
	target, err := url.Parse(destination)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, relayLimit))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 600*time.Second)
	defer cancel()
	stop := context.AfterFunc(leaseContext, cancel)
	defer stop()

	// Start with no guest headers. The transport builds the complete header
	// set from the policy after it has obtained the host credential.
	replay := &relayRequest{gate: g, lease: leaseContext, supplied: r.Header, body: body}
	proxy := httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL, pr.Out.Host = target, target.Host
			clear(pr.Out.Header)
			pr.Out.Trailer = nil
		},
		Transport: replay, FlushInterval: -1,
		ModifyResponse: replay.modify,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			status := http.StatusBadGateway
			var message LoginRefusal
			if errors.As(err, &message) || errors.Is(err, errCredential) || leaseContext.Err() != nil {
				status = http.StatusUnauthorized
			}
			gatewayFailure(w, status, string(message))
		},
		ErrorLog: g.gateway.server.ErrorLog,
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

func gatewayFailure(w http.ResponseWriter, status int, message string) {
	if status != http.StatusUnauthorized {
		w.WriteHeader(status)
		return
	}
	if message == "" {
		message = base.T("en", "intelligences.inference.gateway_login_invalid")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, map[string]any{
		"type": "error",
		"error": map[string]string{
			"type": "authentication_error", "message": message,
		},
	})
}

type relayRequest struct {
	gate     *relay
	lease    context.Context
	supplied http.Header
	body     []byte
	tokens   []string
}

func (x *relayRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	var rejected string
	for attempt := range 2 {
		if x.lease.Err() != nil {
			return nil, errCredential
		}
		token, err := x.gate.source(req.Context(), rejected)
		if err != nil {
			return nil, credentialError(err)
		}
		if token == "" || x.lease.Err() != nil {
			return nil, errCredential
		}
		x.tokens = append(x.tokens, token)
		out := req.Clone(req.Context())
		out.Header = x.gate.policy.Headers(x.supplied, token)
		out.ContentLength = int64(len(x.body))
		out.Body = http.NoBody
		if len(x.body) != 0 {
			out.Body = io.NopCloser(bytes.NewReader(x.body))
		}
		res, err := x.gate.gateway.client.RoundTrip(out)
		if err != nil || res.StatusCode != http.StatusUnauthorized {
			return res, err
		}
		rejected = token
		if attempt == 0 {
			res.Body.Close()
			continue
		}
		if _, err := x.gate.source(req.Context(), token); err != nil {
			res.Body.Close()
			return nil, credentialError(err)
		}
		return res, nil
	}
	panic("unreachable")
}

func credentialError(err error) error {
	var refused LoginRefusal
	if errors.As(err, &refused) {
		return refused
	}
	return errCredential
}

func (x *relayRequest) modify(res *http.Response) error {
	if x.lease.Err() != nil {
		return errCredential
	}
	if res.StatusCode == http.StatusSwitchingProtocols {
		return errors.New("upstream switched protocols")
	}
	for _, value := range res.Header.Values("Content-Encoding") {
		if value != "identity" {
			return errors.New("upstream returned an encoded response")
		}
	}
	res.Header.Del("Content-Length")
	res.Header.Del("Proxy-Connection")
	res.ContentLength, res.Trailer = -1, nil
	for name, values := range res.Header {
		if slices.ContainsFunc(x.tokens, func(token string) bool { return strings.Contains(name, token) }) {
			delete(res.Header, name)
			continue
		}
		for i, value := range values {
			for _, token := range x.tokens {
				value = string(NewMask(token).Feed([]byte(value), true))
			}
			values[i] = value
		}
		res.Header[name] = values
	}
	body := res.Body
	for _, token := range x.tokens {
		body = &maskedBody{ReadCloser: body, lease: x.lease, mask: NewMask(token)}
	}
	res.Body = body
	return nil
}

type maskedBody struct {
	io.ReadCloser
	lease   context.Context
	mask    *Mask
	pending []byte
	err     error
}

func (b *maskedBody) Read(p []byte) (int, error) {
	for b.lease.Err() == nil {
		if len(b.pending) > 0 {
			size := copy(p, b.pending)
			b.pending = b.pending[size:]
			return size, nil
		}
		if b.err != nil {
			return 0, b.err
		}
		n, err := b.ReadCloser.Read(p)
		b.pending, b.err = b.mask.Feed(p[:n], err == io.EOF), err
	}
	return 0, io.EOF
}
