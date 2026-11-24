// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"

	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// PowerModel is the sub-model of the "power options" submenu of the main
// menu (screenPowerOptions, screenPowerConfirm, screenPowerApply). The
// "power options" row of screenMenu (MenuOrder) opens it.
//
// Reboot has a confirm step where the operator must type "yes", because it
// stops each VM on this host, not only this session. Disconnect (the old
// "logout" menu item) goes directly to tea.Quit in app.go, because it only
// ends this TUI session. There is no Shutdown option. After a shutdown,
// there is no way back from inside this TUI, which is different from a
// reboot. See the doc comment of internal/power.
type PowerModel struct {
	Cursor       int
	ConfirmInput textinput.Model
	ConfirmError string

	Pipeline pipeline.Model
}

// PowerOrder is the row order of screenPowerOptions. It is like MenuOrder,
// one level down, for the arrow keys.
var PowerOrder = []string{"Reboot", "Disconnect"}

// Up moves Cursor up by one. It stops at 0, like MenuModel.Up.
func (m PowerModel) Up() PowerModel {
	if m.Cursor > 0 {
		m.Cursor--
	}
	return m
}

// Down moves Cursor down by one. It stops at the last PowerOrder entry, like
// MenuModel.Down.
func (m PowerModel) Down() PowerModel {
	if m.Cursor < len(PowerOrder)-1 {
		m.Cursor++
	}
	return m
}

// ClearConfirm empties ConfirmInput, removes its focus, and clears
// ConfirmError. It does not change Cursor or Pipeline. app.go calls it when
// Esc cancels screenPowerConfirm back to screenPowerOptions. It has the same
// shape as UpdateModel.ClearConfirm.
func (m PowerModel) ClearConfirm() PowerModel {
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	return m
}

// Reset sets each field back to its zero value. app.go calls it when
// screenPowerOptions opens from the main menu. The general Esc handler,
// which leaves any flow and goes back to screenMenu, also calls it.
func (m PowerModel) Reset() PowerModel {
	m = m.ClearConfirm()
	m.Cursor = 0
	m.Pipeline = pipeline.Model{}
	return m
}

// ViewOptions renders screenPowerOptions. It has the same numbered-list
// shape as the menu of MenuModel.ViewHome, one level down.
func (m PowerModel) ViewOptions() string {
	s := "\n" + tui.TitleStyle.Render("Power Options") + "\n\n"
	for i, item := range PowerOrder {
		cursor := "  "
		label := item
		if i == m.Cursor {
			cursor = tui.CursorStyle.Render(">") + " "
			label = tui.SelectedStyle.Render(item)
		}
		s += fmt.Sprintf("  %s%s %s\n", cursor, tui.MenuKeyStyle.Render(fmt.Sprintf("%d.", i+1)), label)
	}
	s += "\n" + tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"Enter", "select"}, [2]string{"Esc", "back"}) + "\n"
	return s
}

// ViewConfirm renders screenPowerConfirm, the step where the operator must
// type "yes" to reboot (see the struct doc).
func (m PowerModel) ViewConfirm() string {
	s := "\n" + tui.TitleStyle.Render("Confirm reboot") + "\n\n"
	s += "The host restarts. All VMs on this host stop immediately. The\n"
	s += "consoles and the cloud UI do not respond until the host runs again.\n"
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render(`Type "yes" to reboot, or Esc to cancel:`), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewApply renders screenPowerApply, the running reboot pipeline, with
// pipeline.Model.View. This is different from the other screens with a
// pipeline. A successful run never comes back here to report done. The
// command gives the reboot to systemd, and this process (with the SSH
// session that runs it) stops with the host. Thus the done text shows only
// in the short time before that happens, if at all.
func (m PowerModel) ViewApply(visibleLines int) string {
	return m.Pipeline.View(
		"Rebooting...",
		tui.SuccessStyle.Render("The host is rebooting.")+" "+tui.HelpStyle.Render("This session disconnects soon."),
		tui.ErrorStyle.Render("Reboot failed.")+" "+tui.HelpStyle.Render("Press Esc to return to Power options."),
		visibleLines,
	)
}
