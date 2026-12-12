package host

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// The runtime labels a loaded image with this device's CPU, so an archive's
// CPU is read from its metadata before loading. No member is extracted.

// UncompressedArchive unpacks a gzip archive into a new file in dir, as the
// runtime loads only seekable, uncompressed tar; "" when the archive is not
// gzip. The caller removes the file.
func UncompressedArchive(path, dir string) (string, error) {
	file, reader, compressed, err := openArchive(path)
	if err != nil || !compressed {
		return "", err
	}
	defer file.Close()
	output, err := os.CreateTemp(dir, "image-*.tar")
	if err != nil {
		return "", err
	}
	if _, err = io.Copy(output, reader); err == nil {
		err = output.Close()
	} else {
		_ = output.Close()
	}
	if err != nil {
		_ = os.Remove(output.Name())
		return "", err
	}
	return output.Name(), nil
}

// CheckArchive refuses an archive whose image is not for device's CPU. An
// archive that names no CPU passes, as the runtime loads it.
func CheckArchive(path, device string) error {
	architecture, err := ArchiveArchitecture(path)
	if err != nil {
		reason := err.Error()
		if errors.Is(err, io.ErrUnexpectedEOF) {
			reason = "failed to read entire block"
		}
		return &vm.Failure{Key: "intelligences.agent_environment.image.unreadable_archive",
			Params: []string{"path", path, "reason", reason}}
	}
	if architecture != "" && architecture != device {
		return &vm.Failure{Key: "intelligences.agent_environment.image.wrong_architecture",
			Params: []string{"path", path, "architecture", architecture, "device", device}}
	}
	return nil
}

// ArchiveArchitecture is the CPU of the first image of a Docker or OCI
// archive, or "" when its metadata names none.
func ArchiveArchitecture(path string) (string, error) {
	manifest, found, err := archiveMember(path, "manifest.json")
	if err != nil {
		return "", err
	}
	if found {
		entries, ok := manifest.([]any)
		if !ok {
			return "", errors.New("invalid Docker manifest")
		}
		if len(entries) > 0 {
			config, ok := member(entries[0], "Config").(string)
			if !ok {
				return "", errors.New("missing Docker config")
			}
			return requiredCPU(path, config)
		}
	}
	descriptor, err := requiredMember(path, "index.json")
	if err != nil {
		return "", err
	}
	// An index may name an image index, which names the manifest.
	for range 2 {
		manifests, _ := member(descriptor, "manifests").([]any)
		if len(manifests) == 0 {
			return "", nil
		}
		first := manifests[0]
		if architecture, ok := member(member(first, "platform"), "architecture").(string); ok {
			return architecture, nil
		}
		name, err := blob(member(first, "digest"))
		if err != nil {
			return "", err
		}
		if descriptor, err = requiredMember(path, name); err != nil {
			return "", err
		}
		if object, ok := descriptor.(map[string]any); ok {
			if _, ok := object["config"]; ok {
				name, err := blob(member(object["config"], "digest"))
				if err != nil {
					return "", err
				}
				return requiredCPU(path, name)
			}
		}
	}
	return "", nil
}

// member is value's member name, nil when value is no object or lacks it.
func member(value any, name string) any {
	object, _ := value.(map[string]any)
	return object[name]
}

func requiredCPU(path, name string) (string, error) {
	config, err := requiredMember(path, name)
	if err != nil {
		return "", err
	}
	object, _ := config.(map[string]any)
	architecture, present := object["architecture"]
	if !present {
		return "", nil
	}
	if text, ok := architecture.(string); ok {
		return text, nil
	}
	return "", errors.New("invalid image architecture")
}

func blob(digest any) (string, error) {
	text, _ := digest.(string)
	algorithm, hex, ok := strings.Cut(text, ":")
	if !ok {
		return "", errors.New("invalid OCI digest")
	}
	return "blobs/" + algorithm + "/" + hex, nil
}

func requiredMember(path, name string) (any, error) {
	value, found, err := archiveMember(path, name)
	if err == nil && !found {
		err = fmt.Errorf("missing archive member %s", name)
	}
	return value, err
}

// archiveMember is the JSON of the regular file name in the archive, which
// may be gzip. Names are compared as paths: "a//b" is "a/b".
func archiveMember(path, name string) (any, bool, error) {
	file, reader, _, err := openArchive(path)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	wanted := pathComponents(name)
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if !slices.Equal(pathComponents(header.Name), wanted) {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return nil, false, errors.New("image metadata must be a regular file")
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			return nil, false, err
		}
		value, err := base.ParseJSON(data)
		return value, err == nil, err
	}
}

// openArchive opens the archive at path, reading its first gzip member
// when it is gzip, as the runtime does.
func openArchive(path string) (*os.File, io.Reader, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, false, err
	}
	buffered := bufio.NewReader(file)
	magic, err := buffered.Peek(2)
	if err != nil && err != io.EOF {
		file.Close()
		return nil, nil, false, err
	}
	if string(magic) != "\x1f\x8b" {
		return file, buffered, false, nil
	}
	unzipped, err := gzip.NewReader(buffered)
	if err != nil {
		file.Close()
		return nil, nil, false, err
	}
	unzipped.Multistream(false)
	return file, unzipped, true, nil
}

// pathComponents are a relative or absolute path's components as Rust's
// Path compares them: empty and inner "." components dropped, a leading
// "." kept.
func pathComponents(path string) []string {
	var components []string
	absolute := strings.HasPrefix(path, "/")
	if absolute {
		components = append(components, "/")
	}
	for i, part := range strings.Split(path, "/") {
		if part == "" || part == "." && (i > 0 || absolute) {
			continue
		}
		components = append(components, part)
	}
	return components
}
