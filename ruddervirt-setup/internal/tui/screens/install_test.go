// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/tui/pipeline"
)

// installStep makes a test installsteps.Step that reports one output line
// and then finishes. It succeeds unless err is not nil.
//
// It is not the real installSteps variable (install_steps.go in package
// main), on purpose. The Run functions of those steps go past the
// exec.CommandRunner interface (for example network.ApplyNetworkConfig and
// config.WriteZincatiConfig). They make real system changes as soon as the
// goroutine of LaunchStep starts. A test step shows that InstallModel
// connects pipeline.Model and pipeline.New correctly, without that risk. The
// tests of internal/tui/pipeline do the same.
func installStep(label string, err error) installsteps.Step {
	return installsteps.Step{
		Label: label,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			ch <- installsteps.StepOutputMsg("running " + label)
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	}
}

// drainPipeline runs cmd, and each cmd that Update returns, until m gets to
// an end state. The tests of internal/tui/pipeline use the same pattern.
// Thus no goroutine stays after the test ends.
func drainPipeline(t *testing.T, m pipeline.Model, cmd tea.Cmd, cfg config.Config) pipeline.Model {
	t.Helper()
	for i := 0; ; i++ {
		if m.Done || m.Failed {
			return m
		}
		if cmd == nil {
			t.Fatal("cmd = nil before pipeline reached Done/Failed - stuck")
		}
		if i > 1000 {
			t.Fatal("drainPipeline: too many iterations, pipeline never finished")
		}
		msg := cmd()
		m, cmd = m.Update(msg, cfg)
	}
}

func TestInstallModelViewPlanning(t *testing.T) {
	m := InstallModel{}
	if out := m.ViewPlanning(); !strings.Contains(out, "Computing install plan") {
		t.Errorf("ViewPlanning() = %q, want it to mention computing the plan", out)
	}
}

func TestInstallModelViewConfirm(t *testing.T) {
	steps := []installsteps.Step{installStep("Step one", nil), installStep("Step two", nil)}
	m := InstallModel{
		PlanLines:    []string{"will do X", ""},
		ConfirmInput: textinput.New(),
		ConfirmError: "boom",
	}
	out := m.ViewConfirm(steps, "")
	if !strings.Contains(out, "Step one") || !strings.Contains(out, "Step two") {
		t.Errorf("ViewConfirm() = %q, want both step labels", out)
	}
	if !strings.Contains(out, "than 30 minutes") {
		t.Errorf("ViewConfirm() = %q, want the full-install preamble when not joining", out)
	}
	if !strings.Contains(out, "will do X") {
		t.Errorf("ViewConfirm() = %q, want the first step's plan line", out)
	}
	if !strings.Contains(out, "will run") {
		t.Errorf("ViewConfirm() = %q, want the second step's default \"will run\" (empty plan line)", out)
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("ViewConfirm() = %q, want the confirm error shown", out)
	}
}

// TestInstallModelPipelineWiringAdvancesToDone uses pipeline.New and
// pipeline.Model.Update in the same way that app.go connects them to
// InstallModel.Pipeline on the "yes" press of screenInstallConfirm. It uses
// test steps. It makes sure that the connection moves a pipeline to Done
// from start to end.
func TestInstallModelPipelineWiringAdvancesToDone(t *testing.T) {
	steps := []installsteps.Step{installStep("first", nil), installStep("second", nil)}
	cfg := config.Config{}

	pl, cmd := pipeline.New(steps, cfg)
	m := InstallModel{ConfirmInput: textinput.New(), Pipeline: pl}

	m.Pipeline = drainPipeline(t, m.Pipeline, cmd, cfg)

	if !m.Pipeline.Done {
		t.Fatal("Pipeline.Done = false, want true after both steps succeed")
	}
	out := m.ViewInstall(10)
	if !strings.Contains(out, "Install complete.") {
		t.Errorf("ViewInstall() = %q, want the success message", out)
	}
	if !strings.Contains(out, "Press Esc to return to menu.") {
		t.Errorf("ViewInstall() = %q, want the return-to-menu hint", out)
	}
}

// TestInstallModelPipelineWiringStopsOnFailure is the same test as above for
// a step that fails.
func TestInstallModelPipelineWiringStopsOnFailure(t *testing.T) {
	steps := []installsteps.Step{installStep("first", errors.New("boom"))}
	cfg := config.Config{}

	pl, cmd := pipeline.New(steps, cfg)
	m := InstallModel{ConfirmInput: textinput.New(), Pipeline: pl}

	m.Pipeline = drainPipeline(t, m.Pipeline, cmd, cfg)

	if !m.Pipeline.Failed {
		t.Fatal("Pipeline.Failed = false, want true after a step errors")
	}
	out := m.ViewInstall(10)
	if !strings.Contains(out, "Install failed.") {
		t.Errorf("ViewInstall() = %q, want the failure message", out)
	}
}

func TestInstallModelUpdateForwardsToConfirmInput(t *testing.T) {
	m := InstallModel{ConfirmInput: textinput.New()}
	m.ConfirmInput.Focus()

	got, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("yes")})
	if got.ConfirmInput.Value() != "yes" {
		t.Fatalf("ConfirmInput.Value() = %q, want %q - typing must forward to ConfirmInput", got.ConfirmInput.Value(), "yes")
	}
}

func TestInstallModelResetClearsPlanConfirmAndPipeline(t *testing.T) {
	m := InstallModel{
		PlanLines:    []string{"will run", "already applied"},
		ConfirmInput: textinput.New(),
		ConfirmError: `Type "yes" to proceed, or Esc to cancel.`,
		Pipeline:     pipeline.Model{Done: true},
	}
	m.ConfirmInput.SetValue("yes")
	m.ConfirmInput.Focus()

	got := m.Reset()

	if got.PlanLines != nil {
		t.Errorf("PlanLines = %v, want nil", got.PlanLines)
	}
	if got.ConfirmInput.Value() != "" || got.ConfirmInput.Focused() {
		t.Errorf("ConfirmInput = %q/focused=%v, want cleared and blurred", got.ConfirmInput.Value(), got.ConfirmInput.Focused())
	}
	if got.ConfirmError != "" {
		t.Errorf("ConfirmError = %q, want cleared", got.ConfirmError)
	}
	if got.Pipeline.Done || got.Pipeline.Steps != nil {
		t.Errorf("Pipeline = %+v, want the zero value", got.Pipeline)
	}
}

// TestInstallModelViewConfirmJoining tests the text for a join. A node that
// joins an existing cluster skips the cluster-wide steps, so the warning
// about "more than 30 minutes" for the storage is wrong for it.
func TestInstallModelViewConfirmJoining(t *testing.T) {
	steps := []installsteps.Step{installStep("Applying kube-ovn", nil)}
	m := InstallModel{
		PlanLines:    []string{"skip - joining the existing cluster at https://10.0.0.5:6443"},
		ConfirmInput: textinput.New(),
	}
	out := m.ViewConfirm(steps, "https://10.0.0.5:6443")
	if !strings.Contains(out, "https://10.0.0.5:6443") {
		t.Errorf("ViewConfirm() = %q, want the joined cluster named", out)
	}
	if !strings.Contains(out, "as one more\ncontrol-plane node") {
		t.Errorf("ViewConfirm() = %q, want the control-plane-join wording", out)
	}
	if strings.Contains(out, "30 minutes") {
		t.Errorf("ViewConfirm() = %q, want the full-install duration warning dropped when joining", out)
	}
}
