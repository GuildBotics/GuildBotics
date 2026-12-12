package vm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// flatSize leaves the managed upper's 4 GiB available for recipe writes
// in addition to the uncompressed base layers and filesystem overhead.
func (r *Runtime) flatSize(held *msb.ImageDetail) (uint32, error) {
	var size uint64
	for _, layer := range held.Layers {
		path := filepath.Join(r.home, "cache", "layers", strings.ReplaceAll(layer.DiffID, ":", "_")+".erofs")
		info, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		size += uint64(info.Size())
	}
	return 4096 + uint32(divCeil(size+size/4, 1<<20)), nil
}

// materializeFlat lets microsandbox 0.7.14 assemble a flat disk from held
// EROFS layers. Image.Load prepares only layered disks, and the SDK needs
// the manifest and config over the registry protocol to prepare a flat one.
// Serve only those two held blobs, under a random loopback repository.
func (r *Runtime) materializeFlat(ctx context.Context, machine, canonical string, held *msb.ImageDetail, options []msb.SandboxOption) (*msb.Sandbox, error) {
	digest := held.ManifestDigest()
	key := sha256.Sum256([]byte(canonical))
	data, err := os.ReadFile(filepath.Join(r.home, "cache", "manifests", hex.EncodeToString(key[:])+".json"))
	if err != nil {
		return nil, err
	}
	var metadata struct {
		Manifest string `json:"raw_manifest_json"`
		Config   string `json:"raw_config_json"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}
	sum := func(body string) string {
		hash := sha256.Sum256([]byte(body))
		return "sha256:" + hex.EncodeToString(hash[:])
	}
	if sum(metadata.Manifest) != digest || held.Config == nil || sum(metadata.Config) != held.Config.Digest {
		return nil, failure("build_image_changed", nil, "reference", held.Reference())
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	repo := randomHex(24)
	mux := http.NewServeMux()
	serve := func(path, body, kind string) {
		mux.HandleFunc("GET /v2/"+repo+path+sum(body), func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Docker-Content-Digest", sum(body))
			_, _ = w.Write([]byte(body))
		})
	}
	serve("/manifests/", metadata.Manifest, "application/vnd.oci.image.manifest.v1+json")
	serve("/blobs/", metadata.Config, "application/vnd.oci.image.config.v1+json")
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(ln)
	defer server.Close()
	options = append(options,
		msb.WithImage(ln.Addr().String()+"/"+repo+"@"+digest), msb.WithPullPolicy(msb.PullPolicyIfMissing),
		msb.WithRegistryAnonymous(), msb.WithRegistryInsecure())
	return msb.CreateSandbox(ctx, machine, options...)
}
