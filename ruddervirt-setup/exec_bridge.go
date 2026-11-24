// SPDX-License-Identifier: GPL-3.0-only

package main

import "ruddervirt-setup/internal/installsteps"

// wrapStepOutput changes a log line into a stepOutputMsg, for the wrap
// parameter of exec.RunStreamed.
func wrapStepOutput(l string) installsteps.StepMsg { return stepOutputMsg(l) }
