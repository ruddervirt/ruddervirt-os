// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"

	"ruddervirt-setup/internal/stabilizer"
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// StabilizerAdoptModel is the sub-model of the "Adopt to ruddervirt.com"
// wizard (screenStabilizerAileronCheck to screenStabilizerAdopt). It holds
// the inputs for the zone, the NATS password, and the Nebula configuration,
// the plan and confirm step, and the adopt pipeline (stabilizer.AdoptSteps).
// Pipeline runs screenStabilizerAdopt in the same way that
// InstallModel.Pipeline runs screenInstall, but for stabilizer.AdoptSteps
// and not installSteps.
//
// It has no Update method, on purpose. InstallModel and UpdateModel each
// send keys to one ConfirmInput. This wizard has four input fields, each
// active on a different screen (ZoneInput, NatsPasswordInput, NebulaInput,
// ConfirmInput). Thus app.go sends key presses directly to the active field,
// and not through one Update method that cannot know which field is active.
// The Enter dispatch between the screens of this wizard (validate the zone,
// then the NATS password, get the Nebula configuration, plan, confirm, and
// start) is local to this group. But by convention, app.go owns the Enter
// dispatch, like for SettingsModel and UpdateModel, so it stays there too.
//
// app.go calls stabilizer.SetPendingSecrets(natsUser, natsPassword,
// nebulaConfig) immediately before it starts Pipeline with pipeline.New. The
// secret values (the value of NatsPasswordInput, and NebulaContent) go
// through SetPendingSecrets. This struct keeps them only in their input
// fields, and they never go into config.Config.
type StabilizerAdoptModel struct {
	ZoneInput         textinput.Model
	NatsPasswordInput textinput.Model
	NebulaInput       textinput.Model
	NebulaResolving   bool
	// NebulaContent holds the Nebula configuration after the fetch and the
	// validation, only until screenStabilizerConfirm starts Pipeline. Then
	// the code gives it to stabilizer.SetPendingSecrets and clears it. It is
	// never saved in config.Config.
	NebulaContent string
	Error         string

	// WillAdopt carries the result of computeStabilizerPlanCmd
	// (stabilizer_bridge.go) into the plan summary of
	// screenStabilizerConfirm.
	WillAdopt    bool
	ConfirmInput textinput.Model
	ConfirmError string

	Pipeline pipeline.Model
}

// ClearInputs empties each input field (ZoneInput, NatsPasswordInput,
// NebulaInput, ConfirmInput) and removes its focus. It also clears the
// temporary state that goes with them (NebulaResolving, NebulaContent,
// Error, ConfirmError). It does not change WillAdopt or Pipeline. app.go
// calls it when Esc cancels directly back to Settings from a screen of this
// wizard before the run. These screens go in one direction only (see the doc
// comment of isStabilizerWizardScreen), so there is no "back one field" to
// support.
func (m StabilizerAdoptModel) ClearInputs() StabilizerAdoptModel {
	m.ZoneInput.SetValue("")
	m.ZoneInput.Blur()
	m.NatsPasswordInput.SetValue("")
	m.NatsPasswordInput.Blur()
	m.NebulaInput.SetValue("")
	m.NebulaInput.Blur()
	m.NebulaResolving = false
	m.NebulaContent = ""
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	m.Error = ""
	return m
}

// Reset sets each field back to its zero value, also WillAdopt and Pipeline,
// which ClearInputs above does not change. The general Esc handler in app.go
// calls it when it leaves a flow and goes back to screenMenu.
func (m StabilizerAdoptModel) Reset() StabilizerAdoptModel {
	m = m.ClearInputs()
	m.WillAdopt = false
	m.Pipeline = pipeline.Model{}
	return m
}

// ViewAileronCheck renders screenStabilizerAileronCheck. It has no state,
// because the aileron readiness check is a short background step, like
// InstallModel.ViewPlanning. It is a method so that all screens in this
// group render from the same place.
func (m StabilizerAdoptModel) ViewAileronCheck() string {
	return "\nChecking that aileron is installed and running...\n"
}

// ViewWarning renders screenStabilizerWarning.
func (m StabilizerAdoptModel) ViewWarning() string {
	s := "\n" + tui.TitleStyle.Render("Adopt to ruddervirt.com") + "\n\n"
	s += tui.ErrorStyle.Render("Do not continue before you contact selfhosted@ruddervirt.com.") + "\n\n"
	s += "Rudder Virt must first give you three secrets: the zone name, the\n"
	s += "NATS password, and the Nebula mesh configuration. If you do not\n"
	s += "have them, send an email to selfhosted@ruddervirt.com.\n"
	s += "\n" + tui.HintBar([2]string{"Enter", "continue"}, [2]string{"Esc", "cancel"}) + "\n"
	return s
}

// ViewField renders screenStabilizerZone, screenStabilizerNatsPassword, and
// screenStabilizerNebula. The caller calculates title, label, and help
// (stabilizerFieldScreenInfo), because it needs the screen enum of package
// main to select one of the three. The caller gives input for the same
// reason.
func (m StabilizerAdoptModel) ViewField(title, label, help string, input textinput.Model) string {
	s := "\n" + tui.TitleStyle.Render(title) + "\n\n"
	s += help
	s += fmt.Sprintf("%s:  %s\n", label, input.View())
	if m.NebulaResolving {
		s += "\n" + tui.HelpStyle.Render("Fetching...") + "\n"
	} else if m.Error != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+m.Error))
	}
	s += "\n" + tui.HintBar([2]string{"Enter", "continue"}, [2]string{"Esc", "cancel"}) + "\n"
	return s
}

// ViewPlanning renders screenStabilizerPlanning. It has no state, like
// ViewAileronCheck above.
func (m StabilizerAdoptModel) ViewPlanning() string {
	return "\nComputing adoption plan...\n"
}

// ViewConfirm renders screenStabilizerConfirm. zone is
// m.cfg.Stabilizer.Zone. It is a parameter and not the full config.Config,
// because this is the only field that the function needs.
func (m StabilizerAdoptModel) ViewConfirm(zone string) string {
	s := "\n" + tui.TitleStyle.Render("Confirm Adoption to ruddervirt.com") + "\n\n"
	s += fmt.Sprintf("Zone: %s\nNATS: %s\nNATS user: %s (= zone name)\n\n", zone, stabilizer.DefaultStabilizerNatsURL, zone)
	s += "This step does these actions:\n"
	s += fmt.Sprintf("  1. Creates the %s and %s Secrets in %s.\n", stabilizer.NatsAuthSecretName, stabilizer.NebulaSecretName, stabilizer.StabilizerNamespace)
	if m.WillAdopt {
		s += "  2. Takes control of the standalone Aileron release. It deletes and\n"
		s += "     creates again the operator, vncgateway, and UI Deployments. The\n"
		s += "     consoles and the API stop for a few seconds. Running VMs\n"
		s += "     continue to run.\n"
	} else {
		s += "  2. Installs stabilizer new. There is no standalone Aileron release\n"
		s += "     to take control of.\n"
	}
	s += "  3. Applies the stabilizer chart and waits until it is ready.\n"
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render("Type \"yes\" to proceed, or Esc to cancel:"), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewAdopt renders screenStabilizerAdopt, the running adopt pipeline, with
// pipeline.Model.View.
func (m StabilizerAdoptModel) ViewAdopt(visibleLines int) string {
	return m.Pipeline.View(
		"Adopting to ruddervirt.com...",
		tui.SuccessStyle.Render("This node is now connected to ruddervirt.com.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		tui.ErrorStyle.Render("Adoption failed.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		visibleLines,
	)
}
