// SPDX-License-Identifier: GPL-3.0-only

// Package power holds the reboot action of the "power options" submenu. The
// reboot is one systemctl call to systemd, like the rpm-ostree step in
// internal/osupdate.
//
// The package has no shutdown action on purpose. A shutdown stops the host
// and all VMs on it. They stay off until a person starts the host again at
// the machine or through out-of-band management. The TUI cannot start the
// host again. If an operator must shut down the host, they can run
// `shutdown` from the shell menu entry.
package power

import (
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
)

// SystemctlBinPath is the path of systemctl on Fedora CoreOS. RebootSteps
// runs it with the one argument "reboot".
const SystemctlBinPath = "/usr/bin/systemctl"

// RebootStepLabel names the single step in RebootSteps.
const RebootStepLabel = "Rebooting"

// RebootSteps is the reboot pipeline of screens.PowerModel. `systemctl
// reboot` gives the reboot to systemd and returns almost immediately. The
// reboot starts a short time later, after systemd stops the services.
var RebootSteps = []installsteps.Step{
	{
		Label: RebootStepLabel,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			wrap := func(l string) installsteps.StepMsg { return installsteps.StepOutputMsg(l) }
			err := exec.RunStreamed(ch, wrap, SystemctlBinPath, "reboot")
			ch <- installsteps.StepDoneMsg{Label: RebootStepLabel, Err: err}
		},
	},
}
