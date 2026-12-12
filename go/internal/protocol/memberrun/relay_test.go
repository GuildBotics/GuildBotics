package memberrun_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"

	"guildbotics/go/internal/protocol/memberrun/memberruntest"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

func accept(t *testing.T, ln net.Listener) net.Conn {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func dial(t *testing.T, addr net.Addr) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func exchange(t *testing.T, from, to net.Conn, data string) {
	t.Helper()
	if _, err := from.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(data))
	if _, err := io.ReadFull(to, got); err != nil || string(got) != data {
		t.Fatalf("relayed %q, %v; want %q", got, err, data)
	}
}

func TestOneSocketMultiplexesBinaryStreamsAndControl(t *testing.T) {
	upstream := listen(t)
	allowed := uint16(upstream.Addr().(*net.TCPAddr).Port)
	ctx, stop := context.WithCancel(t.Context())
	pair := memberruntest.Paired(t, ctx, []uint16{allowed})
	local := listen(t)
	listened := make(chan error, 1)
	go func() { listened <- pair.Runner.Listen(local, allowed) }()

	first := dial(t, local.Addr())
	firstHub := accept(t, upstream)
	second := dial(t, local.Addr())
	secondHub := accept(t, upstream)
	exchange(t, first, firstHub, "\x01\xff\x00")
	exchange(t, second, secondHub, "two")
	exchange(t, firstHub, first, "SSE")

	control := bytes.Repeat([]byte{2}, 43_000)
	if err := pair.Runner.SendControl(control); err != nil {
		t.Fatal(err)
	}
	if got := <-pair.HubIn; !bytes.Equal(got, control) {
		t.Fatalf("the Hub received a control of %d bytes", len(got))
	}
	select {
	case got := <-pair.RunnerIn:
		t.Fatalf("the runner received its own control of %d bytes", len(got))
	default:
	}

	stop()
	if err := <-listened; err != nil {
		t.Fatal(err)
	}
	if _, open := <-pair.HubIn; open {
		t.Fatal("the Hub's controls stay open after the relay stopped")
	}
}
