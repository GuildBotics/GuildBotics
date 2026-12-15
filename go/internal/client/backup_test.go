package client

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/protocol"
)

type backupPeer struct {
	bytes.Buffer
	closed bool
	report string
}

func (p *backupPeer) Close() error { p.closed = true; return nil }

func (p *backupPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	var q protocol.BackupRequest
	if err := json.UnmarshalRead(req.Body, &q); err != nil {
		return nil, err
	}
	if q.Result == "" {
		h := http.Header{}
		h.Set("X-Backup-Kind", "light")
		return &http.Response{StatusCode: 200, Header: h, Body: p}, nil
	}
	if !p.closed {
		p.report = q.Result
	}
	return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
}

func TestBackupReportsLinkFailureBeforeInterruptingStream(t *testing.T) {
	root := t.TempDir()
	prev := filepath.Join(root, "guildbotics-light", "20260101T000000.000000000Z")
	if err := os.MkdirAll(prev, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prev, "same"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	peer := &backupPeer{}
	w := tar.NewWriter(peer)
	// The second identical entry hits EEXIST on the hard link.
	for range 2 {
		if err := w.WriteHeader(&tar.Header{Name: "same", Mode: 0600, PAXRecords: map[string]string{"GB.sha256": fmt.Sprintf("%x", sha256.Sum256(nil))}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	c := OwnerClient{http: &http.Client{Transport: peer}, origin: "http://example.invalid"}
	c.pullBackup(t.Context(), protocol.BackupDestination{Path: root, Light: 2, Full: 2})
	if !peer.closed || peer.report != "write" {
		t.Fatalf("closed=%t report=%q", peer.closed, peer.report)
	}
}
