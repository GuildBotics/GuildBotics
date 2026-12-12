package workspace

import (
	"encoding/binary"
	"errors"
	"os"

	overlay "guildbotics/go/internal/qcow2"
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

// CacheBase is the name of the raw image a work overlay reads through,
// beside the overlay.
const CacheBase = "cache-base.raw"

// CreateWorkOverlay creates the writable layer over the adjacent cache image.
func CreateWorkOverlay(path string, size uint64) (uint64, error) {
	return overlay.Create(path, CacheBase, size)
}
