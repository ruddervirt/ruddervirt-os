// SPDX-License-Identifier: GPL-3.0-only

// Package pipeline implements the generic step-runner sub-model shared by
// every install/update-style flow in this module: launch a
// []installsteps.Step pipeline one step at a time, streaming its output
// into a scrolling log and tracking completion/failure. Embedded by six
// screens in internal/tui/screens (install, self-update, OS-update,
// stabilizer-adopt, stabilizer-settings-apply, stabilizer-version-apply)
// instead of each hand-rolling the same fields and message switch.
package pipeline

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/tui"
)

// Model is the generic step-runner sub-model. Idx indexes the step
// currently running (or, once Done, one past the last step). ch is
// unexported and touched only through New/Update - draining it directly
// from an embedding screen would race the still-running goroutine
// LaunchStep started.
type Model struct {
	Steps  []installsteps.Step
	Idx    int
	Logs   []string
	Done   bool
	Failed bool
	ch     chan installsteps.StepMsg

	// AbortArmed/Aborting/Aborted back the Esc-to-abort escape hatch (see
	// HandleEsc): Esc once arms it, Esc again aborts (SIGTERMs the running
	// command via exec.AbortSteps and stops the pipeline after the current
	// step), and Esc a third time, while that step is still winding down,
	// abandons it outright. Aborted stays true once the pipeline ends
	// because of an abort, so callers can word the outcome accordingly.
	AbortArmed bool
	Aborting   bool
	Aborted    bool

	// stop is closed when the operator abandons a step that won't finish
	// stopping (HandleEsc's third press): it releases the pending
	// readFromCh so nothing from the abandoned step can reach whatever
	// pipeline runs next.
	stop chan struct{}
}

// launch starts step against cfg (via installsteps.LaunchStep's goroutine)
// and returns the tea.Cmd that reads its first message off the resulting
// channel; mirrors package main's launchStep (install_steps.go).
func launch(step installsteps.Step, cfg config.Config, stop chan struct{}) (chan installsteps.StepMsg, tea.Cmd) {
	ch := installsteps.LaunchStep(step, cfg)
	return ch, readFromCh(ch, stop)
}

// readFromCh reads the next message off ch - or returns nil (which
// bubbletea ignores) once stop is closed, so an abandoned step's late
// messages are dropped instead of being delivered into a later pipeline.
func readFromCh(ch chan installsteps.StepMsg, stop chan struct{}) tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-ch:
			return msg
		case <-stop:
			return nil
		}
	}
}

// New launches steps[0] against cfg and returns the resulting Model plus
// the tea.Cmd that reads its first message. If steps is empty, returns a
// no-op Model with Done already true.
func New(steps []installsteps.Step, cfg config.Config) (Model, tea.Cmd) {
	m := Model{Steps: steps, stop: make(chan struct{})}
	if len(steps) == 0 {
		m.Done = true
		return m, nil
	}
	// A fresh, live exec.StepContext per run, so an earlier abort doesn't
	// fail this pipeline's first command.
	exec.BeginSteps()
	ch, cmd := launch(steps[0], cfg, m.stop)
	m.ch = ch
	return m, cmd
}

// Update advances the pipeline on step-output/step-done messages: appends
// one line per StepOutputMsg (and keeps reading ch), and on StepDoneMsg
// either appends "✗ Label: err" and sets Failed, or appends "✓ Label" and
// advances to the next step (or sets Done once Steps is exhausted). cfg is
// only used to launch the next step, so it isn't stored on Model.
//
// Callers route messages here themselves (typically gated on their own "am
// I the active screen" check in the root Model) - Update can't tell which
// pipeline a given message belongs to, since every pipeline in the process
// shares the same two message types (see installsteps' doc comment). Once
// Done or Failed, Update is a no-op: nothing is left in flight to read.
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
			// The step finished on its own just as the abort landed - stop
			// here rather than launching the next one.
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

// Running reports whether the pipeline has a step in flight - launched, not
// yet Done or Failed. The zero Model (no pipeline) isn't running.
func (m Model) Running() bool {
	return m.ch != nil && !m.Done && !m.Failed
}

// HandleEsc is the escape hatch for a running pipeline - Esc used to be
// swallowed outright while one ran, leaving no way out of a hung step but
// killing the session. Three presses, each a deliberate step further:
//
//  1. arms the abort (an accidental Esc mid-install shouldn't stop it);
//  2. aborts: exec.AbortSteps SIGTERMs the running command and makes every
//     later command/download/poll in the step fail immediately, so the
//     step ends with "aborted by operator" and no further step launches;
//  3. if that step still hasn't ended (stuck somewhere that doesn't honour
//     the abort), abandons it: the pipeline is marked failed right away and
//     the step's remaining output is discarded. Anything it tries to run
//     after this is refused, since StepContext stays cancelled.
//
// No-op unless Running. Any other key disarms step 1 (Disarm).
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
		m.Logs = append(m.Logs, "Aborting - stopping the running command...")
	default:
		m.AbortArmed = true
	}
	return m
}

// Disarm cancels an armed-but-not-confirmed abort (HandleEsc's first
// press) - called on any key other than Esc.
func (m Model) Disarm() Model {
	m.AbortArmed = false
	return m
}

// View renders the shared log-scroll shape used by every step-runner
// screen: a title, the tailed log (capped to visibleLines, "tail -f"
// style), and a running/done/failed footer. doneMsg/failedMsg are
// screen-specific copy shown once the pipeline finishes - callers pass them
// ALREADY STYLED, since each flow composes its message from two
// differently-styled parts (e.g. green outcome + muted "Press Esc..."
// hint); View applying its own style on top would flatten that to one
// color. Passed in whole, not hardcoded, since the copy (and where Esc
// returns to) differs per screen.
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
			s += tui.ErrorStyle.Render("Aborting - waiting for the current command to stop.") + " " +
				tui.HelpStyle.Render("Esc again to abandon it.") + "\n"
		case m.AbortArmed:
			s += tui.ErrorStyle.Render("Press Esc again to abort.") + " " +
				tui.HelpStyle.Render("The running command is stopped and no further steps run; any other key continues.") + "\n"
		default:
			s += tui.HelpStyle.Render("Esc: abort") + "\n"
		}
	}
	return s
}
