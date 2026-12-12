package workspace

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAClosedImageCanBeFlushed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.raw")
	write(t, path, "head")
	must(t, Flush(path))
	if got := read(t, path); got != "head" {
		t.Fatal(got)
	}
}

const cluster = 1 << 16

func TestOverlayMetadataCoversEveryL1Cluster(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		size     uint64
		entries  uint32
		clusters int
	}{
		{512 << 20, 1, 4},
		{512<<20 + 1, 2, 4},
		{16_794 << 20, 33, 4},
		{4<<40 + 1, 8193, 5},
	} {
		path := filepath.Join(dir, fmt.Sprintf("%d.qcow2", c.entries))
		_, err := CreateWorkOverlay(path, c.size)
		must(t, err)
		data, err := os.ReadFile(path)
		must(t, err)
		be := binary.BigEndian
		if be.Uint64(data[24:]) != c.size || be.Uint32(data[36:]) != c.entries ||
			be.Uint64(data[40:]) != 3*cluster || be.Uint64(data[cluster:]) != 2*cluster ||
			len(data) != c.clusters*cluster {
			t.Fatalf("%d: header %x, %d bytes", c.size, data[:104], len(data))
		}
		for i := range cluster / 2 {
			want := uint16(0)
			if i < c.clusters {
				want = 1
			}
			if got := be.Uint16(data[2*cluster+2*i:]); got != want {
				t.Fatalf("%d: refcount %d is %d", c.size, i, got)
			}
		}
		if !bytes.Equal(data[3*cluster:], make([]byte, len(data)-3*cluster)) {
			t.Fatalf("%d: L1 is not empty", c.size)
		}
	}
}

// The size of an ext4 file system is read from its superblock, whatever
// the file's length; anything else is refused.
func TestTheFileSystemsSizeComesFromItsSuperblock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fs.raw")
	sb := make([]byte, 1024)
	binary.LittleEndian.PutUint32(sb[0x04:], 5)
	binary.LittleEndian.PutUint32(sb[0x18:], 2)
	binary.LittleEndian.PutUint16(sb[0x38:], 0xEF53)
	file, err := os.Create(path)
	must(t, err)
	defer file.Close()
	must(t, file.Truncate(1<<20))
	_, err = file.WriteAt(sb, 1024)
	must(t, err)
	if n, err := Ext4Bytes(path); err != nil || n != 5*4096 {
		t.Fatal(n, err)
	}
	// 64-bit block counts.
	binary.LittleEndian.PutUint32(sb[0x60:], 0x80)
	binary.LittleEndian.PutUint32(sb[0x150:], 1)
	_, err = file.WriteAt(sb, 1024)
	must(t, err)
	if n, err := Ext4Bytes(path); err != nil || n != (1<<32+5)*4096 {
		t.Fatal(n, err)
	}
	for _, content := range []string{string(make([]byte, 4096)), "short"} {
		write(t, path, content)
		if _, err := Ext4Bytes(path); err == nil {
			t.Fatalf("%d bytes read as ext4", len(content))
		}
	}
}

func TestTheOverlayReadsRawBackingAndKeepsWritesAfterReopening(t *testing.T) {
	dir := t.TempDir()
	published := filepath.Join(dir, "disk.raw")
	base := filepath.Join(dir, CacheBase)
	overlay := filepath.Join(dir, "work.qcow2")
	// A qcow2 signature at the start of the raw image must be read as data.
	original := bytes.Repeat([]byte{0x12}, cluster)
	copy(original, "QFI\xfb")
	must(t, os.WriteFile(published, original, 0o666))
	must(t, os.Link(published, base))
	const size = 512 << 20
	_, err := CreateWorkOverlay(overlay, size)
	must(t, err)

	image := openQcow2(t, overlay)
	if image.backing != CacheBase || image.backingFormat != "raw" || image.size != size {
		t.Fatalf("backing %q (%q), %d bytes", image.backing, image.backingFormat, image.size)
	}
	data := image.read(0, 2*cluster)
	if !bytes.Equal(data[:cluster], original) || !bytes.Equal(data[cluster:], make([]byte, cluster)) {
		t.Fatal("the overlay does not read its backing image")
	}
	image.write(0, []byte("updated"))
	image.write(cluster, []byte("new block"))
	image.close()
	if got := read(t, published); got != string(original) {
		t.Fatal("the backing image changed")
	}
	must(t, os.Remove(published))

	image = openQcow2(t, overlay)
	data = image.read(0, 2*cluster)
	image.close()
	if string(data[:7]) != "updated" || !bytes.Equal(data[7:cluster], original[7:]) ||
		string(data[cluster:cluster+9]) != "new block" {
		t.Fatal("the writes were not kept")
	}
	if got := read(t, base); got != string(original) {
		t.Fatal("the backing image changed")
	}
}

// qcow2 is the least of a qcow2 v3 image that reads through a raw backing
// file and writes whole new clusters, allocating them by the refcounts.
type qcow2 struct {
	t                      *testing.T
	file                   *os.File
	dir                    string
	backing, backingFormat string
	size                   uint64
	l1                     uint64
	refcounts              uint64
}

const qcowOffsetMask = 0x00ff_ffff_ffff_fe00

func openQcow2(t *testing.T, path string) *qcow2 {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	must(t, err)
	q := &qcow2{t: t, file: file, dir: filepath.Dir(path)}
	h := q.at(0, 104)
	be := binary.BigEndian
	if string(h[:4]) != "QFI\xfb" || be.Uint32(h[4:]) != 3 || be.Uint32(h[20:]) != 16 ||
		be.Uint32(h[32:]) != 0 || be.Uint64(h[72:]) != 0 || be.Uint32(h[96:]) != 4 {
		t.Fatalf("not a qcow2 v3 image of 64 KiB clusters and 16-bit refcounts: %x", h)
	}
	q.size, q.l1 = be.Uint64(h[24:]), be.Uint64(h[40:])
	q.backing = string(q.at(be.Uint64(h[8:]), int(be.Uint32(h[16:]))))
	refcountTable := be.Uint64(h[48:])
	if be.Uint32(h[56:]) != 1 {
		t.Fatal("more than one refcount table cluster")
	}
	q.refcounts = be.Uint64(q.at(refcountTable, 8)) & qcowOffsetMask
	for ext := uint64(be.Uint32(h[100:])); ; {
		kind, n := be.Uint32(q.at(ext, 4)), be.Uint32(q.at(ext+4, 4))
		if kind == 0 {
			break
		}
		if kind == 0xE279_2ACA {
			q.backingFormat = string(q.at(ext+8, int(n)))
		}
		ext += 8 + (uint64(n)+7)/8*8
	}
	return q
}

func (q *qcow2) at(offset uint64, n int) []byte {
	b := make([]byte, n)
	if _, err := q.file.ReadAt(b, int64(offset)); err != nil {
		q.t.Fatal(err)
	}
	return b
}

func (q *qcow2) put(offset uint64, b []byte) {
	if _, err := q.file.WriteAt(b, int64(offset)); err != nil {
		q.t.Fatal(err)
	}
}

// entry is the address of the L2 entry of the guest offset, 0 when its
// L2 table is not allocated.
func (q *qcow2) l2Entry(offset uint64) (uint64, uint64) {
	l1Entry := q.l1 + offset/(cluster*cluster/8)*8
	l2 := binary.BigEndian.Uint64(q.at(l1Entry, 8)) & qcowOffsetMask
	if l2 == 0 {
		return l1Entry, 0
	}
	return l1Entry, l2 + offset/cluster%(cluster/8)*8
}

// cluster is the host offset of the guest cluster at offset, 0 when it
// reads from the backing file.
func (q *qcow2) cluster(offset uint64) uint64 {
	if _, entry := q.l2Entry(offset); entry != 0 {
		return binary.BigEndian.Uint64(q.at(entry, 8)) & qcowOffsetMask
	}
	return 0
}

func (q *qcow2) backingCluster(offset uint64) []byte {
	data := make([]byte, cluster)
	backing, err := os.ReadFile(filepath.Join(q.dir, q.backing))
	if err != nil {
		q.t.Fatal(err)
	}
	if offset < uint64(len(backing)) {
		copy(data, backing[offset:])
	}
	return data
}

func (q *qcow2) read(offset uint64, n int) []byte {
	var out []byte
	for at := offset; at < offset+uint64(n); at += cluster {
		if host := q.cluster(at); host != 0 {
			out = append(out, q.at(host, cluster)...)
		} else {
			out = append(out, q.backingCluster(at)...)
		}
	}
	return out
}

// allocate takes the first cluster the refcount block counts as free.
func (q *qcow2) allocate() uint64 {
	for i := range uint64(cluster / 2) {
		if binary.BigEndian.Uint16(q.at(q.refcounts+2*i, 2)) == 0 {
			q.put(q.refcounts+2*i, []byte{0, 1})
			q.put(i*cluster, make([]byte, cluster))
			return i * cluster
		}
	}
	q.t.Fatal("no free cluster")
	return 0
}

// write writes data inside one guest cluster, copying the rest of a new
// cluster from the backing file.
func (q *qcow2) write(offset uint64, data []byte) {
	const copied = 1 << 63
	l1Entry, entry := q.l2Entry(offset)
	if entry == 0 {
		q.put(l1Entry, binary.BigEndian.AppendUint64(nil, q.allocate()|copied))
		_, entry = q.l2Entry(offset)
	}
	host := q.cluster(offset)
	if host == 0 {
		start := offset / cluster * cluster
		content := q.backingCluster(start)
		host = q.allocate()
		q.put(host, content)
		q.put(entry, binary.BigEndian.AppendUint64(nil, host|copied))
	}
	q.put(host+offset%cluster, data)
}

func (q *qcow2) close() {
	if err := errors.Join(q.file.Sync(), q.file.Close()); err != nil {
		q.t.Fatal(err)
	}
}
