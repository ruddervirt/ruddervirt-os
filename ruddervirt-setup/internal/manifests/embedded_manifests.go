// SPDX-License-Identifier: GPL-3.0-only

package manifests

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"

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
// tree of one engine (see the callers in k3s.go and aileron.go). Thus a host
// that is already installed gets a changed manifest through a self-update.
//
//go:embed manifests
var manifestsFS embed.FS

// WriteManifestFile writes /etc/ruddervirt/manifests/<relPath> from the
// embedded copy of ruddervirt-setup/internal/manifests/manifests/<relPath>.
// It runs before a caller reads the file from disk (applyKubeOvn,
// applyAileron, and the static kubectl apply -f manifests in
// prepareK3sStep).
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

// WriteStorageManifests writes /etc/ruddervirt/manifests/<engine> from the
// embedded copy, before kubectl apply -k in applyStorageEngine reads it from
// disk. engine must be one of the storage engine directories under
// manifests/ ("openebs", "longhorn", "rook-ceph"). For any other value, it
// returns an error, sends nothing to ch, and does not call write.
// applyStorageEngine does the same for an "unknown storage engine". wrap and
// write are the same functions of the caller as in WriteManifestFile.
func WriteStorageManifests(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, engine string) error {
	srcRoot := "manifests/" + engine
	if _, err := fs.Stat(manifestsFS, srcRoot); err != nil {
		return fmt.Errorf("unknown storage engine %q", engine)
	}

	ch <- wrap(fmt.Sprintf("Writing %s manifests...", engine))
	return fs.WalkDir(manifestsFS, srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := manifestsFS.ReadFile(path)
		if err != nil {
			return err
		}
		// Remove the "manifests/" go:embed prefix, so that the files go to
		// /etc/ruddervirt/manifests/<engine>/... applyGenericStorageEngine
		// and applyRookCeph run kubectl apply -k on that path.
		rel := strings.TrimPrefix(path, "manifests/")
		return write("/etc/ruddervirt/manifests/"+rel, data)
	})
}
