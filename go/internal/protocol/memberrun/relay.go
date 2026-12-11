package memberrun

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/coder/websocket"
)

// A relay frame is a big-endian u32 stream id, an op and its payload. Stream
// 0 carries the controls; the others are TCP connections, whose bytes the
// relay passes on without looking inside TLS or HTTP.
const (
	chunk        = 32 << 10
	maxStreams   = 64
	opOpen       = 1
	opData       = 2
	opFin        = 3
	opReset      = 4
	opControl    = 5
	opControlEnd = 6
	controlLimit = 1<<30 + 1<<24
)

// MessageLimit is the largest WebSocket message a relay reads: a frame is at
// most a chunk and its header.
const MessageLimit = 128 << 10

var (
	errClosed   = errors.New("member relay closed")
	errBadFrame = errors.New("invalid member relay frame")
)

type outgoing struct {
	bytes []byte
	// flushed, if any, is closed once the frame is written to the socket.
	flushed chan struct{}
}

type streamData struct {
	op   byte
	data []byte
}

// stream is a relayed TCP connection's inbox; done closes when its pump
// ends, so that no frame waits for it.
type stream struct {
	inbox chan streamData
	done  chan struct{}
}

// Relay multiplexes the controls and the run's TCP connections over one
// WebSocket (Connect). Only the Hub's relay has ports, the loopback ports a
// peer's OPEN may reach: a runner cannot dial the Hub's network.
type Relay struct {
	ctx   context.Context
	stop  context.CancelFunc
	out   chan outgoing
	ports []uint16
	next  atomic.Uint32
	// control keeps one control's chunks together.
	control sync.Mutex
	// writing is held while Connect writes a frame.
	writing sync.Mutex
	mu      sync.Mutex
	streams map[uint32]*stream
	// incoming is the control being received; only Connect's reader uses it.
	incoming []byte
}

// NewRelay is a relay that dials the loopback ports (none for a runner). It
// stops when ctx ends, Stop is called or its connection ends.
func NewRelay(ctx context.Context, ports []uint16) *Relay {
	ctx, stop := context.WithCancel(ctx)
	return &Relay{ctx: ctx, stop: stop, out: make(chan outgoing, 16), ports: ports,
		streams: map[uint32]*stream{}}
}

// Context ends when the relay stops.
func (r *Relay) Context() context.Context { return r.ctx }

// Stop stops the relay, its connection and its streams.
func (r *Relay) Stop() { r.stop() }

func (r *Relay) send(id uint32, op byte, payload []byte) error {
	frame := binary.BigEndian.AppendUint32(make([]byte, 0, 5+len(payload)), id)
	frame = append(append(frame, op), payload...)
	var flushed chan struct{}
	if op == opControlEnd {
		flushed = make(chan struct{})
	}
	if r.ctx.Err() != nil {
		return errClosed
	}
	select {
	case <-r.ctx.Done():
		return errClosed
	case r.out <- outgoing{frame, flushed}:
	}
	if flushed != nil {
		// A frame written as the relay stops was sent: its reader may close
		// the connection as soon as it has it.
		select {
		case <-flushed:
		case <-r.ctx.Done():
			r.writing.Lock()
			defer r.writing.Unlock()
			select {
			case <-flushed:
			default:
				return errClosed
			}
		}
	}
	return nil
}

// SendControl sends payload (up to 1 GiB + 16 MiB) as one control, returning
// once its last frame is written to the socket.
func (r *Relay) SendControl(payload []byte) error {
	if len(payload) > controlLimit {
		return errors.New("member relay control exceeds limit")
	}
	r.control.Lock()
	defer r.control.Unlock()
	for part := range slices.Chunk(payload, chunk) {
		if err := r.send(0, opControl, part); err != nil {
			return err
		}
	}
	return r.send(0, opControlEnd, nil)
}

// insert is a new stream id; nil when id is taken or there are too many.
func (r *Relay) insert(id uint32) *stream {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.streams[id]; taken || len(r.streams) >= maxStreams {
		return nil
	}
	s := &stream{inbox: make(chan streamData, 4), done: make(chan struct{})}
	r.streams[id] = s
	return s
}

// remove ends stream s of id.
func (r *Relay) remove(id uint32, s *stream) {
	r.mu.Lock()
	if r.streams[id] == s {
		delete(r.streams, id)
	}
	r.mu.Unlock()
	close(s.done)
}

// reset ends stream s of id and tells the peer.
func (r *Relay) reset(id uint32, s *stream) {
	r.remove(id, s)
	_ = r.send(id, opReset, nil)
}

// receive handles a frame from the peer; true with a control when the frame
// ends one.
func (r *Relay) receive(frame []byte) ([]byte, bool, error) {
	if len(frame) < 5 {
		return nil, false, errBadFrame
	}
	id, op, payload := binary.BigEndian.Uint32(frame), frame[4], frame[5:]
	if r.ctx.Err() != nil {
		return nil, false, errClosed
	}
	switch {
	case id == 0 && op == opControl:
		if len(payload) > chunk || len(r.incoming)+len(payload) > controlLimit {
			return nil, false, errBadFrame
		}
		r.incoming = append(r.incoming, payload...)
	case id == 0 && op == opControlEnd && len(payload) == 0:
		control := r.incoming
		r.incoming = nil
		return control, true, nil
	case id == 0 || op == opControl || op == opControlEnd:
		return nil, false, errBadFrame
	case op == opOpen:
		if len(payload) != 2 {
			return nil, false, errBadFrame
		}
		port := binary.BigEndian.Uint16(payload)
		if slices.Contains(r.ports, port) {
			if s := r.insert(id); s != nil {
				go r.dial(id, port, s)
				return nil, false, nil
			}
		}
		return nil, false, r.send(id, opReset, nil)
	case op == opData || op == opFin || op == opReset:
		if len(payload) > chunk || op != opData && len(payload) > 0 {
			return nil, false, errBadFrame
		}
		r.mu.Lock()
		s := r.streams[id]
		r.mu.Unlock()
		if s != nil {
			select {
			case <-r.ctx.Done():
				return nil, false, errClosed
			case s.inbox <- streamData{op, payload}:
			case <-s.done:
			}
		}
	default:
		return nil, false, errBadFrame
	}
	return nil, false, nil
}

func (r *Relay) dial(id uint32, port uint16, s *stream) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(r.ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		r.reset(id, s)
		return
	}
	r.pump(id, conn, s)
}

// Listen relays every connection ln accepts to port on the peer's side,
// until the relay stops; it closes ln.
func (r *Relay) Listen(ln net.Listener, port uint16) error {
	defer ln.Close()
	defer context.AfterFunc(r.ctx, func() { _ = ln.Close() })()
	open := binary.BigEndian.AppendUint16(nil, port)
	for {
		conn, err := ln.Accept()
		if r.ctx.Err() != nil {
			if conn != nil {
				_ = conn.Close()
			}
			return nil
		}
		if err != nil {
			return err
		}
		id := r.next.Add(1)
		if id == 0 {
			_ = conn.Close()
			return errors.New("member relay stream identifiers exhausted")
		}
		s := r.insert(id)
		if s == nil {
			_ = conn.Close()
			continue
		}
		go func() {
			if err := r.send(id, opOpen, open); err != nil {
				_ = conn.Close()
				r.reset(id, s)
				return
			}
			r.pump(id, conn, s)
		}()
	}
}

// pump passes conn's bytes both ways until both directions finish, one
// fails (the peer's stream is then reset) or the relay stops.
func (r *Relay) pump(id uint32, conn net.Conn, s *stream) {
	results := make(chan error, 2)
	go func() { results <- r.outbound(id, conn) }()
	go func() { results <- r.inbound(conn, s) }()
	failed := func() bool {
		for range 2 {
			select {
			case <-r.ctx.Done():
				return false
			case err := <-results:
				if err != nil {
					return true
				}
			}
		}
		return false
	}()
	_ = conn.Close()
	if failed {
		r.reset(id, s)
	} else {
		r.remove(id, s)
	}
}

func (r *Relay) outbound(id uint32, conn net.Conn) error {
	buf := make([]byte, chunk)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if err := r.send(id, opData, buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return r.send(id, opFin, nil)
		}
		if err != nil {
			return err
		}
	}
}

func (r *Relay) inbound(conn net.Conn, s *stream) error {
	for {
		select {
		case <-r.ctx.Done():
			return errClosed
		case <-s.done:
			return errClosed
		case frame := <-s.inbox:
			switch frame.op {
			case opData:
				if _, err := conn.Write(frame.data); err != nil {
					return err
				}
			case opFin:
				if half, ok := conn.(interface{ CloseWrite() error }); ok {
					return half.CloseWrite()
				}
				return nil
			default:
				return errors.New("member relay stream reset")
			}
		}
	}
}

// Connect drives the relay over conn: it writes the relay's frames, hands
// every control received to controls, and closes controls when it returns,
// which is when the relay stops or conn fails; the relay is then stopped and
// conn closed. Accept or dial conn without compression.
func (r *Relay) Connect(conn *websocket.Conn, controls chan<- []byte) {
	defer close(controls)
	conn.SetReadLimit(MessageLimit)
	ended := make(chan struct{}, 2)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() { ended <- struct{}{} }()
		for {
			select {
			case <-r.ctx.Done():
				return
			case frame := <-r.out:
				r.writing.Lock()
				err := conn.Write(r.ctx, websocket.MessageBinary, frame.bytes)
				if err == nil && frame.flushed != nil {
					close(frame.flushed)
				}
				r.writing.Unlock()
				if err != nil {
					return
				}
			}
		}
	})
	wg.Go(func() {
		defer func() { ended <- struct{}{} }()
		for {
			kind, data, err := conn.Read(r.ctx)
			if err != nil {
				return
			}
			if kind != websocket.MessageBinary {
				continue
			}
			control, complete, err := r.receive(data)
			if err != nil {
				return
			}
			if complete {
				select {
				case controls <- control:
				case <-r.ctx.Done():
					return
				}
			}
		}
	})
	select {
	case <-r.ctx.Done():
	case <-ended:
	}
	r.stop()
	_ = conn.CloseNow()
	wg.Wait()
}
