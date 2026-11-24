// SPDX-License-Identifier: GPL-3.0-only

// Package screens holds the sub-models of the application, one for each
// screen group. Each group has a struct with Update and View methods. The
// six flows with a pipeline use the shape of internal/tui/pipeline.
//
// A screen group holds only its own local state. State that another group
// reads or writes stays on the root Model in package main. Examples are
// shared caches and routing between groups, such as installConfirmOrigin and
// hostnameChangeForUpdate. The root Model is also the only place that
// changes the current screen.
package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/hostname"
	"ruddervirt-setup/internal/tui"
)

// HostnameModel is the sub-model of the forced hostname screen
// (screenHostnameChange). The first time that the hostname of this node is
// still the public default, this screen opens before "configure" or "update"
// (see hostname.HostnameIsDefault and hostnameLocked in package main).
//
// It has no field for the flow that opened the screen
// (hostnameChangeForUpdate in package main), on purpose. That value decides
// which other screen group comes next, so it is routing state between groups
// and stays on the root Model (see the package doc).
type HostnameModel struct {
	Input  textinput.Model
	Saving bool
	Error  string
}

// HostnameSetMsg carries the result of setHostnameCmd back into Update. It
// changes only local state (Saving and Error). On success, package main
// saves cfg.System.HostnameDeclared and decides which screen comes next,
// because that is routing between groups (see finalizeHostnameDeclaredCmd in
// hostname.go and the hostnameDeclaredMsg handling in app.go).
type HostnameSetMsg struct {
	Err error
}

func setHostnameCmd(newHostname string) tea.Cmd {
	return func() tea.Msg {
		return HostnameSetMsg{Err: hostname.SetHostname(newHostname)}
	}
}

// Reset sets Saving, Error, and Input back to their empty start state.
// app.go calls it when screenHostnameChange finishes with success (Saving is
// already false then). The general Esc handler, which leaves any flow and
// goes back to screenMenu, also calls it.
func (m HostnameModel) Reset() HostnameModel {
	m.Saving = false
	m.Error = ""
	m.Input.SetValue("")
	m.Input.Blur()
	return m
}

// Update handles the Enter key of this screen, which validates and submits.
// It sends other key presses to Input. It does not handle Esc, on purpose.
// This flow has no "step back", only "cancel", and the general reset in
// app.go handles that. PasswordModel is different, because its confirm field
// can step back.
func (m HostnameModel) Update(msg tea.Msg) (HostnameModel, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok && key.Type == tea.KeyEnter {
		newHostname, err := hostname.ParseHostname(m.Input.Value())
		if err != nil {
			m.Error = err.Error()
			return m, nil
		}
		m.Saving = true
		m.Error = ""
		return m, setHostnameCmd(newHostname)
	}
	var cmd tea.Cmd
	m.Input, cmd = m.Input.Update(msg)
	return m, cmd
}

// View renders screenHostnameChange.
func (m HostnameModel) View() string {
	s := "\n" + tui.TitleStyle.Render("Set System Hostname") + "\n\n"
	s += "This node uses the default hostname. Set a hostname that\n"
	s += "identifies the node on your network. You cannot change the\n"
	s += "hostname after the installation starts, so you cannot skip\n"
	s += "this step.\n\n"
	s += fmt.Sprintf("Hostname:  %s\n", m.Input.View())
	if m.Saving {
		s += "\n" + tui.HelpStyle.Render("Saving...") + "\n"
	} else if m.Error != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+m.Error))
	}
	s += "\n" + tui.HintBar([2]string{"Enter", "continue"}, [2]string{"Esc", "cancel"}) + "\n"
	return s
}
