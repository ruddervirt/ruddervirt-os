// SPDX-License-Identifier: GPL-3.0-only

package hostname

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// defaultHostname is the /etc/hostname that Ignition writes into each image
// (see server.bu). If the hostname is still this value, the operator did not
// set one.
const defaultHostname = "ruddervirt-os"

// hostnamePath is the file that HostnameIsDefault reads and that the
// hostnamectl call in SetHostname writes.
const hostnamePath = "/etc/hostname"

// hostnameLabelPattern matches one DNS label: letters, digits, and hyphens,
// with no hyphen at the start or the end. hostnamectl enforces the same
// shape.
var hostnameLabelPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// ParseHostname makes sure that hostnamectl accepts val. A valid hostname is
// DNS labels separated by dots, with 253 characters or fewer.
func ParseHostname(val string) (string, error) {
	val = strings.TrimSpace(val)
	if val == "" {
		return "", fmt.Errorf("hostname must not be empty")
	}
	if len(val) > 253 {
		return "", fmt.Errorf("hostname must be 253 characters or fewer")
	}
	for _, label := range strings.Split(val, ".") {
		if !hostnameLabelPattern.MatchString(label) {
			return "", fmt.Errorf("hostname must consist of dot-separated labels of letters, digits, and hyphens, not starting or ending with a hyphen")
		}
	}
	return val, nil
}

// HostnameIsDefault reports whether hostnamePath still holds
// defaultHostname, which means that the operator did not set a hostname.
//
// It reads the file and does not call os.Hostname(). Under `make
// test-container`, the container runtime sets its own kernel hostname, which
// is not the value in /etc/hostname. os.Hostname() would never match, and
// the forced hostname screen would not show. Any user can read the file
// (mode 0644, see server.bu).
func HostnameIsDefault() bool {
	data, err := os.ReadFile(hostnamePath)
	return err == nil && strings.TrimSpace(string(data)) == defaultHostname
}

// SetHostname sets the hostname to newHostname.
//
// It tries hostnamectl first. hostnamectl is the systemd method, and it
// updates the kernel hostname and hostnamePath. If hostnamectl fails,
// SetHostname writes hostnamePath directly. Then it tries the classic
// `hostname` command, and ignores a failure. The fallback is necessary
// because some environments have no systemd as PID 1, for example `make
// test-container`.
//
// The operator cannot skip this step (see screenHostnameChange in the
// KeyCtrlS handler in app.go), so the step must always have a way to
// succeed. ParseHostname already validated the input, so this function does
// not treat a hostnamectl rejection as a separate case.
func SetHostname(newHostname string) error {
	if _, err := exec.RunPrivileged("/usr/bin/hostnamectl", "set-hostname", newHostname).CombinedOutput(); err == nil {
		return nil
	}
	// Do not use writePrivileged here. Its rename() call fails with "Device
	// or resource busy" when /etc/hostname is bind-mounted (docker or
	// podman, as with /etc/hosts and /etc/resolv.conf). tee writes the file
	// in place, which works in both cases.
	cmd := exec.RunPrivileged("/usr/bin/tee", hostnamePath)
	cmd.Stdin = strings.NewReader(newHostname + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	// A failure here is not fatal. HostnameIsDefault reads hostnamePath,
	// which the code above already wrote, and not the live value. For
	// example, the command fails without CAP_SYS_ADMIN.
	_, _ = exec.RunPrivileged("/usr/bin/hostname", newHostname).CombinedOutput()
	return nil
}
