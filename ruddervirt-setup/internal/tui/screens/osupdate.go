// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// OSUpdateModel is the sub-model of the OS update screen (screenOSUpdate
// only). It is the simplest of the screen groups with a pipeline. It only
// puts pipeline.Model around internal/osupdate.OSUpdateSteps, like
// InstallModel and UpdateModel.
//
// The flow screenUpdateVersions -> screenUpdateConfirm -> screenUpdate has a
// check step and a confirm step. This flow has neither. The Update screen
// starts Pipeline directly on Enter (see app.go). rpm-ostree only moves to
// the one latest deployment on the configured stream, and the change starts
// only after a reboot, so there is nothing useful to confirm. Thus this
// struct has no text-input or confirm state and no Update method. app.go
// sends each message that it needs directly to Pipeline.Update, like for
// InstallModel.Pipeline.
type OSUpdateModel struct {
	Pipeline pipeline.Model
}

// ViewAutoUpdateNotice renders screenOSUpdateConfirm. This notice shows
// before OSUpdateSteps starts, only when cfg.System.AutoUpdate is already on
// (see the IsOSUpdate handling in app.go). In that case, a manual update is
// probably not necessary, because Zincati already updates in the background.
//
// Enter continues, and Esc cancels back to Update. There is no "type yes"
// check like the destructive confirms. The step is the same safe `rpm-ostree
// upgrade` that OSUpdateSteps always runs, with no reboot. It is only
// possibly not necessary.
func (m OSUpdateModel) ViewAutoUpdateNotice() string {
	s := "\n" + tui.TitleStyle.Render("Update Operating System") + "\n\n"
	s += tui.WarningStyle.Render("Automatic OS package updates are already turned on for this host.") + "\n"
	s += "Zincati, the automatic update service, already downloads new OS\n"
	s += "versions on its own schedule. You usually do not need a manual update.\n"
	s += "\n" + tui.HintBar([2]string{"Enter", "update anyway"}, [2]string{"Esc", "cancel"}) + "\n"
	return s
}

// View renders screenOSUpdate with pipeline.Model.View.
// InstallModel.ViewInstall goes back to the main menu, but both hints here
// point back to the Update screen, because only screenUpdateVersions opens
// this screen.
//
// The done text offers "Press r to reboot now", because it just told the
// operator that a reboot is necessary. See the tea.KeyRunes handling in
// app.go and the doc comment of powerConfirmOrigin in model.go for how this
// uses the reboot flow of the power options.
func (m OSUpdateModel) View(visibleLines int) string {
	return m.Pipeline.View(
		"Updating operating system...",
		tui.SuccessStyle.Render("The update is ready. Reboot to start the new OS version.")+" "+tui.HelpStyle.Render("Press r to reboot now, or Esc to return to Update."),
		tui.ErrorStyle.Render("Update failed.")+" "+tui.HelpStyle.Render("Press Esc to return to Update."),
		visibleLines,
	)
}
