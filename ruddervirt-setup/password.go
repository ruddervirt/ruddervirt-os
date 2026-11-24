// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/password"
)

// passwordCheckMsg carries the result of checkPasswordChangedCmd back into
// Update.
type passwordCheckMsg struct {
	state password.AdminPasswordState
	err   error
}

// passwordFinalizedMsg carries the result of finalizePasswordChangeCmd back
// into Update. When the admin password is known to be different from the
// default, that command records cfg.System.PasswordChanged and removes the
// old credentials banner.
type passwordFinalizedMsg struct {
	cfg config.Config
	err error
}

// checkPasswordChangedCmd runs as a tea.Cmd, on its own goroutine, because
// password.CheckAdminPassword runs a command through sudo and would block
// the UI loop. saveSettingCmd in config_bridge.go has the same reason.
func checkPasswordChangedCmd() tea.Cmd {
	return func() tea.Msg {
		state, err := password.CheckAdminPassword()
		return passwordCheckMsg{state: state, err: err}
	}
}

// finalizePasswordChangeCmd locks the root account. Then it saves
// cfg.System.PasswordChanged=true and RootLocked=true, so later "configure"
// entries do not read /etc/shadow again. Then it removes the credentials
// banner, which is now wrong.
//
// The root lock is here, and not only in server.bu, to fix nodes from an
// older image that gave root the same public default hash as admin. Each
// path that confirms the admin password goes through this one command. A
// lock failure is fatal, on purpose. To leave a known root password with no
// message is exactly the failure that this prevents. It is better that the
// operator sees the error than gets to Settings and thinks that the node is
// secure.
//
// The AdminCanLogIn check before the lock is the balance. The root password
// is the fallback way to log in, and server.bu adds no SSH keys. If the
// admin account is locked or has no password, a root lock leaves no way to
// log in. A refusal to lock keeps the node reachable and shows the problem.
// That is better than a node that only a bootloader recovery can fix.
func finalizePasswordChangeCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		canLogIn, err := password.AdminCanLogIn()
		if err != nil {
			return passwordFinalizedMsg{err: err}
		}
		if !canLogIn {
			return passwordFinalizedMsg{err: errors.New(
				"admin has neither a password nor an SSH key, so locking root would leave no way into this node - " +
					"set an admin password (passwd admin) or add a key to ~admin/.ssh/authorized_keys first")}
		}
		if err := password.LockRootAccount(); err != nil {
			return passwordFinalizedMsg{err: err}
		}
		// Make sure that the lock worked before the code records
		// RootLocked=true, because that value stops all later checks by
		// "configure". A configuration that says that the node is locked
		// while root still accepts the old public password is the one result
		// that is worth a second system call to prevent.
		locked, err := password.RootIsLocked()
		if err != nil {
			return passwordFinalizedMsg{err: err}
		}
		if !locked {
			return passwordFinalizedMsg{err: errors.New("root still has a usable password after locking it - refusing to record this node as secured")}
		}
		cfg.System.PasswordChanged = true
		cfg.System.RootLocked = true
		if err := config.SaveConfig(cfg, config.ConfigPath); err != nil {
			return passwordFinalizedMsg{err: err}
		}
		// A failure here is not fatal. The banner is cosmetic, and the
		// password is already changed and recorded. A failure to remove the
		// banner must not block the operator from Settings.
		_ = password.RemoveCredentialsBanner()
		return passwordFinalizedMsg{cfg: cfg}
	}
}
