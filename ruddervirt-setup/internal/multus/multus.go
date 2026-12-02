// SPDX-License-Identifier: GPL-3.0-only

package multus

import (
	"fmt"
	"strings"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/manifests"
)

// ApplyMultus puts the version into the __MULTUS_VERSION__ placeholder of
// manifests/multus.yaml and creates the HelmChart object that results with
// kubectl create (manifests.RenderAndCreate). If the HelmChart already
// exists, it returns manifests.ErrAlreadyExists and changes nothing.
//
// The caller uses it only when the multus HelmChart does not exist yet, with
// a version from the stabilizer catalog (internal/components). The version
// is pinned so that two installs get the same chart. Without a version, the
// k3s helm-controller selects the newest chart, which is the "+v" packaging.
// ApplyMultus refuses a "+v" version: that packaging also renders the
// NetworkAttachmentDefinition CRD, which the multus-crd HelmChart owns.
//
// wrap is the tea.Msg wrapper of the caller, and write is its privileged
// file-write function. This package has neither of its own.
func ApplyMultus(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, version string) error {
	if version == "" || strings.Contains(version, "+v") {
		return fmt.Errorf("refusing multus chart version %q: use a plain rke2-multus version such as 4.3.208", version)
	}
	return manifests.RenderAndCreate(ch, wrap, write, kubectlBin, "multus.yaml", "multus", []manifests.Placeholder{
		{Token: "__MULTUS_VERSION__", Value: version},
	})
}
