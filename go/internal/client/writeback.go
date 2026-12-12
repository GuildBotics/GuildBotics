package client

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
)

type savedWriteback struct {
	Host         string     `json:"host"`
	Guest        string     `json:"guest"`
	Excluded     []string   `json:"excluded"`
	Copied       string     `json:"copied"`
	RootIdentity *[2]uint64 `json:"root_identity,omitzero"`
}

func validRunID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-')
	})
}

func writebackPath(data, id string) string {
	return filepath.Join(data, "run", "worktree-receipts", id+".json")
}

func saveWriteback(data, id string, copy *environment.WorktreeCopy, copied []byte) error {
	saved := savedWriteback{
		Host: copy.Host, Guest: copy.Guest, Excluded: copy.Excluded, Copied: string(copied),
		RootIdentity: writebackIdentity(copy.RootInfo()),
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return base.AtomicWrite(writebackPath(data, id), raw)
}

func loadWriteback(data, id string) (*savedWriteback, error) {
	raw, err := os.ReadFile(writebackPath(data, id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var saved savedWriteback
	if err := json.Unmarshal(raw, &saved, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *savedWriteback) copy(data string) (*environment.WorktreeCopy, error) {
	copy, err := environment.NewWorktreeCopy(s.Host, s.Guest, s.Excluded, filepath.Join(data, "run", "worktree-write-back.lock"))
	if err != nil {
		return nil, err
	}
	if current := writebackIdentity(copy.RootInfo()); current != nil && (s.RootIdentity == nil || *current != *s.RootIdentity) {
		//lint:ignore ST1005 Preserve the existing CLI sentence.
		return nil, errors.New("Working directory was replaced")
	}
	return copy, nil
}

func removeWriteback(data, id string) error {
	err := os.Remove(writebackPath(data, id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
