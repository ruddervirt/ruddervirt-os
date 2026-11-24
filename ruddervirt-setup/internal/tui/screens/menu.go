// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"
	"strings"
	"time"

	"ruddervirt-setup/internal/status"
	"ruddervirt-setup/internal/tui"
)

// MenuModel is the sub-model of the main menu and the result screen
// (screenMenu, screenResult). The main menu is the home screen. The result
// screen is a one-line screen for a menu label that app.go does not send to
// another screen. In practice it is not used, because app.go handles each
// menuOptions label. It stays as a fallback.
type MenuModel struct {
	// Input is what the operator typed so far: a number ("1") or a word
	// ("configure"). It is an alternative to Cursor. If Input is not empty,
	// Enter submits it. If not, Enter submits MenuOrder[Cursor].
	Input  string
	Result string
	// ResultSource is not used. Only Reset sets it, to "". It does no harm,
	// and a removal is not worth the risk.
	ResultSource string
	// Cursor is the selection in MenuOrder that the ↑ and ↓ keys move.
	Cursor int
}

// MenuOptions maps each accepted input (numbers and words) to its canonical
// label.
var MenuOptions = map[string]string{
	"1": "configure",
	"2": "k9s",
	"3": "shell",
	"4": "update",
	"5": "power options",
}

// MenuOrder is MenuOptions in display order. The arrow keys need an ordered
// list, and a map does not have an order.
var MenuOrder = []string{"configure", "k9s", "shell", "update", "power options"}

// ResolveInput normalizes input (case and whitespace) and changes it to a
// canonical menuOptions label. It accepts the number or the word.
func ResolveInput(input string) (string, bool) {
	input = strings.ToLower(strings.TrimSpace(input))
	if input == "install" {
		// Old alias: the apply action is now the Apply row of "configure".
		// "update" is not an alias. It is a real menu item, which updates
		// the tool from the latest GitHub release.
		input = "configure"
	}
	if label, ok := MenuOptions[input]; ok {
		return label, true
	}
	for _, label := range MenuOptions {
		if input == label {
			return label, true
		}
	}
	return "", false
}

// Up moves Cursor up by one. It stops at 0.
func (m MenuModel) Up() MenuModel {
	if m.Cursor > 0 {
		m.Cursor--
	}
	return m
}

// Down moves Cursor down by one. It stops at the last MenuOrder entry.
func (m MenuModel) Down() MenuModel {
	if m.Cursor < len(MenuOrder)-1 {
		m.Cursor++
	}
	return m
}

// Reset sets Input, Result, and ResultSource to their zero values. The
// general Esc handler in app.go calls it when it leaves a flow and goes back
// to screenMenu. Cursor does not change, on purpose. There is no reason to
// lose the arrow-key position of the operator when another screen is
// cancelled.
func (m MenuModel) Reset() MenuModel {
	m.Input = ""
	m.Result = ""
	m.ResultSource = ""
	return m
}

// Backspace deletes the last typed rune from Input, if there is one.
func (m MenuModel) Backspace() MenuModel {
	if len(m.Input) > 0 {
		m.Input = m.Input[:len(m.Input)-1]
	}
	return m
}

// TypeRune adds s (the tea.KeyMsg.String() of a KeyRunes press) to Input.
func (m MenuModel) TypeRune(s string) MenuModel {
	m.Input += s
	return m
}

// HomeParams holds the cached and derived state from other groups that the
// home screen (the default View of screenMenu) needs: the service status,
// the host stats, and the "Aileron UI" link. Background fetches from other
// screens and from Init fill these values. Thus they stay on the root Model
// and are not copied into MenuModel. View takes them as a parameter, because
// MenuModel cannot use package-level globals or the aileronUIURL function of
// package main.
type HomeParams struct {
	TermWidth          int
	StabilizerDetected bool
	// AileronUIURL is "" if the configuration is not saved yet, or if
	// Aileron has no URL to show. aileronUIURL in package main calculates
	// it. This package cannot call that function, because domain packages
	// never depend on package main.
	AileronUIURL string
	// ClusterJoinTarget is the cluster that this node joined (the `server:`
	// key of k3s). It is "" on a node that started its own cluster. See
	// cachedClusterJoinTarget in package main.
	//
	// It gets its own line on the home screen. The operator cannot see it in
	// the Services summary, and it changes what "configure -> Apply" does
	// (see skipWhenJoining in k3s_bridge.go).
	ClusterJoinTarget string
	ServiceStatuses   []status.ServiceStatus
	HostStats         status.HostStats
	StatusUpdatedAt   time.Time
	// UpdateAvailable puts a ↑ on the "update" row (see
	// screens.AnyUpdateAvailable). It comes from the same caches that
	// screenUpdateVersions renders from. Thus this flag agrees with that
	// screen.
	UpdateAvailable bool
}

// ViewHome renders the default (home) view of screenMenu.
func (m MenuModel) ViewHome(p HomeParams) string {
	s := "\n" + tui.BigTitle(p.TermWidth) + "\n\n"
	if p.StabilizerDetected {
		s += tui.HelpStyle.Render("This system is connected to and managed by ruddervirt.com") + "\n\n"
	}
	if p.ClusterJoinTarget != "" {
		s += tui.HelpStyle.Render(fmt.Sprintf("Joined to the cluster at %s as an additional control-plane node", p.ClusterJoinTarget)) + "\n\n"
	}
	if p.AileronUIURL != "" {
		s += fmt.Sprintf("Aileron UI:  %s\n\n", tui.LinkStyle.Render(p.AileronUIURL))
	}
	s += tui.RenderHomeStatus(p.ServiceStatuses, p.HostStats, p.StatusUpdatedAt, p.TermWidth)
	// The ↑/↓ cursor shows only while Input is empty. After the operator
	// starts to type, Enter submits Input (the screenMenu case in app.go),
	// so a highlighted cursor row is wrong.
	showCursor := m.Input == ""
	for i, item := range MenuOrder {
		cursor := "  "
		// display adds the ↑ prefix before the style. This is the same rule
		// as in updateRowIconPrefix (internal/tui/screens/update.go): add
		// the style only after the plain text is final. Thus the prefix
		// stays correct in both branches below.
		display := item
		if item == "update" && p.UpdateAvailable {
			display = "↑ " + item
		}
		label := display
		if showCursor && i == m.Cursor {
			cursor = tui.CursorStyle.Render(">") + " "
			label = tui.SelectedStyle.Render(display)
		} else if item == "update" && p.UpdateAvailable {
			label = tui.ColorUpdateIcon(display)
		}
		s += fmt.Sprintf("  %s%s %s\n", cursor, tui.MenuKeyStyle.Render(fmt.Sprintf("%d.", i+1)), label)
	}
	s += fmt.Sprintf("\n%s %s_\n\n", tui.PromptStyle.Render(">"), m.Input)
	s += tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"Enter", "select"}, [2]string{"Ctrl+C", "quit"}) + "\n"
	return s
}

// ViewResult renders screenResult.
func (m MenuModel) ViewResult() string {
	return fmt.Sprintf("\n%s\n\n%s\n", m.Result, tui.HelpStyle.Render("Press Esc to go back, Ctrl+C to quit."))
}
