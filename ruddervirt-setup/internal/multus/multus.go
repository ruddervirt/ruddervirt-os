// SPDX-License-Identifier: GPL-3.0-only

package multus

import (
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/manifests"
)

// ApplyMultus puts the version into the __MULTUS_VERSION__ placeholder of
// manifests/multus.yaml and applies the HelmChart object that results.
//
// The Update screen offers the versions from supported-versions.yaml, a list
// that maintainers edit by hand. The list is not downloaded, because the
// rke2-multus chart versions do not match the multus-cni releases on GitHub.
// The version is pinned so that two installs get the same chart. Without a
// version, the k3s helm-controller selects the latest chart.
//
// wrap is the tea.Msg wrapper of the caller, and write is its privileged
// file-write function. This package has neither of its own.
func ApplyMultus(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, version string) error {
	return manifests.RenderAndApply(ch, wrap, write, kubectlBin, "multus.yaml", "multus", []manifests.Placeholder{
		{Token: "__MULTUS_VERSION__", Value: version},
	})
}
