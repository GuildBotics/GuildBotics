package branvil_test

import (
	"bytes"
	"io"
	"net/http/httptest"
	"testing"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner/ci"
)

type finishUpload func()

func (finish finishUpload) Read([]byte) (int, error) {
	finish()
	return 0, io.EOF
}

func TestExpiredUploadKeepsRecordedArtifact(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.ArtifactPipeline("test")}}, nil)
	claim := runner.NextClaim()
	if status, body := runner.Raw("PUT", claim, "artifacts/report", ciZip()); status != 200 {
		t.Fatalf("artifact: %d %s", status, body)
	}

	// End the lease between the initial lease check and recording the replacement.
	body := io.MultiReader(bytes.NewReader(junitZip(t)), finishUpload(func() {
		if status, v := runner.Finish(claim, "success"); status != 200 {
			t.Fatalf("finish: %d %v", status, v)
		}
	}))
	req := httptest.NewRequest("PUT", branvil.APIPrefix+"/runner/attempts/"+claim.S("attempt_id")+"/artifacts/report", body)
	req.Header.Set("Authorization", "Bearer "+runner.Token)
	req.Header.Set(ci.LeaseHeader, claim.S("lease"))
	rec := httptest.NewRecorder()
	w.Service.Handler().ServeHTTP(rec, req)
	if rec.Code != 409 {
		t.Fatalf("replacement: %d %s", rec.Code, rec.Body)
	}
	if status, data := w.Artifact(claim.S("sha"), "report", w.Mira); status != 200 || !bytes.Equal(data, ciZip()) {
		t.Fatalf("original artifact: %d, %d bytes", status, len(data))
	}
}

func TestRunnerRejectsInvalidUploadsAndResults(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"artifact_max_mib": 1}) })
	r := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.ArtifactPipeline("test")}}, nil)
	c := r.NextClaim()
	for _, tc := range []struct {
		name   string
		data   []byte
		status int
	}{
		{"other", ciZip(), 400},
		{"report", []byte("plain text"), 400},
		{"report", append(ciZip(), make([]byte, 1<<20)...), 413},
	} {
		if status, _ := r.Raw("PUT", c, "artifacts/"+tc.name, tc.data); status != tc.status {
			t.Errorf("upload %s (%d bytes): %d", tc.name, len(tc.data), status)
		}
	}
	if status, _ := w.Artifact(c.S("sha"), "report", w.Mira); status != 404 {
		t.Errorf("rejected upload readable: %d", status)
	}
	bad := bt.J{V: map[string]any{"attempt_id": "invalid", "lease": c.S("lease")}}
	if status, _ := r.Raw("PUT", bad, "artifacts/report", ciZip()); status != 409 {
		t.Errorf("bad id: %d", status)
	}
	if status, _ := r.Heartbeat(bad); status != 409 {
		t.Errorf("bad heartbeat id: %d", status)
	}
	if status, _ := r.Finish(bad, "success"); status != 409 {
		t.Errorf("bad finish id: %d", status)
	}
	if status, _ := w.Artifact("invalid", "report", w.Mira); status != 404 {
		t.Errorf("bad commit: %d", status)
	}
	for _, field := range []string{"image_digest", "cache_key"} {
		if status, _ := r.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": "success", field: "invalid"}); status != 400 {
			t.Errorf("bad %s: %d", field, status)
		}
	}
	if status, _ := r.Post(c, "finish", map[string]any{"lease": "bvl_other", "conclusion": "success"}); status != 409 {
		t.Errorf("wrong lease: %d", status)
	}
	if status, _ := r.Finish(c, "success"); status != 200 {
		t.Errorf("valid finish: %d", status)
	}
}
