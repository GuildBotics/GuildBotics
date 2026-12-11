package branvil

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
)

type CommentableLine struct {
	Line      uint64  `json:"line"`
	Side      string  `json:"side"`
	LeftLine  *uint64 `json:"left_line,omitzero"`
	RightLine *uint64 `json:"right_line,omitzero"`
}

type AgentFileChange struct {
	FileChange
	CommentableLines []CommentableLine `json:"commentable_lines"`
}

var diffHunk = regexp.MustCompile(`^@@ -([0-9]+)(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

func commentableLines(patch string) ([]CommentableLine, error) {
	coordinates := []CommentableLine{}
	var left, right uint64
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		if match := diffHunk.FindStringSubmatch(line); match != nil {
			var lerr, rerr error
			left, lerr = strconv.ParseUint(match[1], 10, 64)
			right, rerr = strconv.ParseUint(match[2], 10, 64)
			if lerr != nil || rerr != nil {
				return nil, base.ErrServiceInvalidResult
			}
			inHunk = true
			continue
		}
		if !inHunk || line == "" {
			continue
		}
		switch line[0] {
		case ' ':
			coordinates = append(coordinates, CommentableLine{Line: right, Side: "RIGHT", LeftLine: ptr(left), RightLine: ptr(right)})
			inHunk = left < math.MaxUint64 && right < math.MaxUint64
			left++
			right++
		case '-':
			coordinates = append(coordinates, CommentableLine{Line: left, Side: "LEFT", LeftLine: ptr(left)})
			inHunk = left < math.MaxUint64
			left++
		case '+':
			coordinates = append(coordinates, CommentableLine{Line: right, Side: "RIGHT", RightLine: ptr(right)})
			inHunk = right < math.MaxUint64
			right++
		}
	}
	return coordinates, nil
}

func (a *Agent) readPullFiles(ctx context.Context, c *caller, repo string, n uint64, page *pageReq) (ReadPage, error) {
	files, err := a.app.pullFiles(ctx, c, repo, n, page)
	if err != nil {
		return ReadPage{}, err
	}
	out := Page[AgentFileChange]{Items: make([]AgentFileChange, 0, len(files.Items)), NextCursor: files.NextCursor}
	for _, file := range files.Items {
		patch := ""
		if file.Patch != nil {
			patch = *file.Patch
		}
		lines, err := commentableLines(patch)
		if err != nil {
			return ReadPage{}, err
		}
		out.Items = append(out.Items, AgentFileChange{FileChange: file, CommentableLines: lines})
	}
	return readPageOf(out, nil)
}
