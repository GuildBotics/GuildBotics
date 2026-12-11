package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/zeebo/xxh3"
)

// The Rust build's store: a redb 4.4 file (file format 3), read without
// redb, only to move it into this build's store. Every page read is
// checked against the checksum its parent holds, and a file its last
// writer did not close is refused, since only redb can repair it.

// redbMagic starts every redb file.
var redbMagic = []byte{'r', 'e', 'd', 'b', 0x1A, 0x0A, 0xA9, 0x0D, 0x0A}

const (
	redbHeaderSize = 64 + 2*redbSlotSize
	redbSlotSize   = 128
	redbFormat     = 3
	// redbPageSize is the only page size redb opens, and so the only one
	// the Rust build wrote.
	redbPageSize     = 4096
	redbMaxPageIndex = 0x000F_FFFF
	redbMaxPageOrder = 20
	redbLeaf         = 1
	redbBranch       = 2
	// redbNormalTable is a table of single values (not a multimap).
	redbNormalTable = 3
	// redbByteType is the type name of `&[u8]`, after its classification
	// byte.
	redbByteType = "&[u8]"
)

// IsRedb is whether the file at path is a redb file. A missing file is not.
func IsRedb(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, len(redbMagic))
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false, err
	}
	return bytes.Equal(head[:n], redbMagic), nil
}

// Redb is a closed redb file opened for reading.
type Redb struct {
	file *os.File
	path string
	// pageSize, regionBytes and regionHeader place a page in the file.
	pageSize, regionBytes, regionHeader, size uint64
	tables                                    []RedbTable
}

// RedbTable is one table of a redb file.
type RedbTable struct {
	Name string
	// Length is the number of entries the table records.
	Length uint64
	root   *redbTree
}

// redbTree is a B-tree's root page, the checksum of that page and the
// number of entries under it.
type redbTree struct {
	page     uint64
	checksum [16]byte
	length   uint64
}

func readTree(b []byte) *redbTree {
	t := &redbTree{page: binary.LittleEndian.Uint64(b), length: binary.LittleEndian.Uint64(b[24:])}
	copy(t.checksum[:], b[8:24])
	return t
}

// OpenRedb opens the redb file at path and reads its table definitions.
func OpenRedb(path string) (*Redb, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	d := &Redb{file: f, path: path}
	if err := d.readHeader(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

// Close closes the file.
func (d *Redb) Close() error { return d.file.Close() }

// Tables are the file's tables, by name.
func (d *Redb) Tables() []RedbTable { return d.tables }

func (d *Redb) readHeader() error {
	info, err := d.file.Stat()
	if err != nil {
		return err
	}
	d.size = uint64(info.Size())
	header := make([]byte, redbHeaderSize)
	if _, err := d.file.ReadAt(header, 0); err != nil {
		return fmt.Errorf("not a redb file: %w", err)
	}
	if !bytes.Equal(header[:len(redbMagic)], redbMagic) {
		return errors.New("not a redb file")
	}
	god := header[9]
	if god&2 != 0 {
		return errors.New("its last writer did not close it: stop the Rust build's server, or if it is not running, start and stop it once to repair the file")
	}
	u32 := func(at int) uint64 { return uint64(binary.LittleEndian.Uint32(header[at:])) }
	d.pageSize = u32(12)
	headerPages, maxPages, fullRegions, trailingPages := u32(16), u32(20), u32(24), u32(28)
	if d.pageSize != redbPageSize || maxPages == 0 ||
		maxPages > redbMaxPageIndex+1 || headerPages > redbMaxPageIndex+1 || trailingPages > maxPages {
		return errors.New("invalid page or region size")
	}
	d.regionHeader = headerPages * d.pageSize
	d.regionBytes = d.regionHeader + maxPages*d.pageSize
	length := d.pageSize + fullRegions*d.regionBytes
	if trailingPages > 0 {
		length += d.regionHeader + trailingPages*d.pageSize
	}
	if length != d.size {
		return fmt.Errorf("the file has %d bytes; its regions take %d", d.size, length)
	}
	slot := header[64+int(god&1)*redbSlotSize:][:redbSlotSize]
	if slot[0] != redbFormat {
		return fmt.Errorf("file format %d; only format %d is read", slot[0], redbFormat)
	}
	if !redbChecksumOK(slot[:redbSlotSize-16], slot[redbSlotSize-16:]) {
		return errors.New("the commit slot does not match its checksum")
	}
	if slot[1] == 0 {
		return nil
	}
	return d.walk(readTree(slot[8:40]), func(key, value []byte) error {
		table, err := readTableDefinition(string(key), value)
		if err == nil {
			d.tables = append(d.tables, table)
		}
		return err
	})
}

// readTableDefinition reads redb's definition of a table of byte keys and
// byte values.
func readTableDefinition(name string, b []byte) (RedbTable, error) {
	const fixed = 1 + 8 + 1 + 32 + 2*(1+4) + 2*4 + 4
	if len(b) < fixed || b[0] != redbNormalTable {
		return RedbTable{}, fmt.Errorf("table %s is not a table of single values", name)
	}
	table := RedbTable{Name: name, Length: binary.LittleEndian.Uint64(b[1:])}
	if b[9] != 0 {
		table.root = readTree(b[10:42])
		if table.root.length != table.Length {
			return RedbTable{}, fmt.Errorf("table %s records %d entries and its tree %d", name, table.Length, table.root.length)
		}
	} else if table.Length != 0 {
		return RedbTable{}, fmt.Errorf("table %s records %d entries and has no tree", name, table.Length)
	}
	keyTypeLength := int(binary.LittleEndian.Uint32(b[fixed-4:]))
	types := b[fixed:]
	if b[42] != 0 || b[47] != 0 || keyTypeLength < 1 || keyTypeLength > len(types) ||
		string(types[1:keyTypeLength]) != redbByteType || len(types) == keyTypeLength ||
		string(types[keyTypeLength+1:]) != redbByteType {
		return RedbTable{}, fmt.Errorf("table %s is not a table of byte keys and byte values", name)
	}
	return table, nil
}

// Scan calls f with every entry of table, in key order. The slices stay
// valid after f returns.
func (d *Redb) Scan(table RedbTable, f func(key, value []byte) error) error {
	if table.root == nil {
		return nil
	}
	var n uint64
	err := d.walk(table.root, func(key, value []byte) error {
		n++
		return f(key, value)
	})
	if err == nil && n != table.Length {
		err = fmt.Errorf("table %s records %d entries and has %d", table.Name, table.Length, n)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", d.path, err)
	}
	return nil
}

// walk calls f with every entry of the tree, checking each page against the
// checksum that refers to it.
func (d *Redb) walk(tree *redbTree, f func(key, value []byte) error) error {
	return d.walkPage(tree.page, tree.checksum[:], f)
}

func (d *Redb) walkPage(number uint64, checksum []byte, f func(key, value []byte) error) error {
	page, err := d.page(number)
	if err != nil {
		return err
	}
	u16 := func(at int) int { return int(binary.LittleEndian.Uint16(page[at:])) }
	end := func(at int) (int, error) {
		if at+4 > len(page) {
			return 0, fmt.Errorf("page %#x is corrupted", number)
		}
		v := int(binary.LittleEndian.Uint32(page[at:]))
		if v > len(page) {
			return 0, fmt.Errorf("page %#x is corrupted", number)
		}
		return v, nil
	}
	n := u16(2)
	switch page[0] {
	case redbLeaf:
		if n == 0 {
			return fmt.Errorf("page %#x is an empty leaf", number)
		}
		start := 4 + 8*n
		valueStart, err := end(4 + 4*(n-1))
		if err != nil {
			return err
		}
		used, err := end(4 + 4*n + 4*(n-1))
		if err != nil || !redbChecksumOK(page[:used], checksum) {
			return errors.Join(err, fmt.Errorf("page %#x does not match its checksum", number))
		}
		for i := range n {
			keyEnd, err1 := end(4 + 4*i)
			valueEnd, err2 := end(4 + 4*n + 4*i)
			if err := errors.Join(err1, err2); err != nil {
				return err
			}
			if start > keyEnd || valueStart > valueEnd {
				return fmt.Errorf("page %#x is corrupted", number)
			}
			if err := f(page[start:keyEnd], page[valueStart:valueEnd]); err != nil {
				return err
			}
			start, valueStart = keyEnd, valueEnd
		}
		return nil
	case redbBranch:
		if n == 0 {
			return fmt.Errorf("page %#x is a branch without keys", number)
		}
		children := n + 1
		used, err := end(8 + 24*children + 4*(n-1))
		if err != nil || !redbChecksumOK(page[:used], checksum) {
			return errors.Join(err, fmt.Errorf("page %#x does not match its checksum", number))
		}
		for i := range children {
			child := binary.LittleEndian.Uint64(page[8+16*children+8*i:])
			if err := d.walkPage(child, page[8+16*i:][:16], f); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("page %#x has an unknown type %d", number, page[0])
	}
}

// page reads the page a page number names: its region, its index in the
// region, and its order (it spans 2^order pages).
func (d *Redb) page(number uint64) ([]byte, error) {
	at, size, err := d.offset(number)
	if err != nil {
		return nil, err
	}
	page := make([]byte, size)
	if _, err := d.file.ReadAt(page, int64(at)); err != nil {
		return nil, err
	}
	return page, nil
}

// RedbSchemaVersion is the schema version of the Rust build's store, the
// one FromRedb moves.
const RedbSchemaVersion = 58

// copyBatch is the most bytes one transaction of FromRedb writes.
const copyBatch = 32 << 20

// FromRedb writes a new database at path with every table of the Rust
// build's store at redb that this build has, entry by entry as the bytes
// they are, marked upgraded and unchecked. dropped are the tables it left
// out: those of older schema versions, which the Rust build kept but no
// longer read. path must not exist; nothing is there when it fails.
func FromRedb(redb, path string) (dropped []string, err error) {
	d, err := OpenRedb(redb)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	if err := redbVersion(d); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s exists", path)
	}
	s, err := Open(path, 1)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err = errors.Join(err, s.Close()); err != nil {
			_ = os.Remove(path)
		}
	}()
	known := map[string]bool{}
	for _, table := range append(PrimaryTables[:len(PrimaryTables):len(PrimaryTables)], IndexTables...) {
		known[string(table)] = true
	}
	want := map[string]uint64{}
	for _, table := range d.Tables() {
		if !known[table.Name] {
			dropped = append(dropped, table.Name)
			continue
		}
		want[table.Name] = table.Length
		if err := copyTable(d, s, table); err != nil {
			return nil, err
		}
	}
	return dropped, s.Write(func(w *Writer) error {
		counts, err := w.Counts()
		if err != nil {
			return err
		}
		for name, n := range want {
			if counts[name] != n {
				return fmt.Errorf("table %s: %d entries copied of %d", name, counts[name], n)
			}
		}
		if err := w.Put(Meta, versionKey(), uint64(SchemaVersion)); err != nil {
			return err
		}
		return w.Put(Meta, uncheckedKey(), true)
	})
}

// redbVersion refuses a Rust store of another schema version than the one
// FromRedb moves.
func redbVersion(d *Redb) error {
	var raw []byte
	for _, table := range d.Tables() {
		if table.Name != string(Meta) {
			continue
		}
		if err := d.Scan(table, func(key, value []byte) error {
			if bytes.Equal(key, versionKey()) {
				raw = value
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var version uint64
	if raw == nil || Decode(raw, &version) != nil {
		return fmt.Errorf("%s has no schema version", d.path)
	}
	if version != RedbSchemaVersion {
		return fmt.Errorf("%s has schema version %d; this build upgrades only version %d (upgrade it with the last Rust build first)",
			d.path, version, RedbSchemaVersion)
	}
	return nil
}

// copyTable copies one table, in transactions of up to copyBatch bytes.
func copyTable(d *Redb, s *Store, table RedbTable) error {
	var batch []Raw
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := s.Write(func(w *Writer) error {
			for _, e := range batch {
				if err := w.PutRaw(Table(table.Name), e.Key, e.Value); err != nil {
					return err
				}
			}
			return nil
		})
		batch, size = nil, 0
		return err
	}
	err := d.Scan(table, func(key, value []byte) error {
		batch = append(batch, Raw{key, value})
		if size += len(key) + len(value); size < copyBatch {
			return nil
		}
		return flush()
	})
	if err != nil {
		return err
	}
	return flush()
}

// offset is where the page is in the file, and its size.
func (d *Redb) offset(number uint64) (at, size uint64, err error) {
	order := number >> 59
	if order > redbMaxPageOrder {
		return 0, 0, fmt.Errorf("page %#x has an invalid order", number)
	}
	index := number & (redbMaxPageIndex >> order)
	region := (number >> 20) & redbMaxPageIndex
	size = d.pageSize << order
	at = d.pageSize + region*d.regionBytes + d.regionHeader + index*size
	if at+size > d.size {
		return 0, 0, fmt.Errorf("page %#x is outside the file", number)
	}
	return at, size, nil
}

// redbChecksumOK is whether data's XXH3-128 (seed 0) is the little-endian
// checksum.
func redbChecksumOK(data, checksum []byte) bool {
	sum := xxh3.Hash128(data)
	var want [16]byte
	binary.LittleEndian.PutUint64(want[:], sum.Lo)
	binary.LittleEndian.PutUint64(want[8:], sum.Hi)
	return bytes.Equal(want[:], checksum)
}
