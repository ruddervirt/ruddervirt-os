// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/exec/exectest"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/stabilizer"
)

// lastStepDone reads all messages from ch and returns the last stepDoneMsg.
// If no such message arrives, the test fails. This file,
// stabilizer_settings_tui_test.go, and stabilizer_version_tui_test.go use
// it. They run functions with the installsteps.Step shape directly.
func lastStepDone(t *testing.T, ch chan installsteps.StepMsg) stepDoneMsg {
	t.Helper()
	var last *stepDoneMsg
	for {
		select {
		case msg := <-ch:
			if d, ok := msg.(stepDoneMsg); ok {
				m := d
				last = &m
			}
		default:
			if last == nil {
				t.Fatal("no stepDoneMsg was sent")
			}
			return *last
		}
	}
}

func TestCheckAileronReadyCmd(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			switch {
			case cmdContains(name, args, "systemctl", "is-active", "k3s.service"):
				return exectest.Outcome{}
			case cmdContains(name, args, "wait", "deployment.apps/aileron"):
				return exectest.Outcome{}
			}
			t.Errorf("unexpected command: %s %v", name, args)
			return exectest.Outcome{}
		}}
		var msg tea.Msg
		exectest.WithFakeRunner(r, func() { msg = checkAileronReadyCmd("/usr/local/bin/kubectl")() })
		got, ok := msg.(aileronReadyCheckMsg)
		if !ok || !got.ready {
			t.Errorf("checkAileronReadyCmd() = %#v, want aileronReadyCheckMsg{ready: true}", msg)
		}
	})

	t.Run("not ready", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			return exectest.Outcome{Err: exectest.ErrFake}
		}}
		var msg tea.Msg
		exectest.WithFakeRunner(r, func() { msg = checkAileronReadyCmd("/usr/local/bin/kubectl")() })
		got, ok := msg.(aileronReadyCheckMsg)
		if !ok || got.ready {
			t.Errorf("checkAileronReadyCmd() = %#v, want aileronReadyCheckMsg{ready: false}", msg)
		}
	})

	// Regression test: before k3s is installed, /usr/local/bin/k3s is only a
	// placeholder text file with no `#!` shebang (server.bu). The ENOEXEC
	// fallback of the POSIX shell runs it as an empty script. Thus kubectl,
	// which runs through it, reports a false success. A plain `wait
	// deployment.apps/aileron` call reports "ready" on a node that was never
	// installed. status.K3sServiceActive() must be checked first.
	t.Run("kubectl false-succeeds via the k3s placeholder script but k3s.service isn't active", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			if cmdContains(name, args, "systemctl", "is-active", "k3s.service") {
				return exectest.Outcome{Err: exectest.ErrFake} // real environment: not active
			}
			// This fakes the placeholder-script problem: each kubectl call
			// "succeeds" and does nothing.
			return exectest.Outcome{}
		}}
		var msg tea.Msg
		exectest.WithFakeRunner(r, func() { msg = checkAileronReadyCmd("/usr/local/bin/kubectl")() })
		got, ok := msg.(aileronReadyCheckMsg)
		if !ok || got.ready {
			t.Errorf("checkAileronReadyCmd() = %#v, want ready=false when k3s.service isn't active, even though kubectl itself reports success", msg)
		}
	})
}

// Basic check: stabilizer.AdoptSteps must never be added to the global
// pipeline for a new install by mistake.
func TestAdoptStepsIsSeparateFromInstallSteps(t *testing.T) {
	if len(stabilizer.AdoptSteps) == 0 {
		t.Fatal("stabilizer.AdoptSteps is empty")
	}
	for _, s := range installSteps {
		for _, ss := range stabilizer.AdoptSteps {
			if s.Label == ss.Label {
				t.Errorf("stabilizer.AdoptSteps step %q also appears in the global installSteps pipeline", ss.Label)
			}
		}
	}
}
