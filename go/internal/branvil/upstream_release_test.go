package branvil

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base/basetest"
)

func TestPreviewUploadTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGitHub(GitHubConfig{APIURL: "http://github.test"})
		g.http.Transport = basetest.ServeInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			select {
			case <-time.After(90 * time.Second):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(201)
		})).Transport
		asset := previewAsset{"manifest.json", make([]byte, 1<<20)}
		if err := g.uploadPreview(t.Context(), upstreamUser{}, "/test", asset); err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start := time.Now()
		if err := g.uploadPreview(ctx, upstreamUser{}, "/test", asset); err == nil || time.Since(start) > 2*time.Second {
			t.Error("cancellation ignored")
		}
	})
}
