package environment

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"time"
)

// Terminal is the person's own terminal on this machine.
type Terminal interface {
	io.ReadWriter
	// Raw gives every key to the reader as it is typed, until restore.
	Raw() (restore func(), err error)
	Size() (columns, rows int)
}

const (
	// quitKey, Ctrl+\, stops a process in the microVM that no longer answers.
	quitKey = 0x1c
	// resizeEvery is how often the terminal's size is looked at: Windows has
	// no signal for it.
	resizeEvery = time.Second

	frameInput, frameSize = 0, 1
)

// attachment carries terminal to one process in a microVM over a connection
// of its own. The runtime copies what a process prints into a log on the
// host's disk, but not what it sends: neither a link nor a code of a login is
// ever written there.
type attachment struct {
	port     uint16
	request  attachRequest
	terminal Terminal
	quit     func()
	listener net.Listener
	done     chan struct{}

	mu     sync.Mutex
	closed bool
	conn   net.Conn
	// refused is why the terminal could not be given to the process.
	refused error
}

// attachRequest is what the process reads to reach the terminal.
type attachRequest struct {
	Host    string `json:"host"`
	Port    uint16 `json:"port"`
	Token   string `json:"token"`
	Columns int    `json:"columns"`
	Rows    int    `json:"rows"`
}

// attach waits for the process that knows the token of its request, and
// carries terminal to it. quit is called when the person gives up on it.
func attach(terminal Terminal, quit func()) (*attachment, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	columns, rows := terminal.Size()
	a := &attachment{
		port: port, terminal: terminal, quit: quit, listener: listener, done: make(chan struct{}),
		request: attachRequest{Host: "host.microsandbox.internal", Port: port, Token: rand.Text(), Columns: columns, Rows: rows},
	}
	go a.serve()
	return a, nil
}

// close ends the connection and gives the terminal back.
func (a *attachment) close() {
	a.mu.Lock()
	a.closed = true
	_ = a.listener.Close()
	if a.conn != nil {
		_ = a.conn.Close()
	}
	a.mu.Unlock()
	<-a.done
}

func (a *attachment) refusal() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

func (a *attachment) serve() {
	defer close(a.done)
	for {
		conn, err := a.listener.Accept()
		if err != nil {
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.conn = conn
		a.mu.Unlock()
		output := bufio.NewReader(conn)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		token := make([]byte, len(a.request.Token)+1)
		_, err = io.ReadFull(output, token)
		if err == nil && subtle.ConstantTimeCompare(token, []byte(a.request.Token+"\n")) == 1 {
			_ = conn.SetReadDeadline(time.Time{})
			a.relay(conn, output)
			return
		}
		// Another process of this machine: the microVM's is still to come.
		_ = conn.Close()
	}
}

func (a *attachment) relay(conn net.Conn, output io.Reader) {
	defer conn.Close()
	restore, err := a.terminal.Raw()
	if err != nil {
		a.mu.Lock()
		a.refused = err
		a.mu.Unlock()
		a.quit()
		return
	}
	defer restore()
	input := make(chan []byte)
	ended := make(chan struct{})
	defer close(ended)
	// A read of a terminal cannot be stopped: this one ends with the command.
	go func() {
		defer close(input)
		for {
			data := make([]byte, 4096)
			n, err := a.terminal.Read(data)
			if n > 0 {
				select {
				case input <- data[:n]:
				case <-ended:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go a.send(conn, input, ended)
	_, _ = io.Copy(a.terminal, output)
}

// send sends what is typed, and the terminal's size whenever it changes.
func (a *attachment) send(conn net.Conn, input <-chan []byte, ended <-chan struct{}) {
	columns, rows := a.request.Columns, a.request.Rows
	resized := time.NewTicker(resizeEvery)
	defer resized.Stop()
	for {
		var kind byte
		var body []byte
		select {
		case <-ended:
			return
		case data, open := <-input:
			if !open || bytes.IndexByte(data, quitKey) >= 0 {
				a.quit()
				return
			}
			kind, body = frameInput, data
		case <-resized.C:
			c, r := a.terminal.Size()
			if c == columns && r == rows {
				continue
			}
			columns, rows = c, r
			kind = frameSize
			body = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, uint16(r)), uint16(c))
		}
		frame := binary.BigEndian.AppendUint16([]byte{kind}, uint16(len(body)))
		if _, err := conn.Write(append(frame, body...)); err != nil {
			return
		}
	}
}
