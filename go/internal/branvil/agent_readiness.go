package branvil

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

type Remark struct {
	ID string `json:"id"`
	At string `json:"at"`
}

type Remarks struct {
	Count  int     `json:"count"`
	Latest *Remark `json:"latest"`
}

type Feedback struct {
	Reviews        Remarks `json:"reviews"`
	Comments       Remarks `json:"comments"`
	ThreadComments Remarks `json:"thread_comments"`
}

type FailedLog struct {
	JobID             string       `json:"job_id"`
	Name              string       `json:"name"`
	Conclusion        string       `json:"conclusion"`
	URL               string       `json:"url"`
	ArtifactNames     []string     `json:"artifact_names"`
	Log               string       `json:"log"`
	LogBytes          int          `json:"log_bytes"`
	TailLimitBytes    int          `json:"tail_limit_bytes"`
	Truncated         bool         `json:"truncated"`
	Evidence          *JobEvidence `json:"evidence,omitzero"`
	EvidenceTruncated bool         `json:"evidence_truncated,omitzero"`
}

type Readiness struct {
	*pullChecks `json:",inline"`
	Feedback    Feedback     `json:"feedback"`
	FailedLogs  *[]FailedLog `json:"failed_logs,omitzero"`
	// CodeScanning is GitHub's verdict on the CodeQL results of the head.
	CodeScanning *codeScanning `json:"code_scanning,omitzero"`
	Target       WorkTarget    `json:"-"`
}

// RequiredChecks returns the completion signal from the same report as landing.
func (r *Readiness) RequiredChecks() *HeadChecks { return r.Required }

func (a *Agent) Readiness(ctx context.Context, url string, logs bool, tail int) (*Readiness, error) {
	repo, n, err := a.pullItem(url)
	if err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "readiness", func(c *caller) (*Readiness, error) {
		return a.readiness(ctx, c, repo, n, logs, tail)
	})
}

func (a *Agent) readiness(ctx context.Context, c *caller, path string, n uint64, logs bool, tail int) (*Readiness, error) {
	repo, p, err := a.app.visiblePull(c, path, n)
	if err != nil {
		return nil, agentError(err, "pulls_checks")
	}
	report, err := a.app.checksForPull(ctx, repo, p)
	if err != nil {
		return nil, agentError(err, "pulls_checks")
	}
	result := &Readiness{pullChecks: report}
	if p.State == "open" {
		if result.CodeScanning, err = codeScanningOf(repo, p, report.Head); err != nil {
			return nil, agentError(err, "pulls_checks")
		}
		if result.CodeScanning != nil {
			if _, err = a.app.scanStates(repo, n, result.CodeScanning); err != nil {
				return nil, agentError(err, "pulls_checks")
			}
		}
	}
	if logs && result.CodeScanning != nil && len(result.CodeScanning.described()) > 0 {
		x, err := publication(p)
		if err == nil {
			err = a.app.readScanPaths(ctx, repo, *x.Number, result.CodeScanning)
		}
		if err != nil {
			return nil, agentError(err, "pulls_checks")
		}
	}
	if logs {
		failed, err := a.failedLogs(ctx, c, repo, report.Checks, tail)
		if err != nil {
			return nil, err
		}
		result.FailedLogs = &failed
	}
	url := a.app.pullURL(repo.Path, n)
	activity, err := read(a.app.Store, func(r *store.Reader) (*Activity, error) {
		return activityOf(r, p, report.Head, url)
	})
	if err != nil {
		return nil, agentError(err, "pulls_activity")
	}
	result.Target = WorkTarget{Kind: "pull_request", URL: url, Title: p.Title, Label: fmt.Sprintf("!%d", n)}
	result.Feedback = feedbackOf(p.Author, activity)
	if err := fitAgentLogTails(result); err != nil {
		return nil, err
	}
	return result, nil
}

func feedbackOf(author string, activity *Activity) Feedback {
	var out Feedback
	me := agentFold(author)
	record := func(r *Remarks, who, id, at string, meta *jsontext.Value) {
		if _, notice := workflowStatus(meta); notice || agentFold(who) == me {
			return
		}
		r.Count++
		if r.Latest == nil || at >= r.Latest.At {
			r.Latest = &Remark{ID: id, At: at}
		}
	}
	for _, r := range activity.Reviews {
		record(&out.Reviews, r.Author, r.ID, r.SubmittedAt, nil)
	}
	for _, c := range activity.Comments {
		record(&out.Comments, c.Author, c.ID, c.CreatedAt, c.Meta)
	}
	for _, t := range activity.Threads {
		for _, c := range t.Comments {
			record(&out.ThreadComments, c.Author, c.ID, c.CreatedAt, c.Meta)
		}
	}
	return out
}

func (a *Agent) failedLogs(ctx context.Context, c *caller, repo *Repo, checks []CICheck, tail int) ([]FailedLog, error) {
	var primary, other []CICheck
	for _, check := range checks {
		if check.AttemptID == nil || check.Conclusion == nil {
			continue
		}
		switch *check.Conclusion {
		case "action_required", "failure", "startup_failure", "timed_out":
			primary = append(primary, check)
		case "cancelled", "stale":
			other = append(other, check)
		}
	}
	selected := primary
	if len(selected) == 0 {
		selected = other
	}
	out := make([]FailedLog, 0, len(selected))
	if len(selected) == 0 {
		return out, nil
	}
	bytes := max(1, min(tail, MaxAgentPageBytes/len(selected)))
	for _, check := range selected {
		id := *check.AttemptID
		log, err := a.app.JobLog(ctx, c, repo.Path, id, uint64(bytes))
		if err != nil {
			return nil, agentError(err, "job_log")
		}
		evidence, err := a.app.JobEvidence(ctx, repo.ID, id)
		if err != nil {
			return nil, agentError(err, "job_failure_evidence")
		}
		details := ""
		if check.DetailsURL != nil {
			details = *check.DetailsURL
		}
		out = append(out, FailedLog{JobID: id, Name: check.Name, Conclusion: *check.Conclusion, URL: details,
			ArtifactNames: check.ArtifactNames, Log: log.Log, LogBytes: len(log.Log), TailLimitBytes: bytes,
			Truncated: log.Truncated, Evidence: evidence})
	}
	return out, nil
}

// agentJSONSize is the size of Python's default json.dumps for the compact
// JSON of value, including ASCII escapes and the spaces around separators.
func agentJSONSize(value any) (int, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, base.ErrServiceInvalidResult
	}
	inString, escaped := false, false
	var source strings.Builder
	size := len(data)
	for _, ch := range string(data) {
		if !inString {
			if ch == '"' {
				inString = true
				source.WriteByte('"')
			} else if ch == ':' || ch == ',' {
				size++
			}
			continue
		}
		source.WriteRune(ch)
		switch {
		case escaped:
			escaped = false
		case ch == '\\':
			escaped = true
		case ch == '"':
			var decoded string
			if err := json.Unmarshal([]byte(source.String()), &decoded); err != nil {
				return 0, base.ErrServiceInvalidResult
			}
			size += agentStringSize(decoded) + 2 - source.Len()
			source.Reset()
			inString = false
		}
	}
	return size, nil
}

func agentRuneSize(ch rune) int {
	switch {
	case strings.ContainsRune("\"\\\n\r\t\b\f", ch):
		return 2
	case ch >= ' ' && ch <= '~':
		return 1
	case ch <= '\uffff':
		return 6
	default:
		return 12
	}
}

func agentStringSize(s string) int {
	size := 0
	for _, ch := range s {
		size += agentRuneSize(ch)
	}
	return size
}

func fitAgentLogTails(result *Readiness) error {
	if result.FailedLogs == nil || len(*result.FailedLogs) == 0 {
		return nil
	}
	logs := *result.FailedLogs
	tails := make([]string, len(logs))
	for i := range logs {
		tails[i] = logs[i].Log
		logs[i].Log = ""
	}
	pageSize := func() (int, error) {
		p, err := agentDetail(result, &result.Target)
		if err != nil {
			return 0, err
		}
		return agentJSONSize(p)
	}
	metadata, err := pageSize()
	if err != nil {
		return err
	}
	if metadata > MaxAgentPageBytes {
		type evidenceSize struct{ count, index int }
		var sizes []evidenceSize
		for i, log := range logs {
			if log.Evidence != nil {
				size, err := agentJSONSize(log)
				if err != nil {
					return err
				}
				sizes = append(sizes, evidenceSize{count: size, index: i})
			}
		}
		slices.SortFunc(sizes, func(a, b evidenceSize) int {
			if a.count == b.count {
				return b.index - a.index
			}
			return b.count - a.count
		})
		for _, entry := range sizes {
			l := &logs[entry.index]
			l.Evidence = nil
			l.EvidenceTruncated = true
			size, err := agentJSONSize(l)
			if err != nil {
				return err
			}
			metadata -= entry.count - size
			if metadata <= MaxAgentPageBytes {
				break
			}
		}
	}
	if metadata > MaxAgentPageBytes {
		return base.ErrServiceResponseTooLarge
	}
	budget := (MaxAgentPageBytes - metadata) / len(logs)
	for i, tail := range tails {
		start, size := len(tail), agentStringSize(tail)
		for offset, ch := range tail {
			if size <= budget {
				start = offset
				break
			}
			size -= agentRuneSize(ch)
		}
		log := &logs[i]
		log.Log, log.LogBytes = tail[start:], len(tail)-start
		if start != 0 {
			log.TailLimitBytes = min(log.TailLimitBytes, log.LogBytes)
			log.Truncated = true
		}
	}
	size, err := pageSize()
	if err != nil {
		return err
	}
	if size > MaxAgentPageBytes {
		return base.ErrServiceResponseTooLarge
	}
	return nil
}
