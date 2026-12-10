package vm

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"path"
	"strings"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	// privateHomeMiB is the size of a private session's home in memory,
	// which also holds what bundled tools extract and cache.
	privateHomeMiB = 512
	// captureTimeout is how long reading a private session's files back may take.
	captureTimeout = 90 * time.Second
)

// privateFiles writes the files given as JSON on its standard input, which
// the runtime does not record: never through a link, readable only by
// their owner.
const privateFiles = `
import base64,json,os,sys
from pathlib import Path
for name,data in json.load(sys.stdin).items():
 p=Path(name)
 if not p.is_absolute() or '..' in p.parts: raise ValueError('invalid private path')
 for parent in [p,*p.parents]:
  if parent.is_symlink(): raise ValueError('private path is a link')
 p.parent.mkdir(parents=True,exist_ok=True,mode=0o700)
 fd=os.open(p,os.O_WRONLY|os.O_CREAT|os.O_TRUNC|os.O_NOFOLLOW,0o600)
 with os.fdopen(fd,'wb') as out: out.write(base64.b64decode(data,validate=True))
`

// Dialogue is how a private session's process talks: in a terminal or not,
// what is typed to it after its input, and where what it writes is shown.
// Input closed ends its input; nil, it ends after the process's Stdin.
type Dialogue struct {
	Interactive bool
	Input       <-chan []byte
	Output      func([]byte)
}

// PrivateSession is how a private session's process ended, and the files
// read back after it.
type PrivateSession struct {
	Ended    Ended
	EndedErr error
	Files    map[string][]byte
	FilesErr error
}

func privateFailed() error   { return runtimeFailure("private_failed", nil) }
func transferFailed() error  { return runtimeFailure("private_transfer_failed", nil) }
func privateTimedOut() error { return runtimeFailure("private_timed_out", nil) }

// Private runs p in a microVM of its own whose files are given on standard
// input, and reads back the regular files named by capture, even when p
// failed or was cancelled through ctx. Credentials enter and leave that way
// because the runtime records neither, while it copies what a process
// writes into its log on the host's disk: p's output reaches only
// d.Output, which must show no credential.
func (r *Runtime) Private(ctx context.Context, b Boot, p Process, files map[string][]byte, capture []string, d Dialogue) (PrivateSession, error) {
	b.ScratchMiB = privateHomeMiB
	m, err := r.Start(ctx, b)
	if err != nil {
		return PrivateSession{}, err
	}
	encoded := map[string]string{}
	for name, data := range files {
		encoded[name] = base64.StdEncoding.EncodeToString(data)
	}
	input, err := json.Marshal(encoded)
	if err != nil {
		m.Close()
		return PrivateSession{}, transferFailed()
	}
	setup, err := m.private(ctx, Process{
		Argv: []string{"/opt/guildbotics/venv/bin/python", "-B", "-c", privateFiles}, Cwd: "/", Stdin: input,
	}, Dialogue{Output: func([]byte) {}})
	if err != nil || setup.Code != 0 {
		m.Close()
		return PrivateSession{}, transferFailed()
	}
	return privateTransaction(
		func() (Ended, error) { return m.private(ctx, p, d) },
		// A process the provider left running holds neither the reading nor
		// the stop after it open.
		func() (map[string][]byte, error) {
			reading, cancel := context.WithTimeout(context.WithoutCancel(ctx), captureTimeout)
			defer cancel()
			return captureFiles(reading, sandboxFiles{m.sandbox.FS()}, capture)
		},
		m.Close), nil
}

// privateTransaction runs the process, then reads its files back, then stops
// the microVM, whatever each one before did.
func privateTransaction(execute func() (Ended, error), capture func() (map[string][]byte, error), close func()) PrivateSession {
	var s PrivateSession
	s.Ended, s.EndedErr = execute()
	s.Files, s.FilesErr = capture()
	close()
	return s
}

// private runs p as d says, killing it when it fails, is cancelled through
// ctx or has run too long.
func (m *Machine) private(ctx context.Context, p Process, d Dialogue) (Ended, error) {
	handle, err := m.sandbox.ExecStream(ctx, p.Argv[0], p.Argv[1:], msb.WithExecCwd(p.Cwd),
		msb.WithExecEnv(p.Env), msb.WithExecStdinPipe(), msb.WithExecTTY(d.Interactive))
	if err != nil {
		return Ended{}, privateFailed()
	}
	defer handle.Close()
	limit := 90 * time.Second
	if d.Interactive {
		limit = 30 * time.Minute
	}
	talking, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stdin := sink{handle.TakeStdin(), talking}
	ended, err := privateDialogue(talking, handle, stdin, p.Stdin, d.Input, d.Output)
	if err == nil {
		return ended, nil
	}
	// The files are read back only once their writer has stopped.
	killing := context.WithoutCancel(ctx)
	_ = handle.Kill(killing)
	waiting, stop := context.WithTimeout(killing, stopTimeout)
	defer stop()
	for {
		event, err := handle.Recv(waiting)
		if err != nil || event.Kind == msb.ExecEventExited || event.Kind == msb.ExecEventFailed || event.Kind == msb.ExecEventDone {
			break
		}
	}
	switch {
	case ctx.Err() != nil:
		return Ended{}, runtimeFailure("private_cancelled", nil)
	case talking.Err() != nil:
		return Ended{}, privateTimedOut()
	}
	return Ended{}, err
}

// privateInput is a process's standard input: Send sends bytes, End ends
// it, and each says whether it was done.
type privateInput interface {
	Send(data []byte) bool
	End() bool
}

type sink struct {
	in  *msb.ExecSink
	ctx context.Context
}

func (s sink) Send(data []byte) bool {
	_, err := s.in.WriteCtx(s.ctx, data)
	return err == nil
}

func (s sink) End() bool { return s.in.Close() == nil }

// privateDialogue sends initial and then what input gives to stdin, shows
// what the process writes, and reads its standard output until it exits.
// Sending fails at random once a process has exited, and then its exit says
// how it ended; a process that has not exited stopTimeout after a send
// failed has failed.
func privateDialogue(ctx context.Context, from events, stdin privateInput, initial []byte,
	input <-chan []byte, output func([]byte)) (Ended, error) {
	reading, stopReading := context.WithCancel(ctx)
	received := make(chan *msb.ExecEvent)
	go func() {
		defer close(received)
		for {
			event, err := from.Recv(reading)
			if err != nil || event.Kind == msb.ExecEventDone {
				return
			}
			select {
			case received <- event:
			case <-reading.Done():
				return
			}
		}
	}()
	defer func() {
		stopReading()
		for range received {
		}
	}()
	sent := stdin.Send(initial)
	if sent && input == nil {
		sent = stdin.End()
	}
	var refused <-chan time.Time
	if !sent {
		refused = time.After(stopTimeout)
	}
	ended := Ended{Code: -1}
	for {
		offered := input
		if !sent {
			offered = nil
		}
		select {
		case <-ctx.Done():
			return Ended{}, ctx.Err()
		case data, ok := <-offered:
			if ok {
				sent = stdin.Send(data)
			} else {
				sent, input = stdin.End(), nil
			}
			if !sent {
				refused = time.After(stopTimeout)
			}
		case <-refused:
			return Ended{}, privateFailed()
		case event, ok := <-received:
			if !ok {
				if !sent || ctx.Err() != nil {
					return Ended{}, privateFailed()
				}
				return ended, nil
			}
			switch event.Kind {
			case msb.ExecEventStdout:
				output(event.Data)
				ended.Reply = append(ended.Reply, event.Data...)
				if len(ended.Reply) > replyLimit {
					return Ended{}, privateFailed()
				}
			case msb.ExecEventStderr:
				output(event.Data)
			case msb.ExecEventExited:
				ended.Code = event.ExitCode
				return ended, nil
			case msb.ExecEventFailed:
				return Ended{}, privateFailed()
			}
		}
	}
}

// guestEntry is what a guest path is, its links not followed.
type guestEntry int

const (
	guestMissing guestEntry = iota
	guestDirectory
	guestFile
	guestLink
	guestOther
)

// guestFiles are the guest's files as its agent reaches them.
type guestFiles interface {
	// entry is what name is in the directory dir, and its size.
	entry(ctx context.Context, dir, name string) (guestEntry, int64, error)
	// read reads the file at path, refusing more than size bytes.
	read(ctx context.Context, path string, size int64) ([]byte, error)
}

// captureFiles reads the regular files named, which are absolute and climb
// nowhere, and skips the missing ones. A link at any of a name's components
// refuses them all: each is looked up in its directory's listing, which
// does not follow it. The guest may still swap a file for a link before it
// is read; reading stays bounded by the size seen, and gives the host only
// what the guest could have written into the file itself.
func captureFiles(ctx context.Context, guest guestFiles, names []string) (map[string][]byte, error) {
	files := map[string][]byte{}
	var total int64
names:
	for _, name := range names {
		if !strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") {
			return nil, transferFailed()
		}
		dir, entry, size := "/", guestOther, int64(0)
		parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' })
		for i, part := range parts {
			var err error
			if entry, size, err = guest.entry(ctx, dir, part); err != nil {
				return nil, transferFailed()
			}
			switch {
			case entry == guestMissing:
				continue names
			case entry == guestLink:
				return nil, transferFailed()
			case i < len(parts)-1 && entry != guestDirectory:
				// What is under a file is missing.
				continue names
			}
			dir = path.Join(dir, part)
		}
		if entry != guestFile {
			return nil, transferFailed()
		}
		if total += size; total > replyLimit {
			return nil, transferFailed()
		}
		data, err := guest.read(ctx, name, size)
		if err != nil {
			return nil, transferFailed()
		}
		files[name] = data
	}
	return files, nil
}

// sandboxFiles are a microVM's files through its agent.
type sandboxFiles struct{ fs *msb.SandboxFSOps }

func (s sandboxFiles) entry(ctx context.Context, dir, name string) (guestEntry, int64, error) {
	listed, err := s.fs.List(ctx, dir)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range listed {
		if path.Base(e.Path) != name {
			continue
		}
		switch e.Kind {
		case msb.FsEntryKindDirectory:
			return guestDirectory, 0, nil
		case msb.FsEntryKindFile:
			return guestFile, e.Size, nil
		case msb.FsEntryKindSymlink:
			return guestLink, 0, nil
		}
		return guestOther, 0, nil
	}
	return guestMissing, 0, nil
}

func (s sandboxFiles) read(ctx context.Context, path string, size int64) ([]byte, error) {
	stream, err := s.fs.ReadStream(ctx, path)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var data []byte
	for {
		chunk, err := stream.Recv(ctx)
		if err != nil {
			return nil, err
		}
		if chunk == nil {
			return data, nil
		}
		if data = append(data, chunk...); int64(len(data)) > size {
			return nil, errors.New("the file grew while it was read")
		}
	}
}
