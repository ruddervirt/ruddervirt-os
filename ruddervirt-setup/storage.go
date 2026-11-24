// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"strings"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/status"
	"ruddervirt-setup/internal/storage"
)

// prepareStorageStep connects storage.PrepareStorageDevice to the
// installsteps.Step shape (install_steps.go). Like each installsteps.Step,
// it accepts only (cfg config.Config, ch chan<- installsteps.StepMsg).
func prepareStorageStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Preparing storage device"

	// The storage engine applies to the full cluster, but this step formats
	// the disk of this host for it. If the configuration of a joining node
	// does not agree with the cluster, the node prepares a layout that the
	// cluster cannot use. Then it waits 30 minutes in "Waiting for all
	// services to become ready" for a namespace that does not exist. This
	// step runs after "Enabling and starting k3s", so a joining node has
	// already joined, and the code can ask the cluster.
	//
	// This is the only time that a refusal costs little.
	// PrepareStorageDevice writes the engine marker, which locks the
	// storage.engine SettingField (see config.go). After that, only an OS
	// reinstall can change the engine. If the detection fails, the step uses
	// the configured engine. This happens when no engine is installed yet,
	// which is usual while the first node starts, or when no cluster is
	// reachable.
	//
	// Each kubectl result below must check status.K3sServiceActive first. It
	// is not only an optimization. Until k3s is installed,
	// /usr/local/bin/k3s is a placeholder with no shebang (see server.bu),
	// and the kubectl wrapper runs it. The ENOEXEC fallback of the POSIX
	// shell then runs it as an empty script, so kubectl exits with 0 and
	// each `get` looks like a success. internal/status documents the same
	// problem for the home screen. Without this check, a false success makes
	// DetectClusterEngine name a random engine and refuse a good node.
	if status.K3sServiceActive() {
		if detected, ok := storage.DetectClusterEngine(kubectlBinPath); ok && detected != cfg.Storage.Engine {
			ch <- stepDoneMsg{Label: label, Err: fmt.Errorf(
				"this cluster runs the %q storage engine, but this node uses %q. Set \"Storage engine\" to %q in Settings -> Advanced, then apply again",
				detected, cfg.Storage.Engine, detected)}
			return
		}

		// Disk preparation has no use on a node where no CSI node plugin can
		// run, and nothing later shows the problem. The pods of the engine
		// are Ready on the other nodes, so "Waiting for all services to
		// become ready" passes, and the install reports success. But this
		// host gives no storage. Only a result that the cluster really gave
		// (ok) counts. A node that is not registered, or a cluster that is
		// not reachable, continues to the next check.
		if node, err := os.Hostname(); err == nil {
			name := strings.ToLower(strings.TrimSpace(node))
			if labelled, ok := storage.NodeIsStorageCapable(kubectlBinPath, name); ok && !labelled {
				ch <- stepDoneMsg{Label: label, Err: fmt.Errorf(
					"node %q is missing the %s=%s label, so no storage engine's CSI node plugin will run on it and preparing this disk would achieve nothing - add %q to node-label in %s and reinstall, or label the already-registered node now with: sudo %s label node %s %s=%s",
					name, storage.MetalNodeLabelKey, storage.MetalNodeLabelValue,
					storage.MetalNodeLabelKey+"="+storage.MetalNodeLabelValue, k3s.ClusterConfigPath,
					kubectlBinPath, name, storage.MetalNodeLabelKey, storage.MetalNodeLabelValue)}
				return
			}
		}
	}

	ch <- stepDoneMsg{Label: label, Err: storage.PrepareStorageDevice(cfg.Storage.Engine, ch, wrapStepOutput, config.WritePrivileged)}
}

// planStorageDevice shows a preview of prepareStorageStep. It uses the same
// storage.AppliedStorageEngine() marker check. If a configuration that a
// person edited manually does not agree with the locked engine of the disk,
// it reports BLOCKED and not a false "will prepare disk for X". Settings
// already prevents a different engine after the marker exists (config.go),
// but the preview stays correct for each origin of cfg.
func planStorageDevice(cfg config.Config) string {
	if applied, err := storage.AppliedStorageEngine(); err == nil {
		if applied == cfg.Storage.Engine {
			return fmt.Sprintf("skip - storage device already prepared for %s", cfg.Storage.Engine)
		}
		return fmt.Sprintf("BLOCKED - disk locked to %s (reinstall OS to switch to %s)", applied, cfg.Storage.Engine)
	}
	return fmt.Sprintf("will prepare disk for %s", cfg.Storage.Engine)
}
