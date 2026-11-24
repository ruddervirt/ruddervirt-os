// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
)

// InstallModel is the sub-model of the install wizard (screenInstall,
// screenInstallPlanning, screenInstallConfirm). PlanLines, ConfirmInput, and
// ConfirmError are for the two screens before the run. Pipeline is the
// step-runner after the operator confirms.
//
// The Apply row of the Settings screen and the Apply-upgrades row of the
// Update screen both open it. The screen that Esc goes back to
// (installConfirmOrigin) is routing between groups, so it stays on the root
// Model (see the package doc). The confirm screen renders and handles yes or
// no in the same way for both origins, so that logic stays in this group.
type InstallModel struct {
	// PlanLines carries the dry-run preview from computeInstallPlanCmd into
	// the plan summary of ViewConfirm. It has one line for each installSteps
	// entry, in the same order.
	PlanLines    []string
	ConfirmInput textinput.Model
	ConfirmError string
	Pipeline     pipeline.Model
}

// Update sends key presses to ConfirmInput. The yes or no submit logic stays
// in app.go, because it starts the pipeline with pipeline.New, which needs
// installSteps and config.Config. The Esc handling for confirm and cancel
// also stays in app.go. app.go uses the fields of this struct directly, like
// for SettingsModel.
func (m InstallModel) Update(msg tea.Msg) (InstallModel, tea.Cmd) {
	var cmd tea.Cmd
	m.ConfirmInput, cmd = m.ConfirmInput.Update(msg)
	return m, cmd
}

// Reset sets PlanLines, ConfirmInput, ConfirmError, and Pipeline back to
// their zero values. app.go calls it when screenInstallConfirm is cancelled
// back to installConfirmOrigin (Pipeline is already zero then). The general
// Esc handler, which leaves any flow and goes back to screenMenu, also calls
// it.
func (m InstallModel) Reset() InstallModel {
	m.PlanLines = nil
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	m.Pipeline = pipeline.Model{}
	return m
}

// ViewPlanning renders screenInstallPlanning. It has no state, because the
// plan is a short background step (see computeInstallPlanCmd in
// install_steps.go). It is a method so that all screens in this group render
// from the same place.
func (m InstallModel) ViewPlanning() string {
	return "\nComputing install plan...\n"
}

// ViewConfirm renders screenInstallConfirm. steps is installSteps
// (install_steps.go). It is a parameter and not an import, because
// internal/installsteps.Step is the type of this package with no
// dependencies, but the install pipeline variable is in package main.
//
// joinTarget is cachedClusterJoinTarget of package main. If it is not empty,
// this node joins an existing cluster, which changes what the operator
// agrees to. The plan lines below give the details. A cluster-wide step is
// skipped when the cluster already runs what the step applies. It runs when
// the operator does a cluster-wide upgrade from this node (see planJoinSkip
// in k3s_bridge.go). Thus this text points to the plan lines and does not
// promise one result.
func (m InstallModel) ViewConfirm(steps []installsteps.Step, joinTarget string) string {
	s := "\n" + tui.TitleStyle.Render("Confirm Install") + "\n\n"
	s += "The installation restarts k3s. The Kubernetes API and the running\n"
	if joinTarget == "" {
		s += "workloads stop for a short time. The installation can take more\n"
		s += "than 30 minutes. Most of that time is the wait for the storage.\n"
	} else {
		s += "workloads on this node stop for a short time.\n\n"
		s += fmt.Sprintf("This node joins the cluster at %s as one more\n", joinTarget)
		s += "control-plane node. If a component version is different, the\n"
		s += "installation runs the cluster-wide steps. If not, it skips them.\n"
		s += "The plan below shows each step.\n"
	}
	s += "\nPlan:\n"
	labelWidth := 0
	for _, step := range steps {
		if l := runewidth.StringWidth(step.Label); l > labelWidth {
			labelWidth = l
		}
	}
	for i, step := range steps {
		line := "will run"
		if i < len(m.PlanLines) && m.PlanLines[i] != "" {
			line = m.PlanLines[i]
		}
		if line == "will run" {
			line = tui.HelpStyle.Render(line)
		}
		s += fmt.Sprintf("  %s  %s\n", fitCell(step.Label, labelWidth), line)
	}
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render("Type \"yes\" to proceed, or Esc to cancel:"), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewInstall renders screenInstall, the running pipeline, with
// pipeline.Model.View. doneMsg and failedMsg already have their styles (a
// green result and a gray "Press Esc to return to menu." hint). See the doc
// comment of pipeline.Model.View for the reason.
func (m InstallModel) ViewInstall(visibleLines int) string {
	return m.Pipeline.View(
		"Installing Rudder Virt OS...",
		tui.SuccessStyle.Render("Install complete.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		tui.ErrorStyle.Render("Install failed.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		visibleLines,
	)
}
