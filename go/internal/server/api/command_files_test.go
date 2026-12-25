package api_test

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

// The shared command files the command screens change.

func fileID(relative string) string { return config.CommandFileID(relative) }

func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	names := []string{}
	for _, entry := range must(os.ReadDir(dir)) {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func TestCreateWritesEachFormatWithItsExtensionAndAnswersTheDetail(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for _, made := range []struct{ command, format, file string }{
		{"md_cmd", "markdown", "md_cmd.md"},
		{"py_cmd", "python", "py_cmd.py"},
		{"yaml_cmd", "yaml", "yaml_cmd.yaml"},
		{"sh_cmd", "shell", "sh_cmd.sh"},
		{"workflows/review", "yaml", "workflows/review.yaml"},
	} {
		status, detail := c.call("POST", "/commands/files", map[string]any{"command": made.command, "format": made.format})
		path := filepath.Join(c.commands(), made.file)
		if status != http.StatusOK || detail["command"] != made.command || detail["format"] != made.format || detail["relative_path"] != made.file ||
			detail["id"] != fileID(made.file) || detail["revision"] != revisionOf(t, path) {
			t.Errorf("%s: %d %v", made.file, status, detail)
		}
		for _, field := range []string{"label", "description", "content", "arguments", "inputs"} {
			if _, ok := detail[field]; !ok {
				t.Errorf("%s: no %s", made.file, field)
			}
		}
	}
}

func TestCreateWithoutContentWritesTheInitialSourceOfItsFormat(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for _, made := range []struct{ format, file, initial string }{
		{"markdown", "a.md", "---\nname: New command\nbrain: none\ninputs:\n  message: hidden\n---\nTODO\n"},
		{"python", "b.py", "COMMAND_METADATA = {\"inputs\": {\"message\": \"hidden\"}}\n\n\ndef main(context) -> str:\n    return \"\"\n"},
		{"shell", "c.sh", "#!/usr/bin/env bash\nset -euo pipefail\n"},
		{"yaml", "d.yaml", "commands: []\n"},
	} {
		command, _, _ := strings.Cut(made.file, ".")
		status, detail := c.call("POST", "/commands/files", map[string]any{"command": command, "format": made.format})
		if status != http.StatusOK || string(must(os.ReadFile(filepath.Join(c.commands(), made.file)))) != made.initial || detail["content"] != made.initial {
			t.Errorf("%s: %d %v", made.file, status, detail)
		}
	}
}

func TestCreateWithContentWritesItByteForByte(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	draft := "def main(context) -> str:\r\n    return 'generated'\n"
	status, detail := c.call("POST", "/commands/files", map[string]any{"command": "drafted", "format": "python", "content": draft})
	if status != http.StatusOK || detail["content"] != draft || string(must(os.ReadFile(filepath.Join(c.commands(), "drafted.py")))) != draft {
		t.Errorf("%d %v", status, detail)
	}
}

func TestInvalidSourcesAreSavedAndAnswerNoArguments(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	listed := "---\nargs:\n  - name: text\n---\nPolish the input text.\n"
	status, created := c.call("POST", "/commands/files", map[string]any{"command": "polish", "format": "markdown", "content": listed})
	if status != http.StatusOK || len(created["arguments"].([]any)) != 0 || string(must(os.ReadFile(filepath.Join(c.commands(), "polish.md")))) != listed {
		t.Fatalf("%d %v", status, created)
	}
	both := "---\nargs:\n  language:\n    required: true\n    default: English\n---\n${language}\n"
	status, updated := c.call("PUT", "/commands/files/"+fileID("polish.md"), map[string]any{"content": both, "expected_revision": created["revision"]})
	if status != http.StatusOK || updated["content"] != both || len(updated["arguments"].([]any)) != 0 {
		t.Errorf("%d %v", status, updated)
	}
}

func TestCreatedFilesGet0755ForShell0644OtherwiseAndAnUpdateKeepsTheMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	c := newCommandsFixture(t, "en", nil)
	mode := func(file string) fs.FileMode { return must(os.Stat(filepath.Join(c.commands(), file))).Mode().Perm() }
	for command, format := range map[string]string{"deploy": "shell", "note": "markdown", "job": "python"} {
		if status, answer := c.call("POST", "/commands/files", map[string]any{"command": command, "format": format}); status != http.StatusOK {
			t.Fatalf("%s: %d %v", command, status, answer)
		}
	}
	if mode("deploy.sh") != 0o755 || mode("note.md") != 0o644 || mode("job.py") != 0o644 {
		t.Errorf("modes %v %v %v", mode("deploy.sh"), mode("note.md"), mode("job.py"))
	}
	if err := os.Chmod(filepath.Join(c.commands(), "note.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, expected := range map[string]fs.FileMode{"deploy.sh": 0o755, "note.md": 0o600} {
		status, _ := c.call("PUT", "/commands/files/"+fileID(file),
			map[string]any{"content": "x\n", "expected_revision": revisionOf(t, filepath.Join(c.commands(), file))})
		if status != http.StatusOK || mode(file) != expected {
			t.Errorf("%s: %d %v", file, status, mode(file))
		}
	}
}

func TestCreateRefusesAnInvalidNameWith400(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for _, name := range []string{"/abs", "..", "a/../b", "back\\slash", "has.dot", "trailing/", "with.md", "", "  ", "nul\x00"} {
		status, answer := c.call("POST", "/commands/files", map[string]any{"command": name, "format": "markdown"})
		if status != http.StatusBadRequest || answer["code"] != "command_file_invalid_name" ||
			!sameJSON(t, answer["context"], jsonOf(t, map[string]any{"command": name})) ||
			answer["message"] != base.T("en", "app_api.errors.command_file_invalid_name.value", "command", name) {
			t.Errorf("%q: %d %v", name, status, answer)
		}
	}
	if names := namesIn(t, c.commands()); len(names) != 0 {
		t.Errorf("written %v", names)
	}
}

func TestCreateRefusesACommandThatExistsInAnyExtension(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "dup.md"), "kept\n")
	c.write(filepath.Join(c.commands(), "task.md"), "kept\n")
	for command, format := range map[string]string{"dup": "markdown", "task": "yaml"} {
		status, answer := c.call("POST", "/commands/files", map[string]any{"command": command, "format": format})
		if status != http.StatusConflict || answer["code"] != "command_file_exists" ||
			!sameJSON(t, answer["context"], jsonOf(t, map[string]any{"relative_path": command + ".md"})) ||
			answer["message"] != base.T("en", "app_api.errors.command_file_exists.exists", "command", command) {
			t.Errorf("%s: %d %v", command, status, answer)
		}
	}
	if names := namesIn(t, c.commands()); !slices.Equal(names, []string{"dup.md", "task.md"}) {
		t.Errorf("files %v", names)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Symlink(filepath.Join(c.Root, "nowhere"), filepath.Join(c.commands(), "linked.sh")); err != nil {
		t.Fatal(err)
	}
	status, answer := c.call("POST", "/commands/files", map[string]any{"command": "linked", "format": "markdown"})
	if status != http.StatusConflict || !sameJSON(t, answer["context"], `{"relative_path":"linked.sh"}`) {
		t.Errorf("a link: %d %v", status, answer)
	}
}

func TestAnUpdateOrDeleteOfAStaleRevisionIs409AndKeepsTheFile(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "greet.md")
	c.write(greet, "hello\n")
	read := revisionOf(t, greet)
	c.write(greet, "newer\n")
	current := jsonOf(t, map[string]any{"current_revision": revisionOf(t, greet)})
	status, answer := c.call("PUT", "/commands/files/"+fileID("greet.md"), map[string]any{"content": "changed", "expected_revision": read})
	if status != http.StatusConflict || answer["code"] != "command_file_changed" ||
		answer["message"] != base.T("en", "app_api.errors.command_file_changed.reloaded") || !sameJSON(t, answer["context"], current) {
		t.Errorf("update: %d %v", status, answer)
	}
	status, answer = c.call("DELETE", "/commands/files/"+fileID("greet.md")+"?expected_revision="+read, nil)
	if status != http.StatusConflict || !sameJSON(t, answer["context"], current) {
		t.Errorf("delete: %d %v", status, answer)
	}
	if text := string(must(os.ReadFile(greet))); text != "newer\n" {
		t.Errorf("kept %q", text)
	}
}

func TestAnUpdateWritesTheContentAndADeleteAnswersTheFilesLeft(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "greet.md")
	c.write(greet, "hello\n")
	c.write(filepath.Join(c.commands(), "other.md"), "other\n")
	before := revisionOf(t, greet)
	status, updated := c.call("PUT", "/commands/files/"+fileID("greet.md"), map[string]any{"content": "changed\n", "expected_revision": before})
	if status != http.StatusOK || string(must(os.ReadFile(greet))) != "changed\n" || updated["revision"] == before || updated["revision"] != revisionOf(t, greet) {
		t.Errorf("update: %d %v", status, updated)
	}
	if names := namesIn(t, c.commands()); !slices.Equal(names, []string{"greet.md", "other.md"}) {
		t.Errorf("a temporary file is left: %v", names)
	}
	status, left := c.call("DELETE", "/commands/files/"+fileID("greet.md")+"?expected_revision="+revisionOf(t, greet), nil)
	if _, err := os.Stat(greet); status != http.StatusOK || !errors.Is(err, fs.ErrNotExist) ||
		!sameJSON(t, left, jsonOf(t, c.get("/commands/files"))) || left["files"].([]any)[0].(map[string]any)["command"] != "other" {
		t.Errorf("delete: %d %v", status, left)
	}
	if status, _ := c.call("DELETE", "/commands/files/"+fileID("other.md"), nil); status != http.StatusUnprocessableEntity {
		t.Errorf("the revision is required: %d", status)
	}
}

func TestWritesToAFileThatIsNotTheEffectiveSharedCommandAre404(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "greet.md"), "md\n")
	yaml := filepath.Join(c.commands(), "greet.yaml")
	c.write(yaml, "commands: []\n")
	c.write(filepath.Join(c.commands(), "reports", "daily.md"), "md\n")
	relatives := []string{"greet.yaml", "missing.md", "../outside.md", "reports//daily.md"}
	if runtime.GOOS != "windows" {
		c.write(filepath.Join(c.Root, "outside.md"), "outside\n")
		if err := os.Symlink(filepath.Join(c.Root, "outside.md"), filepath.Join(c.commands(), "escape.md")); err != nil {
			t.Fatal(err)
		}
		relatives = append(relatives, "escape.md")
	}
	for _, relative := range relatives {
		file := fileID(relative)
		current := ""
		if data, err := os.ReadFile(filepath.Join(c.commands(), relative)); err == nil {
			current = config.CommandFileRevision(data)
		}
		for _, request := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/commands/files/" + file, nil},
			{"PUT", "/commands/files/" + file, map[string]any{"content": "commands: []\n", "expected_revision": "any"}},
			{"DELETE", "/commands/files/" + file + "?expected_revision=" + current, nil},
			{"GET", "/commands/files/" + file + "/execution-status?expected_revision=" + current, nil},
		} {
			status, answer := c.call(request.method, request.path, request.body)
			if status != http.StatusNotFound || answer["code"] != "command_file_not_found" ||
				answer["message"] != base.T("en", "app_api.errors.command_file_not_found.unknown", "file_id", file) {
				t.Errorf("%s %s: %d %v", request.method, relative, status, answer)
			}
		}
	}
	if text := string(must(os.ReadFile(yaml))); text != "commands: []\n" {
		t.Errorf("changed %q", text)
	}
	if listed := c.get("/commands/files"); !sameJSON(t, []any{listed["files"].([]any)[0].(map[string]any)["relative_path"]}, `["greet.md"]`) ||
		len(listed["files"].([]any)) != 2 {
		t.Errorf("listed %v", listed)
	}
}

// A file that leads back into the shared commands from a directory outside
// them is not theirs to replace or remove: that acts on its own name.
func TestWritesNeverReplaceOrRemoveAFileOutsideThroughADirectoryLink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "reports", "greet.md")
	c.write(greet, "old\n")
	outside := filepath.Join(c.Root, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(outside, "kept.md")
	for link, target := range map[string]string{
		kept:                                    greet,
		filepath.Join(c.commands(), "external"): outside,
		filepath.Join(c.commands(), "alias"):    "reports",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	revision, id := revisionOf(t, greet), fileID("external/kept.md")
	proposed := change("update", "external/kept", "markdown", "external/kept.md", translate)
	proposed["file_id"], proposed["expected_revision"] = id, revision
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/commands/files/" + id, nil},
		{"PUT", "/commands/files/" + id, map[string]any{"content": "new\n", "expected_revision": revision}},
		{"POST", "/commands/author/apply", map[string]any{"changes": []any{proposed}}},
		{"DELETE", "/commands/files/" + id + "?expected_revision=" + revision, nil},
	} {
		status, answer := c.call(request.method, request.path, request.body)
		if target, err := os.Readlink(kept); status != http.StatusNotFound || err != nil || target != greet ||
			len(namesIn(t, outside)) != 1 || string(must(os.ReadFile(greet))) != "old\n" {
			t.Fatalf("%s %s: %d %v, the outside file is %q, %v", request.method, request.path, status, answer, target, err)
		}
	}
	// A directory link that stays inside is written through.
	status, answer := c.call("PUT", "/commands/files/"+fileID("alias/greet.md"),
		map[string]any{"content": "new\n", "expected_revision": revision})
	if status != http.StatusOK || string(must(os.ReadFile(greet))) != "new\n" {
		t.Errorf("through the inside link: %d %v", status, answer)
	}
}

// The shared commands are the configuration's: a link that puts them elsewhere,
// even at the workspace's other records, makes nothing there theirs.
func TestACommandsDirectoryLinkedOutsideTheConfigurationHoldsNoSharedFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, elsewhere := range []string{"outside", "workspace/.guildbotics/state/notes"} {
		c := newCommandsFixture(t, "en", nil)
		place := filepath.Join(c.Root, elsewhere)
		if strings.HasPrefix(elsewhere, "workspace/") {
			place = filepath.Join(c.Workspace(), strings.TrimPrefix(elsewhere, "workspace/"))
		}
		kept := filepath.Join(place, "kept.md")
		c.write(kept, "old\n")
		if err := os.RemoveAll(c.commands()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(place, c.commands()); err != nil {
			t.Fatal(err)
		}
		if listed := c.get("/commands/files")["files"].([]any); len(listed) != 0 {
			t.Errorf("%s: listed %v", elsewhere, listed)
		}
		revision, id := revisionOf(t, kept), fileID("kept.md")
		for _, request := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/commands/files/" + id, nil},
			{"PUT", "/commands/files/" + id, map[string]any{"content": "new\n", "expected_revision": revision}},
			{"DELETE", "/commands/files/" + id + "?expected_revision=" + revision, nil},
			{"POST", "/commands/files", map[string]any{"command": "added", "format": "markdown"}},
		} {
			if status, answer := c.call(request.method, request.path, request.body); status != http.StatusNotFound {
				t.Errorf("%s: %s %s: %d %v", elsewhere, request.method, request.path, status, answer)
			}
		}
		if data, err := os.ReadFile(kept); err != nil || string(data) != "old\n" || len(namesIn(t, place)) != 1 {
			t.Errorf("%s: %q, %v, among %v", elsewhere, data, err, namesIn(t, place))
		}
	}
}

// A commands directory outside is not even listed, so what is wrong with it is
// no error of the screen's; one inside that cannot be listed still is.
func TestOnlyACommandsDirectoryInTheConfigurationIsListed(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	c := newCommandsFixture(t, "en", nil)
	for _, place := range []struct {
		file   string
		status int
	}{
		{filepath.Join(c.Root, "outside.md"), http.StatusOK},
		{filepath.Join(filepath.Dir(c.commands()), "inside.md"), http.StatusInternalServerError},
	} {
		c.write(place.file, "no directory\n")
		if err := os.RemoveAll(c.commands()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(place.file, c.commands()); err != nil {
			t.Fatal(err)
		}
		status, answer := c.call("GET", "/commands/files", nil)
		if status != place.status || status == http.StatusOK && !sameJSON(t, answer, `{"files": []}`) {
			t.Errorf("%s: %d %v", place.file, status, answer)
		}
	}
}

func TestReservedMetadataFilesAreNeverSelected(t *testing.T) {
	t.Parallel()
	for _, reserved := range []struct{ language, file string }{
		{"en", "report.metadata.yml"},
		{"en", "report.metadata.en.yml"},
		{"ja", "report.metadata.ja.yaml"},
	} {
		c := newCommandsFixture(t, reserved.language, nil)
		c.write(filepath.Join(c.commands(), reserved.file), "commands: []\n")
		if status, _ := c.call("GET", "/commands/files/"+fileID(reserved.file), nil); status != http.StatusNotFound {
			t.Errorf("%s: %d", reserved.file, status)
		}
		if listed := c.get("/commands/files"); !sameJSON(t, listed, `{"files":[]}`) {
			t.Errorf("%s: %v", reserved.file, listed)
		}
	}
}

func TestSharedFilesLeaveOutMemberCommandsAndAnEmptyRootListsNone(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	if listed := c.get("/commands/files"); !sameJSON(t, listed, `{"files":[]}`) {
		t.Errorf("empty %v", listed)
	}
	c.write(filepath.Join(c.commands(), "shared.md"), "shared\n")
	c.write(filepath.Join(c.config(), "team", "members", "bot", "commands", "member.md"), "member\n")
	files := c.get("/commands/files")["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["command"] != "shared" {
		t.Errorf("listed %v", files)
	}
}

func TestContentWithNulOrOverOneMebibyteIsRefusedBeforeWriting(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "greet.md")
	c.write(greet, "hello\n")
	current := revisionOf(t, greet)
	tooLarge := `{"max_bytes":"1048576"}`
	for _, content := range []struct {
		text    string
		status  int
		code    string
		context string
	}{
		{strings.Repeat("x", config.MaxCommandFileBytes+1), http.StatusRequestEntityTooLarge, "command_file_too_large", tooLarge},
		// Over the request's own limit, before its JSON is read.
		{strings.Repeat("x", 6*config.MaxCommandFileBytes+64<<10), http.StatusRequestEntityTooLarge, "command_file_too_large", tooLarge},
		{"a\x00b", http.StatusBadRequest, "command_file_invalid_source", `{"reason":"nul_byte"}`},
	} {
		for _, request := range []struct {
			method, path string
			body         map[string]any
		}{
			{"POST", "/commands/files", map[string]any{"command": "big", "format": "markdown", "content": content.text}},
			{"PUT", "/commands/files/" + fileID("greet.md"), map[string]any{"content": content.text, "expected_revision": "stale"}},
		} {
			status, answer := c.call(request.method, request.path, request.body)
			if status != content.status || answer["code"] != content.code || !sameJSON(t, answer["context"], content.context) {
				t.Errorf("%s %d bytes: %d %v", request.method, len(content.text), status, answer["code"])
			}
		}
	}
	if names := namesIn(t, c.commands()); !slices.Equal(names, []string{"greet.md"}) || revisionOf(t, greet) != current {
		t.Errorf("written %v", names)
	}
	status, _ := c.call("PUT", "/commands/files/"+fileID("greet.md"),
		map[string]any{"content": strings.Repeat("x", config.MaxCommandFileBytes), "expected_revision": current})
	if status != http.StatusOK {
		t.Errorf("exactly the limit: %d", status)
	}
}

func TestWritesWithoutASelectedWorkspaceAreRefusedAsUnconfigured(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	for _, request := range []struct {
		path string
		body any
	}{
		{"/commands/files", map[string]any{"command": "a", "format": "markdown"}},
		{"/commands/author/apply", map[string]any{"changes": []any{map[string]any{"operation": "create", "command": "a",
			"format": "shell", "relative_path": "a.sh", "content": "x"}}}},
	} {
		response := f.Call(t, "POST", api.Prefix+request.path, request.body, "x-guildbotics-language", "en")
		answer := response.JSON(t)
		if response.Status != http.StatusConflict || answer["code"] != "workspace_not_configured" ||
			answer["message"] != "No workspace is selected, so there are no shared commands." {
			t.Errorf("%s: %d %v", request.path, response.Status, answer)
		}
	}
}

func change(operation, command, format, relative, content string) map[string]any {
	return map[string]any{"operation": operation, "command": command, "format": format, "relative_path": relative, "content": content}
}

const translate = "---\nbrain: default\n---\nTranslate.\n"

func TestAuthoringApplyUpdatesTheCurrentCommandAndCreatesAHelper(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	translatePath := filepath.Join(c.commands(), "translate.md")
	c.write(translatePath, "---\nbrain: none\n---\nOld.\n")
	update := change("update", "translate", "markdown", "translate.md", translate)
	update["file_id"], update["expected_revision"] = fileID("translate.md"), revisionOf(t, translatePath)
	helper := "def main(context) -> str:\n    return 'help'\n"
	status, applied := c.call("POST", "/commands/author/apply", map[string]any{"changes": []any{change("create", "helper", "python", "helper.py", helper), update}})
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, applied)
	}
	var commands []any
	for _, file := range applied["files"].([]any) {
		commands = append(commands, file.(map[string]any)["command"])
	}
	if !sameJSON(t, commands, `["helper","translate"]`) || string(must(os.ReadFile(filepath.Join(c.commands(), "helper.py")))) != helper ||
		string(must(os.ReadFile(translatePath))) != translate {
		t.Errorf("applied %v", applied)
	}
}

func TestAuthoringApplyRefusesTwoChangesThatWriteOneFileThroughALink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the link is a Unix one")
	}
	c := newCommandsFixture(t, "en", nil)
	if err := os.MkdirAll(filepath.Join(c.commands(), "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("reports", filepath.Join(c.commands(), "alias")); err != nil {
		t.Fatal(err)
	}
	// One file, or one command in two formats.
	for format, relative := range map[string]string{"shell": "alias/weekly.sh", "markdown": "alias/weekly.md"} {
		content := translate
		if format == "shell" {
			content = "echo b\n"
		}
		status, answer := c.call("POST", "/commands/author/apply", map[string]any{"changes": []any{
			change("create", "reports/weekly", "shell", "reports/weekly.sh", "echo a\n"),
			change("create", "alias/weekly", format, relative, content),
		}})
		if status != http.StatusConflict || answer["code"] != "command_file_exists" ||
			answer["message"] != base.T("en", "app_api.errors.command_file_exists.duplicate", "command", "alias/weekly") ||
			len(namesIn(t, filepath.Join(c.commands(), "reports"))) != 0 {
			t.Errorf("%s: %d %v", format, status, answer)
		}
	}
}

func TestAuthoringApplyChecksEveryChangeBeforeWritingAny(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	translatePath := filepath.Join(c.commands(), "translate.md")
	c.write(translatePath, "---\nbrain: none\n---\nOld.\n")
	helper := change("create", "helper", "python", "helper.py", "def main(context):\n    return ''\n")
	stale := change("update", "translate", "markdown", "translate.md", translate)
	stale["file_id"], stale["expected_revision"] = fileID("translate.md"), "stale"
	other := filepath.Join(c.commands(), "other.md")
	c.write(other, "---\nbrain: none\n---\nOther.\n")
	retargeted := change("update", "translate", "markdown", "translate.md", translate)
	retargeted["file_id"], retargeted["expected_revision"] = fileID("other.md"), revisionOf(t, other)
	for _, refused := range []struct {
		changes []any
		status  int
		code    string
		key     string
		context string
	}{
		{[]any{helper, stale}, http.StatusConflict, "command_file_changed", "command_file_changed.proposal",
			jsonOf(t, map[string]any{"current_revision": revisionOf(t, translatePath)})},
		{[]any{helper, retargeted}, http.StatusConflict, "command_file_changed", "command_file_changed.retargeted", `{}`},
		{[]any{helper, change("create", "x", "python", "another.py", "def main(c):\n    return ''\n")}, http.StatusBadRequest,
			"command_file_invalid_name", "command_file_invalid_name.path", `{"relative_path":"another.py"}`},
		{[]any{change("create", "helper", "markdown", "helper.md", translate), change("create", "helper", "shell", "helper.sh", "echo\n")},
			http.StatusConflict, "command_file_exists", "command_file_exists.duplicate", `{}`},
		{[]any{helper, change("create", "bad", "markdown", "bad.md", "---\ninputs: []\n---\nx\n")}, http.StatusBadRequest,
			"command_file_invalid_source", "", `{}`},
		{[]any{helper, change("create", "brainless", "markdown", "brainless.md", "No frontmatter.\n")}, http.StatusBadRequest,
			"command_file_invalid_source", "", `{"reason":"generated_brain_not_explicit"}`},
	} {
		status, answer := c.call("POST", "/commands/author/apply", map[string]any{"changes": refused.changes})
		if status != refused.status || answer["code"] != refused.code || !sameJSON(t, answer["context"], refused.context) {
			t.Errorf("%s: %d %v", refused.code, status, answer)
		}
		if refused.key != "" {
			command := ""
			if refused.code == "command_file_exists" {
				command = "helper"
			}
			if want := base.T("en", "app_api.errors."+refused.key, "command", command); answer["message"] != want {
				t.Errorf("%s: %v, not %q", refused.key, answer["message"], want)
			}
		}
		for _, file := range []string{"helper.py", "helper.md"} {
			if _, err := os.Stat(filepath.Join(c.commands(), file)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: %s is written", refused.code, file)
			}
		}
	}
	if text := string(must(os.ReadFile(translatePath))); text != "---\nbrain: none\n---\nOld.\n" {
		t.Errorf("changed %q", text)
	}
}

func TestAuthoringApplyRequestsNameTheirFilesAsTheirOperationDoes(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	createWithFile := change("create", "a", "shell", "a.sh", "x")
	createWithFile["file_id"] = "x"
	extra := change("create", "a", "shell", "a.sh", "x")
	extra["unexpected"] = true
	eleven := []any{}
	for range 11 {
		eleven = append(eleven, change("create", "a", "shell", "a.sh", "x"))
	}
	for _, changes := range [][]any{{}, {createWithFile}, {change("update", "a", "shell", "a.sh", "x")}, {extra}, eleven} {
		status, answer := c.call("POST", "/commands/author/apply", map[string]any{"changes": changes})
		if status != http.StatusUnprocessableEntity || answer["code"] != "validation_error" {
			t.Errorf("%v: %d %v", changes, status, answer)
		}
	}
}
