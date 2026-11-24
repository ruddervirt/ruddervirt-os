// SPDX-License-Identifier: GPL-3.0-only

package pipeline

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
)

// drain runs cmd, and each cmd that Update returns, until the pipeline is
// Done or Failed. If the messages stop first, it fails the test and does not
// hang. It uses the same pattern as the confirm screens in app_test.go. A
// test that reads only the first message can leave its goroutine on a
// channel after the test ends. That goroutine then races with the
// exec.DefaultRunner change of a later test.
func drain(t *testing.T, m Model, cmd tea.Cmd, cfg config.Config) Model {
	t.Helper()
	for i := 0; ; i++ {
		if m.Done || m.Failed {
			return m
		}
		if cmd == nil {
			t.Fatal("cmd = nil before pipeline reached Done/Failed - stuck")
		}
		if i > 1000 {
			t.Fatal("drain: too many iterations, pipeline never finished")
		}
		msg := cmd()
		m, cmd = m.Update(msg, cfg)
	}
}

func step(label string, err error) installsteps.Step {
	return installsteps.Step{
		Label: label,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			ch <- installsteps.StepOutputMsg("running " + label)
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	}
}

func TestNewEmptyStepsIsImmediatelyDone(t *testing.T) {
	m, cmd := New(nil, config.Config{})
	if !m.Done {
		t.Fatal("Done = false, want true for an empty pipeline")
	}
	if cmd != nil {
		t.Fatal("cmd != nil, want nil for an empty pipeline")
	}
}

func TestPipelineAdvancesThroughAllStepsToDone(t *testing.T) {
	steps := []installsteps.Step{step("first", nil), step("second", nil), step("third", nil)}
	m, cmd := New(steps, config.Config{})

	m = drain(t, m, cmd, config.Config{})

	if !m.Done {
		t.Fatal("Done = false, want true after every step succeeds")
	}
	if m.Failed {
		t.Fatal("Failed = true, want false")
	}
	if m.Idx != len(steps) {
		t.Fatalf("Idx = %d, want %d (one past the last step)", m.Idx, len(steps))
	}
	wantLogs := []string{
		"running first", "✓ first",
		"running second", "✓ second",
		"running third", "✓ third",
	}
	if len(m.Logs) != len(wantLogs) {
		t.Fatalf("Logs = %v, want %v", m.Logs, wantLogs)
	}
	for i, w := range wantLogs {
		if m.Logs[i] != w {
			t.Errorf("Logs[%d] = %q, want %q", i, m.Logs[i], w)
		}
	}
}

func TestPipelineStopsAndMarksFailedOnStepError(t *testing.T) {
	wantErr := errors.New("boom")
	steps := []installsteps.Step{step("first", nil), step("second", wantErr), step("third", nil)}
	m, cmd := New(steps, config.Config{})

	m = drain(t, m, cmd, config.Config{})

	if !m.Failed {
		t.Fatal("Failed = false, want true after a step errors")
	}
	if m.Done {
		t.Fatal("Done = true, want false - a failed pipeline never reaches Done")
	}
	if m.Idx != 1 {
		t.Fatalf("Idx = %d, want 1 - must not advance past the failed step", m.Idx)
	}
	last := m.Logs[len(m.Logs)-1]
	if last != "✗ second: boom" {
		t.Fatalf("last log = %q, want %q", last, "✗ second: boom")
	}
	// "third" must never run.
	for _, l := range m.Logs {
		if l == "running third" {
			t.Fatal("step \"third\" ran after \"second\" failed - pipeline must stop, not continue")
		}
	}
}

func TestUpdateIsNoOpOnceTerminal(t *testing.T) {
	m := Model{Done: true, Logs: []string{"✓ first"}}
	got, cmd := m.Update(installsteps.StepOutputMsg("late output"), config.Config{})
	if cmd != nil {
		t.Fatal("cmd != nil, want nil - a Done pipeline must not keep reading a channel")
	}
	if len(got.Logs) != 1 {
		t.Fatalf("Logs = %v, want unchanged (late messages after Done are dropped)", got.Logs)
	}
}

func TestViewRendersRunningDoneAndFailed(t *testing.T) {
	steps := []installsteps.Step{step("only", nil)}

	running := Model{Steps: steps, Idx: 0}
	if out := running.View("Title", "done", "failed", 10); out == "" {
		t.Fatal("View() = \"\", want non-empty output while running")
	}

	done := Model{Steps: steps, Idx: 1, Done: true, Logs: []string{"✓ only"}}
	out := done.View("Title", "All finished.", "failed", 10)
	if !strings.Contains(out, "All finished.") {
		t.Errorf("View() = %q, want it to contain the done message", out)
	}

	failed := Model{Steps: steps, Idx: 0, Failed: true, Logs: []string{"✗ only: boom"}}
	out = failed.View("Title", "done", "It broke.", 10)
	if !strings.Contains(out, "It broke.") {
		t.Errorf("View() = %q, want it to contain the failed message", out)
	}
}

// TestViewTailsLogsToVisibleLines makes sure that View shows only the last
// visibleLines entries of the log, like "tail -f".
func TestViewTailsLogsToVisibleLines(t *testing.T) {
	m := Model{Logs: []string{"one", "two", "three", "four", "five"}}
	out := m.View("Title", "done", "failed", 2)
	if strings.Contains(out, "one") || strings.Contains(out, "two") || strings.Contains(out, "three") {
		t.Errorf("View() with visibleLines=2 shows earlier lines it shouldn't:\n%s", out)
	}
	if !strings.Contains(out, "four") || !strings.Contains(out, "five") {
		t.Errorf("View() with visibleLines=2 is missing the last two lines:\n%s", out)
	}
}

// waitStep blocks until the pipeline is aborted. Then it ends like a real
// step ends when its command gets SIGTERM.
func waitStep(label string) installsteps.Step {
	return installsteps.Step{
		Label: label,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			ch <- installsteps.StepOutputMsg("running " + label)
			<-exec.StepContext().Done()
			ch <- installsteps.StepDoneMsg{Label: label, Err: exec.ErrAborted}
		},
	}
}

// TestHandleEscArmsThenAborts: the first Esc only arms the abort, because an
// accidental press during an install must not stop it. Any other key disarms
// it. A second Esc aborts the running step, and no later step starts.
func TestHandleEscArmsThenAborts(t *testing.T) {
	t.Cleanup(exec.BeginSteps)
	launchedSecond := make(chan struct{}, 1)
	second := installsteps.Step{Label: "second", Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
		launchedSecond <- struct{}{}
		ch <- installsteps.StepDoneMsg{Label: "second"}
	}}
	m, cmd := New([]installsteps.Step{waitStep("first"), second}, config.Config{})
	m, cmd = m.Update(cmd(), config.Config{}) // "running first"
	if !m.Running() {
		t.Fatal("Running() = false with a step in flight")
	}

	m = m.HandleEsc()
	if !m.AbortArmed || exec.Aborted() {
		t.Fatalf("first Esc: AbortArmed=%v Aborted()=%v, want armed and NOT yet aborted", m.AbortArmed, exec.Aborted())
	}
	if out := m.View("t", "", "", 20); !strings.Contains(out, "Press Esc again to stop") {
		t.Errorf("armed view = %q, want the confirm-abort prompt", out)
	}
	m = m.Disarm()
	if m.AbortArmed {
		t.Fatal("Disarm left the abort armed")
	}

	m = m.HandleEsc().HandleEsc()
	if !m.Aborting || !exec.Aborted() {
		t.Fatalf("second Esc: Aborting=%v Aborted()=%v, want the abort in flight", m.Aborting, exec.Aborted())
	}
	m = drain(t, m, cmd, config.Config{})
	if !m.Failed || !m.Aborted || m.Done {
		t.Fatalf("after abort: Failed=%v Aborted=%v Done=%v, want failed+aborted", m.Failed, m.Aborted, m.Done)
	}
	if got := strings.Join(m.Logs, "\n"); !strings.Contains(got, "✗ first: aborted by operator") {
		t.Errorf("logs = %q, want the step marked aborted", got)
	}
	select {
	case <-launchedSecond:
		t.Fatal("the step after the aborted one was launched")
	default:
	}
	if m.Running() {
		t.Fatal("Running() = true after the pipeline ended")
	}
}

// TestHandleEscAbandonsAStuckStep: a third Esc abandons a step that ignores
// the abort. The late messages of the step are dropped (readFromCh returns
// nil) and do not go to the next pipeline.
func TestHandleEscAbandonsAStuckStep(t *testing.T) {
	t.Cleanup(exec.BeginSteps)
	release := make(chan struct{})
	stuck := installsteps.Step{Label: "stuck", Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
		<-release // ignores the abort entirely
		ch <- installsteps.StepDoneMsg{Label: "stuck"}
	}}
	m, cmd := New([]installsteps.Step{stuck}, config.Config{})
	m = m.HandleEsc().HandleEsc() // arm + abort
	if !m.Aborting {
		t.Fatal("not aborting after two Esc presses")
	}
	m = m.HandleEsc() // abandon
	if !m.Failed || !m.Aborted || m.Running() {
		t.Fatalf("after abandon: Failed=%v Aborted=%v Running=%v, want ended", m.Failed, m.Aborted, m.Running())
	}

	got := make(chan tea.Msg, 1)
	go func() { got <- cmd() }()
	close(release)
	select {
	case msg := <-got:
		if msg != nil {
			t.Fatalf("abandoned step's message %#v was delivered, want it dropped (nil)", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the pending read never returned after abandon")
	}
}

// TestAbortAfterStepSucceedsStopsBeforeNextStep: if the running step
// succeeds at the same time as the abort, the pipeline still stops there and
// does not start the next step.
func TestAbortAfterStepSucceedsStopsBeforeNextStep(t *testing.T) {
	t.Cleanup(exec.BeginSteps)
	m, cmd := New([]installsteps.Step{step("first", nil), step("second", nil)}, config.Config{})
	m = m.HandleEsc().HandleEsc()
	m = drain(t, m, cmd, config.Config{})
	if !m.Failed || !m.Aborted {
		t.Fatalf("Failed=%v Aborted=%v, want the pipeline stopped by the abort", m.Failed, m.Aborted)
	}
	if strings.Contains(strings.Join(m.Logs, "\n"), "running second") {
		t.Fatal("second step ran after the abort")
	}
}
