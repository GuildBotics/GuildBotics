package member

import (
	"archive/zip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"

	"guildbotics/go/internal/base"
)

const MaxArtifactBytes = 100 << 20

// SaveAttachment writes at the caller's destination and will not replace a file.
func SaveAttachment(dst, name, id string, content io.Reader) (string, error) {
	valid := func(s string) bool {
		return strings.Trim(s, " .") != "" && !strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsControl(r) || strings.ContainsRune("/\\:*?\"<>|", r)
		})
	}
	if !valid(name) {
		name = id
	}
	if !valid(name) || !filepath.IsLocal(name) {
		return "", Refusal("cli.member.attachment_name")
	}
	dst, err := base.ResolvedPath(dst)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return "", err
	}
	defer root.Close()
	target := filepath.Join(dst, name)
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if errors.Is(err, fs.ErrExist) {
		return "", Refusal("cli.member.attachment_exists", "path", target)
	}
	if err != nil {
		return "", err
	}
	if err := errors.Join(copyFile(f, content), f.Close()); err != nil {
		_ = root.Remove(name)
		return "", err
	}
	return target, nil
}

func copyFile(f *os.File, content io.Reader) error {
	_, err := io.Copy(f, content)
	return err
}

type artifactEntry struct {
	file *zip.File
	name string
}

func artifactTooLarge(size uint64) error {
	return Refusal("cli.member.artifact_too_large", "size", strconv.FormatUint(size, 10), "limit", strconv.Itoa(MaxArtifactBytes))
}

// ExtractArtifact checks the central directory before creating files and
// confines every write to the caller's destination.
func ExtractArtifact(dst string, reader io.ReaderAt, size int64) ([]string, error) {
	archive, err := zip.NewReader(reader, size)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, Refusal("cli.member.artifact_invalid")
	}
	dst, err = base.ResolvedPath(dst)
	if err != nil {
		return nil, err
	}
	entries, err := artifactEntries(dst, archive.File)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files := []string{}
	var actual int64
	for _, entry := range entries {
		if entry.file.FileInfo().IsDir() {
			if err := root.MkdirAll(entry.name, 0755); err != nil {
				return nil, err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(entry.name), 0755); err != nil {
			return nil, err
		}
		n, err := extractEntry(root, entry, MaxArtifactBytes-actual)
		actual += n
		if actual > MaxArtifactBytes {
			return nil, artifactTooLarge(uint64(actual))
		}
		if err != nil {
			return nil, err
		}
		files = append(files, filepath.Join(dst, entry.name))
	}
	return files, nil
}

func artifactEntries(dst string, files []*zip.File) ([]artifactEntry, error) {
	raw, targets := map[string]bool{}, map[string]bool{}
	var size uint64
	var entries []artifactEntry
	for _, file := range files {
		name := file.Name
		if raw[name] {
			return nil, Refusal("cli.member.artifact_duplicate", "path", name)
		}
		raw[name] = true
		bytes := file.UncompressedSize64
		if bytes > MaxArtifactBytes-size {
			return nil, artifactTooLarge(size + min(bytes, ^uint64(0)-size))
		}
		size += bytes
		slashes := strings.ReplaceAll(name, "\\", "/")
		clean := path.Clean(slashes)
		if clean == "." || strings.HasPrefix(slashes, "/") || strings.ContainsRune(slashes, 0) ||
			strings.Contains("/"+slashes+"/", "/../") || runtime.GOOS == "windows" && strings.ContainsRune(slashes, ':') ||
			!filepath.IsLocal(filepath.FromSlash(clean)) {
			return nil, Refusal("cli.member.artifact_path", "path", name)
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return nil, Refusal("cli.member.artifact_symlink", "path", name)
		}
		relative := filepath.FromSlash(clean)
		target := filepath.Join(dst, relative)
		resolved, err := base.ResolvedPath(target)
		if err != nil {
			return nil, err
		}
		under, err := filepath.Rel(dst, resolved)
		if err != nil || !filepath.IsLocal(under) {
			return nil, Refusal("cli.member.artifact_path", "path", name)
		}
		if targets[target] {
			return nil, Refusal("cli.member.artifact_duplicate", "path", target)
		}
		targets[target] = true
		if _, err := os.Lstat(target); err == nil && !file.FileInfo().IsDir() {
			return nil, Refusal("cli.member.artifact_exists", "path", target)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		entries = append(entries, artifactEntry{file, relative})
	}
	return entries, nil
}

func extractEntry(root *os.Root, entry artifactEntry, limit int64) (int64, error) {
	in, err := entry.file.Open()
	if err != nil {
		return 0, Refusal("cli.member.artifact_invalid")
	}
	defer in.Close()
	out, err := root.OpenFile(entry.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	if err = errors.Join(err, out.Close()); err != nil || n > limit {
		_ = root.Remove(entry.name)
	}
	if err != nil {
		return n, Refusal("cli.member.artifact_invalid")
	}
	return n, nil
}
