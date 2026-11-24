// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/k3s"
)

// hostnameLocked reports whether the hostname must not change any more.
//
// k3s.service (the "Enabling and starting k3s" step of installSteps) starts
// `k3s server` with no --node-name flag (see k3sUnitContent in
// install_steps.go). Thus k3s registers this node with the hostname that is
// live at that time. A later change of the hostname leaves the old Node
// object orphaned and does not rename it. k3s.InstalledK3sVersion (is the
// binary installed?) is close enough to "the install pipeline ran" to be the
// point of no return. StorageEngineApplied in internal/storage uses the same
// rule: lock at the first change that cannot be undone.
//
// It stays in package main, because only the hostname check of initialModel
// and Init uses it, and that check is only in package main (model.go).
func hostnameLocked() bool {
	_, ok := k3s.InstalledK3sVersion()
	return ok
}

// hostnameDeclaredMsg carries the result of finalizeHostnameDeclaredCmd back
// into Update. It is used when the operator just set a hostname on
// screenHostnameChange. It is also used when Init() finds that the hostname
// was already changed outside this flow (see finalizeHostnameDeclaredCmd).
type hostnameDeclaredMsg struct {
	cfg config.Config
	err error
}

// finalizeHostnameDeclaredCmd saves cfg.System.HostnameDeclared=true, so
// later launches and "configure" entries do not read the live hostname
// again. finalizePasswordChangeCmd in password.go has the same reason.
func finalizeHostnameDeclaredCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		cfg.System.HostnameDeclared = true
		err := config.SaveConfig(cfg, config.ConfigPath)
		return hostnameDeclaredMsg{cfg: cfg, err: err}
	}
}
