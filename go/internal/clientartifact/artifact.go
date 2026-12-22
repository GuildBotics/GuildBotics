// Package clientartifact verifies client binaries from CI before distribution.
package clientartifact

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"strings"

	"guildbotics/go/internal/protocol"
)

// entry reads at most limit bytes of the archive's entry name.
func entry(archive *zip.Reader, name string, limit int64) ([]byte, error) {
	file, err := archive.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("oversized client artifact entry")
	}
	return data, err
}

// Unpack reads only the exact entries of the distribution contract.
func Unpack(target protocol.ClientTarget, archive []byte, commit string) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	built, err := entry(reader, "client-release/commit", 41)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(built)) != commit {
		return nil, errors.New("client artifact belongs to another commit")
	}
	binary, err := entry(reader, "client-release/"+target.Binary, 128<<20)
	if err != nil {
		return nil, err
	}
	hash, err := entry(reader, "client-release/sha256", 65)
	if err != nil {
		return nil, err
	}
	if protocol.ClientDigest(binary) != strings.TrimSpace(string(hash)) {
		return nil, errors.New("client sha256 mismatch")
	}
	return binary, nil
}
