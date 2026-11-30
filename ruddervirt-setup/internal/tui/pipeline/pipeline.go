// SPDX-License-Identifier: GPL-3.0-only

// Package pipeline is the step-runner sub-model for all install and update
// flows in this module. It runs a []installsteps.Step pipeline one step at a
// time, streams the output into a log that scrolls, and records success or
// failure. Six screens in internal/tui/screens embed it: install,
// self-update, OS update, stabilizer adopt, stabilizer settings apply, and
// stabilizer version apply. Thus no screen needs its own copy of the same
// fields and message switch.
package pipeline

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/tui"
)

// Model is the step-runner sub-model. Idx is the index of the running step.
// After Done, Idx is one past the last step. ch is not exported, and only
// New and Update use it. If an embedding screen reads ch directly, it races
// with the goroutine that LaunchStep started, which is still running.
type Model struct {
	Steps  []installsteps.Step
	Idx    int
	Logs   []string
	Done   bool
	Failed bool
	ch     chan installsteps.StepMsg

	// AbortArmed, Aborting, and Aborted hold the state of the Esc abort (see
	// HandleEsc). The first Esc arms the abort. The second Esc aborts:
	// exec.AbortSteps sends SIGTERM to the running command, and the pipeline
	// stops after the current step. If that step is still stopping, a third
	// Esc abandons it. Aborted stays true after an abort ends the pipeline,
	// so callers can show the correct result.
	AbortArmed bool
	Aborting   bool
	Aborted    bool

	// stop is closed when the operator abandons a step that does not stop
	// (the third press in HandleEsc). It releases the pending readFromCh, so
	// no message from the abandoned step gets to the next pipeline.
	stop chan struct{}
}

// launch starts step with cfg on the goroutine of installsteps.LaunchStep.
// It returns the tea.Cmd that reads the first message from the channel. It
// works like launchStep in install_steps.go of package main.
func launch(step installsteps.Step, cfg config.Config, stop chan struct{}) (chan installsteps.StepMsg, tea.Cmd) {
	ch := installsteps.LaunchStep(step, cfg)
	return ch, readFromCh(ch, stop)
}

// readFromCh reads the next message from ch. After stop is closed, it
// returns nil, which bubbletea ignores. Thus the late messages of an
// abandoned step are dropped and do not go to a later pipeline.
//
// When ch has a message and stop is closed at the same time, select picks
// one at random. Thus stop is checked again after a receive, and a message
// that arrives after the abandon is dropped.
func readFromCh(ch chan installsteps.StepMsg, stop chan struct{}) tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-ch:
			select {
			case <-stop:
				return nil
			default:
				return msg
			}
		case <-stop:
			return nil
		}
	}
}

// New starts steps[0] with cfg. It returns the Model and the tea.Cmd that
// reads the first message. If steps is empty, it returns a Model that does
// nothing, with Done already true.
func New(steps []installsteps.Step, cfg config.Config) (Model, tea.Cmd) {
	m := Model{Steps: steps, stop: make(chan struct{})}
	if len(steps) == 0 {
		m.Done = true
		return m, nil
	}
	// Each run gets a new, live exec.StepContext, so an earlier abort does
	// not fail the first command of this pipeline.
	exec.BeginSteps()
	ch, cmd := launch(steps[0], cfg, m.stop)
	m.ch = ch
	return m, cmd
}

// Update moves the pipeline forward on step-output and step-done messages.
// For each StepOutputMsg, it adds one line and continues to read ch. For a
// StepDoneMsg with an error, it adds "✗ Label: err" and sets Failed. For a
// StepDoneMsg with no error, it adds "✓ Label" and starts the next step, or
// sets Done after the last step. Update uses cfg only to start the next
// step, so Model does not store it.
//
// Callers send messages to Update themselves, usually only if their screen
// is the active screen in the root Model. Update cannot tell which pipeline
// a message is for, because all pipelines in the process use the same two
// message types (see the installsteps doc comment). After Done or Failed,
// Update does nothing, because nothing is left to read.
func (m Model) Update(msg tea.Msg, cfg config.Config) (Model, tea.Cmd) {
	if m.Done || m.Failed {
		return m, nil
	}
	switch msg := msg.(type) {
	case installsteps.StepOutputMsg:
		m.Logs = append(m.Logs, string(msg))
		return m, readFromCh(m.ch, m.stop)

	case installsteps.StepDoneMsg:
		if msg.Err != nil {
			m.Logs = append(m.Logs, fmt.Sprintf("✗ %s: %s", msg.Label, msg.Err.Error()))
			m.Failed = true
			m.Aborted = m.Aborting
			m.Aborting = false
			return m, nil
		}
		m.Logs = append(m.Logs, fmt.Sprintf("✓ %s", msg.Label))
		m.Idx++
		if m.Aborting {
			// The step finished by itself at the same time as the abort.
			// Stop here and do not start the next step.
			m.Logs = append(m.Logs, "✗ Aborted by operator before the next step")
			m.Failed = true
			m.Aborted = true
			m.Aborting = false
			return m, nil
		}
		if m.Idx >= len(m.Steps) {
			m.Done = true
			return m, nil
		}
		ch, cmd := launch(m.Steps[m.Idx], cfg, m.stop)
		m.ch = ch
		return m, cmd
	}
	return m, nil
}

// Running reports whether a step of the pipeline is in progress: started,
// and not Done or Failed. The zero Model (no pipeline) is not running.
func (m Model) Running() bool {
	return m.ch != nil && !m.Done && !m.Failed
}

// HandleEsc lets the operator stop a running pipeline. Before, Esc did
// nothing while a pipeline ran, and the only way out of a stuck step was to
// end the session. Each of the three presses goes one step further:
//
//  1. The first press arms the abort, because an accidental Esc during an
//     install must not stop it.
//  2. The second press aborts. exec.AbortSteps sends SIGTERM to the running
//     command, and each later command, download, or poll in the step fails
//     immediately. The step ends with "aborted by operator", and no other
//     step starts.
//  3. If the step still did not end, because it is stuck in code that does
//     not obey the abort, the third press abandons it. The pipeline is
//     marked failed immediately, and the remaining output of the step is
//     dropped. StepContext stays cancelled, so the step cannot run anything
//     after this.
//
// HandleEsc does nothing unless Running is true. Any other key disarms the
// first step (see Disarm).
func (m Model) HandleEsc() Model {
	if !m.Running() {
		return m
	}
	switch {
	case m.Aborting:
		close(m.stop)
		m.Logs = append(m.Logs, "✗ Abandoned the step that was still stopping - anything it tries to run next is refused")
		m.Failed = true
		m.Aborted = true
		m.Aborting = false
	case m.AbortArmed:
		exec.AbortSteps()
		m.AbortArmed = false
		m.Aborting = true
		m.Logs = append(m.Logs, "Stopping the running command...")
	default:
		m.AbortArmed = true
	}
	return m
}

// Disarm cancels an abort that is armed but not confirmed (the first press
// in HandleEsc). Any key other than Esc calls it.
func (m Model) Disarm() Model {
	m.AbortArmed = false
	return m
}

// View renders the log screen that all step-runner screens share: a title,
// the end of the log (at most visibleLines, like "tail -f"), and a footer
// for running, done, or failed.
//
// doneMsg and failedMsg are the text for each screen when the pipeline
// finishes. Callers must pass them already styled, because each flow makes
// its message from two parts with different styles (for example, a green
// result and a gray "Press Esc..." hint). If View added its own style, both
// parts would have one color. The text is a parameter, because the text and
// the target of Esc are different on each screen.
func (m Model) View(title, doneMsg, failedMsg string, visibleLines int) string {
	s := "\n" + tui.TitleStyle.Render(title) + "\n\n"
	lines := m.Logs
	if len(lines) > visibleLines {
		lines = lines[len(lines)-visibleLines:]
	}
	for _, line := range lines {
		s += line + "\n"
	}
	switch {
	case m.Done:
		s += "\n" + doneMsg + "\n"
	case m.Failed:
		s += "\n" + failedMsg + "\n"
	case m.Idx < len(m.Steps):
		s += "\n" + tui.HelpStyle.Render(fmt.Sprintf("Running: %s...", m.Steps[m.Idx].Label)) + "\n"
		switch {
		case m.Aborting:
			s += tui.ErrorStyle.Render("Stopping. The current command did not stop yet.") + " " +
				tui.HelpStyle.Render("Press Esc again to stop waiting.") + "\n"
		case m.AbortArmed:
			s += tui.ErrorStyle.Render("Press Esc again to stop.") + " " +
				tui.HelpStyle.Render("This stops the running command and all remaining steps. Press any other key to continue.") + "\n"
		default:
			s += tui.HelpStyle.Render("Esc: abort") + "\n"
		}
	}
	return s
}
