// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/osupdate"
)

// osUpdateAvailableMsg is the result of a non-interactive background check:
// does rpm-ostree already see a newer deployment? It is only for the
// "available" icon of the Update screen (see screens.UpdateRowHasUpgrade).
// osupdate.OSUpdateSteps uses interactive sudo through RunStreamed, but this
// check must never cause a password prompt, because a prompt conflicts with
// the raw terminal mode of bubbletea. Thus it uses the same non-interactive
// path as the background polls of internal/status. Any failure only means no
// icon, never a visible error.
type osUpdateAvailableMsg struct {
	available bool
}

func checkOSUpdateAvailableCmd() tea.Cmd {
	return func() tea.Msg {
		return osUpdateAvailableMsg{available: osupdate.OSUpdateAvailable()}
	}
}
