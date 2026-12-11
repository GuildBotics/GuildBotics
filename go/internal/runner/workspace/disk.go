package workspace

import (
	"encoding/binary"
	"errors"
	"os"
)

// On-disk formats used by the runner's dependency cache.

// Flush makes what was written to path reach the file before it is read
// elsewhere. Windows flushes only through a handle that may write.
func Flush(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	err = file.Sync()
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// Ext4Bytes is the size of the ext4 file system on the image path, from
// its superblock: it can be smaller than the file.
func Ext4Bytes(path string) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	sb := make([]byte, 1024)
	if _, err := file.ReadAt(sb, 1024); err != nil {
		return 0, err
	}
	u32At := func(at int) uint64 { return uint64(binary.LittleEndian.Uint32(sb[at:])) }
	if binary.LittleEndian.Uint16(sb[0x38:]) != 0xEF53 {
		return 0, errors.New("not an ext4 file system")
	}
	log := u32At(0x18)
	if log > 6 {
		return 0, errors.New("an unknown block size")
	}
	// INCOMPAT_64BIT: the block count has a high half.
	var high uint64
	if u32At(0x60)&0x80 != 0 {
		high = u32At(0x150)
	}
	return (high<<32 | u32At(0x04)) << (10 + log), nil
}

const cluster = 1 << 16

// CacheBase is the name of the raw image a work overlay reads through,
// beside the overlay.
const CacheBase = "cache-base.raw"

// CreateWorkOverlay creates an empty qcow2 v3 overlay on the raw image
// beside it. All guest writes go to the overlay. The backing format is
// explicit so a raw image whose contents resemble a qcow2 header is still
// opened as raw. Returns the bytes written to the new header and refcount
// metadata.
func CreateWorkOverlay(path string, size uint64) (uint64, error) {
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
		return 0, errors.New("unsupported /work size for a qcow2 overlay")
	}

	metadata := make([]byte, l1Offset)
	header := metadata[:cluster]
	be := binary.BigEndian
	copy(header, "QFI\xfb")
	be.PutUint32(header[4:], 3)
	be.PutUint64(header[8:], backingOffset)
	be.PutUint32(header[16:], uint32(len(CacheBase)))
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
	copy(header[backingOffset:], CacheBase)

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
