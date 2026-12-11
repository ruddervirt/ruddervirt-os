// SPDX-License-Identifier: GPL-3.0-only

package settings

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	// This import has an alias, because LoadStabilizerSettingsState below
	// has a parameter with the name exec (a KubectlExecFunc). Without the
	// alias, that parameter hides this package in the function.
	execpkg "ruddervirt-setup/internal/exec"
)

// This file is the non-interactive `ruddervirt-setup settings` subcommand.
// main.go runs it before the TUI starts. An operator runs it over SSH, for
// example `ssh admin@host ruddervirt-setup settings --set build_max_cpu=16`.
// The `-c` branch of ruddervirt-shell.sh runs a given command directly and
// does not start the menu.
//
// It does not use sudo like the other kubectl calls of this package, on
// purpose. Only root can read the k3s kubeconfig at
// /etc/rancher/k3s/k3s.yaml. Thus an `admin` shell without elevation cannot
// reach the API server unless KUBECONFIG is exported or the shell runs as
// root. This is probably the most frequent failure here, so
// friendlyKubectlError names it and does not show the raw error text of
// kubectl.
//
// A settings change from the cloud UI goes through the Go handler of
// stabilizer (internal/handler/upgrade.go) before it gets to the cluster. A
// change from here writes directly to the HelmChart resource, and nothing
// else validates it. See ParseStabilizerSettingValue in validate.go, which
// is thus the only validator on this path.

// kubectlBinPath has the same value as the constant in status_bridge.go of
// package main. It is a copy, not an import, because each package defines
// its own kubectlBin constant. internal/aileron, internal/k3s, and
// internal/status do the same.
const kubectlBinPath = "/usr/local/bin/kubectl"

// stabilizerNamespace has the same value as
// internal/stabilizer.StabilizerNamespace. It is a plain copy, not an
// import, because internal/stabilizer/upgrade.go imports this package for
// StabilizerSettingsState. An import of internal/stabilizer here makes a
// cycle. kubectlBinPath above is a copy for a similar reason.
const stabilizerNamespace = "ruddervirt-system"

const (
	// defaultStabilizerHelmChartNamespace and defaultStabilizerHelmChartName
	// are the defaults of install.sh for the HelmChart resource that
	// installs stabilizer. --chart-namespace and the release name can change
	// them. Thus these values are only the fallback when the
	// HELM_CHART_NAMESPACE and HELM_CHART_NAME env vars of the running
	// Deployment are not available. install.sh writes those env vars into
	// spec.values.selfUpgrade for this reason.
	defaultStabilizerHelmChartNamespace = "kube-system"
	defaultStabilizerHelmChartName      = "stabilizer"

	// stabilizerAgentDeploymentName and stabilizerAgentContainerName are not
	// configurable. The identity of the HelmChart resource can change, but
	// the release always puts its agent Deployment at this name in
	// stabilizerNamespace (ruddervirt-system, see stabilizer.go in
	// internal/stabilizer).
	stabilizerAgentDeploymentName = "stabilizer"
	stabilizerAgentContainerName  = "stabilizer"

	settingsKubectlTimeout = 15 * time.Second
)

const settingsUsage = `Usage:
  ruddervirt-setup settings
      Report every stabilizer setting's applied and declared value.

  ruddervirt-setup settings --set key=value [--set key2=value2 ...] [-y|--yes]
      Change one or more settings. Prompts for confirmation first (skip
      with -y/--yes) - this restarts the whole stabilizer release.

  Use "unlimited" as a value for any setting that offers one, e.g.
      ruddervirt-setup settings --set build_max_cpu=unlimited
`

// stringSliceFlag collects each -set flag into a slice.
type stringSliceFlag []string

func (f *stringSliceFlag) String() string { return strings.Join(*f, ",") }
func (f *stringSliceFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// RunSettingsCLI is the entry point in main.go for `ruddervirt-setup
// settings ...`. It returns a process exit code.
func RunSettingsCLI(args []string) int {
	var setFlags stringSliceFlag
	fs := flag.NewFlagSet("settings", flag.ContinueOnError)
	fs.Var(&setFlags, "set", "change one setting: key=value (repeatable)")
	var yes bool
	fs.BoolVar(&yes, "yes", false, "skip the confirmation prompt")
	fs.BoolVar(&yes, "y", false, "shorthand for --yes")
	fs.Usage = func() { fmt.Fprint(os.Stderr, settingsUsage) }
	if err := fs.Parse(args); err != nil {
		return 2
	}

	state, err := LoadStabilizerSettingsState(settingsKubectl)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", friendlyKubectlError(err))
		return 1
	}

	if len(setFlags) == 0 {
		printStabilizerSettingsReport(os.Stdout, state)
		return 0
	}

	return applyStabilizerSettingsChanges(state, setFlags, yes)
}

// KubectlExecFunc runs one kubectl command and returns its raw combined
// output and an error. See the doc comment of LoadStabilizerSettingsState
// for the reason. It is exported, so the "Stabilizer Settings" screen of the
// TUI can give its own privileged function in the same way that
// settingsKubectl does.
type KubectlExecFunc func(args ...string) ([]byte, error)

// settingsKubectl runs kubectl without sudo. See the header comment of this
// file for the reason. It returns the raw combined output of kubectl with
// the error, so callers can read the output text (for example with
// isNotFoundOutput) before they decide how to show a failure.
func settingsKubectl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingsKubectlTimeout)
	defer cancel()
	return execpkg.DefaultRunner.CombinedOutput(ctx, kubectlBinPath, args...)
}

// isNotFoundOutput reports whether out looks like the "resource not found"
// error text of kubectl, and not like a different failure.
func isNotFoundOutput(out []byte) bool {
	lower := strings.ToLower(string(out))
	return strings.Contains(lower, "notfound") || strings.Contains(lower, "not found")
}

// friendlyKubectlError changes a kubectl connection or permission failure
// into specific help. The most frequent failure here is probably a shell
// without elevation that cannot read the k3s kubeconfig, which only root can
// read. Thus the function names that case, and does not show the raw error
// text of kubectl, which is often hard to understand.
func friendlyKubectlError(err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "permission denied"),
		strings.Contains(lower, "the connection to the server"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "unable to load"),
		strings.Contains(lower, "no configuration has been provided"):
		return fmt.Errorf("could not reach the Kubernetes API - try: export KUBECONFIG=/etc/rancher/k3s/k3s.yaml (or run as root)\n(%w)", err)
	}
	return err
}

// k8sDeploymentGetJSON holds only the fields of `kubectl get deploy -o json`
// that this package needs. This codebase uses small structs like this and
// not a client-go or apimachinery dependency. Other examples are k8sNodeList
// in k3s.go of internal/k3s and k8sSecretGetJSON in adopt.go of
// internal/stabilizer.
type k8sDeploymentGetJSON struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Name string `json:"name"`
					Env  []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

type k8sHelmChartGetJSON struct {
	Spec struct {
		Values map[string]any `json:"values"`
		// ValuesContent, Version, Chart, and ChartContent are for the
		// guarded chart-version upgrade flow (upgrade.go in
		// internal/stabilizer). See the effectiveValues merge in
		// LoadStabilizerSettingsState below for why the code must read
		// ValuesContent.
		ValuesContent string `json:"valuesContent"`
		Version       string `json:"version"`
		Chart         string `json:"chart"`
		ChartContent  string `json:"chartContent"`
	} `json:"spec"`
}

type k8sJobGetJSON struct {
	Status struct {
		Active int `json:"active"`
	} `json:"status"`
}

// StabilizerSettingsState holds all that printStabilizerSettingsReport and
// applyStabilizerSettingsChanges need. LoadStabilizerSettingsState collects
// it with exactly three kubectl reads.
type StabilizerSettingsState struct {
	// AppliedEnv holds each env var name and value with the SETTING_* prefix
	// (and HELM_CHART_*) in the running stabilizer container. It is the true
	// running state, because helm already resolved all the values precedence
	// to make it.
	AppliedEnv map[string]string
	// DeclaredValues is the effective values tree that helm-controller
	// resolves. It is spec.valuesContent (the user values of the last run,
	// which install.sh carries forward with no change), with spec.values
	// merged over it. spec.values wins. This copies effectiveValues and
	// mergeInto of stabilizer (internal/handler/upgrade.go). A comparison
	// with spec.values alone misses values that were only written into
	// valuesContent.
	//
	// If the path of a setting is missing from this tree, there is no
	// explicit value, and the chart default applies. It does not mean "off"
	// or zero. spec.set is never merged in, on purpose. See the doc comment
	// of buildUpgradePatch (upgrade.go in internal/stabilizer) for the
	// reason.
	DeclaredValues map[string]any

	HelmChartNamespace string
	HelmChartName      string

	// DeclaredVersion, DeclaredChart, and HasLocalChartContent are
	// spec.version, spec.chart, and spec.chartContent of the HelmChart
	// resource. The code reads them here, in the same kubectl call, because
	// upgrade.go in internal/stabilizer needs all three for the same checks
	// that the preflight of stabilizer (internal/handler/upgrade.go)
	// applies.
	DeclaredVersion      string
	DeclaredChart        string
	HasLocalChartContent bool

	// SelfUpgradeEnabled, AllowedChart, and AllowDowngrade are copies of the
	// SelfUpgradeConfig of the running agent. The code reads them from the
	// same Deployment env that this state already parses:
	// SELF_UPGRADE_ENABLED, SELF_UPGRADE_ALLOWED_CHART, and
	// SELF_UPGRADE_ALLOW_DOWNGRADE (see
	// chart/stabilizer/templates/deployment.yaml). Thus this tool on the
	// host applies exactly the same check that the agent applies to the same
	// request over NATS.
	SelfUpgradeEnabled bool
	AllowedChart       string
	AllowDowngrade     bool

	// AppliedChartVersion is CHART_VERSION: the chart version that renders
	// the running pod. DeclaredVersion is different: it is the version that
	// the HelmChart resource asks for now. The two are different while an
	// upgrade is running or after it failed.
	AppliedChartVersion string

	// JobActive is true when `kubectl get job helm-install-<name> -o
	// jsonpath='{.status.active}'` is not zero. This means that an upgrade
	// or another settings change is already running. A missing job is the
	// usual idle state, not this.
	JobActive bool

	// AileronDisabled is true when none of the SETTING_* env vars for the
	// aileron settings (buildLimits, grading, clone, and overcommit) exist.
	// When the aileron subchart is off, the `with` of helm skips those
	// template blocks. Thus there is nothing to report for them, and the
	// values are not real zeros.
	// aileron_ui_enabled is different. It is always rendered, because it
	// uses a `{{ and .Values.aileron.enabled ... }}` check and not `with`.
	AileronDisabled bool
}

// LoadStabilizerSettingsState collects all that is necessary to read or
// change settings. That is the rendered env of the agent Deployment (the
// applied state, and the real namespace and name of the HelmChart resource),
// the declared spec.values of the HelmChart resource, and whether a release
// operation is already running.
//
// exec sets how each kubectl call runs. Thus two callers share this parse
// logic. The CLI subcommand uses settingsKubectl, with no sudo on purpose
// (see the header comment of this file). The "Stabilizer Settings" screen of
// the TUI (stabilizer_settings_tui.go in package main) uses interactive sudo
// through exec.RunPrivileged, like each other kubectl call from the TUI.
func LoadStabilizerSettingsState(exec KubectlExecFunc) (*StabilizerSettingsState, error) {
	depOut, err := exec("-n", stabilizerNamespace, "get", "deploy", stabilizerAgentDeploymentName, "-o", "json")
	if err != nil {
		if isNotFoundOutput(depOut) {
			return nil, fmt.Errorf("stabilizer isn't installed on this cluster (no %s Deployment in %s) - run \"Adopt to ruddervirt.com\" (Settings -> Advanced) from the interactive menu first",
				stabilizerAgentDeploymentName, stabilizerNamespace)
		}
		return nil, execpkg.WrapCmdErr(depOut, err)
	}
	var dep k8sDeploymentGetJSON
	if err := json.Unmarshal(depOut, &dep); err != nil {
		return nil, fmt.Errorf("parsing %s deployment: %w", stabilizerAgentDeploymentName, err)
	}

	appliedEnv := map[string]string{}
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name != stabilizerAgentContainerName {
			continue
		}
		for _, e := range c.Env {
			appliedEnv[e.Name] = e.Value
		}
	}
	if len(appliedEnv) == 0 {
		return nil, fmt.Errorf("container %q not found in the %s Deployment", stabilizerAgentContainerName, stabilizerAgentDeploymentName)
	}

	helmChartNamespace := appliedEnv["HELM_CHART_NAMESPACE"]
	if helmChartNamespace == "" {
		helmChartNamespace = defaultStabilizerHelmChartNamespace
	}
	helmChartName := appliedEnv["HELM_CHART_NAME"]
	if helmChartName == "" {
		helmChartName = defaultStabilizerHelmChartName
	}

	valuesOut, err := exec("-n", helmChartNamespace, "get", "helmchart.helm.cattle.io", helmChartName, "-o", "json")
	if err != nil {
		if isNotFoundOutput(valuesOut) {
			return nil, fmt.Errorf("stabilizer HelmChart resource %s/%s not found", helmChartNamespace, helmChartName)
		}
		return nil, execpkg.WrapCmdErr(valuesOut, err)
	}
	var cr k8sHelmChartGetJSON
	if err := json.Unmarshal(valuesOut, &cr); err != nil {
		return nil, fmt.Errorf("parsing %s/%s HelmChart resource: %w", helmChartNamespace, helmChartName, err)
	}
	if cr.Spec.Values == nil {
		cr.Spec.Values = map[string]any{}
	}

	// effectiveValues: spec.valuesContent is the base, and spec.values is
	// merged over it. This is an exact copy of effectiveValues and mergeInto
	// (internal/handler/upgrade.go). Thus the settings report and the
	// image-pin check of the version upgrade both see a value that exists
	// only in valuesContent.
	effective := map[string]any{}
	if cr.Spec.ValuesContent != "" {
		var base map[string]any
		if err := yaml.Unmarshal([]byte(cr.Spec.ValuesContent), &base); err != nil {
			return nil, fmt.Errorf("parsing %s/%s HelmChart resource's spec.valuesContent as YAML: %w", helmChartNamespace, helmChartName, err)
		}
		mergeInto(effective, base)
	}
	mergeInto(effective, cr.Spec.Values)

	jobActive := false
	jobOut, jobErr := exec("-n", helmChartNamespace, "get", "job", "helm-install-"+helmChartName, "-o", "json")
	switch {
	case jobErr == nil:
		var job k8sJobGetJSON
		if err := json.Unmarshal(jobOut, &job); err == nil {
			jobActive = job.Status.Active > 0
		}
	case isNotFoundOutput(jobOut):
		// No install or upgrade job exists now. This is the usual idle
		// state.
	default:
		return nil, execpkg.WrapCmdErr(jobOut, jobErr)
	}

	aileronPresent := false
	for _, d := range StabilizerSettingDefs {
		if d.Component != "aileron" || d.Key == "aileron_ui_enabled" {
			continue
		}
		if _, ok := appliedEnv[d.Env]; ok {
			aileronPresent = true
			break
		}
	}

	return &StabilizerSettingsState{
		AppliedEnv:           appliedEnv,
		DeclaredValues:       effective,
		HelmChartNamespace:   helmChartNamespace,
		HelmChartName:        helmChartName,
		DeclaredVersion:      cr.Spec.Version,
		DeclaredChart:        cr.Spec.Chart,
		HasLocalChartContent: cr.Spec.ChartContent != "",
		SelfUpgradeEnabled:   appliedEnv["SELF_UPGRADE_ENABLED"] == "true",
		AllowedChart:         appliedEnv["SELF_UPGRADE_ALLOWED_CHART"],
		AllowDowngrade:       appliedEnv["SELF_UPGRADE_ALLOW_DOWNGRADE"] == "true",
		AppliedChartVersion:  appliedEnv["CHART_VERSION"],
		JobActive:            jobActive,
		AileronDisabled:      !aileronPresent,
	}, nil
}

// printStabilizerSettingsReport renders the applied and declared state of
// each setting as a table. Each entry in StabilizerSettingDefs gets a row
// here. This is what "drive the full tool from the manifest" means in
// practice.
func printStabilizerSettingsReport(w io.Writer, state *StabilizerSettingsState) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tAPPLIED\tSTATUS\tSUMMARY")
	for _, d := range StabilizerSettingDefs {
		if d.Component == "aileron" && d.Key != "aileron_ui_enabled" && state.AileronDisabled {
			fmt.Fprintf(tw, "%s\t-\taileron subchart disabled - nothing to report\t%s\n", d.Key, d.Summary)
			continue
		}

		appliedRaw, present := state.AppliedEnv[d.Env]
		if !present {
			fmt.Fprintf(tw, "%s\t?\tno data - this stabilizer may be newer than ruddervirt-setup's vendored settings list\t%s\n", d.Key, d.Summary)
			continue
		}
		applied, aerr := ParseStabilizerSettingValue(d, appliedRaw)
		if aerr != nil {
			fmt.Fprintf(tw, "%s\t%s\tunparseable applied value\t%s\n", d.Key, appliedRaw, d.Summary)
			continue
		}

		status := "settled (chart default)"
		if declRaw, ok := GetByPath(state.DeclaredValues, d.Path); ok {
			declared, cok := CoerceJSONValue(d, declRaw)
			switch {
			case !cok:
				status = "declared value doesn't parse - check the HelmChart resource"
			case StabilizerSettingValuesEqual(d, applied, declared):
				status = "settled"
			default:
				status = fmt.Sprintf("rollout pending -> %s", FormatStabilizerSettingValue(d, declared))
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", d.Key, FormatStabilizerSettingValue(d, applied), status, d.Summary)
	}
	tw.Flush()

	if state.JobActive {
		fmt.Fprintf(w, "\nNote: a stabilizer release operation is in progress (helm-install-%s job is active) - watch it with:\n  kubectl -n %s get job helm-install-%s -w\n",
			state.HelmChartName, state.HelmChartNamespace, state.HelmChartName)
	}

	if unknown := unknownAppliedSettingEnvVars(state.AppliedEnv); len(unknown) > 0 {
		fmt.Fprintf(w, "\nNote: the running stabilizer reports settings this ruddervirt-setup build doesn't know about (%s) - it's likely newer than this tool's vendored settings list. Update ruddervirt-setup to see/change them.\n",
			strings.Join(unknown, ", "))
	}
}

// unknownAppliedSettingEnvVars returns each env var name with the SETTING_*
// prefix in appliedEnv that no entry in StabilizerSettingDefs declares as
// its Env. This means that the installed stabilizer supports a setting that
// is newer than this copied manifest. The result is sorted, so the output is
// always the same.
func unknownAppliedSettingEnvVars(appliedEnv map[string]string) []string {
	known := make(map[string]bool, len(StabilizerSettingDefs))
	for _, d := range StabilizerSettingDefs {
		known[d.Env] = true
	}
	var unknown []string
	for name := range appliedEnv {
		if strings.HasPrefix(name, "SETTING_") && !known[name] {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// stabilizerSettingChange is one validated --set request with its effective
// current value. That value is the declared value if there is one, and the
// applied value if not (see applyStabilizerSettingsChanges). The check that
// skips writes with no change uses it, and the confirm screen shows it as
// "before -> after".
type stabilizerSettingChange struct {
	def     StabilizerSettingDef
	value   any
	current any // nil if really unknown (could not be read or parsed)
}

// EffectiveCurrentValue returns the value to compare a change request with.
// That is the value that is already declared on the HelmChart resource, if
// there is one, also if its rollout is not complete. If not, it is the value
// that is applied now. This copies resolveSettings of stabilizer
// (internal/handler/upgrade.go). Thus a second identical --set during a
// rollout is also treated as a change with no effect.
func EffectiveCurrentValue(state *StabilizerSettingsState, d StabilizerSettingDef) any {
	if declRaw, ok := GetByPath(state.DeclaredValues, d.Path); ok {
		if c, ok := CoerceJSONValue(d, declRaw); ok {
			return c
		}
	}
	if appliedRaw, ok := state.AppliedEnv[d.Env]; ok {
		if a, err := ParseStabilizerSettingValue(d, appliedRaw); err == nil {
			return a
		}
	}
	return nil
}

// applyStabilizerSettingsChanges validates each --set request locally,
// because nothing later checks it (see the header comment of this file). It
// skips each request that changes nothing. It stops if a release operation
// is already running. It explains that the full release restarts, asks for
// confirmation, and then writes one JSON merge patch with each changed leaf
// under spec.values.
func applyStabilizerSettingsChanges(state *StabilizerSettingsState, setArgs []string, skipConfirm bool) int {
	var changes []stabilizerSettingChange
	var errs []string

	for _, kv := range setArgs {
		key, raw, ok := strings.Cut(kv, "=")
		if !ok {
			errs = append(errs, fmt.Sprintf("invalid --set %q: expected key=value", kv))
			continue
		}
		def, ok := StabilizerSettingByKey(key)
		if !ok {
			if strings.Contains(strings.ToLower(key), "version") {
				// This tool does not change the chart version, on purpose. A
				// version change has checks (semver validation, the
				// downgrade policy, the refusal of cross-major changes, and
				// the detection of old image pins) that this tool must not
				// copy or skip. Point to install.sh and not only "unknown
				// setting".
				errs = append(errs, fmt.Sprintf(
					"%s: chart version changes aren't done here - use install.sh on the box, e.g.:\n"+
						"  ./install.sh --version <v> --zone <zone> --namespace %s --chart-namespace %s",
					key, stabilizerNamespace, state.HelmChartNamespace))
				continue
			}
			errs = append(errs, fmt.Sprintf("unknown setting %q", key))
			continue
		}
		if def.Component == "aileron" && def.Key != "aileron_ui_enabled" && state.AileronDisabled {
			errs = append(errs, fmt.Sprintf("%s: the aileron subchart is disabled - enable it before changing its settings", key))
			continue
		}
		if _, present := state.AppliedEnv[def.Env]; !present {
			// The running stabilizer does not render this setting, so the
			// chart does not read the value. A write would have no effect,
			// and the pruner of stabilizer can remove it later as
			// undeclared. The TUI refuses the same case.
			errs = append(errs, fmt.Sprintf("%s: no data (newer stabilizer?) - the running stabilizer does not report this setting, so this tool cannot change it", key))
			continue
		}
		value, verr := ParseStabilizerSettingValue(def, raw)
		if verr != nil {
			errs = append(errs, verr.Error())
			continue
		}
		changes = append(changes, stabilizerSettingChange{
			def:     def,
			value:   value,
			current: EffectiveCurrentValue(state, def),
		})
	}

	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "Error:", e)
		}
		return 1
	}

	var toApply []stabilizerSettingChange
	for _, c := range changes {
		if c.current != nil && StabilizerSettingValuesEqual(c.def, c.value, c.current) {
			fmt.Printf("%s is already %s - skipping (no rollout)\n", c.def.Key, FormatStabilizerSettingValue(c.def, c.value))
			continue
		}
		toApply = append(toApply, c)
	}
	if len(toApply) == 0 {
		fmt.Println("Nothing to change.")
		return 0
	}

	// This refusal comes after the check that skips requests with no effect.
	// A request with no effect can "apply" during a rollout, because it
	// writes nothing. Each request that changes spec.values stops while a
	// release operation is running. Thus the two writers (this tool and the
	// cloud UI) never conflict.
	if state.JobActive {
		fmt.Fprintf(os.Stderr, "Error: a stabilizer release operation is already running (job helm-install-%s). This command did not start another. Wait until it finishes, then try again.\n", state.HelmChartName)
		return 1
	}

	fmt.Println("This will change:")
	for _, c := range toApply {
		curDisplay := "(not set - chart default)"
		if c.current != nil {
			curDisplay = FormatStabilizerSettingValue(c.def, c.current)
		}
		fmt.Printf("  %-32s %s -> %s\n", c.def.Key, curDisplay, FormatStabilizerSettingValue(c.def, c.value))
	}
	fmt.Println()
	fmt.Print(ReleaseRestartWarning)
	fmt.Println()

	if !skipConfirm {
		fmt.Print(`Type "yes" to proceed, or anything else to abort: `)
		reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !strings.EqualFold(strings.TrimSpace(reply), "yes") {
			fmt.Println("Aborted; nothing was changed.")
			return 1
		}
	}

	patch := map[string]any{}
	for _, c := range toApply {
		SetByPath(patch, c.def.Path, c.value)
	}
	patchJSON, err := json.Marshal(map[string]any{"spec": map[string]any{"values": patch}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error building patch:", err)
		return 1
	}

	out, err := settingsKubectl("-n", state.HelmChartNamespace, "patch", "helmchart.helm.cattle.io", state.HelmChartName,
		"--type=merge", "-p", string(patchJSON))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", friendlyKubectlError(execpkg.WrapCmdErr(out, err)))
		return 1
	}

	fmt.Println("Applied. Watch the rollout with:")
	fmt.Printf("  kubectl -n %s get job helm-install-%s -w\n", state.HelmChartNamespace, state.HelmChartName)
	fmt.Println(`Re-run "ruddervirt-setup settings" in about a minute to confirm the applied state caught up.`)
	return 0
}
