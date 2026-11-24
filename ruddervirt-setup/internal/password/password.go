// SPDX-License-Identifier: GPL-3.0-only

package password

import (
	"fmt"
	"strings"

	"ruddervirt-setup/internal/exec"
)

const (
	adminUsername = "admin"
	rootUsername  = "root"
	// defaultAdminPasswordHash is the password_hash for admin in server.bu.
	// If the hash did not change, the operator did not set a new password.
	// Older images, up to the image that added LockRootAccount, also gave
	// root this hash. Thus a fix step locks root on those nodes, and a
	// server.bu change alone is not sufficient.
	defaultAdminPasswordHash = "$6$ruddervirt0$hVyBGZxUjDrV7kW.cEWoJxBLIWzCDxPDRjE3NgDEmeAMoNEpXoJa2fR6PGEKu5dnI78I22zK5z1cC.IEDOnAZ/"
	shadowPath               = "/etc/shadow"
	// credentialsBannerPath is the /etc/issue.d file (see server.bu) that
	// shows the default admin/ruddervirt login at each console and SSH login
	// prompt. After the password changes, the banner is wrong.
	credentialsBannerPath = "/etc/issue.d/30_ruddervirt-credentials.issue"
	// MinAdminPasswordLength is the minimum length of a new admin password
	// that the operator sets (see the forced password-change flow in
	// app.go).
	MinAdminPasswordLength = 8
)

// parseShadowHash gets the password-hash field (the second field, separated
// by colons) from one /etc/shadow line. An example is the output of `grep
// '^admin:' /etc/shadow`.
//
// An empty hash field is a valid entry, not a parse failure. `passwd -d`
// leaves one, and it means that the account logs in with no password.
// Callers must tell it apart from an unknown hash, so the function returns
// "" and not an error. See AdminPasswordUnset.
func parseShadowHash(line string) (string, error) {
	fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
	if len(fields) < 2 {
		return "", fmt.Errorf("unexpected shadow entry: %q", line)
	}
	return fields[1], nil
}

// AdminPasswordState describes the shadow entry of admin, compared with what
// the setup flow requires before it opens Settings.
type AdminPasswordState int

const (
	// AdminPasswordOK is a hash that is not the public default and is not
	// empty. It is a password that the operator selected, or a lock ("!" or
	// "*") on a node that the operator connects to with an SSH key. The flow
	// does not force a change, because there is no password to guess.
	//
	// A locked admin works only if a person added keys manually, because
	// server.bu adds none. Thus AdminCanLogIn, not this state, prevents a
	// root lock on a node that then has no way to log in.
	AdminPasswordOK AdminPasswordState = iota
	// AdminPasswordDefault is still the public default hash from server.bu.
	AdminPasswordDefault
	// AdminPasswordUnset is an empty hash field, which allows login with no
	// password. `passwd -d admin` leaves it. It is worse than the default
	// password, so the flow forces a change here too. A check for only the
	// default hash does not find it.
	AdminPasswordUnset
)

// NeedsChange reports whether the operator must set a new admin password
// before continuing.
func (s AdminPasswordState) NeedsChange() bool { return s != AdminPasswordOK }

// shadowHash returns the password-hash field of user from /etc/shadow.
func shadowHash(user string) (string, error) {
	out, err := exec.RunPrivileged("/usr/bin/grep", "-m", "1", "^"+user+":", shadowPath).Output()
	if err != nil {
		return "", fmt.Errorf("could not read %s for %s: %w", shadowPath, user, err)
	}
	return parseShadowHash(string(out))
}

// isLockedHash reports whether no password can match hash. This is "!" from
// passwd -l, or "*" for an account that never had a password, with or
// without a hash after it. An empty hash is not locked. It means login with
// no password.
func isLockedHash(hash string) bool {
	return strings.HasPrefix(hash, "!") || strings.HasPrefix(hash, "*")
}

// CheckAdminPassword classifies the shadow hash of the admin account.
func CheckAdminPassword() (AdminPasswordState, error) {
	hash, err := shadowHash(adminUsername)
	if err != nil {
		return AdminPasswordOK, err
	}
	switch hash {
	case defaultAdminPasswordHash:
		return AdminPasswordDefault, nil
	case "":
		return AdminPasswordUnset, nil
	}
	return AdminPasswordOK, nil
}

// SetAdminPassword sets the admin login password with chpasswd. chpasswd
// reads the new password on stdin. passwd needs an interactive tty.
func SetAdminPassword(newPassword string) error {
	cmd := exec.RunPrivileged("/usr/sbin/chpasswd")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s:%s\n", adminUsername, newPassword))
	if out, err := cmd.CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

// RootIsLocked reports whether no password can match the shadow hash of
// root. That is "!" (passwd -l), "*" (the Fedora CoreOS default for an
// account that never had a password), or either with nothing after it. Any
// other value means that a person can log in to root directly. An example is
// the default hash that older images gave root.
func RootIsLocked() (bool, error) {
	hash, err := shadowHash(rootUsername)
	if err != nil {
		return false, err
	}
	return isLockedHash(hash), nil
}

// AdminCanLogIn reports whether admin still has a way to log in. That is a
// real password hash, or at least one SSH authorized key. A real hash is not
// the "!" or "*" of a locked account, and not the empty field that `passwd
// -d` leaves.
//
// The function prevents LockRootAccount from removing the last way to log in
// to a node. server.bu adds no SSH keys, so the admin password is usually
// the only credential. If an operator locks admin with no key, and root is
// also locked, only a bootloader or initramfs recovery can get access. A
// failure to read the key files counts as "cannot log in". It is better to
// leave the root fallback than to lock the operator out.
func AdminCanLogIn() (bool, error) {
	hash, err := shadowHash(adminUsername)
	if err != nil {
		return false, err
	}
	// A hash that is not a lock and is not empty is a password that a person
	// can use. At this point, this includes the public default.
	if hash != "" && !isLockedHash(hash) {
		return true, nil
	}
	return adminHasAuthorizedKey(), nil
}

// adminHasAuthorizedKey reports whether admin has at least one line that is
// not empty and not a comment. It looks in the standard authorized_keys file
// and in the Fedora CoreOS authorized_keys.d directory. grep exits with a
// code that is not zero for "no match" and for a read failure. Both mean "no
// key" here, which is the safe answer for AdminCanLogIn.
func adminHasAuthorizedKey() bool {
	home := adminHomeDir()
	err := exec.RunPrivileged("/usr/bin/grep", "-r", "-s", "-q", "-E", `^[^#[:space:]]`,
		home+"/.ssh/authorized_keys", home+"/.ssh/authorized_keys.d").Run()
	return err == nil
}

// adminHomeDir reads the home directory of admin from passwd. It does not
// expect the Fedora CoreOS path /var/home/admin, but uses that path if
// getent fails.
func adminHomeDir() string {
	const fallback = "/var/home/" + adminUsername
	out, err := exec.RunPrivileged("/usr/bin/getent", "passwd", adminUsername).Output()
	if err != nil {
		return fallback
	}
	fields := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(fields) < 6 || fields[5] == "" {
		return fallback
	}
	return fields[5]
}

// LockRootAccount puts "!" before the shadow hash of root, so no password
// can log in as root on the console, the serial line, or su. admin keeps
// full root access through sudo. sudo authenticates the user who runs it and
// never reads the shadow entry of root, so the lock does not affect
// operations.
//
// It is idempotent (safe to run twice). passwd -l does not add a second "!"
// to a locked hash. On a node from a current image, root has no password, so
// the call does nothing.
func LockRootAccount() error {
	if out, err := exec.RunPrivileged("/usr/bin/passwd", "-l", rootUsername).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

// RemoveCredentialsBanner deletes credentialsBannerPath. With -f, a file
// that is already gone is not an error, for example after an earlier
// configure run.
func RemoveCredentialsBanner() error {
	if out, err := exec.RunPrivileged("/usr/bin/rm", "-f", credentialsBannerPath).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}
