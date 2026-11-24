// SPDX-License-Identifier: GPL-3.0-only

package secrets

import (
	"encoding/base64"
	"fmt"
	"os"
	"sort"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// SecretManifestYAML renders a `kind: Secret` object. It base64-encodes each
// value in data into the `data:` field, never into `stringData:`. Thus
// secret content with many lines, for example a Nebula config.yml, cannot
// break the YAML of the manifest. The keys are sorted, so the output is
// always the same. name and namespace are always package constants, never
// operator input.
func SecretManifestYAML(name, namespace string, data map[string][]byte) string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: v1\nkind: Secret\nmetadata:\n  name: %s\n  namespace: %s\ntype: Opaque\ndata:\n", name, namespace)
	for _, k := range keys {
		fmt.Fprintf(&b, "  %s: %s\n", k, base64.StdEncoding.EncodeToString(data[k]))
	}
	return b.String()
}

// ApplySecretManifest writes manifestYAML to a temporary file and applies it
// with `kubectl apply -f`. Then it removes the file, also after a failure.
// os.CreateTemp already sets mode 0600. The function sets 0600 again, as a
// second layer of protection.
//
// Do not send manifestYAML to ch. The manifest holds secrets. A change to
// this function must keep this rule. Output from exec.RunStreamed is safe,
// because `kubectl apply -f` prints only "secret/<name> created" and not the
// file content.
//
// wrap is the tea.Msg wrapper of the caller. This package has none of its
// own.
func ApplySecretManifest(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, kubectlBin, manifestYAML string) error {
	tmp, err := os.CreateTemp("", "ruddervirt-setup-secret-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(manifestYAML); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		return err
	}

	return exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", tmpPath)
}
