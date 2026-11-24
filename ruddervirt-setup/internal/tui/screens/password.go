// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/password"
	"ruddervirt-setup/internal/tui"
)

// PasswordModel is the sub-model of the forced admin password screen
// (screenPasswordChange). screenPasswordCheck is the short background check
// that decides whether to show this screen. It has no UI state except Error,
// and this struct also holds that Error. The root Model owns the change
// between screenPasswordCheck and screenPasswordChange (see app.go).
type PasswordModel struct {
	NewInput     textinput.Model
	ConfirmInput textinput.Model
	// ConfirmFocus is true after the new-password field is valid and the
	// focus moved to the confirm field. False means that NewInput has the
	// focus. On screenPasswordCheck, false means that only the Error field
	// of this struct is in use.
	ConfirmFocus bool
	Saving       bool
	Error        string
	// State is the reason that this screen shows: the default password is
	// still set, or there is no password (see password.AdminPasswordState).
	// Only ViewChange reads it, to say which of the two it is.
	State password.AdminPasswordState
}

// PasswordSetMsg carries the result of setAdminPasswordCmd back into Update.
// It changes only local state (Saving and Error). On success, package main
// saves cfg.System.PasswordChanged and moves on to Settings, because that is
// routing between groups (see finalizePasswordChangeCmd in password.go and
// the passwordFinalizedMsg handling in app.go).
type PasswordSetMsg struct {
	Err error
}

func setAdminPasswordCmd(newPassword string) tea.Cmd {
	return func() tea.Msg {
		return PasswordSetMsg{Err: password.SetAdminPassword(newPassword)}
	}
}

// Update handles the Enter key sequence of screenPasswordChange. It checks
// the length of the new password, moves the focus to the confirm field,
// makes sure that the two values match, and submits. It sends other key
// presses to NewInput or ConfirmInput, whichever has the focus.
//
// It does not handle Esc, on purpose. In the confirm field, Esc steps back
// to the new-password field, which depends on ConfirmFocus. In the
// new-password field, Esc goes back to the main menu, which is a reset
// between groups. app.go keeps that check itself, so Update cannot take an
// Esc that it must not take.
func (m PasswordModel) Update(msg tea.Msg) (PasswordModel, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok && key.Type == tea.KeyEnter {
		if !m.ConfirmFocus {
			// Validate before the confirm field gets the focus. Thus the
			// operator sees a bad password immediately, and not only after
			// the confirm.
			if m.NewInput.Value() == "" {
				m.Error = "password must not be empty"
				return m, nil
			}
			if len(m.NewInput.Value()) < password.MinAdminPasswordLength {
				m.Error = fmt.Sprintf("password must be at least %d characters", password.MinAdminPasswordLength)
				return m, nil
			}
			m.NewInput.Blur()
			m.ConfirmInput.Focus()
			m.ConfirmFocus = true
			m.Error = ""
			return m, nil
		}
		newVal := m.NewInput.Value()
		if newVal != m.ConfirmInput.Value() {
			m.Error = "passwords do not match"
			m.ConfirmInput.SetValue("")
			return m, nil
		}
		m.Saving = true
		m.Error = ""
		return m, setAdminPasswordCmd(newVal)
	}
	var cmd tea.Cmd
	if m.ConfirmFocus {
		m.ConfirmInput, cmd = m.ConfirmInput.Update(msg)
	} else {
		m.NewInput, cmd = m.NewInput.Update(msg)
	}
	return m, cmd
}

// ClearInputs empties NewInput and ConfirmInput and removes their focus. It
// does not change ConfirmFocus, Saving, or Error. app.go uses it after the
// flow finishes with success, and Reset below uses it.
func (m PasswordModel) ClearInputs() PasswordModel {
	m.NewInput.SetValue("")
	m.NewInput.Blur()
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	return m
}

// Reset sets each field back to its zero value. The general Esc handler in
// app.go calls it when it leaves a flow and goes back to screenMenu.
func (m PasswordModel) Reset() PasswordModel {
	m = m.ClearInputs()
	m.Saving = false
	m.Error = ""
	m.ConfirmFocus = false
	m.State = password.AdminPasswordOK
	return m
}

// ViewCheck renders screenPasswordCheck. It reads only Error. NewInput,
// ConfirmInput, Saving, and ConfirmFocus are for screenPasswordChange
// (ViewChange below).
func (m PasswordModel) ViewCheck() string {
	s := "\n" + tui.HelpStyle.Render("Checking admin account credentials...") + "\n"
	if m.Error != "" {
		s += fmt.Sprintf("\n%s\n\n%s\n", tui.ErrorStyle.Render("Error: "+m.Error), tui.HelpStyle.Render("Press Esc to go back, Ctrl+C to quit."))
	}
	return s
}

// ViewChange renders screenPasswordChange.
func (m PasswordModel) ViewChange() string {
	s := "\n" + tui.TitleStyle.Render("Change Admin Password") + "\n\n"
	if m.State == password.AdminPasswordUnset {
		s += "The admin account has no password. Anyone at the console can\n"
		s += "log in. Set a password before you continue.\n\n"
	} else {
		s += "This node uses the default password, which is public. Set a\n"
		s += "new admin password before you continue.\n\n"
	}
	if !m.ConfirmFocus {
		s += fmt.Sprintf("New password:      %s\n", m.NewInput.View())
		s += "Confirm password:\n"
	} else {
		s += fmt.Sprintf("New password:      %s\n", strings.Repeat("•", len(m.NewInput.Value())))
		s += fmt.Sprintf("Confirm password:  %s\n", m.ConfirmInput.View())
	}
	if m.Saving {
		s += "\n" + tui.HelpStyle.Render("Saving...") + "\n"
	} else if m.Error != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+m.Error))
	}
	if m.ConfirmFocus {
		s += "\n" + tui.HintBar([2]string{"Enter", "confirm"}, [2]string{"Esc", "back to new password"}, [2]string{"Ctrl+S", "skip for now"}) + "\n"
	} else {
		s += "\n" + tui.HintBar([2]string{"Enter", "continue"}, [2]string{"Esc", "cancel"}, [2]string{"Ctrl+S", "skip for now"}) + "\n"
	}
	return s
}
