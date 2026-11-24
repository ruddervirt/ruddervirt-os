// SPDX-License-Identifier: GPL-3.0-only

package stabilizer

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/status"
)

// This file is a Go port of scripts/adopt-aileron.sh from the stabilizer
// repository. It uses only kubectl, through the CommandRunner interface. It
// never uses a helm binary, and the appliance includes none.
//
// Background: the Helm chart of stabilizer now includes aileron as a
// subchart. A cluster can already have aileron as its own Helm release with
// the name "aileron". applyAileron (aileron_bridge.go) of ruddervirt-setup
// creates exactly that release on each new install. On that cluster, Helm
// refuses to install the merged "stabilizer" chart, because the aileron
// resources have the annotation meta.helm.sh/release-name: aileron, not
// stabilizer.
//
// An uninstall and reinstall is not possible either. The aileron CRDs apply
// to the full cluster and come from chart templates, so a removal of the
// release also deletes each live VM. Thus this code changes the Helm
// ownership metadata on the live resources in place. It never changes CRDs
// or running VMs.

// helmReleaseRecord is the JSON shape in the data["release"] field of a Helm
// v3 release Secret, in the Helm encoding base64(gzip(json(...))). It has
// only the field that this package needs.
type helmReleaseRecord struct {
	Manifest string `json:"manifest"`
}

// decodeHelmReleaseManifest reverses the release-storage encoding of Helm
// v3. It returns the same text that `helm get manifest` prints.
//
// The Kubernetes API base64 layer is already removed from rawReleaseField.
// k8sSecretGetJSON.Data is a map[string][]byte, so encoding/json decodes
// that layer from `kubectl get secret -o json` automatically. What remains
// is the Helm encoding: base64(gzip(json(release))). This function reverses
// exactly that: base64 decode, gunzip, JSON unmarshal, and return .manifest.
//
// This is the part of the port with the most risk and the most detail. It is
// separate on purpose, with its own fixture tests (adopt_test.go) that use a
// real captured Helm release secret, not only one made by hand.
func decodeHelmReleaseManifest(rawReleaseField []byte) (string, error) {
	gzipBytes, err := base64.StdEncoding.DecodeString(string(rawReleaseField))
	if err != nil {
		return "", fmt.Errorf("decoding helm release secret: %w", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(gzipBytes))
	if err != nil {
		return "", fmt.Errorf("decompressing helm release secret: %w", err)
	}
	defer gz.Close()
	jsonBytes, err := io.ReadAll(gz)
	if err != nil {
		return "", fmt.Errorf("decompressing helm release secret: %w", err)
	}
	var rec helmReleaseRecord
	if err := json.Unmarshal(jsonBytes, &rec); err != nil {
		return "", fmt.Errorf("parsing helm release secret: %w", err)
	}
	return rec.Manifest, nil
}

// k8sSecretGetJSON holds only the fields of `kubectl get secret -o json`
// that this package needs. It uses the same small-struct method as
// k8sNodeList (k3s.go). This repository has no client-go or apimachinery
// dependency and must not add one for this. Data is a map[string][]byte on
// purpose. Thus encoding/json decodes the Kubernetes API base64 layer of
// Secret.data automatically, and only the Helm encoding remains for
// decodeHelmReleaseManifest.
type k8sSecretGetJSON struct {
	Metadata struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
	} `json:"metadata"`
	Data map[string][]byte `json:"data"`
}

// findDeployedHelmReleaseSecret returns the raw bytes of the "release" field
// (after the Kubernetes API base64 decode) of the one Secret in ns with the
// labels owner=helm,name=<release>,status=deployed. Helm makes sure that
// exactly one such Secret exists. The label selector leaves out older
// revisions with status=superseded. ok=false with err=nil means that no such
// Secret exists. "Release not installed" is a usual, expected state, not a
// failure.
func findDeployedHelmReleaseSecret(kubectlBin, ns, release string) (raw []byte, ok bool, err error) {
	out, err := exec.RunPrivileged(kubectlBin, "get", "secret", "-n", ns,
		"-l", fmt.Sprintf("owner=helm,name=%s,status=deployed", release),
		"-o", "json").Output()
	if err != nil {
		return nil, false, fmt.Errorf("listing helm release secrets for %s: %w", release, err)
	}
	var list struct {
		Items []k8sSecretGetJSON `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, false, fmt.Errorf("parsing helm release secret list for %s: %w", release, err)
	}
	if len(list.Items) == 0 {
		return nil, false, nil
	}
	if len(list.Items) > 1 {
		return nil, false, fmt.Errorf("found %d deployed helm release secrets for %s in %s, expected at most 1", len(list.Items), release, ns)
	}
	data, ok := list.Items[0].Data["release"]
	if !ok {
		return nil, false, fmt.Errorf("helm release secret for %s has no 'release' key", release)
	}
	return data, true, nil
}

// fetchHelmReleaseManifest calls findDeployedHelmReleaseSecret and then
// decodeHelmReleaseManifest. It is the Go equivalent of `helm get manifest
// <release> -n <ns>`.
func fetchHelmReleaseManifest(kubectlBin, ns, release string) (manifest string, ok bool, err error) {
	raw, ok, err := findDeployedHelmReleaseSecret(kubectlBin, ns, release)
	if err != nil || !ok {
		return "", ok, err
	}
	manifest, err = decodeHelmReleaseManifest(raw)
	if err != nil {
		return "", true, err
	}
	return manifest, true, nil
}

// manifestHasVncGateway reports whether manifest has a resource with the
// exact name "<release>-vncgateway". It works like the grep
// '^\s*name:\s+aileron-vncgateway(\s|$)' in adopt-aileron.sh. The
// vncAuthProxy of stabilizer uses this Service by name. Thus the check makes
// sure that the release has the shape of a standalone Aileron install before
// the code changes anything.
func manifestHasVncGateway(manifest, release string) bool {
	want := release + "-vncgateway"
	for _, line := range strings.Split(manifest, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "name:") {
			continue
		}
		if strings.TrimSpace(strings.TrimPrefix(trimmed, "name:")) == want {
			return true
		}
	}
	return false
}

// splitYAMLDocuments splits a multi-document manifest at each "---" into its
// documents. It drops empty documents, for example from separators at the
// start or the end.
func splitYAMLDocuments(manifest string) []string {
	var docs []string
	for _, part := range strings.Split(manifest, "\n---") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		docs = append(docs, part)
	}
	return docs
}

// k8sObjectRef is the small identity parsed from one YAML document. It is
// sufficient to run `kubectl get` or another command on the object.
type k8sObjectRef struct {
	APIVersion string
	Kind       string
	Name       string
	Namespace  string
}

// parseObjectRef gets apiVersion, kind, metadata.name, and
// metadata.namespace from one YAML document. It returns an error for a
// document that is not a real object (empty, only comments, or no kind or
// name). Callers then skip the document, like `grep -qE '^[[:space:]]*kind:'
// "$doc" || continue` in adopt-aileron.sh.
func parseObjectRef(doc string) (k8sObjectRef, error) {
	var parsed struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal([]byte(doc), &parsed); err != nil {
		return k8sObjectRef{}, err
	}
	if parsed.Kind == "" || parsed.Metadata.Name == "" {
		return k8sObjectRef{}, fmt.Errorf("document has no kind/name")
	}
	return k8sObjectRef{
		APIVersion: parsed.APIVersion,
		Kind:       parsed.Kind,
		Name:       parsed.Metadata.Name,
		Namespace:  parsed.Metadata.Namespace,
	}, nil
}

// kubectlResourceArg returns the resource argument for `kubectl get` that
// identifies the type of ref with no ambiguity. That is "Kind.group" for
// objects outside the core API group, and plain "Kind" for core ("v1")
// objects.
//
// A plain Kind is not sufficient for CRDs whose singular resource name is
// not the Kind in lowercase. For example, `kubectl get
// NetworkAttachmentDefinition` fails with "the server doesn't have a
// resource type", also when the CRD is installed, because its singular is
// "network-attachment-definition". `kubectl get
// NetworkAttachmentDefinition.k8s.cni.cncf.io` works.
func kubectlResourceArg(ref k8sObjectRef) string {
	group, _, hasGroup := strings.Cut(ref.APIVersion, "/")
	if !hasGroup || group == "" {
		return ref.Kind
	}
	return ref.Kind + "." + group
}

// objectExists reports whether ref exists on the cluster. It uses
// CombinedOutput, not Output, so the text of a NotFound response is in out
// and the code can separate it from other failures. adopt-aileron.sh has the
// same rule for its live-object filter: stop with an error on each failure
// except NotFound.
func objectExists(kubectlBin string, ref k8sObjectRef) (bool, error) {
	args := []string{"get", kubectlResourceArg(ref), ref.Name, "-o", "name"}
	if ref.Namespace != "" {
		args = append(args, "-n", ref.Namespace)
	}
	out, err := exec.RunPrivileged(kubectlBin, args...).CombinedOutput()
	if err == nil {
		return true, nil
	}
	if strings.Contains(strings.ToLower(string(out)), "not found") {
		return false, nil
	}
	return false, exec.WrapCmdErr(out, err)
}

// filterLiveManifest checks each document in docs against the live cluster.
// It returns only the documents that exist, joined again into one manifest
// with "---" separators.
//
// A NotFound response is the only accepted reason to drop a document. The
// chart can render optional resources that this cluster never created, for
// example an optional kube-OVN Subnet. Each other kubectl error stops the
// full run with an error, because adopt-aileron.sh requires that no skip is
// silent.
func filterLiveManifest(ch chan<- installsteps.StepMsg, kubectlBin string, docs []string) (string, error) {
	ch <- installsteps.StepOutputMsg("Checking which rendered resources exist on the cluster...")
	var live []string
	var skipped []string
	for _, doc := range docs {
		ref, err := parseObjectRef(doc)
		if err != nil {
			continue // separator/comment-only artifact, not a real object
		}
		exists, err := objectExists(kubectlBin, ref)
		if err != nil {
			return "", fmt.Errorf("checking %s/%s: %w", ref.Kind, ref.Name, err)
		}
		if !exists {
			skipped = append(skipped, ref.Kind+"/"+ref.Name)
			continue
		}
		live = append(live, doc)
	}
	if len(skipped) > 0 {
		ch <- installsteps.StepOutputMsg(fmt.Sprintf("%d rendered resources are not on this cluster. The merged install creates them: %s", len(skipped), strings.Join(skipped, ", ")))
	}
	return strings.Join(live, "\n---"), nil
}

// restampHelmOwnership changes the labels and annotations of each object in
// liveManifest, so the object belongs to newRelease and newNamespace. It
// does not give -n <namespace> to either kubectl call, on purpose. The
// manifest has the namespace of each object. aileron owns at least one
// resource in another namespace (a NetworkAttachmentDefinition in
// kube-system), and -n rejects each object with a different namespace. It is
// idempotent (--overwrite).
func restampHelmOwnership(ch chan<- installsteps.StepMsg, kubectlBin, liveManifest, newRelease, newNamespace string) error {
	if strings.TrimSpace(liveManifest) == "" {
		ch <- installsteps.StepOutputMsg("No live resources to re-stamp")
		return nil
	}
	tmp, err := os.CreateTemp("", "adopt-live-manifest-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(liveManifest); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	ch <- installsteps.StepOutputMsg("Re-stamping meta.helm.sh/release-{name,namespace} annotations...")
	if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "annotate", "--overwrite", "-f", tmpPath,
		"meta.helm.sh/release-name="+newRelease,
		"meta.helm.sh/release-namespace="+newNamespace); err != nil {
		return err
	}
	ch <- installsteps.StepOutputMsg("Setting app.kubernetes.io/managed-by=Helm label...")
	return exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "label", "--overwrite", "-f", tmpPath, "app.kubernetes.io/managed-by=Helm")
}

// deleteOldReleaseSecrets removes the Secrets with owner=helm,name=<release>
// in ns. The Kubernetes resources that they describe do not change. After
// this, no live release tracks the HelmChart CR (which the next step
// retires), so it is really orphaned. It uses --ignore-not-found, so it is
// idempotent.
func deleteOldReleaseSecrets(ch chan<- installsteps.StepMsg, kubectlBin, ns, release string) error {
	ch <- installsteps.StepOutputMsg(fmt.Sprintf("Deleting old '%s' release history secrets (resources untouched)...", release))
	return exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "delete", "secret", "-n", ns, "-l", fmt.Sprintf("owner=helm,name=%s", release), "--ignore-not-found")
}

// helmChartCR is the small identity of one helm.cattle.io/v1 HelmChart
// object that this package needs. It also has the value of the k3s label
// "objectset.rio.cattle.io/owner-gvk", which selects one of the two branches
// of retireHelmChartCR.
type helmChartCR struct {
	Name            string
	Namespace       string
	TargetNamespace string
	OwnerGVK        string
}

// findOrphanedHelmChartCRs lists each HelmChart CR with the name release and
// an effective spec.targetNamespace equal to targetNamespace. It runs
// kubectl get helmchart --all-namespaces -o json and filters on the client.
// The field selector that stabilizerChartPresent (aileron_bridge.go) uses
// supports only metadata.name, not spec.targetNamespace. An empty
// spec.targetNamespace means the metadata.namespace of the CR, like in
// helm-controller.
//
// applyAileron (aileron_bridge.go) creates exactly one of these (name
// "aileron", namespace "kube-system", targetNamespace "ruddervirt-system").
// Thus this function usually finds it on a Rudder Virt OS host. A cluster
// with no helmcharts CRD gives an empty result, not an error.
func findOrphanedHelmChartCRs(kubectlBin, release, targetNamespace string) ([]helmChartCR, error) {
	out, err := exec.RunPrivileged(kubectlBin, "get", "helmchart.helm.cattle.io", "--all-namespaces", "-o", "json").CombinedOutput()
	if err != nil {
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "not found") || strings.Contains(lower, "no matches for kind") || strings.Contains(lower, "doesn't have a resource type") {
			return nil, nil
		}
		return nil, exec.WrapCmdErr(out, err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name      string            `json:"name"`
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				TargetNamespace string `json:"targetNamespace"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parsing helmchart list: %w", err)
	}
	var crs []helmChartCR
	for _, item := range list.Items {
		if item.Metadata.Name != release {
			continue
		}
		tns := item.Spec.TargetNamespace
		if tns == "" {
			tns = item.Metadata.Namespace
		}
		if tns != targetNamespace {
			continue
		}
		crs = append(crs, helmChartCR{
			Name:            item.Metadata.Name,
			Namespace:       item.Metadata.Namespace,
			TargetNamespace: tns,
			OwnerGVK:        item.Metadata.Labels["objectset.rio.cattle.io/owner-gvk"],
		})
	}
	return crs, nil
}

// retireHelmChartCR retires one orphaned HelmChart CR. It uses the exact
// order of retire_helmchart() in adopt-aileron.sh, which removes the
// finalizers before the delete. Do not change this order: (1) patch the
// finalizers to null, (2) delete the HelmChart, (3) delete its install Job.
// If the code deletes the CR while its
// wrangler.cattle.io/on-helm-chart-remove finalizer is still attached,
// helm-controller runs a real `helm uninstall`. The Aileron CRDs come from
// chart templates, so that deletes the CRDs of each live VirtualMachine.
//
// If cr.OwnerGVK names a packaged Addon of k3s or RKE2, the CR comes from a
// manifest file on the server node, and a restart creates it again. In that
// case, the function prints the exact instructions to remove
// /var/lib/rancher/{k3s,rke2}/server/manifests/*aileron*.yaml. It returns
// nil and deletes nothing.
func retireHelmChartCR(ch chan<- installsteps.StepMsg, kubectlBin string, cr helmChartCR) error {
	if strings.Contains(cr.OwnerGVK, "Addon") {
		ch <- installsteps.StepOutputMsg(fmt.Sprintf(
			"%s/%s is managed by a k3s/RKE2 packaged Addon (%s) - deleting it here would not stick. "+
				"Remove the manifest on EVERY server node, then re-run this: rm /var/lib/rancher/{k3s,rke2}/server/manifests/*aileron*.yaml",
			cr.Namespace, cr.Name, cr.OwnerGVK))
		return nil
	}
	ch <- installsteps.StepOutputMsg(fmt.Sprintf("Retiring orphaned HelmChart %s/%s (dropping finalizers, then deleting)...", cr.Namespace, cr.Name))
	if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "patch", "helmchart.helm.cattle.io", cr.Name, "-n", cr.Namespace,
		"--type=merge", "-p", `{"metadata":{"finalizers":null}}`); err != nil {
		return err
	}
	if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "delete", "helmchart.helm.cattle.io", cr.Name, "-n", cr.Namespace, "--ignore-not-found"); err != nil {
		return err
	}
	return exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "delete", "job", "helm-install-"+cr.Name, "-n", cr.Namespace, "--ignore-not-found")
}

// deleteImmutableSelectorWorkloads deletes each Deployment, StatefulSet, and
// DaemonSet in ns with the label
// app.kubernetes.io/instance=<standaloneAileronReleaseName> whose
// spec.selector.matchLabels also has that value. Selectors cannot change. In
// the merged release, this label changes to stabilizerHelmReleaseName, so
// Helm cannot patch the workload in place. Thus the code deletes those
// workloads here, and the merged install creates them again. Workloads
// without that selector label (for example an egress-bridge DaemonSet) keep
// running, and the stabilizer install that follows patches them in place.
func deleteImmutableSelectorWorkloads(ch chan<- installsteps.StepMsg, kubectlBin, ns string) error {
	out, err := exec.RunPrivileged(kubectlBin, "get", "deployments,statefulsets,daemonsets", "-n", ns,
		"-l", "app.kubernetes.io/instance="+standaloneAileronReleaseName, "-o", "json").CombinedOutput()
	if err != nil {
		return exec.WrapCmdErr(out, err)
	}
	var list struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Selector struct {
					MatchLabels map[string]string `json:"matchLabels"`
				} `json:"selector"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return fmt.Errorf("parsing workload list: %w", err)
	}
	for _, item := range list.Items {
		name := item.Metadata.Name
		kind := item.Kind
		if item.Spec.Selector.MatchLabels["app.kubernetes.io/instance"] == standaloneAileronReleaseName {
			ch <- installsteps.StepOutputMsg(fmt.Sprintf("%s/%s: selector instance %q -> %q (immutable) - deleting", kind, name, standaloneAileronReleaseName, stabilizerHelmReleaseName))
			if err := exec.RunStreamed(ch, wrapStepOutput, kubectlBin, "delete", "-n", ns, kind+"/"+name, "--ignore-not-found"); err != nil {
				return err
			}
		} else {
			ch <- installsteps.StepOutputMsg(fmt.Sprintf("%s/%s: selector unaffected - kept, patched in place", kind, name))
		}
	}
	return nil
}

// adoptAileronStep is the top-level port of the script. It runs as one of
// the AdoptSteps (stabilizer.go). It differs from adopt-aileron.sh, which
// stops on each problem, in exactly one place. "No live aileron release and
// no orphaned aileron HelmChart CR" does nothing and is not an error (a new
// cluster has nothing to adopt). Thus the "Applying stabilizer" step can
// continue with a clean install.
//
// Each other failed precondition is a stepDoneMsg error, like the script,
// which stops with an error. Examples are a release whose manifest has no
// <release>-vncgateway, and a kubectl error other than NotFound during the
// live-manifest filter. There is no interactive confirmation here, because
// the confirm screen of the TUI already asked.
func adoptAileronStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Adopting standalone aileron release"
	const kubectlBin = "/usr/local/bin/kubectl"
	fail := func(err error) { ch <- installsteps.StepDoneMsg{Label: label, Err: err} }
	ns := StabilizerNamespace

	// This is a second check. The entry point of the wizard already refuses
	// to start unless aileron is installed and running
	// (checkAileronReadyCmd). The code checks again here, because aileron
	// can become unhealthy while the operator types the secrets. An adoption
	// with an aileron that is not ready changes the ownership of resources
	// that are not healthy. It calls status.K3sServiceActive() first, for
	// the same reason as checkAileronReadyCmd. See the doc comment of that
	// function in stabilizer_bridge.go.
	if !status.K3sServiceActive() || !status.AileronReady(kubectlBin) {
		fail(fmt.Errorf("aileron isn't installed and running - refusing to adopt"))
		return
	}

	manifest, ok, err := fetchHelmReleaseManifest(kubectlBin, ns, standaloneAileronReleaseName)
	if err != nil {
		fail(fmt.Errorf("reading %s release: %w", standaloneAileronReleaseName, err))
		return
	}
	if !ok {
		crs, err := findOrphanedHelmChartCRs(kubectlBin, standaloneAileronReleaseName, ns)
		if err != nil {
			fail(err)
			return
		}
		if len(crs) == 0 {
			ch <- installsteps.StepOutputMsg("No standalone aileron release found - nothing to adopt")
			ch <- installsteps.StepDoneMsg{Label: label}
			return
		}
		for _, cr := range crs {
			if err := retireHelmChartCR(ch, kubectlBin, cr); err != nil {
				fail(err)
				return
			}
		}
		ch <- installsteps.StepDoneMsg{Label: label}
		return
	}

	if !manifestHasVncGateway(manifest, standaloneAileronReleaseName) {
		fail(fmt.Errorf("%s release manifest has no %s-vncgateway resource - refusing to adopt an unexpected release shape", standaloneAileronReleaseName, standaloneAileronReleaseName))
		return
	}

	liveManifest, err := filterLiveManifest(ch, kubectlBin, splitYAMLDocuments(manifest))
	if err != nil {
		fail(err)
		return
	}

	if err := restampHelmOwnership(ch, kubectlBin, liveManifest, stabilizerHelmReleaseName, StabilizerNamespace); err != nil {
		fail(err)
		return
	}
	if err := deleteOldReleaseSecrets(ch, kubectlBin, ns, standaloneAileronReleaseName); err != nil {
		fail(err)
		return
	}

	crs, err := findOrphanedHelmChartCRs(kubectlBin, standaloneAileronReleaseName, ns)
	if err != nil {
		fail(err)
		return
	}
	for _, cr := range crs {
		if err := retireHelmChartCR(ch, kubectlBin, cr); err != nil {
			fail(err)
			return
		}
	}

	if err := deleteImmutableSelectorWorkloads(ch, kubectlBin, ns); err != nil {
		fail(err)
		return
	}
	ch <- installsteps.StepDoneMsg{Label: label}
}
