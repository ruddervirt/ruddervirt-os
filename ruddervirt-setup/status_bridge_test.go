// SPDX-License-Identifier: GPL-3.0-only

package main

import "strings"

// cmdContains reports whether each of substrs occurs in name and args,
// joined by spaces. Tests use it to identify a command without the exact
// sudo and -n wrapping that exec.RunNonInteractive adds. It is a local copy
// in package main of CmdContains in internal/exec/exectest, because many
// test files that are not related to internal/exec use it.
func cmdContains(name string, args []string, substrs ...string) bool {
	line := strings.Join(append([]string{name}, args...), " ")
	for _, s := range substrs {
		if !strings.Contains(line, s) {
			return false
		}
	}
	return true
}

// hasField reports whether tok is a full space-separated token in line.
// cmdContains matches substrings, so it finds "add" in "ipv4.addresses".
// hasField does not.
func hasField(line, tok string) bool {
	for _, f := range strings.Fields(line) {
		if f == tok {
			return true
		}
	}
	return false
}
