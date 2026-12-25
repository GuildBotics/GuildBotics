package observability

// Incremental complete-row reader, including relocation after retained-tail
// rotation.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"os"

	"guildbotics/go/internal/base"
)

func cursorValue(offset, device, inode uint64, anchor []byte) map[string]any {
	return map[string]any{"offset": offset, "device": device, "inode": inode,
		"anchor": base64.StdEncoding.EncodeToString(anchor)}
}

// recordsAfter is the complete rows after cursor (nil for all of them), and
// the cursor after them.
func (d Diagnostics) recordsAfter(cursor any) ([]any, map[string]any) {
	empty := func() ([]any, map[string]any) {
		return nil, map[string]any{"offset": uint64(0), "device": uint64(0), "inode": uint64(0), "anchor": ""}
	}
	file, err := d.area().Open(d.index)
	if err != nil {
		warnOfLink(err)
		return empty()
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return empty()
	}
	device, inode := fileID(info)
	size := uint64(info.Size())
	var offset uint64
	if cursor != nil {
		anchor, err := base64.StdEncoding.Strict().DecodeString(asText(get(cursor, "anchor")))
		if err != nil {
			anchor = nil
		}
		at, _ := asU64(get(cursor, "offset"))
		if len(anchor) > 0 {
			actual := make([]byte, len(anchor))
			length := uint64(len(anchor))
			if eqU64(get(cursor, "device"), device) && eqU64(get(cursor, "inode"), inode) &&
				at <= size && at >= length && readAt(file, actual, at-length) && bytes.Equal(actual, anchor) {
				offset = at
			} else if all, err := readAll(file); err == nil {
				if i := bytes.LastIndex(all, anchor); i >= 0 {
					offset = uint64(i + len(anchor))
				}
			}
		}
	}
	if _, err := file.Seek(int64(offset), io.SeekStart); err != nil {
		return empty()
	}
	reader := bufio.NewReader(file)
	var records []any
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil || len(line) == 0 || line[len(line)-1] != '\n' {
			break
		}
		offset += uint64(len(line))
		if value, err := base.ParseJSON(line); err == nil && isObject(value) {
			records = append(records, value)
		}
	}
	start := uint64(0)
	if offset > 256 {
		start = offset - 256
	}
	anchor := make([]byte, offset-start)
	if !readAt(file, anchor, start) {
		clear(anchor)
	}
	if len(anchor) > 0 && anchor[len(anchor)-1] == '\n' {
		if i := bytes.LastIndexByte(anchor[:len(anchor)-1], '\n'); i >= 0 {
			anchor = anchor[i+1:]
		}
	}
	return records, cursorValue(offset, device, inode, anchor)
}

// readAt fills buffer from offset, as read_exact after a seek.
func readAt(file *os.File, buffer []byte, offset uint64) bool {
	_, err := file.ReadAt(buffer, int64(offset))
	return err == nil
}

func readAll(file *os.File) ([]byte, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(file)
}
