// Package basetest holds the supports every layer's tests use: HTTP over
// in-memory connections, an environment given as a value, re-running the test
// binary in a role, and captured logs. Only tests import it.
package basetest

import (
	"context"
	"net"
	"net/http"
	"testing"
)

// pipeListener hands out the server ends of in-memory connections. Created
// inside a synctest bubble, its Accept blocks durably, so the bubble's clock
// advances while a server waits for requests.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// ServeInMemory serves handler on in-memory connections until the test ends
// and returns a client that reaches it at any URL. Inside a synctest bubble,
// the handler and its client run on the bubble's clock.
func ServeInMemory(t *testing.T, handler http.Handler) *http.Client {
	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	transport := &http.Transport{DialContext: listener.dial}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = server.Close()
	})
	return &http.Client{Transport: transport}
}
