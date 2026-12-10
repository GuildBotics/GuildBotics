package basetest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMain(m *testing.M) {
	Main(m, map[string]func() int{
		"print-environment": func() int {
			environment := os.Environ()
			slices.Sort(environment)
			fmt.Println(strings.Join(append(environment, strings.Join(os.Args[1:], " ")), "\n"))
			return 3
		},
	})
}

func TestARoleRunsWithOnlyTheGivenEnvironment(t *testing.T) {
	t.Parallel()
	env := NewEnv(t).With("GB_EXAMPLE", "value")
	out, err := Command(t, "print-environment", env, "one", "two").Output()
	if code := err.(interface{ ExitCode() int }).ExitCode(); code != 3 {
		t.Fatalf("exit code %d: %v", code, err)
	}
	want := append(env.With("GB_TEST_ROLE", "print-environment").List(), "one two")
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("the role saw\n%v\nwant\n%v", got, want)
	}
}

// A re-run binary never runs the tests again, so a role that cannot run
// fails once instead of starting the test that started it, without end.
func TestAnUnknownRoleFailsOnceWithoutRunningTheTests(t *testing.T) {
	t.Parallel()
	cmd := Command(t, "no-such-role", NewEnv(t), "-test.run=TestAnUnknownRoleFailsOnceWithoutRunningTheTests")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if code := err.(interface{ ExitCode() int }).ExitCode(); code != 2 || len(out) != 0 {
		t.Fatalf("exit code %d, stdout %q: %v", code, out, err)
	}
	if want := "basetest: no role \"no-such-role\"\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

// A handler on in-memory connections runs on the bubble's clock: a
// ten-minute answer arrives without waiting, and a client timeout ends a
// request that is never answered.
func TestInMemoryHTTPRunsOnTheBubblesClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	synctest.Test(t, func(t *testing.T) {
		if want := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC); !time.Now().Equal(want) {
			t.Errorf("the bubble starts at %v", time.Now())
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /late", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(10 * time.Minute)
			_, _ = io.WriteString(w, "late")
		})
		mux.HandleFunc("GET /never", func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		client := ServeInMemory(t, mux)

		response, err := client.Get("http://host/late")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if string(body) != "late" || time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) != 10*time.Minute {
			t.Errorf("got %q after %v", body, time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://host/never", nil)
		if _, err := client.Do(request); err == nil || ctx.Err() == nil {
			t.Errorf("an unanswered request ended with %v", err)
		}
	})
	if elapsed := time.Since(start); elapsed > time.Minute {
		t.Errorf("the bubble's hour and ten minutes took %v", elapsed)
	}
}

func TestLogsKeepTheMessagesInOrder(t *testing.T) {
	t.Parallel()
	var logs Logs
	logger := logs.Logger().With("member", "example")
	logger.Debug("first")
	logger.Error("second", "error", "detail")
	if got := logs.Messages(); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("captured %v", got)
	}
}
