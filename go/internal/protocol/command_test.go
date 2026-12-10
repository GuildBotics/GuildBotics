package protocol

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestRemoteCopyIsServerStateOnly(t *testing.T) {
	t.Parallel()
	var request RunRequest
	if err := base.DecodeJSON([]byte(`{"command":"probe"}`), &request, json.RejectUnknownMembers(true)); err != nil || request.Command != "probe" {
		t.Fatalf("%+v %v", request, err)
	}
	written, err := json.Marshal(request)
	if err != nil || strings.Contains(string(written), "remote_copy") {
		t.Errorf("%s %v", written, err)
	}
	if err := base.DecodeJSON([]byte(`{"command":"probe","remote_copy":true}`), &request, json.RejectUnknownMembers(true)); err == nil {
		t.Error("a client set remote_copy")
	}
	if err := base.DecodeJSON([]byte(`{"args":[]}`), &request, json.RejectUnknownMembers(true)); err == nil {
		t.Error("a request without its command")
	}
}
