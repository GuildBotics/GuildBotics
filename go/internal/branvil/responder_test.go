package branvil_test

import (
	"reflect"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

func TestResponderPatchIsOwnerOnlyValidatedCanonicalAndRevisioned(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	automatic := map[string]any{"member": "mira", "chosen": false, "automatic": "mira"}
	fresh := w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/fresh"})
	if !reflect.DeepEqual(fresh.At("responder").V, automatic) {
		t.Errorf("a new repository's responder: %v", fresh.At("responder"))
	}
	path := w.RepoPath()
	original := w.OK(path, w.Owner)
	if !reflect.DeepEqual(original.At("responder").V, automatic) {
		t.Errorf("the responder: %v", original.At("responder"))
	}
	revision := original.N("revision")
	w.Member(w.Owner, "runner", "runner")
	for _, name := range []string{"alice", "runner", "missing"} {
		status, v := w.Patch(path, w.Owner, map[string]any{"revision": revision, "responder": name})
		branviltest.WantError(t, status, v, 400, "invalid", name)
		if got := w.OK(path, w.Owner); !reflect.DeepEqual(got.V, original.V) {
			t.Errorf("%s changed the repository: %v", name, got)
		}
	}
	if status, _ := w.Patch(path, w.Mira, map[string]any{"revision": revision, "responder": "mira"}); status != 403 {
		t.Errorf("an agent chose the responder: %d", status)
	}
	chosen := w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": revision, "responder": "MiRa"})
	if want := map[string]any{"member": "mira", "chosen": true, "automatic": "mira"}; !reflect.DeepEqual(chosen.At("responder").V, want) {
		t.Errorf("the chosen responder is not canonical: %v", chosen.At("responder"))
	}
	if got := w.OK(path, w.Owner).At("responder"); !reflect.DeepEqual(got.V, chosen.At("responder").V) {
		t.Errorf("the chosen responder was not kept: %v", got)
	}
	if status, _ := w.Patch(path, w.Owner, map[string]any{"revision": revision, "responder": nil}); status != 409 {
		t.Errorf("an old revision changed the responder: %d", status)
	}
	kept := w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": chosen.N("revision"), "ci_network": true})
	if !reflect.DeepEqual(kept.At("responder").V, chosen.At("responder").V) {
		t.Errorf("another setting changed the responder: %v", kept.At("responder"))
	}
	cleared := w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": kept.N("revision"), "responder": nil})
	if !reflect.DeepEqual(cleared.At("responder").V, automatic) {
		t.Errorf("clearing the responder: %v", cleared.At("responder"))
	}
	for _, r := range w.OK("/repos", w.Owner).Items("items") {
		if r.S("responder", "automatic") != "mira" {
			t.Errorf("listed: %v", r)
		}
	}
}
