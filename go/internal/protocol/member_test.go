package protocol

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"testing"
)

func TestMemberResultFramesMetadataBeforeBinaryContent(t *testing.T) {
	var exchange bytes.Buffer
	result := MemberResult{Metadata: map[string]any{"size": 3, "plan": map[string]any{"arguments": []string{"help"}}}}
	if err := WriteMemberLine(&exchange, result); err != nil {
		t.Fatal(err)
	}
	exchange.Write([]byte{0, '\n', 255})
	reader := bufio.NewReader(&exchange)
	header, err := ReadMemberLine(reader, MaxMemberResult)
	if err != nil {
		t.Fatal(err)
	}
	var decoded MemberResult
	if err := json.Unmarshal(header, &decoded); err != nil {
		t.Fatalf("%s: %v", header, err)
	}
	if decoded.Metadata["size"] != uint64(3) {
		t.Fatalf("member metadata = %#v", decoded.Metadata)
	}
	tail := make([]byte, 3)
	if n, err := reader.Read(tail); err != nil || n != 3 || !bytes.Equal(tail, []byte{0, '\n', 255}) {
		t.Fatalf("%v %v", tail, err)
	}
}

func TestMemberRequestRejectsUnknownFieldsAndPhase(t *testing.T) {
	for _, raw := range []string{
		`{"version":"v","workspace_id":"w","arguments":["help"],"person_id":"someone"}`,
		`{"version":"v","workspace_id":"w","arguments":["help"],"phase":"unknown"}`,
		`{"version":"v","workspace_id":"w","arguments":null}`,
	} {
		if _, err := ReadMemberRequest([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	request, err := ReadMemberRequest([]byte(`{"version":"v","workspace_id":"w","arguments":["ticket","comment","--url","--workspace","--content-stdin"],"stdin":"本文"}`))
	if err != nil || ValidateMemberRequest(request, "v", "w", false) != "" || request.Stdin != "本文" {
		t.Fatalf("%#v %v", request, err)
	}
	for _, code := range []string{ValidateMemberRequest(request, "other", "w", false), ValidateMemberRequest(request, "v", "other", false)} {
		if code != "member_version_mismatch" && code != "member_workspace_mismatch" {
			t.Fatal(code)
		}
	}
}
