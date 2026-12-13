package protocol

import (
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"guildbotics/go/internal/base"
)

// Every program of the machine finds the server the same way: its port, and
// the machine's lock that names the process holding that port.

const (
	// PortEnv names the port the server listens on.
	PortEnv = "GUILDBOTICS_SERVER_PORT"
	// DefaultPort is the port when PortEnv names none.
	DefaultPort = 7878
	// LockFile is the machine's server lock, under the data directory.
	LockFile = "run/app-api.lock"
	// PortNoticePrefix starts the line on stdout that tells a launcher the
	// server listens on the port.
	PortNoticePrefix = "GUILDBOTICS_APP_API_PORT="
)

// ParsePort reads the port as PortEnv names it: blank is DefaultPort, else
// only ASCII digits naming 1-65535. The error is a sentence in language.
func ParsePort(raw, language string) (int, error) {
	raw = strings.TrimFunc(raw, unicode.IsSpace)
	if raw == "" {
		return DefaultPort, nil
	}
	digits := !strings.ContainsFunc(raw, func(r rune) bool { return r < '0' || r > '9' })
	port, err := strconv.ParseUint(raw, 10, 16)
	if !digits || err != nil || port == 0 {
		return 0, errors.New(base.T(language, "runtime.service_lock.invalid_port",
			"variable", PortEnv, "value", strconv.Quote(raw)))
	}
	return int(port), nil
}

// RunningServer is the holder of the machine's lock as its record names it.
type RunningServer struct {
	PID  int `json:"pid"`
	Port int `json:"port"`
}

// Running is the server holding the machine's lock under data, or nil when
// none holds it: a record left on an unlocked file names no running server.
// The error for a held lock with an unreadable record is a sentence in
// language.
func Running(data, language string) (*RunningServer, error) {
	file, err := os.OpenFile(filepath.Join(data, LockFile), os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	probe, err := os.OpenFile(file.Name(), os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	lock, err := base.TryLockFile(probe)
	if lock != nil {
		lock.Release()
		return nil, nil
	}
	_ = probe.Close()
	if err != nil {
		return nil, err
	}
	// The record follows the first byte, which Windows holds locked.
	record, err := io.ReadAll(io.NewSectionReader(file, 1, 4096))
	if err != nil {
		return nil, err
	}
	var owner RunningServer
	if err := base.DecodeJSON(record, &owner); err != nil {
		return nil, base.RecordDecodeError(language, file.Name(), err)
	}
	if owner.PID <= 0 || owner.Port <= 0 || owner.Port > 65535 {
		return nil, errors.New(base.T(language, "runtime.service_lock.invalid_metadata"))
	}
	return &owner, nil
}

// HoldLock takes the machine's lock under data for the server on port,
// recording the process and port after the first byte, which Windows holds
// locked. The holder keeps it for its whole life. The error for a lock
// another server holds is a sentence in language.
func HoldLock(data string, port int, language string) (*base.FileLock, error) {
	lock, err := base.TryLock(filepath.Join(data, LockFile))
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, errors.New(base.T(language, "runtime.service_lock.already_running"))
	}
	record, err := json.Marshal(RunningServer{os.Getpid(), port})
	if err == nil {
		err = writeRecord(lock.File(), append(append([]byte{' '}, record...), '\n'))
	}
	if err != nil {
		lock.Release()
		return nil, err
	}
	return lock, nil
}

func writeRecord(file *os.File, record []byte) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteAt(record, 0); err != nil {
		return err
	}
	return file.Sync()
}
