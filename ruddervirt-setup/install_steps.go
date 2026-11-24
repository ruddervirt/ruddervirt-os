// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/bootrecover"
	"ruddervirt-setup/internal/config"
	execpkg "ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/osupdate"
	"ruddervirt-setup/internal/status"
)

const k3sUnitContent = `[Unit]
Description=Run K3s
Wants=network-online.target
After=network-online.target

[Service]
Type=notify
EnvironmentFile=-/etc/default/%N
EnvironmentFile=-/etc/sysconfig/%N
EnvironmentFile=-/etc/systemd/system/%N.env
KillMode=process
Delegate=yes
LimitNOFILE=1048576
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
TimeoutStartSec=0
# Let kubelet graceful shutdown (120s) drain pod statuses before SIGKILL.
TimeoutStopSec=180
Restart=always
RestartSec=5s
ExecStartPre=/bin/mkdir -p /etc/rancher/k3s
ExecStartPre=-/sbin/modprobe br_netfilter
ExecStartPre=-/sbin/modprobe overlay
ExecStartPre=-/sbin/modprobe iscsi_tcp
ExecStartPre=-/sbin/modprobe dm_crypt
ExecStartPre=-/sbin/modprobe nfs
ExecStartPre=-/sbin/modprobe wireguard
ExecStartPre=-/sbin/modprobe tun
ExecStartPre=-/sbin/modprobe geneve
ExecStartPre=-/sbin/modprobe openvswitch
ExecStartPre=-/sbin/modprobe ip_tables
ExecStartPre=-/sbin/modprobe iptable_nat
ExecStart=/bin/bash -c '/usr/local/bin/k3s server'

[Install]
WantedBy=multi-user.target
`

// downloadAndUntar downloads a .tar.gz from url and extracts only the
// etcdctl binary into destDir.
func downloadAndUntar(url, destDir string) error {
	if err := os.MkdirAll(destDir, 0755); err != nil {
		// /opt is a symlink on Fedora CoreOS, and MkdirAll fails on it. Thus
		// read the target of the link and create the real path directly.
		parent := filepath.Dir(destDir)
		link, readErr := os.Readlink(parent)
		if readErr != nil {
			return err
		}
		// link can be relative (for example "var/opt"). Make it absolute.
		if !filepath.IsAbs(link) {
			link = filepath.Join("/", link)
		}
		realDest := filepath.Join(link, filepath.Base(destDir))
		if mkErr := os.MkdirAll(realDest, 0755); mkErr != nil {
			return mkErr
		}
		destDir = realDest
	}

	req, err := http.NewRequestWithContext(execpkg.StepContext(), http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if execpkg.Aborted() {
			return execpkg.ErrAborted
		}
		return err
	}
	defer resp.Body.Close()

	gzReader, err := gzip.NewReader(resp.Body)
	if err != nil {
		return err
	}
	defer gzReader.Close()

	tarReader := tar.NewReader(gzReader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		if !strings.HasSuffix(header.Name, "etcdctl") {
			continue
		}

		outPath := filepath.Join(destDir, "etcdctl")
		f, err := os.Create(outPath)
		if err != nil {
			return err
		}
		io.Copy(f, tarReader)
		f.Close()
		os.Chmod(outPath, 0755)
		break
	}
	return nil
}

// installPackageNames lists the rpm-ostree layered packages that are
// necessary on top of the base Fedora CoreOS image. The "Installing
// packages" step and its plan preview both use this list, so the two always
// agree.
var installPackageNames = []string{"btop", "mdadm", "iperf3", "k3s-selinux", "lvm2"}

// missingPackages returns the packages of installPackageNames that are not
// installed yet. It also includes k9s if k9s is not on PATH and its rpm is
// at /var/tmp/k9s.rpm.
func missingPackages() []string {
	var missing []string
	for _, p := range installPackageNames {
		if err := execpkg.RunPrivileged("/usr/bin/rpm", "-q", p).Run(); err != nil {
			missing = append(missing, p)
		}
	}
	if _, err := exec.LookPath("k9s"); err != nil {
		if _, statErr := os.Stat("/var/tmp/k9s.rpm"); statErr == nil {
			missing = append(missing, "/var/tmp/k9s.rpm")
		}
	}
	return missing
}

func planInstallPackages(cfg config.Config) string {
	missing := missingPackages()
	if len(missing) == 0 {
		return "skip - all packages already installed"
	}
	return fmt.Sprintf("will install: %s", strings.Join(missing, ", "))
}

const etcdctlPath = "/opt/bin/etcdctl"
const etcdVersion = "v3.5.21"

func etcdctlInstalled() bool {
	_, err := os.Stat(etcdctlPath)
	return err == nil
}

func planInstallEtcdctl(cfg config.Config) string {
	if etcdctlInstalled() {
		return "skip - etcdctl already installed"
	}
	return fmt.Sprintf("will download etcdctl %s", etcdVersion)
}

var installSteps = []installsteps.Step{
	{
		// This applies the settings that need another system component
		// (nmcli, Zincati). It does not apply the settings that later steps
		// apply by reading cfg directly (the k3s version, the pod and
		// service CIDR, and others).
		Label: "Applying settings",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Applying settings"

			ch <- stepOutputMsg(fmt.Sprintf("Applying %s addressing on %s...", cfg.Network.Addressing, cfg.Network.InterfaceName))
			if err := network.ApplyNetworkConfig(cfg.Network); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}
			status := "off"
			if cfg.System.AutoUpdate {
				status = "on"
			}
			ch <- stepOutputMsg(fmt.Sprintf("Setting automatic updates: %s", status))
			if err := config.WriteZincatiConfig(cfg.System.AutoUpdate, config.ZincatiConfigPath); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}

			ch <- stepDoneMsg{Label: label}
		},
	},
	{
		Label: "Installing packages",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			label := "Installing packages"
			missing := missingPackages()
			if len(missing) == 0 {
				ch <- stepOutputMsg("All packages already installed")
				ch <- stepDoneMsg{Label: label}
				return
			}
			ch <- stepOutputMsg(fmt.Sprintf("Installing: %s", strings.Join(missing, ", ")))
			args := append([]string{"install", "--apply-live", "--allow-inactive", "--assumeyes"}, missing...)
			ch <- stepDoneMsg{Label: label, Err: execpkg.RunStreamed(ch, wrapStepOutput, osupdate.RpmOstreeBinPath, args...)}
		},
		Plan: planInstallPackages,
	},
	{
		Label: "Installing etcdctl",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			label := "Installing etcdctl"
			if etcdctlInstalled() {
				ch <- stepOutputMsg("etcdctl already installed")
				ch <- stepDoneMsg{Label: label}
				return
			}
			ch <- stepOutputMsg(fmt.Sprintf("Downloading etcdctl %s...", etcdVersion))
			url := fmt.Sprintf(
				"https://github.com/etcd-io/etcd/releases/download/%s/etcd-%s-linux-amd64.tar.gz",
				etcdVersion, etcdVersion,
			)
			// Download to /tmp first, then move to /opt/bin, to prevent
			// permission problems.
			if err := downloadAndUntar(url, "/tmp"); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}

			// Use sudo to create /var/opt/bin.
			if out, err := execpkg.RunPrivileged("/usr/bin/mkdir", "-p", "/var/opt/bin").CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			// Move the binary into place with sudo.
			if out, err := execpkg.RunPrivileged("/usr/bin/mv", "/tmp/etcdctl", "/opt/bin/etcdctl").CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			ch <- stepOutputMsg("etcdctl installed successfully")
			ch <- stepDoneMsg{Label: label}
		},
		Plan: planInstallEtcdctl,
	},
	{
		Label: "Installing k3s",
		Run:   installK3sStep,
		Plan:  planK3sInstall,
	},
	{
		Label: "Downloading KubeVirt/CDI manifests",
		Run:   downloadKubeVirtCDIManifestsStep,
		Plan:  planKubeVirtCDIDownload,
	},
	{
		Label: "Rendering k3s config",
		Run:   renderK3sConfigStep,
		Plan:  planRenderK3sConfig,
	},
	{
		Label: "Writing k3s systemd unit",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			label := "Writing k3s systemd unit"
			const unitPath = "/etc/systemd/system/k3s.service"
			ch <- stepOutputMsg(fmt.Sprintf("Writing %s...", unitPath))

			// Write to a temporary file first, to prevent permission
			// problems.
			if err := os.WriteFile("/tmp/k3s.service", []byte(k3sUnitContent), 0644); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}

			// Move to /usr/bin with sudo.
			if out, err := execpkg.RunPrivileged("/usr/bin/mv", "/tmp/k3s.service", unitPath).CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			ch <- stepOutputMsg("Running systemctl daemon-reload...")
			out, err := execpkg.RunPrivileged("/usr/bin/systemctl", "daemon-reload").CombinedOutput()
			if s := strings.TrimSpace(string(out)); s != "" {
				ch <- stepOutputMsg(s)
			}
			ch <- stepDoneMsg{Label: label, Err: err}
		},
	},
	// These files come from this step, not from server.bu. Ignition runs one
	// time at install, so nodes that are older than the boot recovery have
	// no other way to get them. The step is idempotent. Each run writes the
	// script, the units, the kubelet configuration, and the watchdog files
	// to the node again. It runs before "Enabling and starting k3s" below,
	// so the k3s restart of that step on a new run uses the new
	// kubelet.config immediately.
	{
		Label: "Writing boot-recover assets",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Writing boot-recover assets"
			if err := bootrecover.WriteAssets(
				func(path string, data []byte) error {
					ch <- stepOutputMsg(fmt.Sprintf("Writing %s...", path))
					return config.WritePrivileged(path, data)
				},
				func(path string, mode os.FileMode) error {
					out, err := execpkg.RunPrivileged("/usr/bin/chmod", fmt.Sprintf("%04o", mode), path).CombinedOutput()
					if err != nil {
						return execpkg.WrapCmdErr(out, err)
					}
					return nil
				},
			); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}

			ch <- stepOutputMsg("Running systemctl daemon-reload...")
			if out, err := execpkg.RunPrivileged("/usr/bin/systemctl", "daemon-reload").CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			ch <- stepOutputMsg("Enabling ruddervirt-boot-recover.service...")
			if out, err := execpkg.RunPrivileged("/usr/bin/systemctl", "enable", "ruddervirt-boot-recover.service").CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			// The timer removes corpses (dead pods) after k3s or containerd
			// restarts that happen outside the time of the boot unit, which
			// exits after the CNI is ready. An example is a new setup run
			// that restarts k3s some minutes after boot.
			ch <- stepOutputMsg("Enabling ruddervirt-boot-recover.timer...")
			if out, err := execpkg.RunPrivileged("/usr/bin/systemctl", "enable", "ruddervirt-boot-recover.timer").CombinedOutput(); err != nil {
				ch <- stepDoneMsg{Label: label, Err: execpkg.WrapCmdErr(out, err)}
				return
			}

			ch <- stepOutputMsg(
				"boot recovery installed; watchdog and shutdown-grace take effect on the next reboot",
			)
			ch <- stepDoneMsg{Label: label}
		},
	},
	{
		Label: "Enabling and starting k3s",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Enabling and starting k3s"
			if err := execpkg.RunStreamed(ch, wrapStepOutput, "/usr/bin/systemctl", "enable", "k3s.service"); err != nil {
				ch <- stepDoneMsg{Label: label, Err: err}
				return
			}
			// A new run of install or update must apply a changed binary or
			// configuration. `enable --now` does nothing on a service that
			// is already running. Thus restart the service if it is active,
			// and start it if not.
			verb := "start"
			if execpkg.RunPrivileged("/usr/bin/systemctl", "is-active", "--quiet", "k3s.service").Run() == nil {
				verb = "restart"
			}
			ch <- stepDoneMsg{Label: label, Err: execpkg.RunStreamed(ch, wrapStepOutput, "/usr/bin/systemctl", verb, "k3s.service")}
		},
	},
	{
		Label: "Applying kube-ovn",
		Run:   applyKubeOvnStep,
		Plan:  planApplyKubeOvn,
	},
	{
		Label: "Preparing storage device",
		Run:   prepareStorageStep,
		Plan:  planStorageDevice,
	},
	{
		Label: "Applying manifests",
		Run:   prepareK3sStep,
		Plan:  planApplyManifests,
	},
	{
		Label: "Waiting for all services to become ready",
		Run:   waitForServicesReadyStep,
	},
}

// waitForServicesReadyStep is the last install step. The earlier steps only
// wait until their part is applied. For example, a Completed helm-install
// Job for aileron only means that the resources exist, not that the pods are
// rolled out. Without this step, "Install complete" can show while the
// Services summary of the home screen still shows rows as "not ready". The
// step blocks until each row (from fetchServiceStatuses in status_bridge.go)
// is ready.
func waitForServicesReadyStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Waiting for all services to become ready"
	ch <- stepOutputMsg(label + " (this can take a while)...")

	deadline := time.Now().Add(30 * time.Minute)
	for {
		statuses := fetchServiceStatuses(cfg)
		if allServicesReady(statuses) {
			ch <- stepDoneMsg{Label: label}
			return
		}
		if time.Now().After(deadline) {
			ch <- stepDoneMsg{Label: label, Err: fmt.Errorf("timed out waiting for: %s", notReadySummary(statuses))}
			return
		}
		if err := execpkg.SleepStep(5 * time.Second); err != nil {
			ch <- stepDoneMsg{Label: label, Err: err}
			return
		}
	}
}

// allServicesReady reports whether each row that fetchServiceStatuses
// returned is in its healthy end state: "running" for k3s, and "ready" for
// all others. An empty result (the configuration is not saved yet, or there
// is no usable sudo ticket) is never ready, because there is nothing to
// confirm yet.
func allServicesReady(statuses []status.ServiceStatus) bool {
	if len(statuses) == 0 {
		return false
	}
	for _, st := range statuses {
		if st.State != "running" && st.State != "ready" {
			return false
		}
	}
	return true
}

// notReadySummary formats the rows that were not ready when
// waitForServicesReadyStep stopped, for its timeout error message.
func notReadySummary(statuses []status.ServiceStatus) string {
	var notReady []string
	for _, st := range statuses {
		if st.State != "running" && st.State != "ready" {
			notReady = append(notReady, fmt.Sprintf("%s=%s", st.Name, st.State))
		}
	}
	return strings.Join(notReady, ", ")
}

// computeInstallPlanCmd shows a preview of installSteps for cfg and does not
// change the system state. It runs on its own goroutine (tea.Cmd), like
// checkForUpdateCmd, so a slow check cannot block the UI thread.
func computeInstallPlanCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		return installPlanMsg{lines: installsteps.ComputePlanLines(installSteps, cfg)}
	}
}
