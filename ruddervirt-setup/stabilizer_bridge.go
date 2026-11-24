// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/stabilizer"
	"ruddervirt-setup/internal/status"
)

// nebulaConfigResolvedMsg carries the result of resolveNebulaConfigCmd back
// into Update. The fetch, the read, and the validation of the Nebula
// configuration run outside the UI thread, because
// internal/stabilizer.ResolveNebulaConfig can wait for a network call.
type nebulaConfigResolvedMsg struct {
	content string
	err     error
}

// resolveNebulaConfigCmd runs internal/stabilizer.ResolveNebulaConfig as one
// tea.Cmd. If the result is a full Secret manifest, it unwraps the plain
// Nebula configuration (ExtractNebulaConfig). Then it runs
// ValidateNebulaConfig. screenStabilizerNebula starts it on Enter and reacts
// to nebulaConfigResolvedMsg when it arrives.
func resolveNebulaConfigCmd(pathOrURL string) tea.Cmd {
	return func() tea.Msg {
		raw, err := stabilizer.ResolveNebulaConfig(pathOrURL)
		if err != nil {
			return nebulaConfigResolvedMsg{err: err}
		}
		content, err := stabilizer.ExtractNebulaConfig(raw)
		if err != nil {
			return nebulaConfigResolvedMsg{err: fmt.Errorf("%s: %w", pathOrURL, err)}
		}
		if err := stabilizer.ValidateNebulaConfig(content); err != nil {
			return nebulaConfigResolvedMsg{err: fmt.Errorf("%s is not a valid Nebula configuration: %w", pathOrURL, err)}
		}
		return nebulaConfigResolvedMsg{content: content}
	}
}

// aileronReadyCheckMsg carries the result of checkAileronReadyCmd back into
// Update. The "Adopt to ruddervirt.com" wizard opens only if it is true.
type aileronReadyCheckMsg struct {
	ready bool
}

// checkAileronReadyCmd reports whether Aileron is installed and running. It
// only reads, and it runs outside the UI thread. It uses
// status.AileronReady, the same live "deployment.apps/aileron Available"
// check that the Services row of the home screen uses. Thus it is correct
// for a standalone Aileron and for an Aileron that stabilizer manages. An
// adoption with an Aileron that is missing or unhealthy changes the
// ownership of resources that do not really exist. This check blocks the
// wizard before it asks for secrets, not only before the final write.
// adoptAileronStep checks again in internal/stabilizer/adopt.go, as a second
// layer.
//
// It checks status.K3sServiceActive() first. Before k3s is installed,
// kubectl (which runs through /usr/local/bin/k3s) reports success and does
// nothing (see the doc comment of K3sServiceActive). Without the check, this
// function reports "ready" on a node where k3s was never installed.
func checkAileronReadyCmd(kubectlBin string) tea.Cmd {
	return func() tea.Msg {
		return aileronReadyCheckMsg{ready: status.K3sServiceActive() && status.AileronReady(kubectlBin)}
	}
}

// stabilizerPlanMsg carries the result of computeStabilizerPlanCmd back into
// Update. The plan summary of screenStabilizerConfirm uses it.
type stabilizerPlanMsg struct {
	willAdopt bool
}

// computeStabilizerPlanCmd checks whether a standalone aileron release is
// present. It only reads, and it runs outside the UI thread, so
// screenStabilizerPlanning can show "Computing plan..." while it runs.
func computeStabilizerPlanCmd(kubectlBin string) tea.Cmd {
	return func() tea.Msg {
		return stabilizerPlanMsg{willAdopt: stabilizer.StandaloneAileronReleasePresent(kubectlBin)}
	}
}
