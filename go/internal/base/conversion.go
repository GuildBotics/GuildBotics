package base

import (
	"fmt"
	"regexp"
	"strconv"
)

// Read the same ordered registrations checked by check-schema-raise.py.
// Never execute code from a candidate to determine its eligibility.
var conversion = regexp.MustCompile(`(?m)^\t\{"(branvil|shared|local)", ([0-9]+), ([A-Za-z_]\w*)\},$`)

func MissingConversion(path string, from, to [3]uint64) string {
	formats := [...]string{"branvil", "shared", "local"}
	for _, step := range conversion.FindAllStringSubmatch(path, -1) {
		for i, f := range formats {
			if step[1] == f && step[3] != "nil" && from[i] < to[i] && step[2] == strconv.FormatUint(from[i]+1, 10) {
				from[i]++
			}
		}
	}
	for i, f := range formats {
		if from[i] != to[i] {
			return fmt.Sprintf("%s %d → %d", f, from[i], min(from[i]+1, to[i]))
		}
	}
	return ""
}
