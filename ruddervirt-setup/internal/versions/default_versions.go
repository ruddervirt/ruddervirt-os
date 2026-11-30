// SPDX-License-Identifier: GPL-3.0-only

package versions

import (
	_ "embed"
	"fmt"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/k3s"
)

//go:embed default-versions.yaml
var defaultVersionsYAML []byte

// defaultVersionsFile is the shape of default-versions.yaml. Each value is
// the version that a new install uses for that component. To change a
// default, edit the YAML file.
type defaultVersionsFile struct {
	K3s        string `yaml:"k3s"`
	Aileron    string `yaml:"aileron"`
	KubeVirt   string `yaml:"kubevirt"`
	CDI        string `yaml:"cdi"`
	Stabilizer string `yaml:"stabilizer"`
	KubeOVN    string `yaml:"kubeovn"`
	Multus     string `yaml:"multus"`
}

// The Default*Version variables get their values from default-versions.yaml
// in init below. They are exported because other packages use them when a
// Config field is not set. These packages are package main (k3s_bridge.go,
// kubevirt_bridge.go, app.go), internal/config, and internal/stabilizer.
var (
	DefaultK3sVersion        string
	DefaultAileronVersion    string
	DefaultKubeVirtVersion   string
	DefaultCDIVersion        string
	DefaultStabilizerVersion string
	DefaultKubeOVNVersion    string
	DefaultMultusVersion     string
)

func init() {
	// The file is compiled in, so a parse failure is a build bug. Panic so
	// that no default version is empty.
	var dv defaultVersionsFile
	if err := yaml.Unmarshal(defaultVersionsYAML, &dv); err != nil {
		panic(fmt.Sprintf("ruddervirt-setup/internal/versions/default-versions.yaml failed to parse: %v", err))
	}

	if _, ok := k3s.ParseK3sVersion(dv.K3s); !ok {
		panic(fmt.Sprintf("ruddervirt-setup/internal/versions/default-versions.yaml: k3s version %q doesn't match vMAJOR.MINOR.PATCH[-rcN]+k3sBUILD", dv.K3s))
	}
	for _, v := range []struct{ name, value string }{
		{"aileron", dv.Aileron},
		{"stabilizer", dv.Stabilizer},
	} {
		if _, ok := ParseSemver(v.value); !ok {
			panic(fmt.Sprintf("ruddervirt-setup/internal/versions/default-versions.yaml: %s version %q doesn't match vMAJOR.MINOR.PATCH", v.name, v.value))
		}
	}
	// The component versions are chart versions from the stabilizer catalog,
	// for example "1.9.1+fix.1" or "4.3.204", so they use the grammar of
	// stabilizer.
	for _, v := range []struct{ name, value string }{
		{"kubevirt", dv.KubeVirt},
		{"cdi", dv.CDI},
		{"kubeovn", dv.KubeOVN},
		{"multus", dv.Multus},
	} {
		if _, ok := components.ParseVersion(v.value); !ok {
			panic(fmt.Sprintf("ruddervirt-setup/internal/versions/default-versions.yaml: %s version %q is not a chart version", v.name, v.value))
		}
	}

	DefaultK3sVersion = dv.K3s
	DefaultAileronVersion = dv.Aileron
	DefaultKubeVirtVersion = dv.KubeVirt
	DefaultCDIVersion = dv.CDI
	DefaultStabilizerVersion = dv.Stabilizer
	DefaultKubeOVNVersion = dv.KubeOVN
	DefaultMultusVersion = dv.Multus
}
