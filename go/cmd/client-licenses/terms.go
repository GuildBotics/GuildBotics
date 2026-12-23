package main

import (
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/licenses"
)

// terms has a phrase of the text of each license, as plain words. A license
// without conditions needs no text and has none.
var terms = map[string]string{
	"0BSD":                           "permission to use copy modify and or distribute this software",
	"AFL-2.1":                        "obtain the express assent of recipients",
	"Apache-2.0":                     "apache license",
	"Apache-2.0 WITH LLVM-exception": "llvm exceptions to the apache 2 0 license",
	"BSD-2-Clause":                   "redistributions in binary form must reproduce",
	"BSD-3-Clause":                   "endorse or promote products derived from this software",
	"BSL-1.0":                        "boost software license",
	"CC0-1.0":                        "cc0 1 0 universal",
	"CDLA-Permissive-2.0":            "community data license agreement permissive version 2 0",
	"GPL-3.0-or-later WITH GCC-exception-3.1": "gcc runtime library exception",
	"ISC": "permission to use copy modify and",
	"LGPL-2.1-or-later WITH GNU-compiler-exception": "in addition to the permissions in the gnu lesser general public license",
	"LicenseRef-Go-source-notices":                  "notices in the source files",
	"LicenseRef-Microsoft-Distributable-Code":       "distributable code",
	"LicenseRef-MinGW-w64-runtime":                  "mingw w64 runtime licensing",
	"LicenseRef-Public-Domain":                      "",
	"MIT":                                           "permission is hereby granted free of charge to any person obtaining a copy",
	"MIT-0":                                         "permission is hereby granted free of charge to any person obtaining a copy",
	"MPL-2.0":                                       "mozilla public license version 2 0",
	"Unicode-3.0":                                   "unicode license v3",
	"Unlicense":                                     "this is free and unencumbered software",
	"Zlib":                                          "altered source versions must be plainly marked",
	"blessing":                                      "",
	"bzip2-1.0.6":                                   "julian",
}

// Some components have only the notice that refers to the Apache license. The
// text it refers to has this, and is shown once for all.
const apacheText = "terms and conditions for use reproduction and distribution"

// words are text in lower case without its symbols and line breaks.
func words(text []byte) string {
	return " " + strings.TrimSpace(symbols.ReplaceAllString(strings.ToLower(string(text)), " ")) + " "
}

// missingTerms are the licenses of an expression whose terms shown, the words of
// a component's texts, does not have. Of a choice, the expression keeps what
// was chosen: the notices say that the terms of all it names are met.
func missingTerms(expression, shown string) []string {
	ids := strings.NewReplacer("(", "", ")", "", " OR ", " AND ").Replace(expression)
	return slices.DeleteFunc(strings.Split(ids, " AND "), func(id string) bool {
		phrase, known := terms[id]
		return known && strings.Contains(shown, phrase)
	})
}

// invalid are the mistakes in the inventory that would hide a component.
func invalid(inventory licenses.Inventory) []error {
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	seen := map[string]bool{}
	for _, c := range inventory.Components {
		title := c.Kind + " " + c.Name + " " + c.Version
		if !slices.Contains([]string{"crate", "module", "other"}, c.Kind) || c.Name == "" || c.Version == "" || c.Source == "" {
			problem("%s has no known kind, name, version or source", title)
		}
		if seen[title] {
			problem("%s is listed twice", title)
		}
		seen[title] = true
		if len(c.Systems) == 0 || slices.ContainsFunc(c.Systems, func(system string) bool {
			return !slices.ContainsFunc(targets, func(t target) bool { return t.system == system })
		}) {
			problem("%s is listed for unknown systems: %q", title, c.Systems)
		}
	}
	if got := resolved(inventory.Components); got != inventory.ResolvedCrates {
		problem("the crates are not those update resolved: restore them from Git, or run update with the source of microsandbox")
	}
	return problems
}

// resolved identifies the crates of every client.
func resolved(components []licenses.Component) string {
	var lines []string
	for _, c := range components {
		if c.Kind == "crate" {
			lines = append(lines, c.Name+" "+c.Version+" "+strings.Join(slices.Sorted(slices.Values(c.Systems)), " ")+"\n")
		}
	}
	slices.Sort(lines)
	name, _, _ := strings.Cut(licenses.TextName([]byte(strings.Join(lines, ""))), ".")
	return name
}
