package environment

import (
	"io"
	"net"
	"net/url"
	"strconv"
	"sync/atomic"
)

// A listener stays bound throughout the boot. Only a leased port has a
// destination, always the window or gateway on this machine's loopback.
type forwardPort struct {
	net.Listener
	target atomic.Uint32
}

func newForwardPort() (*forwardPort, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &forwardPort{Listener: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go forwardWindow(conn, p.target.Load())
		}
	}()
	return p, nil
}

func (p *forwardPort) number() uint16 { return uint16(p.Addr().(*net.TCPAddr).Port) }

func forwardWindow(conn net.Conn, target uint32) {
	defer conn.Close()
	if target == 0 {
		return
	}
	other, err := net.Dial("tcp4", "127.0.0.1:"+strconv.Itoa(int(target)))
	if err != nil {
		return
	}
	defer other.Close()
	go func() { _, _ = io.Copy(other, conn); _ = other.(*net.TCPConn).CloseWrite() }()
	_, _ = io.Copy(conn, other)
}

func routedURL(raw string, routes map[string]string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "host.microsandbox.internal" {
		return raw
	}
	if port := routes[u.Port()]; port != "" {
		u.Host = net.JoinHostPort(u.Hostname(), port)
	}
	return u.String()
}
