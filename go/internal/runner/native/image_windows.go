//go:build windows && amd64

package native

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	winio "github.com/Microsoft/go-winio"
	hcs "github.com/Microsoft/hcsshim"
	"github.com/Microsoft/hcsshim/pkg/ociwclayer"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// The default source is Microsoft's Server Core registry. A trusted builder
// may also provide a local OCI layout, never a program to run on the host.
func ImportWindowsImage(ctx context.Context, home, ref, digest, source string) error {
	driver := hcs.DriverInfo{}
	return registerImage(ctx, home, ref, digest, source, func(path string, parents []string, r io.Reader) error {
		return winio.RunWithPrivileges([]string{winio.SeBackupPrivilege, winio.SeRestorePrivilege}, func() error {
			_, err := ociwclayer.ImportLayerFromTar(ctx, r, path, parents)
			return err
		})
	}, func(path string) error {
		driver.HomeDir = filepath.Dir(path)
		return hcs.DestroyLayer(driver, filepath.Base(path))
	}, hcs.NameToGuid)
}

type imageSource struct {
	root *os.Root
	http *http.Client
}

func (s imageSource) copy(ctx context.Context, kind, digest string, max int64, dst io.Writer) error {
	if !ci.ValidDigest(digest) || max <= 0 || max > 64<<30 {
		return windows.ERROR_INVALID_DATA
	}
	var body io.ReadCloser
	if s.root != nil {
		file, err := s.root.Open(filepath.Join("blobs", "sha256", digest[7:]))
		if err != nil {
			return err
		}
		body = file
	} else {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://mcr.microsoft.com/v2/windows/servercore/"+kind+"/"+digest, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept-Encoding", "identity")
		if kind == "manifests" {
			req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json")
		}
		resp, err := s.http.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("MCR: %s", resp.Status)
		}
		body = resp.Body
	}
	defer body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, dst), io.LimitReader(body, max+1))
	if err != nil {
		return err
	}
	if n > max || kind == "blobs" && n != max || fmt.Sprintf("sha256:%x", h.Sum(nil)) != digest {
		return windows.ERROR_INVALID_DATA
	}
	return nil
}

// Verify each complete compressed blob before giving any bytes to HCS.
func (s imageSource) layer(ctx context.Context, home string, d v1.Descriptor, importLayer func(io.Reader) error) error {
	f, err := os.OpenFile(filepath.Join(home, "incoming.gz"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = s.copy(ctx, "blobs", d.Digest.String(), d.Size, f); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer r.Close()
	return importLayer(r)
}

func registerImage(ctx context.Context, home, ref, digest, source string, importLayer func(string, []string, io.Reader) error, destroy func(string) error, resolve layerGUID) (err error) {
	bad := windows.ERROR_INVALID_DATA
	if !ci.ValidDigest(digest) || !ci.ValidImage(ref) || !ci.SameReference(ref, ref) {
		return bad
	}
	images, err := readImages(home)
	if err != nil {
		return err
	}
	if images == nil {
		return bad
	}
	published := false
	for name, previous := range images {
		if strings.EqualFold(previous, digest) {
			published = true
		}
		if ci.SameReference(name, ref) {
			delete(images, name)
		}
	}
	save := func(path string, value any) error {
		b, err := base.EncodeJSON(value)
		if err != nil {
			return err
		}
		return base.AtomicWrite(path, b)
	}
	images[ref] = digest
	index := filepath.Join(home, "images.json")
	dir := filepath.Join(home, imageVM(digest))
	if st, err := os.Lstat(dir); err == nil {
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return bad
		}
		if _, err := os.Lstat(filepath.Join(dir, "layers.json")); err == nil {
			if _, _, err = registeredLayers(dir, bad, resolve); err != nil {
				return err
			}
			return save(index, images)
		} else if !os.IsNotExist(err) {
			return err
		}
		if published {
			return bad
		}
		// No committed layer list and no reference: only remove this import's
		// deterministic layer names. Leave unknown entries in place.
		if err := discardImport(dir, digest, destroy); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	s := imageSource{http: &http.Client{Timeout: 30 * time.Minute, Transport: &http.Transport{DisableCompression: true}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 5 {
			return http.ErrUseLastResponse
		}
		return nil
	}}}
	if source != "" {
		if !filepath.IsAbs(source) {
			return bad
		}
		s.root, err = os.OpenRoot(source)
		if err != nil {
			return err
		}
		defer s.root.Close()
	}
	var b bytes.Buffer
	if err = s.copy(ctx, "manifests", digest, 4<<20, &b); err != nil {
		return err
	}
	manifest, err := v1.ParseManifest(&b)
	if err != nil {
		return err
	}
	if manifest.SchemaVersion != 2 || len(manifest.Layers) == 0 || len(manifest.Layers) > maxLayers || manifest.Config.Size > 4<<20 {
		return bad
	}
	b.Reset()
	if err = s.copy(ctx, "blobs", manifest.Config.Digest.String(), manifest.Config.Size, &b); err != nil {
		return err
	}
	cfg, err := v1.ParseConfigFile(&b)
	if err != nil {
		return err
	}
	if cfg.OS != "windows" || cfg.Architecture != "amd64" || len(cfg.RootFS.DiffIDs) != len(manifest.Layers) {
		return bad
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	var parents, ids []string
	defer func() {
		if err == nil {
			return
		}
		if _, e := os.Lstat(filepath.Join(dir, "layers.json")); os.IsNotExist(e) {
			err = errors.Join(err, discardImport(dir, digest, destroy))
		}
	}()
	for i, d := range manifest.Layers {
		id := layerID(digest, i)
		path := filepath.Join(dir, id)
		err = s.layer(ctx, dir, d, func(r io.Reader) error {
			prev := parents
			parents = append(parents, path)
			return importLayer(path, prev, r)
		})
		if err != nil {
			return fmt.Errorf("HCS %d: %w", i, err)
		}
		ids = append(ids, id)
	}
	slices.Reverse(ids)
	if _, _, err = importedLayers(dir, ids, bad, resolve); err != nil {
		return err
	}
	if err = save(filepath.Join(dir, "layers.json"), ids); err != nil {
		return err
	}
	return save(index, images)
}

const maxLayers = 128

func layerID(digest string, i int) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d", digest, i))))
}

func discardImport(dir, digest string, destroy func(string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	names := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() {
			names[entry.Name()] = true
		}
	}
	for i := maxLayers - 1; i >= 0; i-- {
		id := layerID(digest, i)
		if names[id] {
			if err := destroy(filepath.Join(dir, id)); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(filepath.Join(dir, "incoming.gz")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Remove(dir)
}
