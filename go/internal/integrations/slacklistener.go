package integrations

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
)

// Socket Mode: a socket address is opened with the app token, and the
// messages of its envelopes are queued, then acknowledged.

const (
	// slackOpenTimeout bounds opening an address and connecting to it.
	slackOpenTimeout = 10 * time.Second
	// slackKeepalive is the quiet time before a ping, and the time its pong
	// has to come back.
	slackKeepalive = 20 * time.Second
	// slackAckTimeout bounds an acknowledgement, within the keepalive.
	slackAckTimeout = 10 * time.Second
	// slackRetryDelay is the wait before connecting again.
	slackRetryDelay = time.Second
	// slackStopGrace is how long Stop waits for the reception to end.
	slackStopGrace = 2 * time.Second
	// slackReadLimit is the largest message read, as tungstenite's.
	slackReadLimit = 64 << 20
)

type slackListener struct {
	token    string
	api      slackAPI
	activity func()

	connected, terminated, authFailed atomic.Bool

	queueMu sync.Mutex
	queue   []ChatEvent

	// mu holds Start and Stop apart.
	mu      sync.Mutex
	running *slackRun
}

// slackRun is one reception, which ends when canceled.
type slackRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newSlackListener(token string, api slackAPI, activity func()) *slackListener {
	return &slackListener{token: token, api: api, activity: activity}
}

func (l *slackListener) Terminated() bool { return l.terminated.Load() && !l.AuthFailed() }
func (l *slackListener) Connected() bool  { return l.connected.Load() }
func (l *slackListener) AuthFailed() bool { return l.authFailed.Load() }

func (l *slackListener) setConnected(connected bool) {
	l.connected.Store(connected)
	l.activity()
}

// Start begins a reception, unless one runs or the app token was refused.
func (l *slackListener) Start(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running != nil {
		select {
		case <-l.running.done:
		default:
			return nil
		}
	}
	if l.AuthFailed() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &slackRun{cancel, make(chan struct{})}
	l.running = run
	l.terminated.Store(false)
	go l.receive(ctx, run)
	return nil
}

// Stop cancels the reception at once and waits a little for it to end.
func (l *slackListener) Stop(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if run := l.running; run != nil {
		l.running = nil
		run.cancel()
		select {
		case <-run.done:
		case <-time.After(slackStopGrace):
		}
	}
	l.setConnected(false)
	return nil
}

func (l *slackListener) DrainEvents() []ChatEvent {
	l.queueMu.Lock()
	events := l.queue
	l.queue = nil
	l.queueMu.Unlock()
	return sortedEvents(events)
}

// A listener reports unexpected exits through Terminated. A panic in a
// socket helper must also stop the parent receive loop.
func guardListener(cancel context.CancelFunc) {
	if recover() != nil && cancel != nil {
		cancel()
	}
}

// receive connects again a second after each failure or disconnection. An
// app token Slack refuses ends it for good; an HTTP 401 does not.
func (l *slackListener) receive(ctx context.Context, run *slackRun) {
	defer func() {
		l.terminated.Store(true)
		l.setConnected(false)
		close(run.done)
	}()
	defer guardListener(nil)
	for {
		conn, err := l.open(ctx)
		if failure, ok := errors.AsType[*slackError](err); ok && failure.kind == slackAuth && failure.code != "unauthorized" {
			l.authFailed.Store(true)
			l.activity()
			return
		}
		if err == nil {
			l.setConnected(true)
			l.session(ctx, conn, run.cancel)
			l.setConnected(false)
			_ = conn.CloseNow()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(slackRetryDelay):
		}
	}
}

// open asks for a socket address and connects to it.
func (l *slackListener) open(ctx context.Context) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, slackOpenTimeout)
	defer cancel()
	payload, err := l.api.post(ctx, "apps.connections.open", l.token, form{})
	if err != nil {
		return nil, err
	}
	conn, _, err := websocket.Dial(ctx, text(payload, "url"), &websocket.DialOptions{
		HTTPClient:      l.api.socket,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, &slackError{kind: slackUnavailable}
	}
	conn.SetReadLimit(slackReadLimit)
	return conn, nil
}

// session receives until the connection ends, the reception is canceled, or
// a ping goes unanswered. Only the pong of the ping counts as an answer.
func (l *slackListener) session(ctx context.Context, conn *websocket.Conn, stop context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := make(chan []byte)
	go func() {
		defer close(frames)
		defer guardListener(stop)
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				data = []byte(base.UTF8Lossy(data))
			}
			select {
			case frames <- data:
			case <-ctx.Done():
				return
			}
		}
	}()
	ping := time.NewTimer(slackKeepalive)
	defer ping.Stop()
	// deadline is when the next ping is due, or its pong while it is awaited.
	deadline := time.Now().Add(slackKeepalive)
	var pong chan error
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			deadline = time.Now().Add(slackKeepalive)
			pong = make(chan error, 1)
			go func(deadline time.Time) {
				defer guardListener(stop)
				ctx, cancel := context.WithDeadline(ctx, deadline)
				defer cancel()
				pong <- conn.Ping(ctx)
			}(deadline)
		case err := <-pong:
			if err != nil {
				return
			}
			pong, deadline = nil, time.Now().Add(slackKeepalive)
			ping.Reset(slackKeepalive)
		case frame, open := <-frames:
			if !open {
				return
			}
			l.receiveFrame(ctx, conn, frame, deadline)
		}
	}
}

// receiveFrame queues a message's envelope, then acknowledges any envelope,
// both before the keepalive deadline and within ten seconds. Frames that
// are not JSON are skipped.
func (l *slackListener) receiveFrame(ctx context.Context, conn *websocket.Conn, frame []byte, deadline time.Time) {
	envelope, err := base.ParseJSON(frame)
	if err != nil {
		return
	}
	if event, ok := incomingEvent(envelope); ok {
		l.queueMu.Lock()
		l.queue = append(l.queue, event)
		l.queueMu.Unlock()
		l.activity()
	}
	if id := text(envelope, "envelope_id"); id != "" {
		ack, err := base.EncodeJSON(struct {
			EnvelopeID string `json:"envelope_id"`
		}{id})
		if err != nil {
			panic(err) // a string
		}
		ackBy := time.Now().Add(slackAckTimeout)
		if deadline.Before(ackBy) {
			ackBy = deadline
		}
		ctx, cancel := context.WithDeadline(ctx, ackBy)
		defer cancel()
		_ = conn.Write(ctx, websocket.MessageText, ack)
	}
}

// incomingEvent is the conversation message an envelope carries.
func incomingEvent(envelope any) (ChatEvent, bool) {
	if text(envelope, "type") != "events_api" {
		return ChatEvent{}, false
	}
	payload, _ := envelope.(map[string]any)["payload"].(map[string]any)
	raw, _ := payload["event"].(map[string]any)
	channel := text(raw, "channel")
	if text(raw, "type") != "message" || channel == "" {
		return ChatEvent{}, false
	}
	event, ok, err := slackEvent(channel, raw)
	return event, ok && err == nil
}
