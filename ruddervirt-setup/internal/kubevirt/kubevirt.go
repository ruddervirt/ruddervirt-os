// SPDX-License-Identifier: GPL-3.0-only

// Package kubevirt holds the logic for KubeVirt and CDI: the manifest
// download, the marker files, and the check that the manifests define the
// required CRDs. The general version functions are in internal/versions.
package kubevirt

import (
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/marker"
)

// kubevirtManifestMarkerPath and cdiManifestMarkerPath record the KubeVirt
// and CDI versions that were last downloaded to /etc/ruddervirt/manifests/.
// DownloadKubeVirtCDIManifestsStep uses them to skip a download that is not
// necessary.
const (
	kubevirtManifestMarkerPath = "/var/lib/ruddervirt/kubevirt-manifest.applied"
	cdiManifestMarkerPath      = "/var/lib/ruddervirt/cdi-manifest.applied"
)

// kubevirtClusterMarkerPath and cdiClusterMarkerPath record the KubeVirt and
// CDI versions that kubectl last applied to the live cluster. The download
// markers above are different: they record only the files on disk. With
// these markers, internal/k3s.PrepareK3sStep can skip an apply of a version
// that is already applied. It also skips the Aileron restart that must
// follow a real apply.
const (
	kubevirtClusterMarkerPath = "/var/lib/ruddervirt/kubevirt-cr.applied"
	cdiClusterMarkerPath      = "/var/lib/ruddervirt/cdi-cr.applied"
)

// kubevirtCDIManifestFiles lists each file that
// DownloadKubeVirtCDIManifestsStep writes into manifestDir. The skip check
// uses the same list. Thus, if a person deletes a file, the step downloads
// again and does not trust an old marker.
var kubevirtCDIManifestFiles = []string{
	"kubevirt-operator.yaml",
	"kubevirt-cr.yaml",
	"cdi-operator.yaml",
	"cdi-cr.yaml",
}

// CDIInstallSpec gives the operator manifest that owns each required CRD,
// and the custom resource to apply after that CRD has the Established
// condition. It is exported for the post-CNI steps in internal/k3s, which
// apply each entry of CDIInstallSpecs in turn.
type CDIInstallSpec struct {
	DisplayName            string
	OperatorManifest       string
	CRDName                string
	CustomResourceManifest string
}

var CDIInstallSpecs = []CDIInstallSpec{
	{
		DisplayName:            "KubeVirt",
		OperatorManifest:       "kubevirt-operator.yaml",
		CRDName:                "kubevirts.kubevirt.io",
		CustomResourceManifest: "kubevirt-cr.yaml",
	},
	{
		DisplayName:            "CDI",
		OperatorManifest:       "cdi-operator.yaml",
		CRDName:                "cdis.cdi.kubevirt.io",
		CustomResourceManifest: "cdi-cr.yaml",
	},
}

func appliedKubeVirtManifestVersion() (string, error) {
	return marker.Read(kubevirtManifestMarkerPath)
}

func appliedCDIManifestVersion() (string, error) {
	return marker.Read(cdiManifestMarkerPath)
}

// markKubeVirtManifestApplied and markCDIManifestApplied write with write,
// the privileged file-write function of the caller
// (internal/config.WritePrivileged).
func markKubeVirtManifestApplied(write func(path string, data []byte) error, version string) error {
	return marker.Write(write, kubevirtManifestMarkerPath, version)
}

func markCDIManifestApplied(write func(path string, data []byte) error, version string) error {
	return marker.Write(write, cdiManifestMarkerPath, version)
}

// KubeVirtClusterApplySatisfied and CDIClusterApplySatisfied report whether
// kubectl already applied the KubeVirt or CDI operator and CR to the cluster
// at the desired version. They only compare the marker version, like the
// download check in kubevirtCDIManifestsSatisfied. They do not look for
// changes on the live cluster.
func KubeVirtClusterApplySatisfied(kubevirtVersion string) bool {
	v, err := marker.Read(kubevirtClusterMarkerPath)
	return err == nil && v == kubevirtVersion
}

func CDIClusterApplySatisfied(cdiVersion string) bool {
	v, err := marker.Read(cdiClusterMarkerPath)
	return err == nil && v == cdiVersion
}

// MarkKubeVirtClusterApplied and MarkCDIClusterApplied record that kubectl
// applied version to the cluster with success. They are exported for
// internal/k3s.PrepareK3sStep, which runs the kubectl apply calls.
func MarkKubeVirtClusterApplied(write func(path string, data []byte) error, version string) error {
	return marker.Write(write, kubevirtClusterMarkerPath, version)
}

func MarkCDIClusterApplied(write func(path string, data []byte) error, version string) error {
	return marker.Write(write, cdiClusterMarkerPath, version)
}

// kubevirtCDIManifestsPresent reports whether each file in
// kubevirtCDIManifestFiles still exists under manifestDir.
func kubevirtCDIManifestsPresent(manifestDir string) bool {
	for _, name := range kubevirtCDIManifestFiles {
		if _, err := os.Stat(manifestDir + name); err != nil {
			return false
		}
	}
	return true
}

// manifestDefinesCRD makes sure that an upstream operator manifest still
// contains the CRD that the TUI expects it to install. The layout of release
// files can change. It is safer to reject an unexpected manifest here than
// to mark the download as complete and fail later, when the custom resource
// is applied.
func manifestDefinesCRD(path, crdName string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	for {
		var document struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := decoder.Decode(&document); err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil
			}
			return false, err
		}
		if document.Kind == "CustomResourceDefinition" && document.Metadata.Name == crdName {
			return true, nil
		}
	}
}

// kubevirtCDIManifestsSatisfied is the check that the skip logic of
// DownloadKubeVirtCDIManifestsStep and PlanKubeVirtCDIDownload use. The
// version markers must match the desired versions, and the manifest files
// must still exist.
func kubevirtCDIManifestsSatisfied(manifestDir, kubevirtVersion, cdiVersion string) bool {
	kv, err := appliedKubeVirtManifestVersion()
	if err != nil || kv != kubevirtVersion {
		return false
	}
	cdi, err := appliedCDIManifestVersion()
	if err != nil || cdi != cdiVersion {
		return false
	}
	return kubevirtCDIManifestsPresent(manifestDir)
}

// PlanKubeVirtCDIDownload shows a preview of
// DownloadKubeVirtCDIManifestsStep. kubevirtVersion and cdiVersion are
// already resolved (the configured value or the default).
func PlanKubeVirtCDIDownload(kubevirtVersion, cdiVersion string) string {
	const manifestDir = "/etc/ruddervirt/manifests/"
	if kubevirtCDIManifestsSatisfied(manifestDir, kubevirtVersion, cdiVersion) {
		return fmt.Sprintf("skip - KubeVirt %s / CDI %s manifests already present", kubevirtVersion, cdiVersion)
	}
	return fmt.Sprintf("will download KubeVirt %s / CDI %s manifests", kubevirtVersion, cdiVersion)
}

// DownloadKubeVirtCDIManifestsStep downloads the upstream KubeVirt and CDI
// manifests for the versions in Settings again. It replaces the files under
// /etc/ruddervirt/manifests/. If kubevirtCDIManifestsSatisfied reports that
// the desired versions are already there, the step does nothing.
//
// kubevirtVersion and cdiVersion are already resolved (the configured value
// or the default). ch, wrap, download, and write are the step-output channel
// and the privileged download and write functions of the caller
// (internal/config.WritePrivileged). This package cannot use package main.
func DownloadKubeVirtCDIManifestsStep(
	kubevirtVersion, cdiVersion string,
	ch chan<- exec.StepMsg,
	wrap func(line string) exec.StepMsg,
	download func(url, destPath string, mode os.FileMode) error,
	write func(path string, data []byte) error,
) error {
	const manifestDir = "/etc/ruddervirt/manifests/"

	if kubevirtCDIManifestsSatisfied(manifestDir, kubevirtVersion, cdiVersion) {
		ch <- wrap(fmt.Sprintf("KubeVirt %s / CDI %s manifests already present", kubevirtVersion, cdiVersion))
		return nil
	}

	downloads := []struct{ url, destName string }{
		{
			fmt.Sprintf("https://github.com/kubevirt/kubevirt/releases/download/%s/kubevirt-operator.yaml", kubevirtVersion),
			"kubevirt-operator.yaml",
		},
		{
			fmt.Sprintf("https://github.com/kubevirt/kubevirt/releases/download/%s/kubevirt-cr.yaml", kubevirtVersion),
			"kubevirt-cr.yaml",
		},
		{
			fmt.Sprintf("https://github.com/kubevirt/containerized-data-importer/releases/download/%s/cdi-operator.yaml", cdiVersion),
			"cdi-operator.yaml",
		},
		{
			fmt.Sprintf("https://github.com/kubevirt/containerized-data-importer/releases/download/%s/cdi-cr.yaml", cdiVersion),
			"cdi-cr.yaml",
		},
	}

	for _, d := range downloads {
		ch <- wrap(fmt.Sprintf("Downloading %s...", d.destName))
		if err := download(d.url, manifestDir+d.destName, 0644); err != nil {
			return err
		}
	}

	for _, component := range CDIInstallSpecs {
		found, err := manifestDefinesCRD(manifestDir+component.OperatorManifest, component.CRDName)
		if err != nil {
			return fmt.Errorf("validating %s: %w", component.OperatorManifest, err)
		}
		if !found {
			return fmt.Errorf("%s does not define required CRD %s", component.OperatorManifest, component.CRDName)
		}
	}

	// Mark the version as applied only after all files above are written. A
	// failure in the loop must never mark a partial download as "applied".
	if err := markKubeVirtManifestApplied(write, kubevirtVersion); err != nil {
		return err
	}
	if err := markCDIManifestApplied(write, cdiVersion); err != nil {
		return err
	}

	ch <- wrap("KubeVirt/CDI manifests downloaded successfully")
	return nil
}
