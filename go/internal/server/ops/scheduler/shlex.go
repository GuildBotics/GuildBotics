package scheduler

import (
	"errors"
	"strings"
)

func splitCommand(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote byte
	started := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote == 0 {
			switch c {
			case ' ', '\t', '\r', '\n':
				if started {
					words = append(words, word.String())
					word.Reset()
					started = false
				}
				continue
			case '#':
				if !started {
					for i+1 < len(line) && line[i+1] != '\n' {
						i++
					}
					continue
				}
			case '\'', '"':
				quote, started = c, true
				continue
			}
		} else if c == quote {
			quote = 0
			continue
		}
		if c == '\\' && quote != '\'' {
			if i+1 == len(line) {
				return nil, errors.New("missing escaped character")
			}
			next := line[i+1]
			if next == '\n' {
				i++
				continue
			}
			if quote == 0 || strings.ContainsRune("\"\\`$", rune(next)) {
				i++
				c = next
			}
		}
		word.WriteByte(c)
		started = true
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}
