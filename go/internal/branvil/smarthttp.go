package branvil

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner"
)

func (a *App) smartHTTP(w http.ResponseWriter, r *http.Request) {
	path, service, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/git/"), ".git/")
	if !ok {
		http.Error(w, "Not a GuildBotics Git URL.", http.StatusNotFound)
		return
	}
	operation := service
	switch {
	case r.Method == http.MethodGet && service == "info/refs":
		operation = r.URL.Query().Get("service")
		if r.URL.RawQuery != "service="+operation || (operation != "git-upload-pack" && operation != "git-receive-pack") {
			http.Error(w, "Only the smart protocol is offered.", http.StatusForbidden)
			return
		}
	case r.Method == http.MethodPost && (service == "git-upload-pack" || service == "git-receive-pack"):
	default:
		http.Error(w, "Not a Smart HTTP endpoint.", http.StatusNotFound)
		return
	}
	user, token, ok := gitBasicAuth(r.Header.Get("Authorization"))
	if !ok {
		gitChallenge(w)
		return
	}
	member, err := a.authenticateFor(token, true)
	if err != nil || fold(member.Name) != fold(user) {
		gitChallenge(w)
		return
	}
	if member.Kind == MemberRunner {
		http.Error(w, "A runner uses only the runner API.", http.StatusForbidden)
		return
	}
	if operation == "git-receive-pack" {
		id, _, _ := parseToken(token)
		if !strings.HasPrefix(id, "tok_"+gitWriteScope) {
			http.Error(w, "Read-only Git token. Use guildbotics member git for writes.", http.StatusForbidden)
			return
		}
	}
	repo, err := read(a.Store, func(rd *store.Reader) (*Repo, error) { return repoByPath(rd, path) })
	if err != nil {
		e := appError(err)
		http.Error(w, e.Message, e.Status)
		return
	}
	select {
	case a.transfers <- struct{}{}:
		defer func() { <-a.transfers }()
	case <-a.closing:
		http.Error(w, "Git is shutting down.", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}
	a.serveGit(w, r, repo, member, service)
}

func gitBasicAuth(header string) (string, string, bool) {
	encoded, ok := strings.CutPrefix(header, "Basic ")
	if !ok {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(encoded))
	if err != nil || !utf8.Valid(decoded) {
		return "", "", false
	}
	return strings.Cut(string(decoded), ":")
}

func gitChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="GuildBotics", charset="UTF-8"`)
	http.Error(w, "GuildBotics needs your member name and a token.", http.StatusUnauthorized)
}

func (a *App) serveGit(w http.ResponseWriter, r *http.Request, repo *Repo, member *Member, service string) {
	timeout := time.Duration(a.Config.Limits.GitHTTPTimeoutSecs) * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	stderr := &capped{limit: maxStderr}
	defer func() {
		cancel()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			slog.Warn("Git HTTP timed out", "repo", repo.Path, "stderr", gitDiagnostic(string(stderr.buf), a.hookKey))
		} else if len(stderr.buf) > 0 {
			slog.Warn("Git HTTP stderr", "repo", repo.Path, "stderr", gitDiagnostic(string(stderr.buf), a.hookKey))
		}
	}()
	deadline, _ := ctx.Deadline()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline.Add(termGrace))
	env := append(a.hookEnv(repo.ID, member.Name),
		"GIT_PROJECT_ROOT="+a.Layout.Repos(), "GIT_HTTP_EXPORT_ALL=1",
		"PATH_INFO=/"+repo.Path+".git/"+service, "REQUEST_METHOD="+r.Method,
		"QUERY_STRING="+r.URL.RawQuery, "CONTENT_TYPE="+r.Header.Get("Content-Type"),
		"REMOTE_USER="+member.Name, "REMOTE_ADDR=127.0.0.1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0="+a.Layout.Hooks(),
	)
	for _, pair := range [][2]string{{"Git-Protocol", "GIT_PROTOCOL"}, {"Content-Encoding", "HTTP_CONTENT_ENCODING"}} {
		if value := r.Header.Get(pair[0]); value != "" {
			env = append(env, pair[1]+"="+value)
		}
	}
	var input *os.File
	if r.Method == http.MethodPost {
		// Check the whole request before giving Git anything it could apply,
		// including when the client sends a chunked request.
		limit := int64(min(a.Config.Limits.GitPushMaxMiB, (1<<43)-1) << 20)
		if r.ContentLength > limit {
			http.Error(w, "Git request body is too large.", http.StatusRequestEntityTooLarge)
			return
		}
		var err error
		input, err = os.CreateTemp(string(a.Layout), "git-request-*")
		if err != nil {
			http.Error(w, "Cannot buffer the Git request.", http.StatusInternalServerError)
			return
		}
		defer input.Close()
		// The descriptor is the only name Git needs. Unlink it immediately
		// so an interrupted service cannot leave a large request on disk.
		if err := os.Remove(input.Name()); err != nil {
			http.Error(w, "Cannot buffer the Git request.", http.StatusInternalServerError)
			return
		}
		n, err := io.Copy(input, http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "Git request body is too large.", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "Cannot read the Git request.", http.StatusBadRequest)
			}
			return
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			http.Error(w, "Cannot buffer the Git request.", http.StatusInternalServerError)
			return
		}
		env = append(env, "CONTENT_LENGTH="+strconv.FormatInt(n, 10))
	}
	cmd := base.Command(ctx, a.git.program, []string{"http-backend"}, runner.GitEnv(a.Layout.GitConfig(), env), string(a.Layout))
	cmd.SysProcAttr, cmd.ExtraFiles = groupAttr(), a.git.extraFiles()
	cmd.Cancel = func() error { return stopGroup(cmd.Process) }
	cmd.WaitDelay = termGrace
	if input != nil {
		cmd.Stdin = input
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "Cannot read the Git response.", http.StatusInternalServerError)
		return
	}
	defer stdout.Close()
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		http.Error(w, "Cannot start Git.", http.StatusInternalServerError)
		return
	}
	// Read from the child before Wait closes its stdout pipe. A child that
	// doesn't exit on SIGTERM is killed with the rest of its group.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(termGrace)
			defer timer.Stop()
			select {
			case <-timer.C:
				_ = killGroup(cmd.Process)
			case <-done:
			}
		case <-done:
		}
	}()
	defer func() {
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		close(done)
	}()
	reader := bufio.NewReader(stdout)
	limited := &io.LimitedReader{R: reader, N: 32 << 10}
	// Preserve bytes read ahead by the MIME reader for the response body.
	headersReader := bufio.NewReader(limited)
	headers, err := textproto.NewReader(headersReader).ReadMIMEHeader()
	status := http.StatusOK
	if value := headers.Get("Status"); value != "" {
		code, _, _ := strings.Cut(value, " ")
		status, err = parseCGIStatus(code, err)
	}
	if err != nil {
		if ctx.Err() != nil {
			http.Error(w, "Git timed out.", http.StatusServiceUnavailable)
		} else {
			http.Error(w, "Cannot read the Git response.", http.StatusInternalServerError)
		}
		return
	}
	headers.Del("Status")
	for name, values := range headers {
		w.Header()[name] = values
	}
	w.WriteHeader(status)
	_, _ = io.Copy(w, io.MultiReader(headersReader, reader))
}

func parseCGIStatus(code string, previous error) (int, error) {
	status, err := strconv.Atoi(code)
	if status < 200 || status > 599 || err != nil {
		return 0, errors.New("invalid Git CGI status")
	}
	return status, previous
}
