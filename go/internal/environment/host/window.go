package host

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"mime"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"guildbotics/go/internal/environment"
)

// Calls answer a guest's host calls: the result, or why not.
type Calls func(ctx context.Context, call string, args jsontext.Value) (any, *CallError)

// CallError is a host call's failure as the guest is told of it. A refused
// call is one the command may not make.
type CallError struct {
	Category string
	Message  string
}

// Refused is a call the command may not make.
func Refused(message string) *CallError { return &CallError{Category: "refused", Message: message} }

// Window is the HTTP window on the host a command's guest calls it through,
// with the command's token.
type Window struct {
	server *http.Server
	token  string
	port   uint16
	// calls are the calls being answered; closed refuses more.
	mu     sync.Mutex
	closed bool
	calls  sync.WaitGroup
}

// callLimit is the most a call's arguments may hold.
const callLimit = 8 << 20

// guestHosts are the names the guest reaches the window by.
var guestHosts = []string{"127.0.0.1", "localhost", "[::1]", "host.microsandbox.internal"}

// OpenWindow opens a window on a loopback port of its own, answering with
// calls one call at a time.
func OpenWindow(calls Calls, broker *Broker) (*Window, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	w := &Window{token: rand.Text(), port: uint16(listener.Addr().(*net.TCPAddr).Port)}
	var serial sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("POST /host/{call}", w.authorize(func(rw http.ResponseWriter, r *http.Request, args jsontext.Value) {
		if args.Kind() != '{' {
			reply(rw, nil, Refused("A call takes a JSON object."))
			return
		}
		call := r.PathValue("call")
		ctx := r.Context()
		if call != "begin_turn" && call != "wait_instruction" && call != "acquire_inference" {
			serial.Lock()
			defer serial.Unlock()
			// Accepted writes settle even if the guest disconnects.
			ctx = context.WithoutCancel(ctx)
		}
		result, failed := calls(ctx, call, args)
		reply(rw, result, failed)
	}))
	mux.HandleFunc("POST /mcp", w.authorize(func(w http.ResponseWriter, r *http.Request, args jsontext.Value) {
		mcp(w, r, args, broker)
	}))
	w.server = &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.calls.Add(1)
		w.mu.Unlock()
		defer w.calls.Done()
		mux.ServeHTTP(rw, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = w.server.Serve(listener) }()
	return w, nil
}

// authorize authenticates the command before reading its bounded JSON body.
func (w *Window) authorize(call func(http.ResponseWriter, *http.Request, jsontext.Value)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if !w.admitted(r) {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/json" {
			rw.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		var args jsontext.Value
		if err := json.UnmarshalRead(http.MaxBytesReader(rw, r.Body, callLimit), &args); err != nil {
			status := http.StatusBadRequest
			if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
				status = http.StatusRequestEntityTooLarge
			}
			rw.WriteHeader(status)
			return
		}
		call(rw, r, args)
	}
}

// MCPURL is the member broker endpoint in the guest network.
func (w *Window) MCPURL() string {
	return "http://host.microsandbox.internal:" + strconv.Itoa(int(w.port)) + "/mcp"
}

// admitted is a request with the command's token, sent to a name the guest
// reaches the window by.
func (w *Window) admitted(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
		if host == "::1" {
			host = "[::1]"
		}
	}
	presented := []byte(r.Header.Get("Authorization"))
	return slices.Contains(guestHosts, host) &&
		subtle.ConstantTimeCompare(presented, []byte("Bearer "+w.token)) == 1
}

func reply(rw http.ResponseWriter, result any, failed *CallError) {
	rw.Header().Set("Content-Type", "application/json")
	if failed == nil {
		_ = json.MarshalWrite(rw, struct {
			Result any `json:"result"`
		}{result})
		return
	}
	status := http.StatusUnprocessableEntity
	if failed.Category == "refused" {
		status = http.StatusForbidden
	}
	rw.WriteHeader(status)
	type detail struct {
		Category string   `json:"category"`
		Message  string   `json:"message"`
		Details  struct{} `json:"details"`
	}
	_ = json.MarshalWrite(rw, struct {
		Error detail `json:"error"`
	}{detail{Category: failed.Category, Message: failed.Message}})
}

// Guest is the window as the command's guest is given it.
func (w *Window) Guest() environment.Window {
	return environment.Window{
		URL:   "http://host.microsandbox.internal:" + strconv.Itoa(int(w.port)) + "/host",
		Token: w.token, Port: w.port,
	}
}

// Close closes the window and its connections, then waits for the calls it
// is answering: their writes settle without the guest. It does not wait for
// connections to fall idle, as a connection that never sends a call would
// hold it.
func (w *Window) Close() error {
	err := w.server.Close()
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.calls.Wait()
	return err
}
