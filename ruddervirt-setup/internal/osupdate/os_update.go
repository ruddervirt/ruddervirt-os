// SPDX-License-Identifier: GPL-3.0-only

// Package osupdate holds the update flow for the Fedora CoreOS base image
// ("rpm-ostree upgrade"). internal/selfupdate is different: it updates the
// ruddervirt-setup binary. The name osupdate is also different from the
// Bubble Tea Update() router in app.go, which is not related.
package osupdate

import (
	"context"
	"os"
	"strings"
	"time"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
)

// RpmOstreeBinPath is rpm-ostree in the Fedora CoreOS base image.
// install_steps.go also uses it to install layered packages. Here, it runs
// the "Operating system" row of the Update screen.
const RpmOstreeBinPath = "/usr/bin/rpm-ostree"

// osUpdateAvailableCheckTimeout is the time limit for the background check
// in OSUpdateAvailable. "upgrade --check" downloads data over the network.
// The timeouts in internal/status are for local systemctl and kubectl
// probes, which are faster.
const osUpdateAvailableCheckTimeout = 20 * time.Second

// UpdateStepLabel is the label of the one step that OSUpdateSteps runs.
const UpdateStepLabel = "Updating operating system"

// OSUpdateSteps is the pipeline for the "OS Packages" row of the Update
// screen. `rpm-ostree upgrade --bypass-driver` stages the latest deployment
// immediately. It does not wait for the Zincati update schedule
// (config.SystemConfig.AutoUpdate and WriteZincatiConfig). This is an update
// that the operator asks for, which is different from the automatic update
// setting. The step does not reboot. The staged deployment starts at the
// next reboot.
var OSUpdateSteps = []installsteps.Step{
	{
		Label: UpdateStepLabel,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			wrap := func(l string) installsteps.StepMsg { return installsteps.StepOutputMsg(l) }
			err := exec.RunStreamed(ch, wrap, RpmOstreeBinPath, "upgrade", "--bypass-driver")
			ch <- installsteps.StepDoneMsg{Label: UpdateStepLabel, Err: err}
		},
	},
}

// CurrentOSVersion reads VERSION_ID from /etc/os-release for the Update
// screen. Any user can read the file, so this function needs no privilege.
// The other functions in this package need privilege. If the file or
// VERSION_ID is missing, the function returns an empty string and the row
// stays empty. It never returns an error.
func CurrentOSVersion() string {
	return CurrentOSVersionFromPath("/etc/os-release")
}

// CurrentOSVersionFromPath is CurrentOSVersion with the path as a parameter.
// Tests use it with a fixture file in place of /etc/os-release.
func CurrentOSVersionFromPath(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// OSUpdateAvailable runs `rpm-ostree upgrade --check` to refresh the cached
// update state of rpm-ostree. It ignores the exit code, because the code is
// not zero when there is no update. Then it searches the output of
// `rpm-ostree status` for the "AvailableUpdate" header. rpm-ostree prints
// that header only when it finds a newer deployment. The rpm-ostree test
// tests/vmcheck/test-autoupdate-check.sh relies on the same behavior.
//
// This function must never cause a password prompt, because a prompt
// conflicts with the raw terminal mode of bubbletea. OSUpdateSteps can
// prompt, but this function cannot. So it uses the same non-interactive path
// as internal/status. Any failure returns false and shows no error.
func OSUpdateAvailable() bool {
	ctx, cancel := context.WithTimeout(context.Background(), osUpdateAvailableCheckTimeout)
	defer cancel()
	_, _ = exec.RunNonInteractive(ctx, RpmOstreeBinPath, "upgrade", "--check").CombinedOutput()

	ctx2, cancel2 := context.WithTimeout(context.Background(), osUpdateAvailableCheckTimeout)
	defer cancel2()
	out, err := exec.RunNonInteractive(ctx2, RpmOstreeBinPath, "status").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "AvailableUpdate")
}
