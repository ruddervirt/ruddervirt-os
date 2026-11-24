// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/stabilizer"
	"ruddervirt-setup/internal/stabilizer/settings"
)

// This file is the interactive TUI version of
// internal/stabilizer/settings/cli.go (the `ruddervirt-setup settings` SSH
// subcommand). After a node adopted stabilizer, the stabilizer settings show
// in Settings -> Advanced, in place of the "Adopt to ruddervirt.com" row
// (see screens.SettingsModel.Rows in internal/tui/screens/settings.go). The
// state and the validation are the same as in the CLI. Only the way that
// kubectl runs and the way that results show are different.
//
// The CLI applies many --set key=value flags in one merge patch. This screen
// edits one setting at a time, like the edit-and-save shape of the Settings
// screen (settings.Editing and settings.Picking in screens.SettingsModel).

// tuiKubectlExec is the settings.KubectlExecFunc that this screen gives to
// settings.LoadStabilizerSettingsState. settingsKubectl, the function of the
// CLI, has no privilege on purpose (see the header comment of cli.go). This
// function uses interactive sudo through exec.RunPrivileged, like each other
// kubectl call from the TUI, because the TUI can ask for sudo at any time.
func tuiKubectlExec(args ...string) ([]byte, error) {
	return exec.RunPrivileged(kubectlBinPath, args...).CombinedOutput()
}

// stabilizerSettingsLoadedMsg carries the result of
// loadStabilizerSettingsStateCmd back into Update. The code handles it in
// the background (see stabilizerDetectedMsg and stepDoneMsg in app.go), and
// it never changes the screen. Settings renders again with newer data when
// it arrives.
type stabilizerSettingsLoadedMsg struct {
	state *settings.StabilizerSettingsState
	err   error
}

// loadStabilizerSettingsStateCmd fetches the live cluster state outside the
// UI thread. It runs after stabilizer is confirmed present, and again after
// a successful settings change. It never runs at other times, because its
// kubectl calls can ask for sudo.
func loadStabilizerSettingsStateCmd() tea.Cmd {
	return func() tea.Msg {
		state, err := settings.LoadStabilizerSettingsState(tuiKubectlExec)
		return stabilizerSettingsLoadedMsg{state: state, err: err}
	}
}

// resolveStabilizerSettingChange validates raw against def, with the same
// rules as --set in the CLI. It also reports the value to compare with
// (EffectiveCurrentValue: the declared value if there is one, also during a
// rollout, and the applied value if not). The picker path (boolean settings)
// and the free-text edit path (int and quantity settings) both use it. Both
// must validate the value and decide if it changed before they show a
// confirmation.
func resolveStabilizerSettingChange(state *settings.StabilizerSettingsState, def settings.StabilizerSettingDef, raw string) (value any, current any, err error) {
	value, err = settings.ParseStabilizerSettingValue(def, raw)
	if err != nil {
		return nil, nil, err
	}
	return value, settings.EffectiveCurrentValue(state, def), nil
}

// stabilizerSettingRowDisplay calculates what the list screen shows for one
// setting. It uses the applied and declared comparison rules of the CLI
// (printStabilizerSettingsReport). It returns a (value, status, editable)
// tuple and not a table row, because the list screen needs editable to
// decide if Enter does something.
func stabilizerSettingRowDisplay(d settings.StabilizerSettingDef, state *settings.StabilizerSettingsState) (value, status string, editable bool) {
	if d.Component == "aileron" && d.Key != "aileron_ui_enabled" && state.AileronDisabled {
		return "-", "aileron subchart disabled", false
	}

	appliedRaw, present := state.AppliedEnv[d.Env]
	if !present {
		return "?", "no data (newer stabilizer?)", false
	}
	applied, err := settings.ParseStabilizerSettingValue(d, appliedRaw)
	if err != nil {
		return appliedRaw, "unparseable applied value", false
	}

	display := settings.FormatStabilizerSettingValue(d, applied)
	status = "settled"
	if declRaw, ok := settings.GetByPath(state.DeclaredValues, d.Path); ok {
		if declared, ok := settings.CoerceJSONValue(d, declRaw); ok {
			if !settings.StabilizerSettingValuesEqual(d, applied, declared) {
				status = "rollout pending -> " + settings.FormatStabilizerSettingValue(d, declared)
			}
		} else {
			status = "declared value doesn't parse"
		}
	} else {
		status = "settled (chart default)"
	}
	return display, status, true
}

// stabilizerSettingListValue makes one display string from
// stabilizerSettingRowDisplay for the one Value column of the list screen.
// The usual case ("settled" or "settled (chart default)") shows only the
// value. Anything that needs attention is added in parentheses.
func stabilizerSettingListValue(d settings.StabilizerSettingDef, state *settings.StabilizerSettingsState) (display string, editable bool) {
	value, status, editable := stabilizerSettingRowDisplay(d, state)
	switch status {
	case "settled", "settled (chart default)":
		return value, editable
	default:
		return fmt.Sprintf("%s (%s)", value, status), editable
	}
}

// stabilizerSettingsApplySteps makes the installsteps.Step pipeline with two
// steps that screenStabilizerSettingsApply runs after a confirmed edit:
// patch, then watch the rollout until it completes, from inside the TUI. The
// SSH `settings` CLI prints "run `kubectl ... -w` yourself", because it
// exits to a real shell. That message is not useful here, because the TUI
// keeps the terminal in raw mode, so there is no shell to run it in.
//
// It uses the same installsteps.Step, stepOutputMsg, and stepDoneMsg system
// that the "Adopt to ruddervirt.com" flow (stabilizer.AdoptSteps) uses to
// stream progress. Its second step works like the "Waiting for stabilizer to
// become ready" step of that flow: wait for the helm-install job, then wait
// until the Deployment is Available again.
//
// The code makes a new pipeline for each confirmed edit, with closures that
// hold helmChartNamespace, helmChartName, def, and value. It is not a static
// package variable, because the signature of installsteps.Step.Run has no
// other way to carry these values.
func stabilizerSettingsApplySteps(helmChartNamespace, helmChartName string, def settings.StabilizerSettingDef, value any) []installsteps.Step {
	return []installsteps.Step{
		{
			Label: fmt.Sprintf("Applying %s", def.Key),
			Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
				label := fmt.Sprintf("Applying %s", def.Key)
				patch := map[string]any{}
				settings.SetByPath(patch, def.Path, value)
				patchJSON, err := json.Marshal(map[string]any{"spec": map[string]any{"values": patch}})
				if err != nil {
					ch <- stepDoneMsg{Label: label, Err: err}
					return
				}
				ch <- stepOutputMsg(fmt.Sprintf("Patching %s/%s...", helmChartNamespace, helmChartName))
				err = exec.RunStreamed(ch, wrapStepOutput, kubectlBinPath, "-n", helmChartNamespace, "patch", "helmchart.helm.cattle.io", helmChartName,
					"--type=merge", "-p", string(patchJSON))
				ch <- stepDoneMsg{Label: label, Err: err}
			},
		},
		waitForStabilizerRolloutStep(helmChartNamespace, helmChartName),
	}
}

// waitForStabilizerRolloutStep is the second half of
// stabilizerSettingsApplySteps above and of stabilizerVersionApplySteps
// (stabilizer_version_tui.go). It watches the rollout of the patch that step
// 1 already committed.
//
// When spec.values or spec.version changes the pod template, the k3s
// helm-controller does not patch the existing helm-install-<name> Job in
// place. Jobs cannot change, so the controller replaces the job in several
// steps. It suspends the old job, waits until the suspension syncs and the
// pods stop, deletes it, creates a new suspended job, and resumes it after
// its creation syncs back. Each step is its own reconcile with requeue and
// backoff, so the full replacement can take several minutes. Between the
// deletion of the old job and the creation of the new one, `kubectl get
// job/helm-install-<name>` returns NotFound for a time. This behavior is
// confirmed in reconcileJob of k3s-io/helm-controller.
//
// Thus this step only confirms. It is never the source of truth for success,
// because the merge patch before it is already committed. A timeout here
// never reports a failure. It only logs "could not confirm in time" as
// information and does not change the result to Failed. Thus an operator
// does not see "Failed" for a change that, some minutes later, is applied.
func waitForStabilizerRolloutStep(helmChartNamespace, helmChartName string) installsteps.Step {
	// 180 x 5 seconds = 15 minutes. The value is large on purpose (see the
	// replacement above).
	return waitForStabilizerRolloutStepWithPoll(helmChartNamespace, helmChartName, 180, 5*time.Second)
}

// waitForStabilizerRolloutStepWithPoll is waitForStabilizerRolloutStep with
// the tries and the interval of the job poll as parameters. This is only so
// that tests can test the "job did not appear in time" branch in
// milliseconds, not in the real 15 minutes.
func waitForStabilizerRolloutStepWithPoll(helmChartNamespace, helmChartName string, pollAttempts int, pollInterval time.Duration) installsteps.Step {
	return installsteps.Step{
		Label: "Waiting for the rollout to complete",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Waiting for the rollout to complete"
			jobName := "job/helm-install-" + helmChartName

			if err := k3s.PollUntil(ch, wrapStepOutput, "Waiting for the stabilizer helm-install job", pollAttempts, pollInterval, func() bool {
				return exec.RunPrivileged(kubectlBinPath, "-n", helmChartNamespace, "get", jobName).Run() == nil
			}); err != nil {
				ch <- stepOutputMsg("The change is applied, but the helm-install job did not start in the wait time. The k3s helm-controller can take a long time to replace a release job that is running. Open Settings again in a few minutes.")
				ch <- stepDoneMsg{Label: label}
				return
			}
			if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBinPath, "-n", helmChartNamespace, "wait", "--for=condition=complete", jobName, "--timeout=600s"); err != nil {
				ch <- stepOutputMsg("The change is applied, but the job did not finish in the wait time. Open Settings again in a few minutes.")
				ch <- stepDoneMsg{Label: label}
				return
			}
			ch <- stepOutputMsg("Waiting for stabilizer to become ready again...")
			if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBinPath, "-n", stabilizer.StabilizerNamespace, "wait",
				"--for=condition=Available", "deployment.apps/stabilizer", "--timeout=600s"); err != nil {
				ch <- stepOutputMsg("The change is applied, but stabilizer was not ready again in the wait time. Open Settings again in a few minutes.")
			}
			ch <- stepDoneMsg{Label: label}
		},
	}
}
