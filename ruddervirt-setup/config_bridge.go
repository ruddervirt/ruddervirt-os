// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
)

// saveSettingCmd saves cfg after a settings field changes, and does nothing
// more. Settings only validates and records the change. The install is the
// only place that applies it (see the "Applying settings" install step).
// saveSettingCmd runs as a tea.Cmd, on its own goroutine, because
// config.SaveConfig runs a command through sudo, and a slow write or a write
// to a directory that root owns must not block the UI loop.
// checkPasswordChangedCmd in password.go has the same reason.
func saveSettingCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		return settingsSavedMsg{err: config.SaveConfig(cfg, config.ConfigPath)}
	}
}
