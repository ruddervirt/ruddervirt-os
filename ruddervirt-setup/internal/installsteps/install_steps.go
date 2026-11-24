// SPDX-License-Identifier: GPL-3.0-only

// Package installsteps holds the step-runner shape that all pipelines in
// this module use. The pipelines are install, self-update, OS update, and
// the three stabilizer flows. A step is a Step{Label, Run, Plan} value.
// LaunchStep runs it on its own goroutine and channel, and ComputePlanLines
// shows a preview of it.
//
// This package does not use bubbletea (see the StepMsg doc comment). The
// tea.Cmd wrappers in package main (launchStep and readFromCh in
// install_steps.go) connect the plain channel of LaunchStep to the bubbletea
// event loop.
package installsteps

import (
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
)

// StepMsg is a type alias for exec.StepMsg, not a new type. Thus a chan
// StepMsg and a chan exec.StepMsg are the same type, with no conversion.
//
// The type is in internal/exec and not here, because exec.RunStreamed is at
// the bottom of the dependency graph of this module. If the type were here,
// exec and each domain package that streams steps (aileron, k3s, kubevirt,
// multus, secrets, manifests, storage) must import this package only for the
// type. That is the opposite of the real dependency direction.
type StepMsg = exec.StepMsg

// StepOutputMsg holds one output line from a running step. Each
// exec.RunStreamed call in a Step.Run function sends this StepMsg through
// its wrap parameter.
type StepOutputMsg string

// StepDoneMsg reports that the Run function of one Step finished. Err is nil
// on success.
type StepDoneMsg struct {
	Label string
	Err   error
}

// Step is one entry in an install or update pipeline. Run does the work: it
// streams progress to ch, then sends a StepDoneMsg. Plan, if not nil, shows
// what Run does for cfg and does not change the state. All pipelines in this
// module use this shape. Before you change it, look at all of them.
type Step struct {
	Label string
	Run   func(cfg config.Config, ch chan<- StepMsg)
	// Plan, if not nil, returns a one-line read-only preview of what Run
	// does for cfg. For example: "skip - k3s v1.34.5+k3s1 already installed"
	// or "will download k3s v1.34.5+k3s1".
	//
	// Plan runs before the operator confirms Apply, possibly on a node with
	// nothing installed. Thus Plan must not change the state, must not run a
	// privileged or sudo command, and must not expect a live k3s API. A nil
	// Plan means that a fast prediction is not possible. ComputePlanLines
	// then shows the general line "will run".
	Plan func(cfg config.Config) string
}

// LaunchStep starts step.Run with cfg on its own goroutine. It returns the
// channel that Run streams StepMsg values to. The channel has a large
// buffer, so a slow UI does not block Run. A caller that needs a tea.Cmd
// must wrap the channel (see launchStep in install_steps.go of package
// main).
func LaunchStep(step Step, cfg config.Config) chan StepMsg {
	ch := make(chan StepMsg, 100)
	go step.Run(cfg, ch)
	return ch
}

// ComputePlanLines shows a preview of steps for cfg, one line for each step,
// in order. It does not change the system state. Callers run it in their own
// tea.Cmd (see computeInstallPlanCmd in package main), so a slow check does
// not block the UI.
func ComputePlanLines(steps []Step, cfg config.Config) []string {
	lines := make([]string, len(steps))
	for i, step := range steps {
		if step.Plan != nil {
			lines[i] = step.Plan(cfg)
		} else {
			lines[i] = "will run"
		}
	}
	return lines
}
