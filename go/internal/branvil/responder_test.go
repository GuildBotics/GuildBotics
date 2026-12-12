package branvil_test

import (
	"fmt"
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

// The automatic responder is the agent author of the repository's latest
// merge, else its first agent by person_id; a chosen responder overrides it.
func TestTheAutomaticResponderFollowsTheLatestAgentMergeOfTheRepository(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path := w.RepoPath()
	want := func(member string, chosen bool, automatic, what string) {
		t.Helper()
		got := w.OK(path, w.Owner).At("responder").V
		if want := map[string]any{"member": member, "chosen": chosen, "automatic": automatic}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: responder %v, want %v", what, got, want)
		}
	}
	w.Member(w.Owner, "Alpha", "agent")
	w.Member(w.Owner, "aaron", "agent")
	w.Member(w.Owner, "aa-runner", "runner")
	want("aaron", false, "aaron", "without merges, the first agent by person_id")
	// open opens a pull request of a new branch in repo as token.
	open := func(repo, token, branch string) (branviltest.J, string) {
		w.SyncMain()
		head := w.PushChange(branch, branch+".txt", branch)
		if repo != branviltest.Repo {
			w.PushTo(repo, "+HEAD:refs/heads/"+branch)
		}
		return w.Want(201, "POST", "/repos/"+branviltest.Encode(repo)+"/pulls", token,
			map[string]any{"head": branch, "title": branch, "body": "b", "tickets": []any{}}).At("pull"), head
	}
	merge := func(repo, token, branch string) {
		p, head := open(repo, token, branch)
		w.Want(200, "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", branviltest.Encode(repo), numberOf(p)), w.Owner,
			map[string]any{"expected_head": head, "expected_base": p.S("base_sha")})
	}
	merge(branviltest.Repo, w.Rowan, "by-rowan")
	want("rowan", false, "rowan", "after an agent's merge")
	merge(branviltest.Repo, w.Owner, "by-owner")
	want("rowan", false, "rowan", "after the owner's merge")
	const other = "acme/other"
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": other, "default_branch": "main"})
	w.Want(200, "PATCH", "/repos/"+branviltest.Encode(other), w.Owner, map[string]any{"revision": 1, "required_approvals": 0})
	w.PushTo(other, "main")
	merge(other, w.Mira, "elsewhere")
	open(branviltest.Repo, w.Mira, "unmerged")
	want("rowan", false, "rowan", "after a merge elsewhere and an open pull request")
	revision := w.OK(path, w.Owner).N("revision")
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": revision, "responder": "mira"})
	want("mira", true, "rowan", "with a chosen responder")
}
