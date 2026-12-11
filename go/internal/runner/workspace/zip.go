package workspace

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
)

// A minimal zip writer (stored entries, no compression, no zip64): enough
// for CI artifacts, which are capped far below 4 GiB. archive/zip is not
// used: it leaves the UTF-8 flag off ASCII names and adds an extended
// timestamp when a modification time is set, while every header here has
// the UTF-8 flag and the fixed DOS date 1980-01-01, time 0, and no extra
// field.

const (
	dosTime uint16 = 0
	// dosDate is 1980-01-01.
	dosDate uint16 = 1<<5 | 1
	// utf8Flag is general purpose flag bit 11: names are UTF-8.
	utf8Flag uint16 = 1 << 11
)

var errTooBig = errors.New("the archive would exceed 4 GiB")

type zipEntry struct {
	name   string
	crc    uint32
	size   uint32
	offset uint32
}

type zipWriter struct {
	out     io.Writer
	written uint64
	entries []zipEntry
}

func newZipWriter(out io.Writer) *zipWriter { return &zipWriter{out: out} }

// position is where the next byte goes, which must fit a zip's 32 bits.
func (z *zipWriter) position() (uint32, error) {
	if z.written > math.MaxUint32 {
		return 0, errTooBig
	}
	return uint32(z.written), nil
}

func (z *zipWriter) write(parts ...[]byte) error {
	for _, p := range parts {
		n, err := z.out.Write(p)
		z.written += uint64(n)
		if err != nil {
			return err
		}
	}
	return nil
}

// add adds a file. name is a /-separated relative path.
func (z *zipWriter) add(name string, data io.Reader) error {
	offset, err := z.position()
	if err != nil {
		return err
	}
	content, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	if uint64(len(content)) > math.MaxUint32 {
		return errTooBig
	}
	size, crc := uint32(len(content)), crc32.ChecksumIEEE(content)
	h := binary.LittleEndian.AppendUint32(nil, 0x0403_4b50)
	h = binary.LittleEndian.AppendUint16(h, 20) // version needed
	h = binary.LittleEndian.AppendUint16(h, utf8Flag)
	h = binary.LittleEndian.AppendUint16(h, 0) // stored
	h = binary.LittleEndian.AppendUint16(h, dosTime)
	h = binary.LittleEndian.AppendUint16(h, dosDate)
	h = binary.LittleEndian.AppendUint32(h, crc)
	h = binary.LittleEndian.AppendUint32(h, size)
	h = binary.LittleEndian.AppendUint32(h, size)
	h = binary.LittleEndian.AppendUint16(h, uint16(len(name)))
	h = binary.LittleEndian.AppendUint16(h, 0) // extra
	if err := z.write(h, []byte(name), content); err != nil {
		return err
	}
	z.entries = append(z.entries, zipEntry{name, crc, size, offset})
	return nil
}

// finish writes the central directory and its end.
func (z *zipWriter) finish() error {
	start, err := z.position()
	if err != nil {
		return err
	}
	for _, e := range z.entries {
		h := binary.LittleEndian.AppendUint32(nil, 0x0201_4b50)
		h = binary.LittleEndian.AppendUint16(h, 3<<8|20) // made by: Unix, 2.0
		h = binary.LittleEndian.AppendUint16(h, 20)
		h = binary.LittleEndian.AppendUint16(h, utf8Flag)
		h = binary.LittleEndian.AppendUint16(h, 0)
		h = binary.LittleEndian.AppendUint16(h, dosTime)
		h = binary.LittleEndian.AppendUint16(h, dosDate)
		h = binary.LittleEndian.AppendUint32(h, e.crc)
		h = binary.LittleEndian.AppendUint32(h, e.size)
		h = binary.LittleEndian.AppendUint32(h, e.size)
		h = binary.LittleEndian.AppendUint16(h, uint16(len(e.name)))
		h = binary.LittleEndian.AppendUint16(h, 0)            // extra
		h = binary.LittleEndian.AppendUint16(h, 0)            // comment
		h = binary.LittleEndian.AppendUint16(h, 0)            // disk
		h = binary.LittleEndian.AppendUint16(h, 0)            // internal attributes
		h = binary.LittleEndian.AppendUint32(h, 0o100644<<16) // external: regular file
		h = binary.LittleEndian.AppendUint32(h, e.offset)
		if err := z.write(h, []byte(e.name)); err != nil {
			return err
		}
	}
	end, err := z.position()
	if err != nil {
		return err
	}
	if len(z.entries) > math.MaxUint16 {
		return errTooBig
	}
	count := uint16(len(z.entries))
	eocd := binary.LittleEndian.AppendUint32(nil, 0x0605_4b50)
	eocd = binary.LittleEndian.AppendUint16(eocd, 0)
	eocd = binary.LittleEndian.AppendUint16(eocd, 0)
	eocd = binary.LittleEndian.AppendUint16(eocd, count)
	eocd = binary.LittleEndian.AppendUint16(eocd, count)
	eocd = binary.LittleEndian.AppendUint32(eocd, end-start)
	eocd = binary.LittleEndian.AppendUint32(eocd, start)
	eocd = binary.LittleEndian.AppendUint16(eocd, 0)
	return z.write(eocd)
}
