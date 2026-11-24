// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"strings"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/kubevirt"
	"ruddervirt-setup/internal/versions"
)

// resolveKubeVirtVersion and resolveCDIVersion return the configured
// versions in cfg, or the defaults if they are not set.
// downloadKubeVirtCDIManifestsStep and planKubeVirtCDIDownload both use
// them, so the two always agree about the desired version. They are here and
// not in internal/kubevirt, because downloadKubeVirtCDIManifestsStep below
// makes the stepDoneMsg of package main directly. resolveK3sVersion in
// k3s_bridge.go is here for the same reason.
func resolveKubeVirtVersion(cfg config.Config) string {
	v := strings.TrimSpace(cfg.Versions.KubeVirt)
	if v == "" {
		return versions.DefaultKubeVirtVersion
	}
	return v
}

func resolveCDIVersion(cfg config.Config) string {
	v := strings.TrimSpace(cfg.Versions.CDI)
	if v == "" {
		return versions.DefaultCDIVersion
	}
	return v
}

// downloadKubeVirtCDIManifestsStep and planKubeVirtCDIDownload connect the
// functions of internal/kubevirt, which do not use Config, to the
// installsteps.Step{Run, Plan} shape (install_steps.go).
func downloadKubeVirtCDIManifestsStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Downloading KubeVirt/CDI manifests"
	kubevirtVersion := resolveKubeVirtVersion(cfg)
	cdiVersion := resolveCDIVersion(cfg)
	err := kubevirt.DownloadKubeVirtCDIManifestsStep(kubevirtVersion, cdiVersion, ch, wrapStepOutput, k3s.DownloadToPrivilegedPath, config.WritePrivileged)
	ch <- stepDoneMsg{Label: label, Err: err}
}

func planKubeVirtCDIDownload(cfg config.Config) string {
	kubevirtVersion := resolveKubeVirtVersion(cfg)
	cdiVersion := resolveCDIVersion(cfg)
	return kubevirt.PlanKubeVirtCDIDownload(kubevirtVersion, cdiVersion)
}
