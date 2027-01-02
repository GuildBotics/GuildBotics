package hubcli

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

func TestSecretsSetReadsTheFirstNonemptyLineWithoutTrimmingSpaces(t *testing.T) {
	t.Setenv(base.HomeEnv, realTempDir(t))
	t.Setenv(base.IdentityRootEnv, realTempDir(t))
	t.Setenv("LANGUAGE", "en")
	keys := &relocationKeys{}
	provider := func(string, string) config.Keychain { return keys }
	original := os.Stdin
	defer func() { os.Stdin = original }()
	for _, tc := range []struct {
		input string
		code  int
	}{{"\n fixture \r\nignored\n", 0}, {"\r\n\n", 1}} {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, tc.input); err != nil {
			t.Fatal(err)
		}
		writer.Close()
		os.Stdin = reader
		var out, diag bytes.Buffer
		code := runCLI([]string{"secrets", "--identities", "set", "EXAMPLE"}, &out, &diag, provider)
		os.Stdin = original
		reader.Close()
		if code != tc.code || (code == 1 && !strings.Contains(diag.String(), io.ErrUnexpectedEOF.Error())) ||
			strings.Count(diag.String(), "Value for EXAMPLE ") != 1 || strings.Contains(out.String()+diag.String(), "fixture") {
			t.Fatalf("unexpected prompt, echo or exit code %d (want %d)", code, tc.code)
		}
	}
	var values bytes.Buffer
	if code := runCLI([]string{"secrets", "--identities", "export"}, &values, io.Discard, provider); code != 0 || values.String() != "EXAMPLE=\" fixture \"\n" {
		t.Fatalf("saved value changed or could not be exported (exit %d)", code)
	}
}

func TestHiddenSecretInputHandlesEditingAndAbortsWithoutAValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input, value string
		err          error
	}{
		{"ad\r", "ad", nil}, {"\rabc\b\x1b[Ad\r", "abd", nil}, {"abc\x03\r", "", syscall.EINTR}, {"abc\x04\r", "", io.ErrUnexpectedEOF},
	} {
		var echo bytes.Buffer
		got, err := hiddenInput(bufio.NewReader(strings.NewReader(row.input)), &echo, "Value:")
		if got != row.value || !errors.Is(err, row.err) {
			t.Errorf("unexpected hidden input result: %v", err)
		}
		if bytes.Contains(echo.Bytes(), []byte("abc")) || bytes.Contains(echo.Bytes(), []byte("ad")) {
			t.Error("hidden input was echoed")
		}
	}
}
