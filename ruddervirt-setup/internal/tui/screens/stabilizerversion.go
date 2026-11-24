// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"

	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// StabilizerVersionModel is the sub-model of the confirm and apply screens
// for a guarded chart-version change (screenStabilizerVersionConfirm and
// screenStabilizerVersionApply). The "Aileron version" row of the Update
// screen opens it after stabilizer is detected. The doc comment of
// UpdateModel describes the special case for versions.aileron that sends the
// operator to this group. That logic stays in app.go, because it is routing
// between groups.
//
// Pipeline runs screenStabilizerVersionApply in the same way that
// StabilizerSettingsModel.Pipeline runs screenStabilizerSettingsApply. Here
// the pipeline is a new pipeline with two steps (patch, then watch the
// rollout, from stabilizerVersionApplySteps). It comes from a patch that is
// already validated (PlanStabilizerVersionUpgrade in internal/stabilizer),
// not from the value of one setting.
//
// It has no Update method, on purpose, for the same reason as
// StabilizerSettingsModel. The choice in the picker (screenUpdateVersions)
// validates and fills Target, Patch, and ClearedPins with
// internal/stabilizer.PlanStabilizerVersionUpgrade. The "yes" of this screen
// starts Pipeline with pipeline.New. Both stay in app.go, which uses the
// fields of this struct directly.
type StabilizerVersionModel struct {
	// Target, Patch, and ClearedPins carry the validated result of
	// PlanStabilizerVersionUpgrade from the picker confirm into the summary
	// of ViewConfirm. On "yes", they go into Pipeline. The patch is made one
	// time, when the operator selects the version (in app.go of package
	// main), and not again at confirm time. Thus the screen shows exactly
	// what is applied.
	Target       string
	Patch        []byte
	ClearedPins  []string
	ConfirmInput textinput.Model
	ConfirmError string

	Pipeline pipeline.Model
}

// ClearConfirm empties ConfirmInput, removes its focus, and clears
// ConfirmError. It does not change Target, Patch, ClearedPins, or Pipeline.
// app.go calls it when Esc cancels screenStabilizerVersionConfirm directly
// back to Update (Pipeline is already zero then).
func (m StabilizerVersionModel) ClearConfirm() StabilizerVersionModel {
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	return m
}

// Reset sets each field back to its zero value, also Target, Patch,
// ClearedPins, and Pipeline, which ClearConfirm above does not change. The
// general Esc handler in app.go calls it when it leaves a flow and goes back
// to screenMenu.
func (m StabilizerVersionModel) Reset() StabilizerVersionModel {
	m = m.ClearConfirm()
	m.Target = ""
	m.Patch = nil
	m.ClearedPins = nil
	m.Pipeline = pipeline.Model{}
	return m
}

// ViewConfirm renders screenStabilizerVersionConfirm. current is the
// declared version to compare with ("(unset)" if there is none). app.go
// gives it, because it needs the stabilizerSettingsState cache of the root
// Model (state between groups, see the package doc).
func (m StabilizerVersionModel) ViewConfirm(current string) string {
	s := "\n" + tui.TitleStyle.Render("Confirm Version Change") + "\n\n"
	s += fmt.Sprintf("%s -> %s\n", current, m.Target)
	if len(m.ClearedPins) > 0 {
		s += "\nThis change also removes these image pins. Each one sets the tag that\nthe release already uses:\n"
		for _, p := range m.ClearedPins {
			s += "  " + p + "\n"
		}
	}
	s += "\n" + settings.ReleaseRestartWarning
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render("Type \"yes\" to proceed, or Esc to cancel:"), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewApply renders screenStabilizerVersionApply, the running apply
// pipeline, with pipeline.Model.View. StabilizerSettingsModel.ViewApply goes
// back to Settings, but both hints here point back to Update, because only
// screenUpdateVersions opens this screen.
func (m StabilizerVersionModel) ViewApply(visibleLines int) string {
	return m.Pipeline.View(
		fmt.Sprintf("Patching to %s...", m.Target),
		tui.SuccessStyle.Render("Applied and rolled out.")+" "+tui.HelpStyle.Render("Press Esc to return to Update."),
		tui.ErrorStyle.Render("Failed.")+" "+tui.HelpStyle.Render("Press Esc to return to Update."),
		visibleLines,
	)
}
