// SPDX-License-Identifier: GPL-3.0-only

package versions

// Version is overridden at build time via:
//
//	go build -ldflags "-X ruddervirt-setup/internal/versions.Version=$(VERSION)"
//
// The $(TUI_BIN) rule in the Makefile does this. If VERSION is not a release
// tag, the value stays "dev". This is the case for a local `go build`,
// `make build-tui`, or `make boot`.
var Version = "dev"
