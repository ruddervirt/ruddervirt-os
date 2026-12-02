// SPDX-License-Identifier: GPL-3.0-only

package manifests

import (
	"errors"
	"os"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// Placeholder is one __TOKEN__ -> value replacement for RenderAndApply.
type Placeholder struct {
	Token string
	Value string
}

// RenderAndApply writes the embedded manifest to disk for the operator.
// Then it replaces the placeholders, writes the result to a temporary file,
// and runs kubectl apply on it. These callers use it with the same bytes:
// applyKubeOvn in internal/k3s, ApplyAileron in internal/aileron,
// applyStabilizer in internal/stabilizer, and ApplyMultus in
// internal/multus.
//
// The wait after the apply is not part of this function on purpose, because
// it is different for each caller. kube-ovn waits for live workload
// rollouts, not for a Job. multus does not wait. aileron and stabilizer wait
// for a helm-install Job (see internal/k3s.WaitForHelmInstallJob). That
// function cannot be here, because internal/k3s already imports this
// package.
//
// ch and wrap are the tea.Msg channel and wrapper of the caller. write is
// the privileged file-write function of the caller
// (internal/config.WritePrivileged). This package has none of its own.
// manifestFile is the relative path of the embedded manifest, which goes to
// WriteManifestFile. tempFilePrefix names the temporary file
// (os.CreateTemp(tempFilePrefix + "-*.yaml")). It is a parameter, because it
// cannot always come from manifestFile.
func RenderAndApply(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, manifestFile, tempFilePrefix string, placeholders []Placeholder) error {
	if err := WriteManifestFile(ch, wrap, write, manifestFile); err != nil {
		return err
	}
	// Render from the embedded bytes. They are the same bytes that
	// WriteManifestFile just wrote to disk, and a read from memory lets
	// unit tests run the callers without a file that root owns.
	data, err := manifestsFS.ReadFile("manifests/" + manifestFile)
	if err != nil {
		return err
	}
	return renderSubstituteApply(ch, wrap, kubectlBin, tempFilePrefix, data, placeholders)
}

// ErrAlreadyExists is the error of RenderAndCreate when the object already
// exists on the cluster.
var ErrAlreadyExists = errors.New("the object already exists")

// RenderAndCreate is RenderAndApply with kubectl create in place of kubectl
// apply. The component HelmCharts that stabilizer also changes use it:
// stabilizer can create the same HelmChart (an adoption) between the read
// of the caller and this call, and an apply would then change the object of
// stabilizer. A create fails instead, and the existing object wins. In that
// case RenderAndCreate returns ErrAlreadyExists, and the caller handles the
// HelmChart as an existing one.
func RenderAndCreate(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, manifestFile, tempFilePrefix string, placeholders []Placeholder) error {
	if err := WriteManifestFile(ch, wrap, write, manifestFile); err != nil {
		return err
	}
	data, err := manifestsFS.ReadFile("manifests/" + manifestFile)
	if err != nil {
		return err
	}
	return renderSubstituteRun(ch, wrap, kubectlBin, "create", tempFilePrefix, data, placeholders)
}

// renderSubstituteApply is the second half of RenderAndApply: the
// replacement, the temporary file, and the apply. It is a separate function
// so that unit tests can give it test template bytes.
func renderSubstituteApply(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, kubectlBin, tempFilePrefix string, data []byte, placeholders []Placeholder) error {
	return renderSubstituteRun(ch, wrap, kubectlBin, "apply", tempFilePrefix, data, placeholders)
}

// renderSubstituteRun does the replacement, writes the temporary file, and
// runs kubectl verb -f on it. verb is "apply" or "create". For "create", an
// AlreadyExists answer becomes ErrAlreadyExists.
func renderSubstituteRun(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, kubectlBin, verb, tempFilePrefix string, data []byte, placeholders []Placeholder) error {
	rendered := string(data)
	for _, p := range placeholders {
		rendered = strings.ReplaceAll(rendered, p.Token, p.Value)
	}

	tmp, err := os.CreateTemp("", tempFilePrefix+"-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(rendered); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	alreadyExists := false
	watch := func(line string) exec.StepMsg {
		if strings.Contains(line, "AlreadyExists") || strings.Contains(line, "already exists") {
			alreadyExists = true
		}
		return wrap(line)
	}
	err = exec.RunStreamed(ch, watch, kubectlBin, verb, "-f", tmpPath)
	if err != nil && verb == "create" && alreadyExists {
		return ErrAlreadyExists
	}
	return err
}
