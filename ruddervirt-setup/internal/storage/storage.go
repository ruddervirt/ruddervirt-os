// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"fmt"
	"path/filepath"
	"strings"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/marker"
)

// storageMarkerPath records the storage engine that the disk is prepared for
// (see PrepareStorageDevice). After the file exists, Settings does not let
// the operator change the engine. A change formats a disk that can already
// hold VM data.
const storageMarkerPath = "/var/lib/ruddervirt/storage-engine.applied"

const (
	// longhornDataPath is where Longhorn keeps replica data as usual files.
	// Longhorn needs a mounted file system, not a raw device like Ceph.
	longhornDataPath  = "/var/lib/longhorn"
	longhornMountUnit = "/etc/systemd/system/var-lib-longhorn.mount"

	// OpenebsVGName and OpenebsThinPoolLV are the volume group and thin pool
	// for the StorageClass of the OpenEBS LVM LocalPV CSI driver.
	// manifests/openebs/base/storage-class.yaml uses this VG name. A thin
	// pool, not plain (thick) LVM, makes CSI snapshots practical at scale.
	//
	// The name of OpenebsThinPoolLV must be exactly "<volgroup>_thinpool".
	// The LVM-LocalPV driver uses an existing pool only with that name. With
	// any other name, the driver ignores this pool, which has 95% of the VG,
	// and makes its own very small pool. That pool fills up under real load.
	// The result is ext4 I/O errors, not a clear provisioning failure.
	OpenebsVGName     = "ruddervirt-vg"
	OpenebsThinPoolLV = OpenebsVGName + "_thinpool"
)

const (
	findmntBin  = "/usr/bin/findmnt"
	lsblkBin    = "/usr/bin/lsblk"
	blkidBin    = "/usr/sbin/blkid"
	mkfsExt4Bin = "/usr/sbin/mkfs.ext4"
	vgsBin      = "/usr/sbin/vgs"
	// LvsBin is exported for openebsVGCapacity in status.go.
	LvsBin      = "/usr/sbin/lvs"
	pvcreateBin = "/usr/sbin/pvcreate"
	vgcreateBin = "/usr/sbin/vgcreate"
	lvcreateBin = "/usr/sbin/lvcreate"
)

// bootDiskPartitionNumber is the partition for the remaining space on the
// boot disk. In the storage.disks section of server.bu, partition 4 is the
// 100 GB root, and partition 5 is the rest of the disk, with no format.
// Rook-Ceph finds it as a raw block device. Longhorn and OpenEBS need a
// preparation step (see PrepareStorageDevice).
const bootDiskPartitionNumber = "5"

// rootDiskDevice finds the whole-disk device (for example /dev/vda or
// /dev/nvme0n1) of the running system. It finds the mount source of
// /sysroot, which is the real ostree partition mount. Then lsblk gives the
// parent disk of that source. This works also under composefs and
// unified-core, where "/" is an overlay and not a plain bind mount.
//
// /dev/disk/by-id/coreos-boot-disk (which server.bu uses at Ignition time)
// is an alias that exists only at configuration time. The running system
// never has it as a symlink, so this code cannot read it. The live mount
// table works with or without by-id links. The by-id links also depend on
// the disk type. For example, virtio-blk disks have no serial number for
// udev to make a link from.
func rootDiskDevice() (string, error) {
	out, err := exec.RunPrivileged(findmntBin, "-n", "-o", "SOURCE", "/sysroot").Output()
	if err != nil {
		return "", fmt.Errorf("finding /sysroot's device: %w", err)
	}
	rootPart := strings.TrimSpace(string(out))
	if rootPart == "" {
		return "", fmt.Errorf("findmnt returned no source device for /sysroot")
	}

	out, err = exec.RunPrivileged(lsblkBin, "-no", "PKNAME", rootPart).Output()
	if err != nil {
		return "", fmt.Errorf("finding parent disk of %s: %w", rootPart, err)
	}
	pkname := strings.TrimSpace(string(out))
	if pkname == "" {
		return "", fmt.Errorf("lsblk returned no parent disk for %s", rootPart)
	}
	return "/dev/" + pkname, nil
}

// storagePartitionPath returns the device path of bootDiskPartitionNumber on
// the disk that the system booted from.
func storagePartitionPath() (string, error) {
	disk, err := rootDiskDevice()
	if err != nil {
		return "", fmt.Errorf("determining boot disk: %w", err)
	}
	return disk + partitionSuffix(disk) + bootDiskPartitionNumber, nil
}

// partitionSuffix returns "p" if the device name of disk ends in a digit
// (for example nvme0n1 or mmcblk0). The "p" separates the partition number
// from the last digit of the disk name. For other names (for example sda or
// vda), it returns "".
func partitionSuffix(disk string) string {
	base := filepath.Base(disk)
	if base == "" {
		return ""
	}
	last := base[len(base)-1]
	if last >= '0' && last <= '9' {
		return "p"
	}
	return ""
}

// EngineProbe tells how to find one storage engine on a live cluster. It has
// two values. The first is the CSIDriver that the operator of the engine
// registers. Each engine has a different CSIDriver, and that object
// provisions the volumes, so if it exists, the engine is fully installed.
// The second is the namespace that the workloads of the engine run in.
//
// These values are defined only here. applyStorageEngine in internal/k3s
// waits for them after it applies an engine, and DetectClusterEngine below
// reads them.
type EngineProbe struct {
	CSIDriver string
	Namespace string
}

// EngineProbes has exactly the engines that the storage.engine SettingField
// offers (see internal/config). If you add an engine there, add it here and
// to EngineProbeOrder below.
var EngineProbes = map[string]EngineProbe{
	"openebs":   {CSIDriver: "local.csi.openebs.io", Namespace: "openebs"},
	"longhorn":  {CSIDriver: "driver.longhorn.io", Namespace: "longhorn-system"},
	"rook-ceph": {CSIDriver: "rook-ceph.rbd.csi.ceph.com", Namespace: "rook-ceph"},
}

// EngineProbeOrder sets the order in which DetectClusterEngine looks for
// engines. Go uses a random order for map iteration. A cluster can have more
// than one CSIDriver, during a migration or after an engine was only partly
// removed. With a random order, that cluster reports a different engine on
// each run, and the same host gets a different accept or refuse decision.
var EngineProbeOrder = []string{"openebs", "longhorn", "rook-ceph"}

// MetalNodeLabel is the node label that the CSI node plugin of each storage
// engine selects. openebs and longhorn use nodeSelector, and rook-ceph uses
// nodeAffinity (see internal/manifests/manifests/*-helmchart.yaml).
//
// A node without the label joins the cluster and runs workloads with no
// problem. But it gets no CSI node plugin, so it can never hold VM storage.
// Nothing shows the problem, because the pods of the engine are Ready on all
// other nodes. k3s applies the label from the `node-label:` list in its
// configuration, but only when the node registers for the first time.
const (
	MetalNodeLabelKey   = "ruddervirt"
	MetalNodeLabelValue = "metal"
)

// DetectClusterEngine reports the storage engine that is already installed
// on the cluster. It looks for the CSIDriver of each engine. ok is false
// when it finds none. This is usual while the first node is still in
// bootstrap, because PrepareK3sStep applies the engine one step later. It is
// also false when kubectl cannot connect to a cluster. In those cases,
// callers use the configured engine, which is the earlier behavior.
//
// The function is for nodes that join a cluster. The engine applies to the
// full cluster, but PrepareStorageDevice formats the disk of this host for
// it. If the two are different, the disk cannot serve the cluster, and the
// readiness wait can never pass.
func DetectClusterEngine(kubectlBin string) (string, bool) {
	for _, engine := range EngineProbeOrder {
		if exec.RunPrivileged(kubectlBin, "get", "csidriver", EngineProbes[engine].CSIDriver).Run() == nil {
			return engine, true
		}
	}
	return "", false
}

// NodeIsStorageCapable reports whether nodeName has MetalNodeLabel. This
// tells whether the CSI node plugin of a storage engine can ever run on the
// node. ok is false when the code cannot read the node object, because the
// node did not register yet or no cluster is reachable. In that case,
// callers must not treat "no label" as a result.
func NodeIsStorageCapable(kubectlBin, nodeName string) (labelled bool, ok bool) {
	out, err := exec.RunPrivileged(kubectlBin, "get", "node", nodeName,
		"-o", "jsonpath={.metadata.labels."+MetalNodeLabelKey+"}").Output()
	if err != nil {
		return false, false
	}
	return strings.TrimSpace(string(out)) == MetalNodeLabelValue, true
}

// StorageEngineApplied reports whether the storage device is already
// prepared for an engine. The storage.engine settingField uses it to lock
// itself.
func StorageEngineApplied() bool {
	_, err := AppliedStorageEngine()
	return err == nil
}

// AppliedStorageEngine returns the engine name in storageMarkerPath. If the
// disk is not prepared for an engine, it returns an error.
func AppliedStorageEngine() (string, error) {
	return marker.Read(storageMarkerPath)
}

// markStorageEngineApplied records engine as the engine that the disk is
// prepared for. write is the privileged file-write function of the caller,
// because this package cannot use package main.
func markStorageEngineApplied(write func(path string, data []byte) error, engine string) error {
	return marker.Write(write, storageMarkerPath, engine)
}

// PrepareStorageDevice prepares storagePartitionPath for engine. It runs as
// its own install step, before the Helm chart of the engine is applied.
//
// It is the second half of the engine lock. Settings already blocks a change
// of engine after storageMarkerPath exists. This check also blocks a change
// in a configuration file that a person edited manually. wrap changes a
// progress line into the tea.Msg type of the caller. write is the privileged
// file-write function of the caller.
func PrepareStorageDevice(engine string, ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error) error {
	if applied, err := AppliedStorageEngine(); err == nil {
		if applied == engine {
			ch <- wrap(fmt.Sprintf("Storage device already prepared for %s", engine))
			return nil
		}
		return fmt.Errorf("the disk is already prepared for the %q storage engine. To use %q, reinstall the OS", applied, engine)
	}

	switch engine {
	case "rook-ceph":
		// Rook-Ceph finds the raw partition itself (see useAllDevices in
		// spec.set of manifests/rook-ceph-cluster-helmchart.yaml).
		ch <- wrap("Rook-Ceph uses the raw device. The device needs no preparation.")
	case "longhorn":
		device, err := storagePartitionPath()
		if err != nil {
			return err
		}
		if err := prepareLonghornDevice(ch, wrap, write, device); err != nil {
			return err
		}
	case "openebs":
		device, err := storagePartitionPath()
		if err != nil {
			return err
		}
		if err := prepareOpenEBSDevice(ch, wrap, device); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown storage engine %q", engine)
	}

	return markStorageEngineApplied(write, engine)
}

// prepareLonghornDevice formats device, if it has no file system, and mounts
// it at longhornDataPath.
func prepareLonghornDevice(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, device string) error {
	if exec.RunPrivileged(findmntBin, "--noheadings", longhornDataPath).Run() == nil {
		ch <- wrap(fmt.Sprintf("%s already mounted", longhornDataPath))
		return nil
	}

	// The exit code of blkid is not reliable here. It exits with 0 on a
	// device with no format, if it can read the partition table. -o value -s
	// TYPE limits the output to the file-system type, so empty output is the
	// real sign of "no file system".
	fsType, _ := exec.RunPrivileged(blkidBin, "-o", "value", "-s", "TYPE", device).Output()
	if strings.TrimSpace(string(fsType)) == "" {
		ch <- wrap(fmt.Sprintf("Formatting %s as ext4...", device))
		if err := exec.RunStreamed(ch, wrap, mkfsExt4Bin, "-F", device); err != nil {
			return err
		}
	} else {
		ch <- wrap(fmt.Sprintf("%s already has a filesystem, skipping mkfs", device))
	}

	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", longhornDataPath).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}

	unit := fmt.Sprintf(`[Unit]
Description=Longhorn data volume

[Mount]
What=%s
Where=%s
Type=ext4

[Install]
WantedBy=local-fs.target
`, device, longhornDataPath)
	if err := write(longhornMountUnit, []byte(unit)); err != nil {
		return err
	}

	if out, err := exec.RunPrivileged("/usr/bin/systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	ch <- wrap(fmt.Sprintf("Mounting %s...", longhornDataPath))
	return exec.RunStreamed(ch, wrap, "/usr/bin/systemctl", "enable", "--now", "var-lib-longhorn.mount")
}

// prepareOpenEBSDevice makes device into an LVM volume group with a thin
// pool. The LVM LocalPV CSI driver provisions volumes from it.
func prepareOpenEBSDevice(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, device string) error {
	if exec.RunPrivileged(vgsBin, "--noheadings", "-o", "vg_name", OpenebsVGName).Run() == nil {
		ch <- wrap(fmt.Sprintf("Volume group %s already exists", OpenebsVGName))
		return nil
	}

	ch <- wrap(fmt.Sprintf("Creating physical volume on %s...", device))
	if err := exec.RunStreamed(ch, wrap, pvcreateBin, "-f", device); err != nil {
		return err
	}
	ch <- wrap(fmt.Sprintf("Creating volume group %s...", OpenebsVGName))
	if err := exec.RunStreamed(ch, wrap, vgcreateBin, OpenebsVGName, device); err != nil {
		return err
	}
	ch <- wrap(fmt.Sprintf("Creating thin pool %s/%s...", OpenebsVGName, OpenebsThinPoolLV))
	return exec.RunStreamed(ch, wrap, lvcreateBin, "--type", "thin-pool", "-l", "95%VG", "-n", OpenebsThinPoolLV, OpenebsVGName)
}
