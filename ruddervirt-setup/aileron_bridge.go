// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/aileron"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/installsteps"
)

// aileronUIURL connects internal/aileron.AileronUIURL, which does not use
// Config, to the callers in package main (the home screen in view.go). It is
// here because it only takes values out of config.Config, and it is not
// domain logic.
func aileronUIURL(cfg config.Config) string {
	return aileron.AileronUIURL(cfg.System.AileronUIEnabled, cfg.Network)
}

// applyAileron connects internal/aileron.ApplyAileron to the fixed shape
// func(ch chan<- installsteps.StepMsg, kubectlBin, version string, uiEnabled
// bool) error. prepareK3sStep in k3s_bridge.go gives that function to
// PrepareK3sStep as the applyAileronFn parameter.
func applyAileron(ch chan<- installsteps.StepMsg, kubectlBin, version string, uiEnabled bool) error {
	return aileron.ApplyAileron(ch, wrapStepOutput, config.WritePrivileged, kubectlBin, version, uiEnabled)
}

// aileronVersionsFetchedMsg carries the result of fetchAileronVersionsCmd
// back into Update, for the same reason as k3sVersionsFetchedMsg
// (k3s_bridge.go).
type aileronVersionsFetchedMsg struct {
	versions []string
}

func fetchAileronVersionsCmd() tea.Cmd {
	return func() tea.Msg {
		versions, _ := aileron.FetchAileronVersions() // A failure is not an error. The picker then has no options.
		return aileronVersionsFetchedMsg{versions: versions}
	}
}

// stabilizerChartPresent connects internal/aileron.StabilizerChartPresent to
// the plain func() bool shape. prepareK3sStep in k3s_bridge.go and
// fetchServiceStatuses in status_bridge.go give it to other functions as a
// parameter.
func stabilizerChartPresent() bool {
	return aileron.StabilizerChartPresent()
}

// stabilizerDetectedMsg carries the result of detectStabilizerCmd back into
// Update, for the same reason as aileronVersionsFetchedMsg above.
type stabilizerDetectedMsg struct {
	present bool
}

// Init() starts detectStabilizerCmd one time, like fetchAileronVersionsCmd.
func detectStabilizerCmd() tea.Cmd {
	return func() tea.Msg {
		return stabilizerDetectedMsg{present: aileron.StabilizerChartPresent()}
	}
}
