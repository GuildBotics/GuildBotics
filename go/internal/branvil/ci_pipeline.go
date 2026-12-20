package branvil

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/runner/ci"
)

// The pipeline definition, `.guildbotics-ci.toml`, read from the commit
// that runs it. The schema is small and validated strictly: anything
// unknown or out of range makes the whole pipeline invalid, which shows as
// a failing `pipeline` check, never as success.

// PipelinePath is where the pipeline lives in a commit.
const PipelinePath = ".guildbotics-ci.toml"

// MaxPipelineBytes is the largest pipeline file read.
const MaxPipelineBytes = 64 << 10

const (
	maxJobs         = 32
	maxCommands     = 64
	maxCommandBytes = 8 << 10
	maxScriptBytes  = 64 << 10
	maxArtifacts    = 16
	maxPaths        = 32
	maxCachePaths   = 8
	maxTmpfsMiB     = 4096
)

// pipelineFile is a read pipeline file: absent (nothing at PipelinePath),
// invalid (why), or parsed.
type pipelineFile struct {
	absent  bool
	invalid *string
	parsed  *parsedPipeline
}

// parsedPipeline is a valid pipeline.
type parsedPipeline struct {
	jobs     []ci.JobDef
	required []string
	// postMerge is by job name whether the job runs only after merge.
	postMerge map[string]bool
	release   releaseRule
}

// ReadPipeline reads the pipeline of commit sha in the repository at dir.
// Only a pipeline path the commit's tree does not have reads as absent; any
// Git failure (a missing commit, an unreadable tree or blob) is an error,
// never a pipeline (the service's registration is retried by the
// reconciler).
func ReadPipeline(ctx context.Context, g *Git, dir, sha string) (PipelineState, error) {
	file, err := readPipelineFile(ctx, g, dir, sha)
	switch {
	case err != nil:
		return PipelineState{}, err
	case file.absent:
		return PipelineState{State: PipelineAbsent}, nil
	case file.invalid != nil:
		return PipelineState{State: PipelineInvalid, Message: *file.invalid}, nil
	}
	return PipelineState{State: PipelineJobs, Jobs: file.parsed.jobs}, nil
}

// RequiredJobs are the jobs a commit's pipeline marks required: Absent
// (no pipeline, which requires nothing), Invalid (what it requires cannot
// be known, so nothing may land on it), or Jobs.
type RequiredJobs struct {
	Absent  bool
	Invalid bool
	Jobs    []string
}

// ReadRequired is the jobs commit sha's pipeline marks required.
func ReadRequired(ctx context.Context, g *Git, dir, sha string) (RequiredJobs, error) {
	file, err := readPipelineFile(ctx, g, dir, sha)
	switch {
	case err != nil:
		return RequiredJobs{}, err
	case file.absent:
		return RequiredJobs{Absent: true}, nil
	case file.invalid != nil:
		return RequiredJobs{Invalid: true}, nil
	}
	return RequiredJobs{Jobs: file.parsed.required}, nil
}

// ReadPostMerge is by job name whether each job of commit sha's pipeline
// runs only after merge: empty without a pipeline, nil when it is invalid.
func ReadPostMerge(ctx context.Context, g *Git, dir, sha string) (map[string]bool, error) {
	file, err := readPipelineFile(ctx, g, dir, sha)
	switch {
	case err != nil:
		return nil, err
	case file.absent:
		return map[string]bool{}, nil
	case file.invalid != nil:
		return nil, nil
	}
	return file.parsed.postMerge, nil
}

func readPipelineFile(ctx context.Context, g *Git, dir, sha string) (pipelineFile, error) {
	return readPipelineWith(ctx, g, dir, sha, parsePipeline)
}

func readPipelineWith(ctx context.Context, g *Git, dir, sha string, parse func(string) (*parsedPipeline, string)) (pipelineFile, error) {
	failed := func(what, stderr string) error {
		return errInternal(fmt.Sprintf("%s %s of %s: %s", what, PipelinePath, sha, strings.TrimSpace(stderr)))
	}
	invalid := func(message string) (pipelineFile, error) { return pipelineFile{invalid: &message}, nil }
	out, err := g.run(ctx, dir, "ls-tree", "-z", sha, "--", PipelinePath)
	if err != nil {
		return pipelineFile{}, err
	}
	if !out.ok() {
		return pipelineFile{}, failed("listing", out.Stderr)
	}
	// `<mode> <type> <object>\t<path>`, or nothing when the path is not there.
	entry := out.text()
	fields := strings.FieldsFunc(strings.TrimRight(entry, "\x00"), func(r rune) bool { return r == '\t' || r == ' ' })
	switch {
	case len(fields) == 0:
		return pipelineFile{absent: true}, nil
	case len(fields) < 3:
		return pipelineFile{}, failed("listing", fmt.Sprintf("unexpected entry %q", entry))
	case fields[1] != "blob":
		return invalid(PipelinePath + " is not a file.")
	}
	out, err = g.run(ctx, dir, "cat-file", "blob", fields[2])
	if err != nil {
		return pipelineFile{}, err
	}
	if !out.ok() {
		return pipelineFile{}, failed("reading", out.Stderr)
	}
	if out.Truncated || len(out.Stdout) > MaxPipelineBytes {
		return invalid(fmt.Sprintf("%s is larger than %d bytes.", PipelinePath, MaxPipelineBytes))
	}
	if !utf8.Valid(out.Stdout) {
		return invalid(PipelinePath + " is not UTF-8.")
	}
	parsed, why := parse(string(out.Stdout))
	if why != "" {
		return invalid(why)
	}
	return pipelineFile{parsed: parsed}, nil
}

// parsePipeline parses and validates a pipeline; the message is shown on
// the failing `pipeline` check.
func parsePipeline(text string) (*parsedPipeline, string) {
	return parsePipelineWithRelease(text, parseReleaseRule)
}

func parsePipelineWithRelease(text string, parseRelease func(tomlTable) (releaseRule, string)) (*parsedPipeline, string) {
	var root map[string]any
	if err := toml.Unmarshal([]byte(text), &root); err != nil {
		return nil, fmt.Sprintf("%s is not valid: %v", PipelinePath, err)
	}
	file := tomlTable{values: root, err: new(error)}
	version := file.uint("version", math.MaxUint32)
	jobTables := file.tables("jobs")
	release := file.table("release")
	file.only("version", "jobs", "release")
	release.only("tag_prefix", "schedule", "time_zone")
	rule, releaseProblem := parseRelease(release)
	var schemas []jobSchema
	for _, t := range jobTables {
		schemas = append(schemas, readJobSchema(t))
	}
	if *file.err != nil {
		return nil, fmt.Sprintf("%s is not valid: %v", PipelinePath, *file.err)
	}
	if version != nil && *version != 1 {
		return nil, fmt.Sprintf("%s: version %d is not supported (this server reads version 1).", PipelinePath, *version)
	}
	if len(schemas) == 0 {
		return nil, PipelinePath + " defines no [[jobs]]."
	}
	if len(schemas) > maxJobs {
		return nil, fmt.Sprintf("%s defines more than %d jobs.", PipelinePath, maxJobs)
	}
	if releaseProblem != "" {
		return nil, releaseProblem
	}
	p := &parsedPipeline{required: []string{}, postMerge: map[string]bool{}, release: rule}
	for i := range schemas {
		job, why := validateJob(&schemas[i])
		if why != "" {
			return nil, why
		}
		if slices.ContainsFunc(p.jobs, func(x ci.JobDef) bool { return fold(x.Name) == fold(job.Name) }) {
			return nil, fmt.Sprintf("Two jobs are named %s.", job.Name)
		}
		if schemas[i].required {
			p.required = append(p.required, job.Name)
		}
		p.postMerge[job.Name] = schemas[i].postMerge
		p.jobs = append(p.jobs, *job)
	}
	return p, ""
}

// jobSchema is a `[[jobs]]` table as written.
type jobSchema struct {
	verifiedSHA, required, postMerge bool
	name, image                      string
	os                               *string
	commands, paths                  []string
	timeoutSecs                      *uint64
	tmpfsMiB                         *uint32
	ramWorkspace                     *ci.RAMWorkspace
	artifacts                        []ci.ArtifactDef
	cache                            *ci.CacheDef
	// runnerSettings is that cpus or memory_mib is given, which are not
	// pipeline settings.
	runnerSettings bool
}

func readJobSchema(t tomlTable) jobSchema {
	// serde reports a missing field only after every key it read: an
	// unknown key comes first.
	t.only("verified_sha", "required", "post_merge", "name", "image", "os", "commands", "paths", "timeout_secs",
		"tmpfs_mib", "ram_workspace", "artifacts", "cache", "cpus", "memory_mib")
	j := jobSchema{
		verifiedSHA: t.bool("verified_sha"), required: t.bool("required"), postMerge: t.bool("post_merge"),
		name: t.requiredString("name"), image: t.requiredString("image"), os: t.string("os"), commands: t.requiredStrings("commands"),
		paths: t.strings("paths"), timeoutSecs: t.uint("timeout_secs", math.MaxUint64),
		runnerSettings: t.has("cpus") || t.has("memory_mib"),
	}
	if mib := t.uint("tmpfs_mib", math.MaxUint32); mib != nil {
		j.tmpfsMiB = ptr(uint32(*mib))
	}
	if ram := t.table("ram_workspace"); ram.values != nil {
		ram.only("paths", "max_mib")
		j.ramWorkspace = &ci.RAMWorkspace{Paths: ram.requiredStrings("paths")}
		if mib := ram.requiredUint("max_mib", math.MaxUint32); mib != nil {
			j.ramWorkspace.MaxMiB = uint32(*mib)
		}
	}
	j.artifacts = []ci.ArtifactDef{}
	for _, a := range t.tables("artifacts") {
		a.only("name", "paths", "junit")
		j.artifacts = append(j.artifacts, ci.ArtifactDef{Name: a.requiredString("name"),
			Paths: a.requiredStrings("paths"), JUnit: a.string("junit")})
	}
	if cache := t.table("cache"); cache.values != nil {
		cache.only("paths", "key_files")
		j.cache = &ci.CacheDef{Paths: cache.requiredStrings("paths"), KeyFiles: cache.strings("key_files")}
	}
	return j
}

func validateJob(j *jobSchema) (*ci.JobDef, string) {
	name := j.name
	at := func(format string, args ...any) string { return "Job " + name + ": " + fmt.Sprintf(format, args...) }
	if !validName(name) || name == "pipeline" {
		return nil, fmt.Sprintf("'%s' is not a valid job name ([A-Za-z0-9_.-], at most 64, not 'pipeline').", name)
	}
	if j.required && j.postMerge {
		return nil, at("required and post_merge cannot both be true: a post-merge job does not run on the pull requests that must pass it.")
	}
	if !ci.ValidImage(j.image) {
		return nil, at("'%s' is not an image reference ([registry/]name[:tag], without a digest: a job runs the image the runner's cache holds under the tag).", j.image)
	}
	os := ""
	if j.os != nil && *j.os != "linux" {
		os = *j.os
		if os != ci.MacOS && os != ci.Windows {
			return nil, at("os must be linux, %s or %s.", ci.MacOS, ci.Windows)
		}
		if j.tmpfsMiB != nil || j.ramWorkspace != nil {
			return nil, at("tmpfs_mib and ram_workspace are only for os linux.")
		}
	}
	if len(j.commands) == 0 || len(j.commands) > maxCommands {
		return nil, at("commands must have 1 to %d entries.", maxCommands)
	}
	total := 0
	for _, c := range j.commands {
		if strings.TrimSpace(c) == "" || len(c) > maxCommandBytes || strings.Contains(c, "\x00") {
			return nil, at("every command must be non-empty, without NUL, at most %d bytes.", maxCommandBytes)
		}
		total += len(c)
	}
	if total > maxScriptBytes {
		return nil, at("the commands are longer than %d bytes together.", maxScriptBytes)
	}
	if t := j.timeoutSecs; t != nil && (*t < 1 || *t > 86_400) {
		return nil, at("timeout_secs must be between 1 and 86400.")
	}
	if mib := j.tmpfsMiB; mib != nil && (*mib < 1 || *mib > maxTmpfsMiB) {
		return nil, at("tmpfs_mib must be between 1 and %d.", maxTmpfsMiB)
	}
	if j.ramWorkspace != nil {
		if err := j.ramWorkspace.Validate(); err != nil {
			return nil, at("%s", err.Error())
		}
	}
	if len(j.paths) > maxPaths {
		return nil, at("paths takes at most %d entries.", maxPaths)
	}
	if why := checkRelativeAll(j.paths); why != "" {
		return nil, at("%s", why)
	}
	if j.runnerSettings {
		return nil, at("cpus and memory_mib are not pipeline settings: every job runs with the CPUs and memory set for the runner (Settings → Machines).")
	}
	if len(j.artifacts) > maxArtifacts {
		return nil, at("at most %d artifacts.", maxArtifacts)
	}
	var names []string
	junitDeclared := false
	for _, a := range j.artifacts {
		switch {
		case !validName(a.Name):
			return nil, at("'%s' is not a valid artifact name.", a.Name)
		case slices.Contains(names, fold(a.Name)):
			return nil, at("two artifacts are named %s.", a.Name)
		}
		names = append(names, fold(a.Name))
		if len(a.Paths) == 0 || len(a.Paths) > maxPaths {
			return nil, at("artifact %s needs 1 to %d paths.", a.Name, maxPaths)
		}
		if why := checkRelativeAll(a.Paths); why != "" {
			return nil, at("%s", why)
		}
		if a.JUnit != nil {
			if junitDeclared {
				return nil, at("only one artifact can declare a JUnit report.")
			}
			if strings.HasSuffix(*a.JUnit, "/") || !slices.Contains(a.Paths, *a.JUnit) {
				return nil, at("an artifact's junit must name a file explicitly listed in its paths.")
			}
			junitDeclared = true
		}
	}
	if c := j.cache; c != nil {
		if len(c.Paths) == 0 || len(c.Paths) > maxCachePaths {
			return nil, at("cache needs 1 to %d paths.", maxCachePaths)
		}
		if len(c.KeyFiles) > maxCachePaths {
			return nil, at("cache takes at most %d key_files.", maxCachePaths)
		}
		if why := checkRelativeAll(append(slices.Clone(c.Paths), c.KeyFiles...)); why != "" {
			return nil, at("%s", why)
		}
	}
	return &ci.JobDef{VerifiedSHA: j.verifiedSHA, Name: name, Image: j.image, OS: os, Commands: j.commands,
		Paths: j.paths, TimeoutSecs: j.timeoutSecs, TmpfsMiB: j.tmpfsMiB, RAMWorkspace: j.ramWorkspace,
		Artifacts: j.artifacts, Cache: j.cache}, ""
}

func checkRelativeAll(paths []string) string {
	for _, p := range paths {
		if err := ci.CheckRelative(p); err != nil {
			return err.Error()
		}
	}
	return ""
}

// tomlTable reads the keys of a table as the schema types them; the first
// problem, naming the key, is kept in *err, which the tables read from it
// share.
type tomlTable struct {
	values map[string]any
	at     string
	err    *error
}

func (t *tomlTable) fail(key, format string, args ...any) {
	if *t.err == nil {
		*t.err = fmt.Errorf("%s `%s`", fmt.Sprintf(format, args...), t.at+key)
	}
}

func (t *tomlTable) has(key string) bool {
	_, ok := t.values[key]
	return ok
}

func (t *tomlTable) get(key string, required bool) (any, bool) {
	v, ok := t.values[key]
	if !ok && required {
		t.fail(key, "missing field")
	}
	return v, ok
}

// only refuses keys other than known.
func (t *tomlTable) only(known ...string) {
	keys := make([]string, 0, len(t.values))
	for key := range t.values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if !slices.Contains(known, key) {
			t.fail(key, "unknown field")
		}
	}
}

func (t *tomlTable) child(key string, values map[string]any) tomlTable {
	return tomlTable{values: values, at: t.at + key + ".", err: t.err}
}

func (t *tomlTable) bool(key string) bool {
	v, ok := t.get(key, false)
	b, isBool := v.(bool)
	if ok && !isBool {
		t.fail(key, "invalid type: expected a boolean for")
	}
	return b
}

func (t *tomlTable) string(key string) *string {
	v, ok := t.get(key, false)
	if !ok {
		return nil
	}
	s, isString := v.(string)
	if !isString {
		t.fail(key, "invalid type: expected a string for")
	}
	return &s
}

func (t *tomlTable) requiredString(key string) string {
	if !t.has(key) {
		t.fail(key, "missing field")
		return ""
	}
	return *t.string(key)
}

func (t *tomlTable) strings(key string) []string {
	v, ok := t.get(key, false)
	out := []string{}
	if !ok {
		return out
	}
	items, isList := v.([]any)
	for _, item := range items {
		s, isString := item.(string)
		if !isString {
			isList = false
			break
		}
		out = append(out, s)
	}
	if !isList {
		t.fail(key, "invalid type: expected a list of strings for")
	}
	return out
}

func (t *tomlTable) requiredStrings(key string) []string {
	if !t.has(key) {
		t.fail(key, "missing field")
	}
	return t.strings(key)
}

// uint is an optional integer from 0 to limit.
func (t *tomlTable) uint(key string, limit uint64) *uint64 {
	v, ok := t.get(key, false)
	if !ok {
		return nil
	}
	n, isInt := v.(int64)
	if !isInt || n < 0 || uint64(n) > limit {
		t.fail(key, "invalid value: expected an integer from 0 to %d for", limit)
		return nil
	}
	return ptr(uint64(n))
}

func (t *tomlTable) requiredUint(key string, limit uint64) *uint64 {
	if !t.has(key) {
		t.fail(key, "missing field")
	}
	return t.uint(key, limit)
}

// table is an optional table; its values are nil when it is absent.
func (t *tomlTable) table(key string) tomlTable {
	v, ok := t.get(key, false)
	values, isTable := v.(map[string]any)
	if ok && !isTable {
		t.fail(key, "invalid type: expected a table for")
	}
	return t.child(key, values)
}

// tables is an optional array of tables.
func (t *tomlTable) tables(key string) []tomlTable {
	v, ok := t.get(key, false)
	if !ok {
		return nil
	}
	var out []tomlTable
	items, isList := v.([]any)
	if maps, isTables := v.([]map[string]any); isTables {
		for _, m := range maps {
			items = append(items, m)
		}
		isList = true
	}
	for i, item := range items {
		values, isTable := item.(map[string]any)
		if !isTable {
			isList = false
			break
		}
		out = append(out, t.child(fmt.Sprintf("%s[%d]", key, i), values))
	}
	if !isList {
		t.fail(key, "invalid type: expected an array of tables for")
	}
	return out
}
