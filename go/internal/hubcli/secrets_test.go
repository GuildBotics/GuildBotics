package hubcli

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
)

func TestSecretPromptRequiresANonemptyValueAndPreservesWhitespace(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"", "\r\n\n", "\n fixture \r\n"} {
		var output bytes.Buffer
		entry := cliEntry{stdin: strings.NewReader(input), stderr: &output}
		value, err := entry.secretPrompt("Value:")
		if input == "\n fixture \r\n" {
			if err != nil || value != " fixture " {
				t.Errorf("value or spaces lost: %v", err)
			}
		} else if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("accepted empty input: %v", err)
		}
		if output.String() != "Value: " {
			t.Errorf("unexpected output from the prompt")
		}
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
