// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"

	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// StabilizerSettingsModel is the sub-model of the confirm and apply screens
// for one setting change (screenStabilizerSettingsConfirm and
// screenStabilizerSettingsApply). A usual Settings table row opens it after
// stabilizer is adopted (see the StabilizerDef rows of SettingsModel.Rows).
// Pipeline runs screenStabilizerSettingsApply in the same way that
// InstallModel.Pipeline runs screenInstall. Here the pipeline is a new
// pipeline with two steps (patch, then watch the rollout, from
// stabilizerSettingsApplySteps), not a static package variable.
//
// It has no Update method, on purpose. The Enter dispatch of screenSettings
// opens screenStabilizerSettingsConfirm (the Picking and Editing branches).
// Those branches validate the new value against stabilizerSettingsState with
// resolveStabilizerSettingChange before they fill the Pending* fields of
// this struct. The "yes" of this screen starts Pipeline with pipeline.New.
// Both stay in app.go, which uses the fields of this struct directly, like
// for SettingsModel and InstallModel.
//
// stabilizerSettingsApplySteps, tuiKubectlExec, and
// loadStabilizerSettingsStateCmd (stabilizer_settings_tui.go) stay bridge
// functions in package main on purpose, and do not move into
// internal/stabilizer/settings. They make and start a live pipeline. Its
// installsteps.Step values run kubectl, also through the privileged
// tuiKubectlExec, which must stay separate from settingsKubectl of the CLI,
// which has no privilege. Like the installSteps variable in
// install_steps.go, their own tests in package main use them directly with
// exectest.FakeRunner. A move does not reduce the coupling. It only moves
// it.
type StabilizerSettingsModel struct {
	// PendingDef, PendingValue, and PendingCurrent hold one validated change
	// that is not applied yet. They carry it from the picker or free-text
	// edit of the Settings row, through the "yes" of
	// screenStabilizerSettingsConfirm, to Pipeline.
	PendingDef     settings.StabilizerSettingDef
	PendingValue   any
	PendingCurrent any
	ConfirmInput   textinput.Model
	ConfirmError   string

	Pipeline pipeline.Model
}

// ClearConfirm empties ConfirmInput, removes its focus, and clears
// ConfirmError. It does not change PendingDef, PendingValue, PendingCurrent,
// or Pipeline. app.go calls it when Esc cancels
// screenStabilizerSettingsConfirm directly back to Settings (Pipeline is
// already zero then).
func (m StabilizerSettingsModel) ClearConfirm() StabilizerSettingsModel {
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	return m
}

// Reset sets each field back to its zero value, also PendingDef,
// PendingValue, PendingCurrent, and Pipeline, which ClearConfirm above does
// not change. The general Esc handler in app.go calls it when it leaves a
// flow and goes back to screenMenu.
func (m StabilizerSettingsModel) Reset() StabilizerSettingsModel {
	m = m.ClearConfirm()
	m.PendingDef = settings.StabilizerSettingDef{}
	m.PendingValue = nil
	m.PendingCurrent = nil
	m.Pipeline = pipeline.Model{}
	return m
}

// ViewConfirm renders screenStabilizerSettingsConfirm.
func (m StabilizerSettingsModel) ViewConfirm() string {
	def := m.PendingDef
	curDisplay := "(not set - chart default)"
	if m.PendingCurrent != nil {
		curDisplay = settings.FormatStabilizerSettingValue(def, m.PendingCurrent)
	}
	s := "\n" + tui.TitleStyle.Render("Confirm Stabilizer Setting Change") + "\n\n"
	s += fmt.Sprintf("%s:  %s -> %s\n\n", def.Key, curDisplay, settings.FormatStabilizerSettingValue(def, m.PendingValue))
	s += settings.ReleaseRestartWarning
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render("Type \"yes\" to proceed, or Esc to cancel:"), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewApply renders screenStabilizerSettingsApply, the running apply
// pipeline, with pipeline.Model.View.
func (m StabilizerSettingsModel) ViewApply(visibleLines int) string {
	return m.Pipeline.View(
		fmt.Sprintf("Applying %s...", m.PendingDef.Key),
		tui.SuccessStyle.Render("Applied and rolled out.")+" "+tui.HelpStyle.Render("Press Esc to return to Settings."),
		tui.ErrorStyle.Render("Failed.")+" "+tui.HelpStyle.Render("Press Esc to return to Settings."),
		visibleLines,
	)
}
