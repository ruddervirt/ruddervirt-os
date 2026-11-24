// SPDX-License-Identifier: GPL-3.0-only

// Package bootrecover owns the files that recover the cluster after a
// reboot. A shutdown corpse is a pod that a reboot left stuck with the
// terminated reason ContainerStatusUnknown. The files are:
//
//   - ruddervirt-boot-recover.sh: the one-time script that removes shutdown
//     corpses and waits until kube-ovn is ready. The script is embedded here.
//     This is the only copy, and server.bu has none.
//   - ruddervirt-boot-recover.service: the unit that runs the script on each
//     boot after k3s is installed. ConditionPathExists controls this.
//   - kubelet.config: the kubelet graceful-shutdown configuration
//     (shutdownGracePeriod 120s). It lets kubelet send the pod statuses
//     before systemd sends SIGKILL to the k3s unit. It matches
//     TimeoutStopSec=180 in k3sUnitContent in install_steps.go.
//   - the systemd softdog watchdog drop-in (RuntimeWatchdogSec=60 and the
//     iTCO_wdt and softdog modules). If a host stops responding, it reboots,
//     and boot-recover starts the cluster again.
//
// ruddervirt-setup writes these files, and the first-boot Ignition in
// server.bu does not. Ignition runs only one time, so nodes that were
// installed before this feature have no other way to get the files. A setup
// step writes them on each run, so all nodes have the same files. server.bu
// holds only what the first boot needs.
package bootrecover

import (
	_ "embed"
	"fmt"
	"os"
)

//go:embed ruddervirt-boot-recover.sh
var recoveryScript []byte

// ServiceUnit is the one-time unit that runs on boot after k3s is ready. The
// "Writing boot-recover assets" step in install_steps.go enables it with
// systemctl. ConditionPathExists stops it on a node that is not configured,
// so it does not change a new ISO before k3s is installed.
const ServiceUnit = `[Unit]
Description=Recover cluster state after boot (reap shutdown corpses, wait for CNI)
Wants=k3s.service
After=k3s.service
ConditionPathExists=/etc/rancher/k3s/k3s.yaml

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/bin/ruddervirt-boot-recover

[Install]
WantedBy=multi-user.target
`

// TimerUnit runs a --reap-only sweep a short time after each boot and then
// every 5 minutes. The boot unit above exits after the CNI is ready. A later
// k3s or containerd restart (a new setup run or a crash restart) can make
// new corpses, and no sweep removes them. This happened: corpses appeared
// some minutes after boot. The cost of the timer is one kubectl list every 5
// minutes. systemctl enables it, like the boot unit.
const TimerUnit = `[Unit]
Description=Sweep shutdown corpses after k3s/containerd restarts

[Timer]
OnActiveSec=5min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
`

// TimerServiceUnit is the service that the timer starts. It runs the same
// script in --reap-only mode: one sweep and no waits. If the API is down, it
// does nothing. The unit has no [Install] section, because only the timer
// starts it. If you enable it, it only adds a boot-time run that the boot
// unit already does.
const TimerServiceUnit = `[Unit]
Wants=ruddervirt-boot-recover.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/ruddervirt-boot-recover --reap-only
`

// KubeletConfig gives kubelet up to 120 seconds to mark its pods as
// terminating and to send the statuses to the API server. After that,
// systemd sends SIGKILL to the local k3s process (TimeoutStopSec=180 in
// k3sUnitContent in install_steps.go). The kubelet-arg
// config=/etc/kubelet.config in k3s-config.yaml points to this file.
const KubeletConfig = `apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
shutdownGracePeriod: 120s
shutdownGracePeriodCriticalPods: 10s
`

// WatchdogSystemdConf turns on the systemd software watchdog. systemd reads
// RuntimeWatchdogSec when it starts, so the setting starts at the next
// reboot. The modules-load.d entry below makes sure that a watchdog device
// exists.
const WatchdogSystemdConf = `[Manager]
RuntimeWatchdogSec=60
`

// WatchdogModulesLoad loads iTCO_wdt (bare metal with a BMC) and softdog
// (machines with no hardware watchdog, for example VMs). Thus systemd always
// has /dev/watchdog. If a module is missing, there is no watchdog, and
// nothing fails.
const WatchdogModulesLoad = `iTCO_wdt
softdog
`

// Asset is one file that WriteAssets writes, with its mode.
type Asset struct {
	Path string
	Mode os.FileMode
	Data []byte
}

// Assets lists each file that the setup step writes, in write order.
func Assets() []Asset {
	return []Asset{
		{
			Path: "/usr/local/bin/ruddervirt-boot-recover",
			Mode: 0o755,
			Data: recoveryScript,
		},
		{
			Path: "/etc/systemd/system/ruddervirt-boot-recover.service",
			Mode: 0o644,
			Data: []byte(ServiceUnit),
		},
		{
			Path: "/etc/kubelet.config",
			Mode: 0o644,
			Data: []byte(KubeletConfig),
		},
		{
			Path: "/etc/systemd/system/ruddervirt-boot-recover.timer",
			Mode: 0o644,
			Data: []byte(TimerUnit),
		},
		{
			Path: "/etc/systemd/system/ruddervirt-boot-recover-sweep.service",
			Mode: 0o644,
			Data: []byte(TimerServiceUnit),
		},
		{
			Path: "/etc/systemd/system.conf.d/10-ruddervirt-watchdog.conf",
			Mode: 0o644,
			Data: []byte(WatchdogSystemdConf),
		},
		{
			Path: "/etc/modules-load.d/ruddervirt-watchdog.conf",
			Mode: 0o644,
			Data: []byte(WatchdogModulesLoad),
		},
	}
}

// WriteAssets writes each asset with write, the privileged temporary-file
// write function of the caller (for example
// internal/config.WritePrivileged). If the mode of an asset is not the
// default 0644 of write, WriteAssets changes the mode. It stops at the first
// asset that fails, so the caller can fail the step and the file system is
// not left half updated.
func WriteAssets(write func(path string, data []byte) error, chmod func(path string, mode os.FileMode) error) error {
	for _, a := range Assets() {
		path, data := a.Path, a.Data
		if err := write(path, data); err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
		if a.Mode != 0 && a.Mode != 0o644 {
			if err := chmod(path, a.Mode); err != nil {
				return fmt.Errorf("chmod %s: %w", path, err)
			}
		}
	}
	return nil
}
