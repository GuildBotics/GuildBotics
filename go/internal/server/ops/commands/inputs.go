package commands

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/vm"
)

const (
	// MaxInputFile is the most an uploaded file holds.
	MaxInputFile = 20 << 20
	// InputFileRequestLimit is the most an upload's request body holds.
	InputFileRequestLimit = MaxInputFile + 64<<10
	// maxInputFiles is the most uploads a run selects.
	maxInputFiles = 100
	// inputNameChars is the most characters an uploaded file's name keeps.
	inputNameChars = 60
	// pendingInput is the name an upload is written under until it is
	// whole.
	pendingInput = ".upload"
)

// Inputs are the files uploaded for runs, each in a directory of its own
// named by its ID, kept independently of any run for as long as a run's
// files are, until a run selects them explicitly.
type Inputs struct{ Root string }

// InputsOf are the uploads of the machine's records data.
func InputsOf(data string) Inputs { return Inputs{Root: filepath.Join(data, "command_inputs")} }

// errInvalidInput is a selection of uploads that names none that is kept.
var errInvalidInput = errors.New("invalid upload selection")

func inputID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdefABCDEF") == ""
}

func expired(dir *base.Dir) (bool, error) {
	info, err := dir.File().Stat()
	if err != nil {
		return false, err
	}
	return time.Since(info.ModTime()) >= environment.RunFilesRetention, nil
}

// Mounts are the uploads ids selects, each read-only at its own path in the
// microVM. A selection of more than a run takes, or of an upload not kept,
// is refused.
func (s Inputs) Mounts(ids []string) ([]vm.Mount, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxInputFiles {
		return nil, errInvalidInput
	}
	root, err := base.OpenHostDirectory(s.Root, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var mounts []vm.Mount
	for _, id := range ids {
		if !inputID(id) {
			return nil, errInvalidInput
		}
		dir, err := root.OpenDir(id)
		if err != nil {
			return nil, err
		}
		old, err := expired(dir)
		dir.Close()
		if err != nil {
			return nil, err
		}
		if old {
			return nil, errInvalidInput
		}
		host := filepath.Join(root.Path(), id)
		guest, err := environment.GuestPath(host)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, vm.Mount{Guest: guest, Host: host, Readonly: true})
	}
	return mounts, nil
}

// Prune removes the uploads past their retention.
func (s Inputs) Prune() error {
	root, err := base.OpenHostDirectory(s.Root, true)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := root.ReadDir()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !inputID(entry.Name()) {
			continue
		}
		dir, err := root.OpenDir(entry.Name())
		if err != nil {
			continue
		}
		old, err := expired(dir)
		dir.Close()
		if err != nil {
			return err
		}
		if old {
			if err := os.RemoveAll(filepath.Join(root.Path(), entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Problem is why the uploads cannot be kept, "" when they can.
func (s Inputs) Problem() string {
	if err := s.Prune(); err != nil {
		return err.Error()
	}
	return ""
}

// inputName is the name an upload keeps of the name its client sent: the
// last part of the path, trimmed, without control characters, at most
// inputNameChars characters, and "file" when nothing is left.
func inputName(sent string) string {
	if i := strings.LastIndexAny(sent, `/\`); i >= 0 {
		sent = sent[i+1:]
	}
	var name []rune
	for _, r := range strings.TrimFunc(sent, unicode.IsSpace) {
		if len(name) == inputNameChars {
			break
		}
		if !unicode.IsControl(r) {
			name = append(name, r)
		}
	}
	if text := string(name); text != "" && text != "." && text != ".." {
		return text
	}
	return "file"
}

// ErrInputTooLarge is an upload larger than MaxInputFile.
var ErrInputTooLarge = errors.New("upload too large")

// ErrInputEmpty is an upload with nothing in it.
var ErrInputEmpty = errors.New("upload empty")

// InputUnreadable is an upload whose bytes could not be read.
type InputUnreadable struct{ Err error }

func (e InputUnreadable) Error() string { return e.Err.Error() }

// Upload keeps what content holds under the name its client sent, in a
// directory of its own; the upload's ID and path. content is read up to
// MaxInputFile; a read that fails is InputUnreadable, and nothing is kept
// of an upload that is refused.
func (s Inputs) Upload(sent string, content io.Reader) (id, path string, err error) {
	if err := s.Prune(); err != nil {
		return "", "", err
	}
	root, err := base.OpenHostDirectory(s.Root, true)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	id = strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := root.Mkdir(id, 0o700); err != nil {
		return "", "", err
	}
	dir, err := root.OpenDir(id)
	if err != nil {
		return "", "", err
	}
	defer dir.Close()
	file, err := dir.OpenFile(pendingInput, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", err
	}
	kept := false
	defer func() {
		if !kept {
			_ = dir.Remove(pendingInput)
		}
	}()
	size, err := io.Copy(file, io.LimitReader(readerOnly{content}, MaxInputFile+1))
	if closeErr := file.Close(); err == nil && closeErr != nil {
		return "", "", closeErr
	}
	switch {
	case err != nil && errors.As(err, new(readFailure)):
		return "", "", InputUnreadable{err}
	case err != nil:
		return "", "", err
	case size > MaxInputFile:
		return "", "", ErrInputTooLarge
	case size == 0:
		return "", "", ErrInputEmpty
	}
	name := inputName(sent)
	if err := dir.Rename(pendingInput, name); err != nil {
		return "", "", err
	}
	kept = true
	return id, filepath.Join(root.Path(), id, name), nil
}

// readerOnly marks the errors of the reader it wraps, so that a failure to
// read the upload is told from a failure to write it.
type readerOnly struct{ io.Reader }

type readFailure struct{ error }

func (r readerOnly) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		err = readFailure{err}
	}
	return n, err
}
