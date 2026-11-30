// SPDX-License-Identifier: GPL-3.0-only

package manifests

import (
	"embed"
	"fmt"

	"ruddervirt-setup/internal/exec"
)

// manifestsFS embeds the copy in this repository of each solution manifest
// that ruddervirt-setup applies
// (ruddervirt-setup/internal/manifests/manifests/). The build puts the files
// into the binary.
//
// Ignition does not write anything under /etc/ruddervirt/manifests (see
// server.bu). Ignition runs only one time, at first boot, so a one-time copy
// is old after a later release changes a manifest. Instead, the code writes
// each manifest from this embed immediately before it uses the file.
// WriteManifestFile writes one file, and WriteStorageManifests writes the
// files of one engine (see the callers in k3s.go and aileron.go). Thus a host
// that is already installed gets a changed manifest through a self-update.
//
//go:embed manifests
var manifestsFS embed.FS

// WriteManifestFile writes /etc/ruddervirt/manifests/<relPath> from the
// embedded copy of ruddervirt-setup/internal/manifests/manifests/<relPath>.
// It runs before a caller reads the file from disk (applyKubeOvn,
// applyAileron, and the static HelmChart files in prepareK3sStep).
//
// wrap changes a progress line into the tea.Msg type of the caller. write is
// the privileged file-write function of the caller
// (internal/config.WritePrivileged). This package has neither of its own.
func WriteManifestFile(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, relPath string) error {
	data, err := manifestsFS.ReadFile("manifests/" + relPath)
	if err != nil {
		return fmt.Errorf("writing %s: %w", relPath, err)
	}
	ch <- wrap(fmt.Sprintf("Writing %s...", relPath))
	return write("/etc/ruddervirt/manifests/"+relPath, data)
}

// StorageEngineManifests lists the HelmChart files of each storage engine,
// in apply order, relative to manifests/. The keys are the same as in
// internal/storage.EngineProbes.
var StorageEngineManifests = map[string][]string{
	"openebs":   {"openebs-helmchart.yaml"},
	"longhorn":  {"longhorn-helmchart.yaml"},
	"rook-ceph": {"rook-ceph-operator-helmchart.yaml", "rook-ceph-cluster-helmchart.yaml"},
}

// WriteStorageManifests writes the HelmChart files of engine
// (StorageEngineManifests) to /etc/ruddervirt/manifests from the embedded
// copy, before applyStorageEngine runs kubectl apply -f on them. It returns
// the paths on disk in apply order. For an engine that is not in
// StorageEngineManifests, it returns an error, sends nothing to ch, and does
// not call write. wrap and write are the same functions of the caller as in
// WriteManifestFile.
func WriteStorageManifests(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, engine string) ([]string, error) {
	files, ok := StorageEngineManifests[engine]
	if !ok {
		return nil, fmt.Errorf("unknown storage engine %q", engine)
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if err := WriteManifestFile(ch, wrap, write, f); err != nil {
			return nil, err
		}
		paths = append(paths, "/etc/ruddervirt/manifests/"+f)
	}
	return paths, nil
}
