// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"strings"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/versions"
)

// resolveKubeVirtVersion and resolveCDIVersion return the configured
// versions in cfg, or the defaults if they are not set. prepareK3sStep and
// planApplyManifests in k3s_bridge.go both use them, so the two always agree
// about the desired version. resolveK3sVersion in k3s_bridge.go works in the
// same way.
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
