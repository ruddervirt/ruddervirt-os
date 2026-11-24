// SPDX-License-Identifier: GPL-3.0-only

// Package stabilizer holds the business logic of the "Adopt to
// ruddervirt.com" wizard. It applies the stabilizer HelmChart, gets and
// validates a Nebula mesh configuration, changes the Helm ownership one time
// (adopt.go, a port of adopt-aileron.sh), and holds the guarded
// chart-version upgrade logic (upgrade.go). stabilizer_bridge.go in package
// main connects the functions of this package, which use no tea.Cmd, to
// AdoptSteps, SetPendingSecrets, and the other entry points.
package stabilizer

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/manifests"
	"ruddervirt-setup/internal/secrets"
	"ruddervirt-setup/internal/versions"
)

// kubectlBinPath has the same value as the constant in status_bridge.go of
// package main. It is a copy, not an import, because each package defines
// its own kubectlBin constant. internal/aileron, internal/k3s,
// internal/status, and internal/stabilizer/settings do the same.
const kubectlBinPath = "/usr/local/bin/kubectl"

// wrapStepOutput changes a log line into installsteps.StepOutputMsg. It is a
// local copy of wrapStepOutput in exec_bridge.go of package main, because
// AdoptSteps, applyStabilizer, and adopt.go make their own pipeline.
func wrapStepOutput(l string) installsteps.StepMsg { return installsteps.StepOutputMsg(l) }

const (
	// StabilizerNamespace is the targetNamespace of
	// stabilizer-helmchart.yaml. applyAileron (internal/aileron) installs
	// Aileron into the same namespace.
	StabilizerNamespace = "ruddervirt-system"
	// stabilizerHelmReleaseName is the same as stabilizerHelmChartName
	// (internal/aileron). The HelmChart CR that applyStabilizer below
	// creates has this name. It is also the release name that
	// adoptAileronStep gives the ownership to.
	stabilizerHelmReleaseName = "stabilizer"
	// standaloneAileronReleaseName is the release that adoptAileronStep
	// looks for and retires. applyAileron (internal/aileron) of
	// ruddervirt-setup creates a release with exactly this name on each new
	// install.
	standaloneAileronReleaseName = "aileron"
	// NatsAuthSecretName and NebulaSecretName are the two Secrets that
	// natsAuthSecretManifest and nebulaSecretManifest below make. They are
	// exported, because the summary text of the confirm screen uses them
	// directly.
	NatsAuthSecretName = "stabilizer-nats-auth"
	NebulaSecretName   = "stabilizer-nebula"

	// DefaultStabilizerNatsURL is the shared NATS bus that each zone
	// connects to. It is fixed, and the operator cannot edit it. Rudder Virt
	// gives this value for each adoption, so the wizard does not ask for it.
	DefaultStabilizerNatsURL = "nats://172.16.100.40:4222,nats://172.16.100.41:4222,nats://172.16.100.42:4222"
)

// VncIngressHost is the vncAuthProxy Ingress host for zone. The chart has no
// default, and the install stops without a value (`required` in
// templates/vncauthproxy.yaml).
//
// It is necessary also for zones that have no public address and use the
// ruddervirt.com tunnel. The tunnel proxy of the hub sends traffic over the
// Nebula mesh to the meshIngress relay with Host <zone>.vm.ruddervirt.com.
// That Ingress rule sends the traffic to vncauthproxy. The install.sh --zone
// of the stabilizer repository makes the value in the same way.
func VncIngressHost(zone string) string {
	return zone + ".vm.ruddervirt.com"
}

// applyStabilizer puts values into the placeholders of
// manifests/stabilizer-helmchart.yaml and applies the HelmChart object that
// results. Then it waits until the install Job, which the controller creates
// asynchronously, completes. It uses internal/manifests.RenderAndApply and
// internal/k3s.WaitForHelmInstallJob, with the same shape as ApplyAileron in
// internal/aileron. The k3s helm-controller installs the chart as a Job in
// the cluster. This code never runs a helm binary.
func applyStabilizer(ch chan<- installsteps.StepMsg, kubectlBin, version, zone, natsURL string) error {
	const jobNamespace = "kube-system"
	const jobName = "job/helm-install-stabilizer"

	chartVersion := strings.TrimPrefix(version, "v")

	if err := manifests.RenderAndApply(ch, wrapStepOutput, config.WritePrivileged, kubectlBin, "stabilizer-helmchart.yaml", "stabilizer-helmchart", []manifests.Placeholder{
		{Token: "__STABILIZER_VERSION__", Value: chartVersion},
		{Token: "__STABILIZER_ZONE__", Value: zone},
		{Token: "__NATS_URL__", Value: natsURL},
		{Token: "__VNC_INGRESS_HOST__", Value: VncIngressHost(zone)},
	}); err != nil {
		return err
	}

	return k3s.WaitForHelmInstallJob(ch, wrapStepOutput, kubectlBin, jobNamespace, jobName, "stabilizer")
}

// StandaloneAileronReleasePresent reports whether a live Helm release with
// the name standaloneAileronReleaseName exists in StabilizerNamespace. The
// plan summary of the confirm screen uses it. It is different from
// aileron.StabilizerChartPresent, which looks for a "stabilizer" HelmChart
// CR. This function looks for an "aileron" Helm release Secret, which
// adoptAileronStep (adopt.go) adopts.
func StandaloneAileronReleasePresent(kubectlBin string) bool {
	_, ok, err := findDeployedHelmReleaseSecret(kubectlBin, StabilizerNamespace, standaloneAileronReleaseName)
	return err == nil && ok
}

// nebulaFetchTimeout is the time limit for the URL branch of
// ResolveNebulaConfig. It is long enough for a slow link to a private CA
// host. It is short enough that a wrong or unreachable URL does not stop the
// TUI.
const nebulaFetchTimeout = 15 * time.Second

// ResolveNebulaConfig accepts a local file path or an http(s):// URL and
// returns the raw content. It reads the local file, or sends an HTTP GET
// with a time limit. A status that is not 2xx, and each network or read
// error, makes the validation fail. It never makes a secret that is empty or
// wrong. The Nebula mesh identity must come from outside, and this code
// cannot make one. Thus a fetch failure must stop the flow.
func ResolveNebulaConfig(pathOrURL string) (string, error) {
	pathOrURL = strings.TrimSpace(pathOrURL)
	if strings.HasPrefix(pathOrURL, "http://") || strings.HasPrefix(pathOrURL, "https://") {
		client := &http.Client{Timeout: nebulaFetchTimeout}
		resp, err := client.Get(pathOrURL)
		if err != nil {
			return "", fmt.Errorf("fetching %s: %w", pathOrURL, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("fetching %s: unexpected status %s", pathOrURL, resp.Status)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", fmt.Errorf("reading response from %s: %w", pathOrURL, err)
		}
		return string(body), nil
	}
	data, err := os.ReadFile(pathOrURL)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", pathOrURL, err)
	}
	return string(data), nil
}

// nebulaPKI is the shape that ValidateNebulaConfig looks for in a plain
// Nebula configuration: the "ca", "cert", and "key" leaves under a top-level
// "pki:" map. This is the documented shape of the stabilizer-nebula Secret:
// one complete Nebula configuration with the PEM material inline.
type nebulaPKI struct {
	CA   string `yaml:"ca"`
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// k8sSecretManifestShape is the small shape that ExtractNebulaConfig uses to
// decide if content is a full Kubernetes Secret manifest or a plain Nebula
// configuration file. The provisioning process of Rudder Virt gives a full
// Secret manifest.
type k8sSecretManifestShape struct {
	Kind       string            `yaml:"kind"`
	Data       map[string]string `yaml:"data"`
	StringData map[string]string `yaml:"stringData"`
}

// ExtractNebulaConfig accepts the two shapes that an operator can get. In
// both cases, it returns the plain Nebula configuration text (the text with
// a top-level "pki:" key):
//
//   - A full `kind: Secret` manifest. The provisioning of Rudder Virt makes
//     this shape, for example with `kubectl create secret generic
//     stabilizer-nebula --from-file=config.yml=<tenant>.yml -o yaml
//     --dry-run=client`. The real configuration is base64-encoded under
//     data["config.yml"], or plain under stringData["config.yml"], one
//     level below the top of the Secret.
//   - A plain Nebula configuration (a "pki: ..." document). The function
//     returns it with no change.
//
// If the content is a Secret with no "config.yml" entry, the function uses
// the one data or stringData entry, if there is exactly one. It returns an
// error only if there is more than one entry or none.
func ExtractNebulaConfig(content string) (string, error) {
	var secret k8sSecretManifestShape
	if err := yaml.Unmarshal([]byte(content), &secret); err != nil || secret.Kind != "Secret" {
		// The content is not a Secret manifest, or it is not valid YAML.
		// Treat it as a plain Nebula configuration. ValidateNebulaConfig
		// rejects content that is really malformed.
		return content, nil
	}

	if raw, ok := secret.StringData["config.yml"]; ok {
		return raw, nil
	}
	if b64, ok := secret.Data["config.yml"]; ok {
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return "", fmt.Errorf("Secret's data[\"config.yml\"] isn't valid base64: %w", err)
		}
		return string(decoded), nil
	}

	// There is no key with the exact name "config.yml". Use the one entry
	// under data or stringData, if there is exactly one.
	switch {
	case len(secret.StringData) == 1:
		for _, v := range secret.StringData {
			return v, nil
		}
	case len(secret.Data) == 1:
		for _, b64 := range secret.Data {
			decoded, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return "", fmt.Errorf("Secret's data entry isn't valid base64: %w", err)
			}
			return string(decoded), nil
		}
	}
	return "", fmt.Errorf("Secret manifest has no config.yml entry in data/stringData")
}

// ValidateNebulaConfig parses content as YAML. ExtractNebulaConfig already
// unwrapped it, if necessary. It makes sure that there is a top-level "pki"
// map with "ca", "cert", and "key" values that are not empty. The check is
// shallow on purpose. It checks only the shape, not that the PKI material is
// valid PEM. stabilizer checks that when its pod starts.
func ValidateNebulaConfig(content string) error {
	var parsed struct {
		PKI nebulaPKI `yaml:"pki"`
	}
	if err := yaml.Unmarshal([]byte(content), &parsed); err != nil {
		return fmt.Errorf("not valid YAML: %w", err)
	}
	var missing []string
	if parsed.PKI.CA == "" {
		missing = append(missing, "pki.ca")
	}
	if parsed.PKI.Cert == "" {
		missing = append(missing, "pki.cert")
	}
	if parsed.PKI.Key == "" {
		missing = append(missing, "pki.key")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required field(s): %s", strings.Join(missing, ", "))
	}
	return nil
}

// natsAuthSecretManifest and nebulaSecretManifest make the two Secret
// manifests that this flow applies, with secrets.SecretManifestYAML
// (internal/secrets). They are small wrappers, so that the secret values go
// through only that one general path.
func natsAuthSecretManifest(user, password string) string {
	return secrets.SecretManifestYAML(NatsAuthSecretName, StabilizerNamespace, map[string][]byte{
		"user":     []byte(user),
		"password": []byte(password),
	})
}

func nebulaSecretManifest(configYAML string) string {
	return secrets.SecretManifestYAML(NebulaSecretName, StabilizerNamespace, map[string][]byte{
		"config.yml": []byte(configYAML),
	})
}

// The pendingStabilizer* variables carry the secret values of the confirmed
// wizard into the Run functions of AdoptSteps. The signature of Run (cfg
// config.Config, ch chan<- installsteps.StepMsg) has no place for them.
// SetPendingSecrets sets them immediately before LaunchStep (app.go in
// package main), like pendingUpdate* in internal/selfupdate.
//
// pendingUpdate* is not secret, but these values are. Thus the code sets
// them to zero when the pipeline ends, after success or failure, so
// credentials in plain text do not stay after the run. They are not exported
// on purpose. Never make them shared state, and never put them in
// config.Config, because that saves them to disk.
var (
	pendingStabilizerNatsUser     string
	pendingStabilizerNatsPassword string
	pendingStabilizerNebulaConfig string
)

// SetPendingSecrets records the secret values from the wizard that the Run
// functions of AdoptSteps apply. app.go in package main calls it one time,
// immediately before it starts AdoptSteps. It has the same shape as
// internal/selfupdate.SetPending.
func SetPendingSecrets(natsUser, natsPassword, nebulaConfig string) {
	pendingStabilizerNatsUser = natsUser
	pendingStabilizerNatsPassword = natsPassword
	pendingStabilizerNebulaConfig = nebulaConfig
}

// ClearPendingSecrets sets each pendingStabilizer* variable to zero.
func ClearPendingSecrets() {
	pendingStabilizerNatsUser = ""
	pendingStabilizerNatsPassword = ""
	pendingStabilizerNebulaConfig = ""
}

// AdoptSteps is the step list of the "Adopt to ruddervirt.com" flow. It is
// not added to the global installSteps of package main, on purpose. The
// operator selects this flow, and it is not part of each new install or
// Apply.
var AdoptSteps = []installsteps.Step{
	{
		Label: "Creating stabilizer-nats-auth secret",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Creating stabilizer-nats-auth secret"
			err := secrets.ApplySecretManifest(ch, wrapStepOutput, kubectlBinPath, natsAuthSecretManifest(pendingStabilizerNatsUser, pendingStabilizerNatsPassword))
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	},
	{
		Label: "Creating stabilizer-nebula secret",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Creating stabilizer-nebula secret"
			err := secrets.ApplySecretManifest(ch, wrapStepOutput, kubectlBinPath, nebulaSecretManifest(pendingStabilizerNebulaConfig))
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	},
	{
		Label: "Adopting standalone aileron release",
		Run:   adoptAileronStep,
	},
	{
		Label: "Applying stabilizer",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Applying stabilizer"
			version := strings.TrimSpace(cfg.Stabilizer.Version)
			if version == "" {
				version = versions.DefaultStabilizerVersion
			}
			ch <- installsteps.StepOutputMsg("Applying stabilizer...")
			err := applyStabilizer(ch, kubectlBinPath, version, cfg.Stabilizer.Zone, cfg.Stabilizer.NatsURL)
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	},
	{
		Label: "Waiting for stabilizer to become ready",
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			const label = "Waiting for stabilizer to become ready"
			err := exec.RunStreamed(ch, wrapStepOutput, kubectlBinPath, "-n", StabilizerNamespace, "wait",
				"--for=condition=Available", "deployment.apps/stabilizer", "--timeout=600s")
			ch <- installsteps.StepDoneMsg{Label: label, Err: err}
		},
	},
}

// NonEmptyField validates the plain-text fields of the wizard (zone and NATS
// password). The chart requires zone and has no useful default
// (deploymentZone in values.yaml of the stabilizer chart). An empty value
// here shows later only as a Helm template error that is hard to understand.
func NonEmptyField(name, val string) (string, error) {
	val = strings.TrimSpace(val)
	if val == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return val, nil
}
