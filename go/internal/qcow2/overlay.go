// Package qcow2 creates writable overlays over raw virtual disks.
package qcow2

import (
	"encoding/binary"
	"errors"
	"os"
)

const cluster = 1 << 16

// Create creates an empty qcow2 v3 overlay on the raw image
// at backing. All guest writes go to the overlay. The backing format is
// explicit so a raw image whose contents resemble a qcow2 header is still
// opened as raw. Returns the bytes written to the new header and refcount
// metadata.
func Create(path, backing string, size uint64) (uint64, error) {
	const (
		headerLen = 104
		// L2 entries are 8 bytes; each maps one data cluster.
		l1Coverage    = (cluster / 8) * cluster
		l1Offset      = 3 * cluster
		backingOffset = headerLen + 16 + 8
	)
	l1Entries := divCeil(size, l1Coverage)
	l1Clusters := divCeil(l1Entries*8, cluster)
	metadataClusters := 3 + l1Clusters
	// The single refcount block must cover all preallocated clusters.
	if size == 0 || metadataClusters > cluster/2 {
		return 0, errors.New("unsupported disk size for a qcow2 overlay")
	}

	metadata := make([]byte, l1Offset)
	header := metadata[:cluster]
	be := binary.BigEndian
	copy(header, "QFI\xfb")
	be.PutUint32(header[4:], 3)
	be.PutUint64(header[8:], backingOffset)
	be.PutUint32(header[16:], uint32(len(backing)))
	be.PutUint32(header[20:], 16)
	be.PutUint64(header[24:], size)
	be.PutUint32(header[36:], uint32(l1Entries))
	be.PutUint64(header[40:], l1Offset)
	be.PutUint64(header[48:], cluster)
	be.PutUint32(header[56:], 1)
	be.PutUint32(header[96:], 4)
	be.PutUint32(header[100:], headerLen)
	be.PutUint32(header[104:], 0xE279_2ACA)
	be.PutUint32(header[108:], 3)
	copy(header[112:], "raw")
	copy(header[backingOffset:], backing)

	// The refcount table points at cluster 2, which counts itself as well
	// as the header, the table and every L1 cluster. L1 starts all zero.
	be.PutUint64(metadata[cluster:], 2*cluster)
	for i := range metadataClusters {
		be.PutUint16(metadata[2*cluster+2*i:], 1)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return 0, err
	}
	_, err = file.Write(metadata)
	if err == nil {
		err = file.Truncate(int64(metadataClusters * cluster))
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		_ = os.Remove(path)
		return 0, err
	}
	return uint64(len(metadata)), nil
}

func divCeil(a, b uint64) uint64 { return a/b + min(a%b, 1) }
