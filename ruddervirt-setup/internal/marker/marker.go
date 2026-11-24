// SPDX-License-Identifier: GPL-3.0-only

// Package marker reads and writes marker files. A marker file records a
// value that a step applied. If the file holds the same value, the step is
// already done. internal/storage and internal/kubevirt keep marker files
// under /var/lib/ruddervirt so that they do not do a one-time host change
// again. This package is not in internal/versions, because the value is not
// always a version. The storage marker holds an engine name.
package marker

import (
	"os"
	"strings"
)

// Read returns the contents of the marker file at path, with whitespace
// removed. An error means that no value was applied. The usual error is
// os.ErrNotExist. All callers treat each read error as "not applied".
func Read(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// Write records value at path. It uses write, the privileged file-write
// function of the caller (internal/config.WritePrivileged). This package has
// no write function of its own.
func Write(write func(path string, data []byte) error, path, value string) error {
	return write(path, []byte(value))
}
