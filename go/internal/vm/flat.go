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

	v1 "github.com/google/go-containerregistry/pkg/v1"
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

// 0.7.14 reports a missing or stale flat artifact as Internal, even
// when the image and every layer are held.
func missingFlat(err error) (string, bool) {
	if snapshotLayout != "flat" || !msb.IsKind(err, msb.ErrInternal) {
		return "", false
	}
	return strings.CutPrefix(err.Error(), "image error: image not cached: ")
}

// cachedImage is the SDK's metadata for one reference. The registry digest
// identifies the original manifest, whose stored JSON may have been compacted.
type cachedImage struct {
	Digest   string `json:"manifest_digest"`
	Manifest string `json:"raw_manifest_json"`
	Config   string `json:"raw_config_json"`
	Layers   []struct {
		Digest string `json:"digest"`
		DiffID string `json:"diff_id"`
	} `json:"layers"`
}

func blobDigest(body string) string {
	hash := sha256.Sum256([]byte(body))
	return "sha256:" + hex.EncodeToString(hash[:])
}

func (metadata *cachedImage) matches(held *msb.ImageDetail) bool {
	var manifest v1.Manifest
	if metadata.Digest != held.ManifestDigest() || held.Config == nil || blobDigest(metadata.Config) != held.Config.Digest ||
		json.Unmarshal([]byte(metadata.Manifest), &manifest) != nil || manifest.Config.Digest.String() != held.Config.Digest ||
		len(manifest.Layers) != len(held.Layers) || len(metadata.Layers) != len(held.Layers) {
		return false
	}
	// The SDK shares layers by uncompressed diff ID. Two archives may
	// encode that same layer differently and have distinct blob digests.
	for i, layer := range metadata.Layers {
		if manifest.Layers[i].Digest.String() != layer.Digest || layer.DiffID != held.Layers[i].DiffID {
			return false
		}
	}
	return true
}

// materializeFlat lets microsandbox 0.7.14 assemble a flat disk from held
// EROFS layers. Image.Load prepares only layered disks, and the SDK needs
// the manifest and config over the registry protocol to prepare a flat one.
// Serve only those two held blobs, under a random loopback repository.
func (r *Runtime) materializeFlat(ctx context.Context, machine, canonical string, held *msb.ImageDetail, options []msb.SandboxOption) (*msb.Sandbox, error) {
	key := sha256.Sum256([]byte(canonical))
	data, err := os.ReadFile(filepath.Join(r.home, "cache", "manifests", hex.EncodeToString(key[:])+".json"))
	if err != nil {
		return nil, err
	}
	var metadata cachedImage
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}
	if !metadata.matches(held) {
		return nil, failure("build_image_changed", nil, "reference", held.Reference())
	}
	digest := blobDigest(metadata.Manifest)
	// A previous build may have already materialized this serialization.
	// Reuse its pin without connecting to the temporary registry again.
	if digest != metadata.Digest {
		images, err := msb.Image.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, image := range images {
			if image.ManifestDigest() == digest && strings.HasSuffix(image.Reference(), "@"+digest) {
				sandbox, err := msb.CreateSandbox(ctx, machine, append(options, msb.WithImage(image.Reference()))...)
				if _, missing := missingFlat(err); !missing {
					return sandbox, err
				}
				break
			}
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	repo := randomHex(24)
	mux := http.NewServeMux()
	serve := func(path, body, kind string) {
		digest := blobDigest(body)
		mux.HandleFunc("GET /v2/"+repo+path+digest, func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Docker-Content-Digest", digest)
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
