package branvil

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"guildbotics/go/internal/base"
)

// timeLayout is the stored form of a time: UTC with milliseconds and a Z.
const timeLayout = "2006-01-02T15:04:05.000Z"

// now is the current time in the stored form.
func now() string { return formatTime(time.Now()) }

func formatTime(t time.Time) string { return base.FormatUTC(t, timeLayout) }

// parseTime reads a client's RFC 3339 time and gives it in the stored form.
func parseTime(value string) (string, error) {
	t, err := base.ParseRFC3339(value)
	if err != nil {
		return "", errInvalid("'%s' is not an RFC 3339 timestamp.", value)
	}
	return formatTime(t), nil
}

var lower = cases.Lower(language.Und)

// fold is the case folding of every comparison of names and paths.
func fold(value string) string { return lower.String(value) }

// validName is a name: [A-Za-z0-9_.-]{1,64}, not ".", ".." or "-", not
// ending in .git.
func validName(name string) bool {
	if name == "" || len(name) > 64 || name == "." || name == ".." || name == "-" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '.' || b == '-') {
			return false
		}
	}
	return !strings.HasSuffix(fold(name), ".git")
}

// repositoryPage is the screen of a repository.
func repositoryPage(repo string) string {
	workspace, name, _ := strings.Cut(repo, "/")
	return "/workspaces/" + workspace + "/repos/" + name
}

func itemPath(repo, kind string, item any) string {
	return fmt.Sprintf("%s/%s/%v", repositoryPage(repo), kind, item)
}

func itemURL(baseURL, repo, kind string, item any) string {
	return baseURL + itemPath(repo, kind, item)
}

// parseItemURL is the repository and item of an item URL of baseURL.
func parseItemURL(baseURL, url, kind string) (repo, item string, ok bool) {
	rest, found := strings.CutPrefix(url, baseURL)
	if !found {
		return "", "", false
	}
	if rest, found = strings.CutPrefix(rest, "/workspaces/"); !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 5 || parts[1] != "repos" || !validName(parts[0]) || !validName(parts[2]) || parts[3] != kind {
		return "", "", false
	}
	item = parts[4]
	if item == "" || strings.ContainsAny(item, "?#%") {
		return "", "", false
	}
	return parts[0] + "/" + parts[2], item, true
}

// validatePath checks a repository path: <workspace>/<name>.
func validatePath(path string) error {
	ws, name, found := strings.Cut(path, "/")
	if !found || !validName(ws) || !validName(name) {
		return errInvalid("'%s' is not a valid repository path (<workspace>/<name>).", path)
	}
	return nil
}

func validateMemberName(name string) error {
	if !validName(name) {
		return errInvalid("'%s' is not a valid member name.", name)
	}
	return nil
}

// newULID is the current time's milliseconds and 80 random bits.
func newULID() ulid.ULID {
	return ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader)
}

// newID is a new opaque id with a type prefix (cmt_01J...).
func newID(prefix string) string { return prefix + "_" + newULID().String() }

// isSHA is whether value is a full 40-hex object name.
func isSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
