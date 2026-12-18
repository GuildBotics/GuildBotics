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
