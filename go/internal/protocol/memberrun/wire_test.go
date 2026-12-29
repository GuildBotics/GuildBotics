package memberrun_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	"guildbotics/go/internal/protocol/memberrun"
)

// The controls as Rust's serde writes them.
var controls = []string{
	`{"Start":{"workspace_key":"workspace","slots":2,"logical_cpus":4,"read_only":true,"key":"k","build_cache":"b","snapshot":"s","memory_mib":2048,"cpus":2,` +
		`"mounts":[{"at":"/work","source":"session_dir","quota_mib":null,"generated":[["auth.json",3]]},` +
		`{"at":"/cache","source":"build_cache","quota_mib":512,"generated":[]}],` +
		`"connection_ports":[8443],"domains":["example.com"],"unrestricted":false,"local_network":true,` +
		`"nameservers":[],"cwd":"/work","env":[["LANG","C"]],"request":{"command":"x","n":1.0}}}`,
	`{"Run":{"argv":["git","status"],"cwd":"/work","environment":[["A","1"]],"limit":32,"timeout_ms":1000}}`,
	`{"Output":{"code":-1,"stdout_len":3}}`,
	`{"Error":{"Command":"Guest process timed out."}}`,
	`{"CaptureSession":{"index":2,"id":"one","patterns":["{id}/","rollout-*-{id}.jsonl"]}}`,
	`"SessionCaptured"`,
	`"Interrupt"`,
	`"Stop"`,
	`{"Finish":{"reply":{"Ok":{"text_output":"","value":1.0}}}}`,
	`{"Finish":{"reply":{"Err":{"Runtime":"fixture VM failure"}}}}`,
	`"Finished"`,
}

func packet(json string, payload string) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(json))), json+payload...)
}

func TestControlsKeepRustsJSON(t *testing.T) {
	for _, json := range controls {
		control, payload, err := memberrun.Decode(packet(json, "\x00payload"))
		if err != nil {
			t.Fatalf("%s: %v", json, err)
		}
		if string(payload) != "\x00payload" {
			t.Errorf("%s: payload %q", json, payload)
		}
		again, err := memberrun.Encode(control, payload)
		if err != nil || !bytes.Equal(again, packet(json, "\x00payload")) {
			t.Errorf("%s: encoded as %q, %v", json, again, err)
		}
	}
	control, _, _ := memberrun.Decode(packet(controls[0], ""))
	if m := control.Start.Mounts[0]; m.Source != memberrun.SourceSessionDir || m.QuotaMiB != nil ||
		m.Generated[0] != (memberrun.Generated{Leaf: "auth.json", Index: 3}) {
		t.Errorf("read the mount as %+v", m)
	}
	control, _, _ = memberrun.Decode(packet(controls[9], ""))
	if f := control.Finish.Reply.Failure; control.Kind != memberrun.ControlFinish || f == nil || !f.Runtime ||
		f.Text != "fixture VM failure" {
		t.Errorf("read the failed result as %+v", control)
	}
}

func TestControlsRustRefusesAreRefused(t *testing.T) {
	for _, json := range []string{
		`{"Output":{"code":0}}`,
		`{"Output":{"code":0,"stdout_len":-1}}`,
		`{"Run":{"argv":null,"cwd":"/","environment":[],"limit":1,"timeout_ms":1}}`,
		`{"Run":{"argv":[],"cwd":"/","environment":[["A"]],"limit":1,"timeout_ms":1}}`,
		`"Start"`,
		`{"Stop":{}}`,
		`{"Nope":{}}`,
		`{"Output":{"code":0,"stdout_len":0},"Stop":null}`,
		`{"Error":{"Other":"x"}}`,
		`{"Finish":{"reply":{"Ok":null}}}`,
		`{"Finish":{"reply":{"Maybe":{}}}}`,
	} {
		if _, _, err := memberrun.Decode(packet(json, "")); err == nil {
			t.Errorf("%s was read", json)
		}
	}
	for _, short := range [][]byte{{0, 0, 0}, {0, 0, 0, 9, '"'}} {
		if _, _, err := memberrun.Decode(short); err == nil {
			t.Errorf("the packet %q was read", short)
		}
	}
}
