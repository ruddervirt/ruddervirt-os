// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
)

// stabilizerVersionApplySteps makes the installsteps.Step pipeline with two
// steps. Step 1 applies a guarded chart-version patch that is already
// validated (see stabilizer.PlanStabilizerVersionUpgrade in
// internal/stabilizer/upgrade.go). Step 2 watches the rollout. The shape is
// the same as stabilizerSettingsApplySteps (stabilizer_settings_tui.go).
// Step 1 is different: it applies a marshalled patch for the version and the
// pins, not the value of one setting. Step 2 is the same function,
// waitForStabilizerRolloutStep.
func stabilizerVersionApplySteps(helmChartNamespace, helmChartName string, patchJSON []byte, targetVersion string) []installsteps.Step {
	return []installsteps.Step{
		{
			Label: fmt.Sprintf("Patching to %s", targetVersion),
			Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
				label := fmt.Sprintf("Patching to %s", targetVersion)
				ch <- stepOutputMsg(fmt.Sprintf("Patching %s/%s...", helmChartNamespace, helmChartName))
				err := exec.RunStreamed(ch, wrapStepOutput, kubectlBinPath, "-n", helmChartNamespace, "patch", "helmchart.helm.cattle.io", helmChartName,
					"--type=merge", "-p", string(patchJSON))
				ch <- stepDoneMsg{Label: label, Err: err}
			},
		},
		waitForStabilizerRolloutStep(helmChartNamespace, helmChartName),
	}
}
