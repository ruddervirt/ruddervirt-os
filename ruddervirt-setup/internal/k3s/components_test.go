// SPDX-License-Identifier: GPL-3.0-only

package k3s

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/exec/exectest"
	"ruddervirt-setup/internal/manifests"
)

// fakeChart is one HelmChart in fakeCluster.
type fakeChart struct {
	Version, Chart, Repo, FailurePolicy, ValuesContent string
}

// fakeCluster answers the kubectl calls of the component code like a
// cluster with helm-controller: an apply creates a HelmChart, a patch
// changes spec.version, and either one releases that version at once.
type fakeCluster struct {
	charts      map[string]*fakeChart
	released    map[string]string
	deployments map[string]bool // "namespace/name"
	activeJobs  []string
	// stuckJobs are active install Jobs of a failed release under abort:
	// no ready pod, started long ago (components.InstallStuckAfter).
	stuckJobs []string
	noForce   bool // the HelmChart CRD has no spec.forceConflicts
	// failedReleases are Helm releases with a release Secret of status
	// failed. A delete of those Secrets also ends the stuck install Job of
	// the release, like its next pod restart on a cluster.
	failedReleases map[string]bool
	nadCRD         bool // the NetworkAttachmentDefinition CRD exists without a multus-crd HelmChart

	configs map[string]string // HelmChartConfig name -> valuesContent
	jobUIDs map[string]int    // HelmChart name -> generation of its install job
	gens    map[string]int    // "chart/<name>" or "config/<name>" -> metadata.generation
	sources map[string]string // HelmChart name -> content of its last apply
	// deploymentErr is the output of a `get deployment` that fails with an
	// error other than NotFound (a timeout, for example).
	deploymentErr string

	applied []string // content of each apply -f or create -f of a HelmChart
	creates int      // number of create -f calls
	// patches has the effective change of each accepted patch, as
	// `name {"spec":{"version":"X"}}`. rawPatches has the patch as sent.
	patches    []string
	rawPatches []string
	refused    int // patches that the API server refused (a failed test op)
	labeled    bool
	events     []string // "label", "config <name>", "chart <name>", "patch <name>", in order
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{charts: map[string]*fakeChart{}, released: map[string]string{}, deployments: map[string]bool{},
		configs: map[string]string{}, jobUIDs: map[string]int{}, gens: map[string]int{}, sources: map[string]string{}}
}

// add puts a HelmChart that is already released at version on the cluster.
func (f *fakeCluster) add(key, version, failurePolicy string) *fakeChart {
	c := components.MustGet(key)
	fc := &fakeChart{Version: version, Chart: c.Chart, Repo: c.Repo, FailurePolicy: failurePolicy}
	f.charts[c.HelmChart] = fc
	f.released[c.HelmChart] = version
	return fc
}

var (
	manifestNameRE    = regexp.MustCompile(`(?m)^  name: (\S+)$`)
	manifestVersionRE = regexp.MustCompile(`(?m)^  version: (\S+)$`)
	manifestChartRE   = regexp.MustCompile(`(?m)^  chart: (\S+)$`)
	manifestRepoRE    = regexp.MustCompile(`(?m)^  repo: (\S+)$`)
	manifestPolicyRE  = regexp.MustCompile(`(?m)^  failurePolicy: (\S+)$`)
)

func firstMatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeCluster) respond(name string, args []string) exectest.Outcome {
	line := strings.Join(args, " ")
	switch {
	case exectest.CmdContains(name, args, "get", "helmchartconfig.helm.cattle.io"):
		cfgName := argAfter(args, "helmchartconfig.helm.cattle.io")
		vc, ok := f.configs[cfgName]
		if !ok {
			return exectest.Outcome{Out: []byte("Error from server (NotFound)"), Err: exectest.ErrFake}
		}
		out, _ := json.Marshal(map[string]any{"metadata": map[string]any{"generation": f.gens["config/"+cfgName]}, "spec": map[string]any{"valuesContent": vc}})
		return exectest.Outcome{Out: out}
	case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io") && argAfter(args, "-o") == "json":
		chartName := argAfter(args, "helmchart.helm.cattle.io")
		c, ok := f.charts[chartName]
		if !ok {
			return exectest.Outcome{Out: []byte(`Error from server (NotFound): helmcharts.helm.cattle.io "` + chartName + `" not found`), Err: exectest.ErrFake}
		}
		out, _ := json.Marshal(map[string]any{"metadata": map[string]any{"generation": f.gens["chart/"+chartName]}, "spec": map[string]any{
			"version": c.Version, "chart": c.Chart, "repo": c.Repo, "failurePolicy": c.FailurePolicy, "valuesContent": c.ValuesContent,
		}})
		return exectest.Outcome{Out: out}
	case exectest.CmdContains(name, args, "get", "jobs", "-o", "json"):
		var items []map[string]any
		for _, j := range f.activeJobs {
			items = append(items, map[string]any{"metadata": map[string]any{"name": j}, "status": map[string]any{"active": 1, "ready": 1, "startTime": time.Now().UTC().Format(time.RFC3339)}})
		}
		for _, j := range f.stuckJobs {
			items = append(items, map[string]any{"metadata": map[string]any{"name": j}, "status": map[string]any{"active": 1, "ready": 0, "startTime": stuckStart()}})
		}
		out, _ := json.Marshal(map[string]any{"items": items})
		return exectest.Outcome{Out: out}
	case exectest.CmdContains(name, args, "get", "job", "helm-install-", "-o", "json"):
		chartName := strings.TrimPrefix(argAfter(args, "job"), "helm-install-")
		for _, j := range f.stuckJobs {
			if j == argAfter(args, "job") {
				out := fmt.Sprintf(`{"metadata":{"uid":"uid-%d"},"status":{"active":1,"ready":0,"startTime":%q}}`, f.jobUIDs[chartName], stuckStart())
				return exectest.Outcome{Out: []byte(out)}
			}
		}
		v, ok := f.released[chartName]
		if !ok {
			return exectest.Outcome{Out: []byte("Error from server (NotFound)"), Err: exectest.ErrFake}
		}
		out := fmt.Sprintf(`{"metadata":{"uid":"uid-%d"},"spec":{"template":{"spec":{"containers":[{"env":[{"name":"VERSION","value":%q}]}]}}},"status":{"conditions":[{"type":"Complete","status":"True"}]}}`, f.jobUIDs[chartName], v)
		return exectest.Outcome{Out: []byte(out)}
	case exectest.CmdContains(name, args, "get", "deployment"):
		if f.deploymentErr != "" {
			return exectest.Outcome{Out: []byte(f.deploymentErr), Err: exectest.ErrFake}
		}
		key := argAfter(args, "-n") + "/" + args[len(args)-1]
		if f.deployments[key] {
			return exectest.Outcome{}
		}
		return exectest.Outcome{Out: []byte("NotFound"), Err: exectest.ErrFake}
	case exectest.CmdContains(name, args, "get", "crd", multusCRDName):
		if f.nadCRD || f.charts["multus-crd"] != nil {
			return exectest.Outcome{}
		}
		return exectest.Outcome{Out: []byte("NotFound"), Err: exectest.ErrFake}
	case exectest.CmdContains(name, args, "get", "crd", "helmcharts.helm.cattle.io"):
		if f.noForce {
			return exectest.Outcome{}
		}
		return exectest.Outcome{Out: []byte("boolean")}
	case exectest.CmdContains(name, args, "patch", "helmchart.helm.cattle.io"):
		chartName := argAfter(args, "helmchart.helm.cattle.io")
		patch := argAfter(args, "-p")
		f.rawPatches = append(f.rawPatches, chartName+" "+patch)
		version := ""
		if argAfter(args, "--type") == "json" || strings.Contains(line, "--type=json") {
			var ops []map[string]string
			_ = json.Unmarshal([]byte(patch), &ops)
			for _, op := range ops {
				switch op["op"] {
				case "test":
					if op["path"] != "/spec/version" || op["value"] != f.charts[chartName].Version {
						f.refused++
						return exectest.Outcome{Out: []byte(`The request is invalid: the server rejected our request due to an error in our request`), Err: exectest.ErrFake}
					}
				case "replace":
					version = op["value"]
				}
			}
		} else {
			var p struct {
				Spec struct {
					Version string `json:"version"`
				} `json:"spec"`
			}
			_ = json.Unmarshal([]byte(patch), &p)
			version = p.Spec.Version
		}
		f.patches = append(f.patches, chartName+` {"spec":{"version":"`+version+`"}}`)
		f.charts[chartName].Version = version
		f.released[chartName] = version
		f.jobUIDs[chartName]++
		f.gens["chart/"+chartName]++
		f.events = append(f.events, "patch "+chartName)
		return exectest.Outcome{}
	case exectest.CmdContains(name, args, "apply", "-f") || exectest.CmdContains(name, args, "create", "-f"):
		data, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return exectest.Outcome{}
		}
		s := string(data)
		if exectest.CmdContains(name, args, "create", "-f") {
			f.creates++
			if n := firstMatch(manifestNameRE, s); f.charts[n] != nil {
				return exectest.Outcome{Out: []byte(`Error from server (AlreadyExists): error when creating "x.yaml": helmcharts.helm.cattle.io "` + n + `" already exists`), Err: exectest.ErrFake}
			}
		}
		if strings.Contains(s, "kind: HelmChartConfig") {
			n := firstMatch(manifestNameRE, s)
			vc := s[strings.Index(s, "valuesContent: |-")+len("valuesContent: |-"):]
			f.events = append(f.events, "config "+n)
			if old, ok := f.configs[n]; ok && old == vc {
				return exectest.Outcome{} // unchanged: no new generation, no new Job
			}
			f.configs[n] = vc
			f.gens["config/"+n]++
			f.jobUIDs[n]++
			return exectest.Outcome{}
		}
		f.applied = append(f.applied, s)
		if n := firstMatch(manifestNameRE, s); n != "" && strings.Contains(s, "kind: HelmChart") {
			f.events = append(f.events, "chart "+n)
			if f.sources[n] == s {
				return exectest.Outcome{} // unchanged: no new generation, no new Job
			}
			f.sources[n] = s
			f.gens["chart/"+n]++
			f.jobUIDs[n]++
			f.charts[n] = &fakeChart{
				Version: firstMatch(manifestVersionRE, s), Chart: firstMatch(manifestChartRE, s),
				Repo: firstMatch(manifestRepoRE, s), FailurePolicy: firstMatch(manifestPolicyRE, s),
			}
			f.released[n] = firstMatch(manifestVersionRE, s)
		}
		return exectest.Outcome{}
	case exectest.CmdContains(name, args, "delete", "secret"):
		sel := argAfter(args, "-l")
		for rel := range f.failedReleases {
			if sel == "owner=helm,name="+rel+",status=failed" {
				delete(f.failedReleases, rel)
				var jobs []string
				for _, j := range f.stuckJobs {
					if j != "helm-install-"+rel {
						jobs = append(jobs, j)
					}
				}
				f.stuckJobs = jobs
				return exectest.Outcome{Out: []byte(`secret "sh.helm.release.v1.` + rel + `.v1" deleted`)}
			}
		}
		return exectest.Outcome{}
	case strings.Contains(line, "label nodes"):
		f.labeled = true
		f.events = append(f.events, "label")
		return exectest.Outcome{}
	}
	return exectest.Outcome{}
}

// run runs fn against f, with the kubectl wrapper of the component code
// sent through the fake runner. The wait for active install Jobs is short,
// because the fake Jobs never finish.
func (f *fakeCluster) run(t *testing.T, fn func()) *exectest.FakeRunner {
	t.Helper()
	saved := installJobWait
	installJobWait.attempts, installJobWait.interval = 2, time.Millisecond
	t.Cleanup(func() { installJobWait = saved })
	r := &exectest.FakeRunner{Respond: f.respond}
	exectest.WithFakeRunner(r, fn)
	return r
}

func noWriteFile(string, []byte) error { return nil }

// stuckStart is a start time older than components.InstallStuckAfter.
func stuckStart() string {
	return time.Now().Add(-components.InstallStuckAfter - time.Minute).UTC().Format(time.RFC3339)
}

func drain(ch chan exec.StepMsg) string {
	close(ch)
	var b strings.Builder
	for m := range ch {
		fmt.Fprintf(&b, "%v\n", m)
	}
	return b.String()
}

func TestEnsureComponentVersionCreatesOnlyWhenMissing(t *testing.T) {
	f := newFakeCluster()
	var created string
	ch := make(chan exec.StepMsg, 100)
	var res componentResult
	var err error
	f.run(t, func() {
		res, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.KubeVirt), "v1.9.1", func(v string) error {
			created = v
			return nil
		})
	})
	if err != nil || res != componentCreated {
		t.Fatalf("ensureComponentVersion() = %v, %v, want componentCreated, nil", res, err)
	}
	// An older configuration has the release tag "v1.9.1". The HelmChart
	// gets the listed chart version "1.9.1".
	if created != "1.9.1" {
		t.Errorf("create got %q, want the listed chart version 1.9.1", created)
	}
}

func TestEnsureComponentVersionPatchesOnlySpecVersion(t *testing.T) {
	f := newFakeCluster()
	f.add(components.KubeVirt, "1.9.1", "abort").ValuesContent = "someone: set-this"
	ch := make(chan exec.StepMsg, 100)
	var err error
	f.run(t, func() {
		_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.KubeVirt), "1.9.1+fix.1", func(string) error {
			t.Error("create called for an existing HelmChart")
			return nil
		})
	})
	if err != nil {
		t.Fatalf("ensureComponentVersion() err = %v", err)
	}
	if len(f.applied) != 0 {
		t.Errorf("applied %d manifests over an existing HelmChart, want none", len(f.applied))
	}
	if want := []string{`kubevirt {"spec":{"version":"1.9.1+fix.1"}}`}; strings.Join(f.patches, "|") != strings.Join(want, "|") {
		t.Errorf("patches = %v, want %v", f.patches, want)
	}
	if f.charts["kubevirt"].ValuesContent != "someone: set-this" {
		t.Error("valuesContent changed")
	}
}

func TestEnsureComponentVersionNeverDowngrades(t *testing.T) {
	f := newFakeCluster()
	f.add(components.KubeVirt, "1.9.1+fix.1", "abort")
	ch := make(chan exec.StepMsg, 100)
	var res componentResult
	var err error
	f.run(t, func() {
		res, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.KubeVirt), "1.9.1", nil)
	})
	if err != nil || res != componentUnchanged || len(f.patches) != 0 {
		t.Fatalf("ensureComponentVersion() = %v, %v, patches %v; want unchanged with no patch", res, err, f.patches)
	}
	if out := drain(ch); !strings.Contains(out, "Keeping 1.9.1+fix.1") {
		t.Errorf("output does not say that the live version stays:\n%s", out)
	}
}

func TestEnsureComponentVersionGuards(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(f *fakeCluster)
		key     string
		desired string
		wantErr string
	}{
		{
			name: "an install job is active",
			setup: func(f *fakeCluster) {
				f.add(components.CDI, "1.64.0", "abort")
				f.activeJobs = []string{"helm-install-stabilizer"}
			},
			key:     components.CDI,
			desired: "1.65.0",
			wantErr: "helm-install-stabilizer",
		},
		{
			name:    "an unlisted version",
			setup:   func(f *fakeCluster) { f.add(components.CDI, "1.64.0", "abort") },
			key:     components.CDI,
			desired: "1.66.0",
			wantErr: "not a listed version",
		},
		{
			name: "kube-ovn before its CRDs",
			setup: func(f *fakeCluster) {
				f.add(components.KubeOVN, "v1.15.32", "abort")
				f.add(components.KubeOVNCRDs, "1.15.32", "abort")
			},
			key:     components.KubeOVN,
			desired: "v1.15.35",
			wantErr: "kube-ovn-crds released 1.15.32",
		},
		{
			name:    "kube-ovn with no kube-ovn-crds HelmChart",
			setup:   func(f *fakeCluster) { f.add(components.KubeOVN, "v1.15.32", "abort") },
			key:     components.KubeOVN,
			desired: "v1.15.35",
			wantErr: "kube-ovn-crds has no HelmChart",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCluster()
			c.setup(f)
			ch := make(chan exec.StepMsg, 100)
			var err error
			f.run(t, func() {
				_, err = ensureComponentVersion(ch, testWrap, components.MustGet(c.key), c.desired, nil)
			})
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want it to contain %q", err, c.wantErr)
			}
			if len(f.patches) != 0 {
				t.Errorf("patched %v after a refused guard", f.patches)
			}
		})
	}
}

// TestEnsureComponentVersionSkipsWithoutAbort: a multus HelmChart from an
// older ruddervirt-setup has no failurePolicy. The step shows a warning and
// does not fail, and nothing is patched.
func TestEnsureComponentVersionSkipsWithoutAbort(t *testing.T) {
	f := newFakeCluster()
	f.add(components.Multus, "v4.3.118", "")
	ch := make(chan exec.StepMsg, 100)
	var res componentResult
	var err error
	f.run(t, func() {
		res, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.Multus), "4.3.204", nil)
	})
	if err != nil || res != componentUnchanged || len(f.patches) != 0 {
		t.Fatalf("ensureComponentVersion() = %v, %v, patches %v; want unchanged, nil, no patch", res, err, f.patches)
	}
	if out := drain(ch); !strings.Contains(out, "WARNING") || !strings.Contains(out, "failurePolicy unset") {
		t.Errorf("no failurePolicy warning in:\n%s", out)
	}
}

// TestEnsureComponentVersionWaitsForActiveJobs: an install Job that runs
// when the step starts and then finishes does not fail the patch.
func TestEnsureComponentVersionWaitsForActiveJobs(t *testing.T) {
	f := newFakeCluster()
	f.add(components.CDI, "1.64.0", "abort")
	f.activeJobs = []string{"helm-install-longhorn"}
	calls := 0
	respond := f.respond
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		if exectest.CmdContains(name, args, "get", "jobs", "-o", "json") {
			if calls++; calls > 1 {
				f.activeJobs = nil // the longhorn Job finished
			}
		}
		return respond(name, args)
	}}
	saved := installJobWait
	installJobWait.attempts, installJobWait.interval = 5, time.Millisecond
	defer func() { installJobWait = saved }()
	ch := make(chan exec.StepMsg, 100)
	var err error
	exectest.WithFakeRunner(r, func() {
		_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.CDI), "1.65.0", nil)
	})
	if err != nil || strings.Join(f.patches, "|") != `cdi {"spec":{"version":"1.65.0"}}` {
		t.Errorf("err = %v, patches = %v; want the patch after the wait", err, f.patches)
	}
	if out := drain(ch); !strings.Contains(out, "Waiting for the running install jobs (helm-install-longhorn) to finish") {
		t.Errorf("no wait message in:\n%s", out)
	}
}

func TestApplyKubeVirtCDIStep(t *testing.T) {
	t.Run("fresh install creates both HelmCharts with failurePolicy abort", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyKubeVirtCDIStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "1.9.1+fix.1", "1.65.0")
		})
		if err != nil {
			t.Fatalf("applyKubeVirtCDIStep() err = %v", err)
		}
		if len(f.applied) != 2 {
			t.Fatalf("applied %d manifests, want 2", len(f.applied))
		}
		for i, want := range []string{"chart: oci://ghcr.io/ruddervirt/charts/kubevirt", "chart: oci://ghcr.io/ruddervirt/charts/cdi"} {
			if !strings.Contains(f.applied[i], want) || !strings.Contains(f.applied[i], "failurePolicy: abort") {
				t.Errorf("apply %d does not contain %q and failurePolicy: abort:\n%s", i, want, f.applied[i])
			}
		}
		if f.charts["kubevirt"].Version != "1.9.1+fix.1" || f.charts["cdi"].Version != "1.65.0" {
			t.Errorf("versions = %q, %q", f.charts["kubevirt"].Version, f.charts["cdi"].Version)
		}
	})

	t.Run("a kubectl-applied install waits for stabilizer adoption", func(t *testing.T) {
		f := newFakeCluster()
		f.deployments["kubevirt/virt-operator"] = true
		f.deployments["cdi/cdi-operator"] = true
		ch := make(chan exec.StepMsg, 100)
		var err error
		r := f.run(t, func() {
			err = applyKubeVirtCDIStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "1.9.1+fix.1", "1.65.0")
		})
		if err != nil {
			t.Fatalf("applyKubeVirtCDIStep() err = %v", err)
		}
		if len(f.applied) != 0 || len(f.patches) != 0 {
			t.Errorf("changed a kubectl-applied install: applied %d, patches %v", len(f.applied), f.patches)
		}
		for _, c := range r.Calls {
			if strings.Contains(c, " apply ") {
				t.Errorf("ran %q over a kubectl-applied install", c)
			}
		}
		if out := drain(ch); strings.Count(out, "waiting for stabilizer adoption") != 2 {
			t.Errorf("output does not report the adoption wait for both:\n%s", out)
		}
	})

	t.Run("a failed operator lookup fails the step and applies nothing", func(t *testing.T) {
		f := newFakeCluster()
		f.deploymentErr = "Unable to connect to the server: net/http: TLS handshake timeout"
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyKubeVirtCDIStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "1.9.1+fix.1", "1.65.0")
		})
		if err == nil || !strings.Contains(err.Error(), "TLS handshake timeout") {
			t.Errorf("err = %v, want the kubectl error", err)
		}
		if len(f.applied) != 0 {
			t.Errorf("applied %d HelmCharts after a failed lookup, want none", len(f.applied))
		}
	})

	t.Run("existing HelmCharts get a version patch, KubeVirt first", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.KubeVirt, "1.8.2", "abort")
		f.add(components.CDI, "1.64.0", "abort")
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyKubeVirtCDIStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "1.9.1", "1.65.0")
		})
		if err != nil {
			t.Fatalf("applyKubeVirtCDIStep() err = %v", err)
		}
		want := `kubevirt {"spec":{"version":"1.9.1"}}|cdi {"spec":{"version":"1.65.0"}}`
		if got := strings.Join(f.patches, "|"); got != want || len(f.applied) != 0 {
			t.Errorf("patches = %s, applied %d; want %s and no apply", got, len(f.applied), want)
		}
	})
}

func TestApplyMultusStep(t *testing.T) {
	t.Run("fresh install renders the catalog version with failurePolicy abort", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyMultusStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "4.3.204")
		})
		if err != nil {
			t.Fatalf("applyMultusStep() err = %v", err)
		}
		if len(f.applied) != 1 || !strings.Contains(f.applied[0], "version: 4.3.204") || !strings.Contains(f.applied[0], "failurePolicy: abort") {
			t.Errorf("applied = %v", f.applied)
		}
	})

	t.Run("never installs a +v packaging", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyMultusStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "4.3.204+v1.3436")
		})
		if err == nil || len(f.applied) != 0 {
			t.Errorf("applyMultusStep(+v) = %v, applied %d; want an error and no apply", err, len(f.applied))
		}
	})

	t.Run("a box on the +v line steps to the plain chart", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.Multus, "4.3.204+v1.3436", "abort")
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyMultusStep(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "4.3.204")
		})
		if err != nil || strings.Join(f.patches, "|") != `multus {"spec":{"version":"4.3.204"}}` {
			t.Errorf("err = %v, patches = %v", err, f.patches)
		}
	})
}

func TestApplyMultusCRD(t *testing.T) {
	target := components.MustGet(components.Multus).Target
	waitedEstablished := func(r *exectest.FakeRunner) bool {
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "wait", "--for=condition=Established", "crd/"+multusCRDName) {
				return true
			}
		}
		return false
	}
	addCRDChart := func(f *fakeCluster, version string) {
		f.charts["multus-crd"] = &fakeChart{Version: version, Chart: "rke2-multus-crd", Repo: "https://rke2-charts.rancher.io", FailurePolicy: "abort"}
		f.released["multus-crd"] = version
	}

	t.Run("fresh install creates the HelmChart at the multus catalog target", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		var err error
		r := f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "") })
		if err != nil || len(f.applied) != 1 {
			t.Fatalf("applyMultusCRD() = %v, applied %d", err, len(f.applied))
		}
		for _, want := range []string{
			"kind: HelmChart", "name: multus-crd", "namespace: kube-system",
			"repo: https://rke2-charts.rancher.io", "chart: rke2-multus-crd", "version: " + target,
			"targetNamespace: kube-system", "takeOwnership: true", "forceConflicts: true", "failurePolicy: abort",
		} {
			if !strings.Contains(f.applied[0], want) {
				t.Errorf("multus-crd HelmChart does not contain %q:\n%s", want, f.applied[0])
			}
		}
		if !waitedEstablished(r) {
			t.Errorf("no wait for the CRD to be Established; calls = %v", r.Calls)
		}
	})

	t.Run("an older HelmChart gets a spec.version patch only", func(t *testing.T) {
		f := newFakeCluster()
		addCRDChart(f, "v4.3.118")
		ch := make(chan exec.StepMsg, 100)
		var err error
		r := f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "") })
		if err != nil || len(f.applied) != 0 || strings.Join(f.patches, "|") != `multus-crd {"spec":{"version":"`+target+`"}}` {
			t.Errorf("err = %v, applied %d, patches = %v", err, len(f.applied), f.patches)
		}
		if !waitedEstablished(r) {
			t.Error("no wait for the CRD to be Established")
		}
	})

	t.Run("a newer HelmChart is not downgraded", func(t *testing.T) {
		f := newFakeCluster()
		addCRDChart(f, "4.3.208")
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "") })
		if err != nil || len(f.applied) != 0 || len(f.patches) != 0 {
			t.Errorf("err = %v, applied %d, patches = %v; want no change", err, len(f.applied), f.patches)
		}
	})

	t.Run("an old k3s keeps a CRD that kubectl applied", func(t *testing.T) {
		f := newFakeCluster()
		f.noForce, f.nadCRD = true, true
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "") })
		if err != nil || len(f.applied) != 0 {
			t.Errorf("applyMultusCRD() = %v, applied %d; want a skip", err, len(f.applied))
		}
		if out := drain(ch); !strings.Contains(out, "WARNING") {
			t.Errorf("no warning in %q", out)
		}
	})

	t.Run("an old k3s with no CRD fails", func(t *testing.T) {
		f := newFakeCluster()
		f.noForce = true
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "") })
		if err == nil || !strings.Contains(err.Error(), "forceConflicts") || len(f.applied) != 0 {
			t.Errorf("applyMultusCRD() = %v, applied %d; want an error", err, len(f.applied))
		}
	})
}

func TestCreateKubeOvnCRDs(t *testing.T) {
	t.Run("creates the HelmChart at the kube-ovn release", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = createKubeOvnCRDs(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "v1.15.35")
		})
		if err != nil || len(f.applied) != 1 {
			t.Fatalf("createKubeOvnCRDs() = %v, applied %d", err, len(f.applied))
		}
		for _, want := range []string{
			"chart: oci://ghcr.io/ruddervirt/charts/kube-ovn-crds", "version: 1.15.35", "targetNamespace: kube-system",
			"takeOwnership: true", "forceConflicts: true", "failurePolicy: abort",
		} {
			if !strings.Contains(f.applied[0], want) {
				t.Errorf("kube-ovn-crds HelmChart does not contain %q:\n%s", want, f.applied[0])
			}
		}
	})

	t.Run("skips on a k3s without spec.forceConflicts", func(t *testing.T) {
		f := newFakeCluster()
		f.noForce = true
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = createKubeOvnCRDs(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", "v1.15.35")
		})
		if err != nil || len(f.applied) != 0 {
			t.Errorf("createKubeOvnCRDs() = %v, applied %d; want a skip", err, len(f.applied))
		}
	})
}

func TestInstallKubeOvnPutsMasterNodesInTheHelmChartConfig(t *testing.T) {
	f := newFakeCluster()
	masters := masterNodes{IPs: []string{"10.0.0.1"}, Selector: "node-role.kubernetes.io/control-plane"}
	ch := make(chan exec.StepMsg, 200)
	var err error
	f.run(t, func() {
		err = installKubeOvn(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", masters, "v1.15.35", "10.42.0.0/16", "10.43.0.0/16")
	})
	if err != nil {
		t.Fatalf("installKubeOvn() err = %v", err)
	}
	want := "label|config kube-ovn|chart kube-ovn|chart kube-ovn-crds"
	if got := strings.Join(f.events, "|"); got != want {
		t.Errorf("events = %s, want %s", got, want)
	}
	if !strings.Contains(f.configs["kube-ovn"], `masterNodes: ["10.0.0.1"]`) {
		t.Errorf("HelmChartConfig valuesContent = %q", f.configs["kube-ovn"])
	}
	if spec := f.applied[0][strings.Index(f.applied[0], "\nspec:"):]; strings.Contains(spec, "masterNodes") {
		t.Errorf("the kube-ovn HelmChart has masterNodes:\n%s", f.applied[0])
	}
}

func TestUpgradeExistingKubeOvn(t *testing.T) {
	masters := masterNodes{IPs: []string{"10.0.0.1"}, Selector: "node-role.kubernetes.io/control-plane"}
	joined := masterNodes{IPs: []string{"10.0.0.1", "10.0.0.2"}, Selector: masters.Selector}
	upgrade := func(t *testing.T, f *fakeCluster, m masterNodes, desired string) (string, error) {
		t.Helper()
		ch := make(chan exec.StepMsg, 200)
		var err error
		f.run(t, func() {
			state, _ := components.LoadHelmChart(componentKubectl, components.MustGet(components.KubeOVN))
			err = upgradeExistingKubeOvn(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", state, m, desired)
		})
		return drain(ch), err
	}

	t.Run("same masters: patches kube-ovn-crds, then kube-ovn, and applies nothing", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.KubeOVN, "v1.15.32", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
		f.add(components.KubeOVNCRDs, "1.15.32", "abort")
		if _, err := upgrade(t, f, masters, "v1.15.35"); err != nil {
			t.Fatalf("upgradeExistingKubeOvn() err = %v", err)
		}
		if got, want := strings.Join(f.events, "|"), "label|patch kube-ovn-crds|patch kube-ovn"; got != want {
			t.Errorf("events = %s, want %s", got, want)
		}
		if len(f.applied) != 0 || len(f.configs) != 0 {
			t.Errorf("applied %d HelmCharts and %d HelmChartConfigs, want none", len(f.applied), len(f.configs))
		}
	})

	t.Run("a joined node goes into the HelmChartConfig, not the HelmChart", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.KubeOVN, "v1.15.35", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
		f.add(components.KubeOVNCRDs, "1.15.35", "abort")
		f.jobUIDs["kube-ovn"] = 1
		out, err := upgrade(t, f, joined, "v1.15.35")
		if err != nil {
			t.Fatalf("upgradeExistingKubeOvn() err = %v\n%s", err, out)
		}
		if got, want := strings.Join(f.events, "|"), "label|config kube-ovn"; got != want {
			t.Errorf("events = %s, want %s", got, want)
		}
		if !strings.Contains(f.configs["kube-ovn"], `masterNodes: ["10.0.0.1", "10.0.0.2"]`) {
			t.Errorf("HelmChartConfig valuesContent = %q", f.configs["kube-ovn"])
		}
		if f.charts["kube-ovn"].ValuesContent != `masterNodes: ["10.0.0.1"]` || len(f.patches) != 0 {
			t.Error("the kube-ovn HelmChart changed")
		}
		if !strings.Contains(out, "Waiting for a new helm-install-kube-ovn job to complete") {
			t.Errorf("did not wait for the new install job:\n%s", out)
		}
	})

	t.Run("an existing HelmChartConfig overrides the HelmChart list", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.KubeOVN, "v1.15.35", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
		f.add(components.KubeOVNCRDs, "1.15.35", "abort")
		f.configs["kube-ovn"] = "\n    masterNodes: [\"10.0.0.1\", \"10.0.0.2\"]"
		if _, err := upgrade(t, f, joined, "v1.15.35"); err != nil {
			t.Fatalf("upgradeExistingKubeOvn() err = %v", err)
		}
		if got := strings.Join(f.events, "|"); got != "label" {
			t.Errorf("events = %s, want only the label: the config already lists both nodes", got)
		}
	})

	t.Run("an older box gets kube-ovn-crds at the live release, then upgrades", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.KubeOVN, "v1.15.32", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
		if out, err := upgrade(t, f, masters, "v1.15.35"); err != nil {
			t.Fatalf("upgradeExistingKubeOvn() err = %v\n%s", err, out)
		}
		if got, want := strings.Join(f.events, "|"), "label|chart kube-ovn-crds|patch kube-ovn-crds|patch kube-ovn"; got != want {
			t.Errorf("events = %s, want %s", got, want)
		}
		if len(f.applied) != 1 || !strings.Contains(f.applied[0], "version: 1.15.32") {
			t.Errorf("kube-ovn-crds was not created at the live release 1.15.32: %v", f.applied)
		}
	})

	t.Run("a box with no kube-ovn-crds on an old k3s keeps kube-ovn with a warning", func(t *testing.T) {
		f := newFakeCluster()
		f.noForce = true
		f.add(components.KubeOVN, "v1.15.32", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
		out, err := upgrade(t, f, masters, "v1.15.35")
		if err != nil {
			t.Fatalf("upgradeExistingKubeOvn() err = %v, want a warning and no error", err)
		}
		if len(f.patches) != 0 || len(f.applied) != 0 {
			t.Errorf("patches %v, applied %d; want no change", f.patches, len(f.applied))
		}
		if !strings.Contains(out, "kube-ovn stays at v1.15.32") {
			t.Errorf("no warning that kube-ovn stays:\n%s", out)
		}
	})

	t.Run("guards stop the change before any label or apply", func(t *testing.T) {
		for name, setup := range map[string]func(f *fakeCluster){
			"an install job is active": func(f *fakeCluster) { f.activeJobs = []string{"helm-install-stabilizer"} },
			"failurePolicy is unset":   func(f *fakeCluster) { f.charts["kube-ovn"].FailurePolicy = "" },
		} {
			f := newFakeCluster()
			f.add(components.KubeOVN, "v1.15.35", "abort").ValuesContent = `masterNodes: ["10.0.0.1"]`
			setup(f)
			if _, err := upgrade(t, f, joined, "v1.15.35"); err == nil {
				t.Errorf("%s: err = nil, want a refusal", name)
			}
			if len(f.events) != 0 {
				t.Errorf("%s: events = %v, want none", name, f.events)
			}
		}
	})
}

// TestApplyAndWaitForJob: a changed object waits for a new install Job. An
// unchanged object starts no Job, so it does not wait for one.
func TestApplyAndWaitForJob(t *testing.T) {
	masters := []string{"10.0.0.1", "10.0.0.2"}
	apply := func(ch chan exec.StepMsg) func() error {
		return func() error { return applyKubeOvnConfig(ch, testWrap, noWriteFile, "/usr/local/bin/kubectl", masters) }
	}

	t.Run("changed: waits for the new job", func(t *testing.T) {
		f := newFakeCluster()
		f.released["kube-ovn"] = "v1.15.35"
		f.jobUIDs["kube-ovn"] = 1
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyAndWaitForJob(ch, testWrap, "helmchartconfig.helm.cattle.io", "kube-ovn", "helm-install-kube-ovn", apply(ch), nil)
		})
		out := drain(ch)
		if err != nil || !strings.Contains(out, "Waiting for a new helm-install-kube-ovn job to complete") {
			t.Errorf("err = %v; want a wait for the new job:\n%s", err, out)
		}
	})

	t.Run("unchanged: no wait for a job that never comes", func(t *testing.T) {
		f := newFakeCluster()
		f.released["kube-ovn"] = "v1.15.35"
		ch := make(chan exec.StepMsg, 100)
		f.run(t, func() { _ = apply(ch)() }) // the live config now has these bytes
		f.jobUIDs["kube-ovn"] = 7
		calledUnchanged := false
		var err error
		f.run(t, func() {
			err = applyAndWaitForJob(ch, testWrap, "helmchartconfig.helm.cattle.io", "kube-ovn", "helm-install-kube-ovn", apply(ch),
				func() error { calledUnchanged = true; return nil })
		})
		out := drain(ch)
		if err != nil || !calledUnchanged || strings.Contains(out, "Waiting for a new") {
			t.Errorf("err = %v, unchanged called = %v; want no wait for a new job:\n%s", err, calledUnchanged, out)
		}
		if f.jobUIDs["kube-ovn"] != 7 {
			t.Errorf("a new install job started for an unchanged config")
		}
	})
}

// respondWith runs fn against f with a hook that sees each kubectl call
// before the fake cluster answers it.
func (f *fakeCluster) respondWith(t *testing.T, hook func(name string, args []string), fn func()) {
	t.Helper()
	savedJobs, savedRelease := installJobWait, releaseWait
	installJobWait.attempts, installJobWait.interval = 5, time.Millisecond
	releaseWait.attempts, releaseWait.interval = 5, time.Millisecond
	t.Cleanup(func() { installJobWait, releaseWait = savedJobs, savedRelease })
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		hook(name, args)
		return f.respond(name, args)
	}}
	exectest.WithFakeRunner(r, fn)
}

// TestEnsureComponentVersionRereadsAfterTheJobWait: stabilizer upgrades the
// component while ruddervirt-setup waits for its install job. The decision
// uses the HelmChart as it is after the wait, so nothing moves it back.
func TestEnsureComponentVersionRereadsAfterTheJobWait(t *testing.T) {
	f := newFakeCluster()
	f.add(components.KubeVirt, "1.8.2", "abort")
	f.activeJobs = []string{"helm-install-kubevirt"} // the upgrade of stabilizer
	calls := 0
	ch := make(chan exec.StepMsg, 100)
	var res componentResult
	var err error
	f.respondWith(t, func(name string, args []string) {
		if exectest.CmdContains(name, args, "get", "jobs", "-o", "json") {
			if calls++; calls > 1 {
				f.charts["kubevirt"].Version = "1.9.1+fix.1"
				f.released["kubevirt"] = "1.9.1+fix.1"
				f.activeJobs = nil
			}
		}
	}, func() {
		res, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.KubeVirt), "1.9.1", nil)
	})
	if err != nil || res != componentUnchanged || len(f.rawPatches) != 0 {
		t.Fatalf("ensureComponentVersion() = %v, %v, patches %v; want unchanged with no patch", res, err, f.rawPatches)
	}
	if out := drain(ch); !strings.Contains(out, "newer than 1.9.1. Keeping 1.9.1+fix.1") {
		t.Errorf("no keep message in:\n%s", out)
	}
}

// TestEnsureComponentVersionPatchTestsTheReadVersion: the patch carries a
// test of the version that the guards read. When stabilizer changes the
// version between the read and the patch, the API server refuses it.
func TestEnsureComponentVersionPatchTestsTheReadVersion(t *testing.T) {
	t.Run("the patch tests the live version", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.CDI, "1.64.0", "abort")
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.CDI), "1.65.0", nil)
		})
		want := `cdi [{"op":"test","path":"/spec/version","value":"1.64.0"},{"op":"replace","path":"/spec/version","value":"1.65.0"}]`
		if err != nil || strings.Join(f.rawPatches, "|") != want {
			t.Errorf("err = %v, patches = %v, want %s", err, f.rawPatches, want)
		}
	})

	for _, tc := range []struct {
		name, moved string
		wantErr     bool
	}{
		{"stabilizer moved it to the target or newer", "1.9.1+fix.1", false},
		{"stabilizer moved it, but not far enough", "1.9.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCluster()
			f.add(components.KubeVirt, "1.8.2", "abort")
			ch := make(chan exec.StepMsg, 100)
			var err error
			f.respondWith(t, func(name string, args []string) {
				if exectest.CmdContains(name, args, "patch", "helmchart.helm.cattle.io") {
					f.charts["kubevirt"].Version = tc.moved
				}
			}, func() {
				_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.KubeVirt), "1.9.1+fix.1", nil)
			})
			if f.refused != 1 || len(f.patches) != 0 || f.charts["kubevirt"].Version != tc.moved {
				t.Fatalf("refused %d, patches %v, version %s; want one refused patch and %s kept", f.refused, f.patches, f.charts["kubevirt"].Version, tc.moved)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want error %v", err, tc.wantErr)
			}
			if out := drain(ch); !strings.Contains(out, "changed from 1.8.2 to "+tc.moved+" in the meantime") {
				t.Errorf("no message about the change in:\n%s", out)
			}
		})
	}
}

// TestEnsureComponentVersionStuckJobs: a stuck install job (a failed release
// under abort) blocks a change of its own component, but not of another.
func TestEnsureComponentVersionStuckJobs(t *testing.T) {
	t.Run("its own job is stuck", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.CDI, "1.64.0", "abort")
		f.stuckJobs = []string{"helm-install-cdi"}
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.CDI), "1.65.0", nil)
		})
		if err == nil || !strings.Contains(err.Error(), "waits for operator intervention") || !strings.Contains(err.Error(), "-n cdi get secret") {
			t.Errorf("err = %v, want the failed-release error for namespace cdi", err)
		}
		if len(f.rawPatches) != 0 {
			t.Errorf("patched %v", f.rawPatches)
		}
	})

	t.Run("another job is stuck", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.CDI, "1.64.0", "abort")
		f.stuckJobs = []string{"helm-install-ruddervirt-storage-profiles"}
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.CDI), "1.65.0", nil)
		})
		if err != nil || strings.Join(f.patches, "|") != `cdi {"spec":{"version":"1.65.0"}}` {
			t.Errorf("err = %v, patches = %v; want the patch", err, f.patches)
		}
		if out := drain(ch); !strings.Contains(out, "WARNING: these install jobs wait for operator intervention") {
			t.Errorf("no warning in:\n%s", out)
		}
	})

	t.Run("the release fails after the patch", func(t *testing.T) {
		f := newFakeCluster()
		f.add(components.CDI, "1.64.0", "abort")
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.respondWith(t, func(name string, args []string) {
			if exectest.CmdContains(name, args, "patch", "helmchart.helm.cattle.io") {
				f.stuckJobs = []string{"helm-install-cdi"}
			}
		}, func() {
			_, err = ensureComponentVersion(ch, testWrap, components.MustGet(components.CDI), "1.65.0", nil)
		})
		if err == nil || !strings.Contains(err.Error(), "waits for operator intervention") {
			t.Errorf("err = %v, want the failed-release error", err)
		}
	})
}

// TestEnsureComponentVersionCreateRace: stabilizer adoption creates the
// HelmChart between the read and the create. kubectl create fails, and the
// HelmChart of stabilizer stays as it is.
func TestEnsureComponentVersionCreateRace(t *testing.T) {
	f := newFakeCluster()
	ch := make(chan exec.StepMsg, 100)
	var res componentResult
	var err error
	f.respondWith(t, func(name string, args []string) {
		if exectest.CmdContains(name, args, "create", "-f") {
			f.add(components.KubeVirt, "1.9.1+fix.1", "abort")
		}
	}, func() {
		res, err = applyKubeVirtCDIStepOnly(ch, components.KubeVirt, "1.9.1")
	})
	if err != nil || res != componentUnchanged {
		t.Fatalf("ensureComponentVersion() = %v, %v; want unchanged, nil", res, err)
	}
	if f.creates != 1 || len(f.rawPatches) != 0 || f.charts["kubevirt"].Version != "1.9.1+fix.1" {
		t.Errorf("creates %d, patches %v, version %s; want one refused create and the stabilizer HelmChart kept",
			f.creates, f.rawPatches, f.charts["kubevirt"].Version)
	}
	if out := drain(ch); !strings.Contains(out, "created by someone else") {
		t.Errorf("no message about the other writer in:\n%s", out)
	}
}

// applyKubeVirtCDIStepOnly runs ensureComponentVersion with the create
// callback of applyKubeVirtCDIStep for one component.
func applyKubeVirtCDIStepOnly(ch chan<- exec.StepMsg, key, version string) (componentResult, error) {
	for _, kc := range kubevirtCDICharts {
		if kc.Name != key {
			continue
		}
		return ensureComponentVersion(ch, testWrap, components.MustGet(key), version, func(target string) error {
			return manifests.RenderAndCreate(ch, testWrap, noWriteFile, kubectlBinPath, kc.Manifest, kc.Name+"-helmchart", []manifests.Placeholder{
				{Token: kc.Token, Value: target},
			})
		})
	}
	return componentUnchanged, fmt.Errorf("no chart %s", key)
}

// TestApplyMultusCRDFollowsTheAdoptionGuards: on a box with a multus
// HelmChart and no multus-crd HelmChart, ruddervirt-setup creates multus-crd
// only where stabilizer would adopt it, and at the release multus runs.
func TestApplyMultusCRDFollowsTheAdoptionGuards(t *testing.T) {
	for _, tc := range []struct {
		name, multus, policy string
		wantVersion          string // "" means no create
	}{
		{"multus on the +v packaging", "4.3.204+v1.3436", "abort", ""},
		{"multus not claimed", "4.3.204", "", ""},
		{"multus with no multus-crd chart", "v4.3.118", "abort", ""},
		{"multus at an older listed release", "4.3.204", "abort", "4.3.204"},
		{"multus at the target", "4.3.208", "abort", "4.3.208"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCluster()
			f.add(components.Multus, tc.multus, tc.policy)
			f.nadCRD = true
			ch := make(chan exec.StepMsg, 100)
			var err error
			f.run(t, func() { err = applyMultusCRD(ch, testWrap, noWriteFile, kubectlBinPath, "4.3.208") })
			if err != nil {
				t.Fatalf("applyMultusCRD() = %v", err)
			}
			out := drain(ch)
			if tc.wantVersion == "" {
				if len(f.applied) != 0 || f.charts["multus-crd"] != nil {
					t.Errorf("created multus-crd; want no create")
				}
				if !strings.Contains(out, "WARNING: the multus-crd HelmChart was not created") {
					t.Errorf("no warning in:\n%s", out)
				}
				return
			}
			if len(f.applied) != 1 || f.charts["multus-crd"] == nil || f.charts["multus-crd"].Version != tc.wantVersion {
				t.Errorf("applied %d, multus-crd %+v; want a create at %s", len(f.applied), f.charts["multus-crd"], tc.wantVersion)
			}
		})
	}
}
