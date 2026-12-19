// Package slacktest is Slack's Web API and Socket Mode at one address,
// reached in memory, for the tests of integrations and the layers above it.
// Only tests import it.
package slacktest

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base/basetest"
)

// Base is the Web API's base URL; the socket is at its host.
const Base = "http://slack.test/api"

// Call is a Web API call as the double received it.
type Call struct {
	Method        string
	Authorization string
	Form          url.Values
}

// Socket is what one socket connection does: it sends Frames (in binary
// frames when Binary) while it records the envelope IDs it is acknowledged
// with and answers pings. A Silent one is a blackhole: it accepts the
// connection, then takes in every byte and answers nothing.
type Socket struct {
	Frames []string
	Binary bool
	Silent bool
}

type reply struct {
	status int
	body   any
	hang   bool
}

// Double answers each Web API method with the replies queued for it, in
// order, then with Slack's usual answer; the socket connections follow the
// Sockets queued, then a plain Socket.
type Double struct {
	// Transport reaches the double at any address.
	Transport http.RoundTripper
	BotUsers  map[string]string

	mu       sync.Mutex
	calls    []Call
	replies  map[string][]reply
	sockets  []Socket
	acks     []string
	messages []any
	// ended is done when the test ends, closing the blackholes.
	ended context.Context
}

// New starts a double that serves until the test ends. Inside a synctest
// bubble, it runs on the bubble's clock.
func New(t *testing.T) *Double {
	d := &Double{replies: map[string][]reply{}, ended: t.Context()}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/{method}", d.call)
	mux.HandleFunc("GET /socket", d.socket)
	d.Transport = basetest.ServeInMemory(t, mux).Transport
	return d
}

// Reply queues a reply to method: body as JSON with status, or no body.
func (d *Double) Reply(method string, status int, body any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replies[method] = append(d.replies[method], reply{status: status, body: body})
}

// Hang queues a call to method that is never answered: it waits until its
// caller gives up.
func (d *Double) Hang(method string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replies[method] = append(d.replies[method], reply{hang: true})
}

// Queue queues the next socket connections' behaviour.
func (d *Double) Queue(sockets ...Socket) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sockets = append(d.sockets, sockets...)
}

// SetMessages is what conversations.history and conversations.replies list.
func (d *Double) SetMessages(messages ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.messages = messages
}

// Calls are the Web API calls so far, in order.
func (d *Double) Calls() []Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// Acks are the envelope IDs acknowledged so far, in order.
func (d *Double) Acks() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.acks)
}

func (d *Double) call(w http.ResponseWriter, r *http.Request) {
	method := r.PathValue("method")
	_ = r.ParseForm()
	d.mu.Lock()
	d.calls = append(d.calls, Call{method, r.Header.Get("Authorization"), r.PostForm})
	next := reply{http.StatusOK, d.usual(method, r.PostForm.Get("channel")), false}
	if id := d.BotUsers[r.Header.Get("Authorization")]; method == "auth.test" && id != "" {
		next.body = map[string]any{"ok": true, "user_id": id}
	}
	if queued := d.replies[method]; len(queued) > 0 {
		next, d.replies[method] = queued[0], queued[1:]
	}
	d.mu.Unlock()
	if next.hang {
		<-r.Context().Done()
		return
	}
	if next.body == nil {
		w.WriteHeader(next.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(next.status)
	_ = json.MarshalWrite(w, next.body)
}

// usual is Slack's answer to method for a workspace with one channel.
func (d *Double) usual(method, channel string) any {
	switch method {
	case "auth.test":
		return map[string]any{"ok": true, "user_id": "U01234567", "user": "Test bot", "team": "Test workspace"}
	case "apps.connections.open":
		return map[string]any{"ok": true, "url": "ws://slack.test/socket"}
	case "conversations.list":
		return map[string]any{"ok": true, "channels": []any{map[string]any{"id": "C01234567", "name": "general"}},
			"response_metadata": map[string]any{"next_cursor": ""}}
	case "conversations.history", "conversations.replies":
		return map[string]any{"ok": true, "messages": append([]any{}, d.messages...), "has_more": false}
	case "chat.postMessage":
		return map[string]any{"ok": true, "channel": channel, "ts": "1800000000.000200"}
	case "reactions.add":
		return map[string]any{"ok": true}
	}
	return map[string]any{"ok": false, "error": "unknown_method"}
}

func (d *Double) socket(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	var plan Socket
	if len(d.sockets) > 0 {
		plan, d.sockets = d.sockets[0], d.sockets[1:]
	}
	d.mu.Unlock()
	if plan.Silent {
		d.blackhole(w, r)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx := r.Context()
	kind := websocket.MessageText
	if plan.Binary {
		kind = websocket.MessageBinary
	}
	go func() {
		for _, frame := range plan.Frames {
			if conn.Write(ctx, kind, []byte(frame)) != nil {
				return
			}
		}
	}()
	// As Slack does, the socket answers pings while it reads.
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var ack struct {
			EnvelopeID string `json:"envelope_id"`
		}
		if json.Unmarshal(data, &ack) == nil {
			d.mu.Lock()
			d.acks = append(d.acks, ack.EnvelopeID)
			d.mu.Unlock()
		}
	}
}

// blackhole completes the WebSocket handshake by hand, then discards what
// arrives until the client or the test ends the connection.
func (d *Double) blackhole(w http.ResponseWriter, r *http.Request) {
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	stop := context.AfterFunc(d.ended, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		base64.StdEncoding.EncodeToString(sum[:]))
	if rw.Flush() == nil {
		_, _ = io.Copy(io.Discard, rw)
	}
}
