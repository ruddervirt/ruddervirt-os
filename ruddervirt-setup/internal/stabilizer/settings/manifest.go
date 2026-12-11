// SPDX-License-Identifier: GPL-3.0-only

// Package settings implements `ruddervirt-setup settings`, a non-interactive
// CLI subcommand that main.go runs before the TUI starts. It reads and
// changes the configurable settings of stabilizer directly on the HelmChart
// resource, so the operator does not need to know helm or kubectl. The
// package also holds the parse and validation logic that the "Stabilizer
// Settings" screen of the TUI (stabilizer_settings_tui.go) uses.
package settings

import (
	_ "embed"
	"fmt"
	"math"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file, cli.go, and validate.go implement the shared CLI and TUI logic
// that the package doc comment above describes.
//
// stabilizer-settings.yaml (embedded below) is a copy of
// internal/settings/settings.yaml from the stabilizer repository.
// Maintainers update the copy by hand. That file defines each value that a
// user can set, and the Go handler of stabilizer and the cloud UI use the
// same file. The build does not download it. ruddervirt/stabilizer is a
// private repository (no anonymous access to the GitHub API or releases), so
// a `go build` here cannot get it. Instead, the copy is in this repository.
// Update it each time that the pinned stabilizer version
// (versions.DefaultStabilizerVersion in internal/versions) changes.
// default-versions.yaml uses the same pattern.
//
// Use this file for all settings. Do not put the list of settings in code
// anywhere else. There are 14 settings now, and there will be more. A list
// in code does not get the new settings, and then the writers (this tool,
// the cloud UI, and the Go handler of stabilizer) do not agree about which
// settings exist.

// ReleaseRestartWarning is the warning that the CLI and the TUI show before
// a change that restarts the stabilizer release. Both use this one constant
// so that the text stays the same.
const ReleaseRestartWarning = "This change restarts the full release: stabilizer, vncauthproxy, the\n" +
	"aileron operator, and the VNC gateway. The restart takes 30 to 90 seconds.\n" +
	"During that time, the consoles disconnect and the cloud UI cannot reach\n" +
	"the zone. Running VMs continue to run.\n"

//go:embed stabilizer-settings.yaml
var stabilizerSettingsYAML []byte

// StabilizerSettingType is one of the four value shapes of a setting. It is
// a copy of settings.Type of stabilizer.
type StabilizerSettingType string

const (
	StabilizerSettingBool     StabilizerSettingType = "bool"
	StabilizerSettingInt      StabilizerSettingType = "int"
	StabilizerSettingQuantity StabilizerSettingType = "quantity"
	// StabilizerSettingRatio is a decimal number such as 1.25. It goes into
	// spec.values as a JSON number, with at most StabilizerSettingRatioDecimals
	// digits after the decimal point.
	StabilizerSettingRatio StabilizerSettingType = "ratio"
)

// StabilizerSettingRatioDecimals is the most digits that a ratio can have
// after the decimal point. It is a copy of settings.RatioDecimals of
// stabilizer.
const StabilizerSettingRatioDecimals = 2

// StabilizerSettingDef is one entry from stabilizer-settings.yaml. The field
// names and shapes are exact copies of internal/settings.Setting of
// stabilizer. The header comment of internal/settings/settings.yaml in that
// repository explains each field. A short version is below.
//
// Unlimited and Default have the type `any` on purpose, not one Go type.
// Unlimited is an int (0) for int settings, a string ("") for quantity
// settings, and missing (nil) for settings that have no "no limit" value
// (the two watchdog timeouts). After yaml.Unmarshal, a YAML key that exists
// with a zero value still gives a field that is not nil. A key that is
// missing gives nil. Callers need this difference. "unlimited" is a choice
// that a setting offers or does not offer. It never means "not set".
//
// Min and Max are float64 because a ratio has decimal bounds (for example
// max: 1.5). For an int setting, init() makes sure that they are whole
// numbers.
type StabilizerSettingDef struct {
	Key       string                `yaml:"key"`
	Path      string                `yaml:"path"`
	Env       string                `yaml:"env"`
	Type      StabilizerSettingType `yaml:"type"`
	Min       float64               `yaml:"min"`
	Max       float64               `yaml:"max"`
	Unlimited any                   `yaml:"unlimited"`
	Default   any                   `yaml:"default"`
	Component string                `yaml:"component"`
	Summary   string                `yaml:"summary"`
	Detail    string                `yaml:"detail"`
}

// HasUnlimited reports whether d declares a value that means "no limit".
// This is different from d.Unlimited only being the zero value of Go. See
// the doc comment above.
func (d StabilizerSettingDef) HasUnlimited() bool {
	return d.Unlimited != nil
}

type stabilizerSettingsFile struct {
	Settings []StabilizerSettingDef `yaml:"settings"`
}

// init() fills StabilizerSettingDefs and stabilizerSettingDefsByKey one time
// from the embedded YAML. The init() in default_versions.go has the same
// role: the data is compiled in, parsed one time at startup, and causes a
// panic if it is not valid. A parse failure here means that the copied file
// is broken, which is a build bug. The program must fail immediately and not
// offer an empty settings command.
var (
	StabilizerSettingDefs      []StabilizerSettingDef
	stabilizerSettingDefsByKey map[string]StabilizerSettingDef
)

func init() {
	StabilizerSettingDefs, stabilizerSettingDefsByKey = parseStabilizerSettings(stabilizerSettingsYAML)
}

// parseStabilizerSettings parses and checks a settings manifest. It panics
// if the manifest is not valid. It is separate from init() so that the tests
// can give it a manifest that is not valid.
func parseStabilizerSettings(data []byte) ([]StabilizerSettingDef, map[string]StabilizerSettingDef) {
	var f stabilizerSettingsFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml failed to parse: %v", err))
	}
	if len(f.Settings) == 0 {
		panic("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml declares no settings")
	}

	byKey := make(map[string]StabilizerSettingDef, len(f.Settings))
	for _, d := range f.Settings {
		// These are the same checks that the init() in settings.go of
		// stabilizer applies. A copy that fails them does not agree with
		// what stabilizer and the cloud UI enforce, and nothing shows the
		// difference.
		if d.Key == "" || d.Path == "" || d.Env == "" || d.Component == "" || d.Summary == "" {
			panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q is missing a required field (key/path/env/component/summary)", d.Key))
		}
		if d.Component != "stabilizer" && d.Component != "aileron" {
			panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q has unknown component %q", d.Key, d.Component))
		}
		switch d.Type {
		case StabilizerSettingBool, StabilizerSettingQuantity:
		case StabilizerSettingInt:
			if d.Max <= d.Min {
				panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q has max <= min (%g <= %g)", d.Key, d.Max, d.Min))
			}
			if d.Min != math.Trunc(d.Min) || d.Max != math.Trunc(d.Max) {
				panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q is an int and needs whole-number min/max (got %g and %g)", d.Key, d.Min, d.Max))
			}
		case StabilizerSettingRatio:
			if d.Max <= d.Min {
				panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q has max <= min (%g <= %g)", d.Key, d.Max, d.Min))
			}
			// A ratio divides a declared resource, so it must be positive.
			if d.Min <= 0 {
				panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q is a ratio and needs min > 0 (got %g)", d.Key, d.Min))
			}
		default:
			panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: setting %q has unknown type %q", d.Key, d.Type))
		}
		if _, dup := byKey[d.Key]; dup {
			panic(fmt.Sprintf("ruddervirt-setup/internal/stabilizer/settings/stabilizer-settings.yaml: duplicate setting key %q", d.Key))
		}
		byKey[d.Key] = d
	}

	return f.Settings, byKey
}

// StabilizerSettingByKey finds a setting by its wire key (for example
// "build_max_cpu").
func StabilizerSettingByKey(key string) (StabilizerSettingDef, bool) {
	d, ok := stabilizerSettingDefsByKey[key]
	return d, ok
}

// pathSegments splits a dotted path from the settings manifest
// ("aileron.buildLimits.maxCPU") into its segments.
func pathSegments(path string) []string {
	return strings.Split(path, ".")
}

// GetByPath follows the dotted segments of path through values and returns
// the leaf value at the end. values is decoded from the spec.values JSON, so
// nested objects are map[string]any. ok is false if a segment is missing or
// is not a map[string]any, which means that the path does not exist in
// values. Callers must treat that as "no declared value, so the chart
// default applies", never as an error.
func GetByPath(values map[string]any, path string) (v any, ok bool) {
	cur := any(values)
	for _, seg := range pathSegments(path) {
		m, isMap := cur.(map[string]any)
		if !isMap {
			return nil, false
		}
		next, present := m[seg]
		if !present {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// mergeInto merges src deeply over dst. It goes into nested maps, so an
// override does not remove the keys next to it. It is an exact copy of
// mergeInto in internal/handler/upgrade.go of stabilizer. It combines
// spec.valuesContent (the base) with spec.values (which wins) into one
// effective view. See LoadStabilizerSettingsState (cli.go).
func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			existing, _ := dst[k].(map[string]any)
			if existing == nil {
				existing = map[string]any{}
			}
			mergeInto(existing, sub)
			dst[k] = existing
			continue
		}
		dst[k] = v
	}
}

// SetByPath writes value into dst at the dotted segments of path. It creates
// the map[string]any nodes between as necessary, and merges into nodes that
// already exist. Thus two settings with the same path prefix, for example
// aileron.buildLimits.maxCPU and aileron.buildLimits.maxMemory, both go into
// the same nested aileron.buildLimits map. One does not replace the other.
func SetByPath(dst map[string]any, path string, value any) {
	segs := pathSegments(path)
	cur := dst
	for _, seg := range segs[:len(segs)-1] {
		next, ok := cur[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
	cur[segs[len(segs)-1]] = value
}
