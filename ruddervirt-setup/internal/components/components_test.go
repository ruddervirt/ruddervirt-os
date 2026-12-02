// SPDX-License-Identifier: GPL-3.0-only

package components

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in   string
		want Version
		ok   bool
	}{
		{"1.9.1", Version{1, 9, 1, 0, ""}, true},
		{"v1.15.35", Version{1, 15, 35, 0, ""}, true},
		{"1.9.1+fix.2", Version{1, 9, 1, 2, ""}, true},
		{"v4.3.017", Version{4, 3, 17, 0, ""}, true},
		{"4.3.204+v1.3436", Version{4, 3, 204, 0, "+v1.3436"}, true},
		{"", Version{}, false},
		{"1.9", Version{}, false},
		{"1.9.1-rc1", Version{}, false},
		{"1.9.1+build1", Version{}, false},
		{"1.9.1+fix.1+v1.2", Version{}, false},
		{" 1.9.1", Version{}, false},
		{"1.9.1" + strings.Repeat("0", MaxVersionLen), Version{}, false},
	}
	for _, c := range cases {
		got, ok := ParseVersion(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ParseVersion(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.9.1+fix.1", "1.9.1", 1},
		{"1.9.1", "v1.9.1", 0},
		{"4.3.204+v1.3436", "4.3.204", 0}, // a build suffix compares equal
		{"v4.3.118", "4.3.204", -1},
		{"v4.3.017", "v4.3.118", -1},
		{"1.10.0", "1.9.9", 1},
	}
	for _, c := range cases {
		if got, ok := CompareVersions(c.a, c.b); !ok || got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, %v; want %d", c.a, c.b, got, ok, c.want)
		}
	}
	if _, ok := CompareVersions("latest", "1.0.0"); ok {
		t.Error("CompareVersions accepted a version that does not parse")
	}
}

func TestAtLeastRelease(t *testing.T) {
	if !AtLeastRelease("1.15.35", "v1.15.35") || !AtLeastRelease("1.15.35+fix.1", "v1.15.35") {
		t.Error("the same release must count as released")
	}
	if AtLeastRelease("1.15.32", "v1.15.35") || AtLeastRelease("", "v1.15.35") {
		t.Error("an older or unknown release must not count")
	}
}

func TestCanonical(t *testing.T) {
	kv, cdi, multus := MustGet(KubeVirt), MustGet(CDI), MustGet(Multus)
	cases := []struct {
		c    Component
		in   string
		want string
		ok   bool
	}{
		{kv, "1.9.1+fix.1", "1.9.1+fix.1", true},
		{kv, "v1.9.1", "1.9.1", true}, // a configuration from an older ruddervirt-setup
		{cdi, "v1.65.0", "1.65.0", true},
		{multus, "v4.3.118", "v4.3.118", true},
		{multus, "4.3.204+v1.3436", "", false}, // never the "+v" packaging
		{kv, "1.10.0", "", false},
	}
	for _, c := range cases {
		got, ok := c.c.Canonical(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("%s.Canonical(%q) = %q, %v; want %q, %v", c.c.Key, c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestNewerListed(t *testing.T) {
	kv := MustGet(KubeVirt)
	if got := kv.NewerListed("1.8.2"); !reflect.DeepEqual(got, []string{"1.9.1+fix.1", "1.9.1"}) {
		t.Errorf("NewerListed(1.8.2) = %v", got)
	}
	if got := kv.NewerListed("1.9.1+fix.1"); len(got) != 0 {
		t.Errorf("NewerListed(target) = %v, want none", got)
	}
	if got := kv.NewerListed(""); len(got) != len(kv.Versions) {
		t.Errorf("NewerListed(unknown) = %v, want every listed version", got)
	}
}

func TestCheckTransition(t *testing.T) {
	step := Component{Key: "x", MaxMinorStep: 1, Versions: []ListedVersion{
		{Version: "1.1.0"}, {Version: "1.2.0"}, {Version: "1.3.0"}, {Version: "2.0.0"}, {Version: "1.3.1", MinFrom: "1.2.0"},
	}}
	cases := []struct {
		cur, tgt, wantErr string
	}{
		{"1.1.0", "1.2.0", ""},
		{"1.1.0", "1.3.0", "at most 1 per step"},
		{"1.2.0", "1.1.0", "refusing to downgrade"},
		{"1.3.0", "2.0.0", "cross-major"},
		{"1.1.0", "1.9.0", "not a listed version"},
		{"garbage", "1.2.0", "not a chart version"},
		{"1.1.5", "1.3.1", "at most 1 per step"},
		{"1.2.0", "1.3.1", ""},
	}
	for _, c := range cases {
		err := step.CheckTransition(c.cur, c.tgt)
		if (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("CheckTransition(%s, %s) = %v, want %q", c.cur, c.tgt, err, c.wantErr)
		}
	}
}

func TestPlanVersionPatch(t *testing.T) {
	kv := MustGet(KubeVirt)
	ok := HelmChartState{Exists: true, Version: "1.9.1", Chart: kv.Chart, FailurePolicy: "abort", ValuesContent: "keep: me"}

	patch, err := PlanVersionPatch(PatchInput{Component: kv, State: ok, Target: "1.9.1+fix.1"})
	if err != nil {
		t.Fatalf("PlanVersionPatch() err = %v", err)
	}
	var got []map[string]string
	if err := json.Unmarshal(patch, &got); err != nil {
		t.Fatal(err)
	}
	// A test of the version that the guards read, then a replace of
	// spec.version and nothing else.
	want := []map[string]string{
		{"op": "test", "path": "/spec/version", "value": "1.9.1"},
		{"op": "replace", "path": "/spec/version", "value": "1.9.1+fix.1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("patch = %s, want %v", patch, want)
	}

	kubeOvn := MustGet(KubeOVN)
	ovn := HelmChartState{Exists: true, Version: "v1.15.32", Chart: kubeOvn.Chart, Repo: kubeOvn.Repo, FailurePolicy: "abort"}
	refused := []struct {
		name    string
		in      PatchInput
		wantErr string
	}{
		{"missing HelmChart", PatchInput{Component: kv, Target: "1.9.1+fix.1"}, "no HelmChart"},
		{"chartContent", PatchInput{Component: kv, State: with(ok, func(s *HelmChartState) { s.HasChartContent = true }), Target: "1.9.1+fix.1"}, "spec.chartContent"},
		{"other chart", PatchInput{Component: kv, State: with(ok, func(s *HelmChartState) { s.Chart = "kubevirt" }), Target: "1.9.1+fix.1"}, "not chart"},
		{"same version", PatchInput{Component: kv, State: ok, Target: "1.9.1"}, "already at"},
		{"unlisted", PatchInput{Component: kv, State: ok, Target: "1.10.0"}, "not a listed version"},
		{"downgrade", PatchInput{Component: kv, State: with(ok, func(s *HelmChartState) { s.Version = "1.9.1+fix.1" }), Target: "1.9.1"}, "downgrade"},
		{"minor step", PatchInput{Component: Component{Key: "x", Chart: "c", MaxMinorStep: 0, Versions: []ListedVersion{{Version: "1.2.0"}}},
			State: HelmChartState{Exists: true, Version: "1.1.0", Chart: "c", FailurePolicy: "abort"}, Target: "1.2.0"}, "at most 0 per step"},
		{"failurePolicy", PatchInput{Component: kv, State: with(ok, func(s *HelmChartState) { s.FailurePolicy = "" }), Target: "1.9.1+fix.1"}, "failurePolicy unset"},
		{"job active", PatchInput{Component: kv, State: ok, Target: "1.9.1+fix.1", ActiveJobs: []string{"helm-install-cdi"}}, "helm-install-cdi"},
		{"no CRD chart", PatchInput{Component: kubeOvn, State: ovn, Target: "v1.15.35"}, "kube-ovn-crds has no HelmChart"},
		{"CRDs not released", PatchInput{Component: kubeOvn, State: ovn, Target: "v1.15.35", CRDsChartExists: true, CRDsReleased: "1.15.32"}, "released 1.15.32"},
	}
	for _, c := range refused {
		if _, err := PlanVersionPatch(c.in); err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: PlanVersionPatch() = %v, want an error containing %q", c.name, err, c.wantErr)
		}
	}
	if _, err := PlanVersionPatch(PatchInput{Component: kubeOvn, State: ovn, Target: "v1.15.35", CRDsChartExists: true, CRDsReleased: "1.15.35"}); err != nil {
		t.Errorf("kube-ovn with its CRDs released: PlanVersionPatch() = %v, want nil", err)
	}
}

func with(s HelmChartState, f func(*HelmChartState)) HelmChartState {
	f(&s)
	return s
}

// TestCatalogRules checks the rules of stabilizer that ruddervirt-setup
// relies on, so a bad copy of the catalog fails here.
func TestCatalogRules(t *testing.T) {
	for _, key := range []string{KubeVirt, CDI, KubeOVNCRDs, KubeOVN, Multus} {
		c, ok := Get(key)
		if !ok {
			t.Fatalf("catalog has no component %q", key)
		}
		if newest := c.Versions[len(c.Versions)-1].Version; newest != c.Target {
			t.Errorf("%s: target %s is not the newest listed version %s", key, c.Target, newest)
		}
		for _, v := range c.Versions {
			if p, _ := ParseVersion(v.Version); p.Build != "" {
				t.Errorf("%s lists %s, which has a build suffix", key, v.Version)
			}
		}
	}
	if HelmChartNamespace() != "kube-system" {
		t.Errorf("helmchart_namespace = %q", HelmChartNamespace())
	}
	if MustGet(KubeOVN).CRDsFrom != KubeOVNCRDs {
		t.Error("kube-ovn must take its CRDs from kube-ovn-crds")
	}
}

// TestListInstallJobs: an active install job with no ready pod for
// InstallStuckAfter is stuck, like in stabilizer. A job that misses the
// ready count or the start time still counts as running, so it blocks.
func TestListInstallJobs(t *testing.T) {
	fixed := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	saved := now
	now = func() time.Time { return fixed }
	defer func() { now = saved }()
	ago := func(d time.Duration) string { return fixed.Add(-d).Format(time.RFC3339) }
	items := []map[string]any{
		{"metadata": map[string]any{"name": "helm-install-cdi"}, "status": map[string]any{"active": 1, "ready": 1, "startTime": ago(time.Hour)}},
		{"metadata": map[string]any{"name": "helm-install-storage"}, "status": map[string]any{"active": 1, "ready": 0, "startTime": ago(18 * time.Hour)}},
		{"metadata": map[string]any{"name": "helm-install-young"}, "status": map[string]any{"active": 1, "ready": 0, "startTime": ago(5 * time.Minute)}},
		{"metadata": map[string]any{"name": "helm-install-noready"}, "status": map[string]any{"active": 1, "startTime": ago(time.Hour)}},
		{"metadata": map[string]any{"name": "helm-install-nostart"}, "status": map[string]any{"active": 1, "ready": 0}},
		{"metadata": map[string]any{"name": "helm-install-done"}, "status": map[string]any{"active": 0, "ready": 0, "startTime": ago(time.Hour)}},
		{"metadata": map[string]any{"name": "other-job"}, "status": map[string]any{"active": 1, "ready": 0, "startTime": ago(time.Hour)}},
	}
	out, _ := json.Marshal(map[string]any{"items": items})
	kubectl := func(args ...string) ([]byte, error) { return out, nil }

	jobs, err := ListInstallJobs(kubectl)
	if err != nil {
		t.Fatal(err)
	}
	wantRunning := []string{"helm-install-cdi", "helm-install-young", "helm-install-noready", "helm-install-nostart"}
	if !reflect.DeepEqual(jobs.Running, wantRunning) || !reflect.DeepEqual(jobs.Stuck, []string{"helm-install-storage"}) {
		t.Errorf("ListInstallJobs() = %+v, want running %v and stuck [helm-install-storage]", jobs, wantRunning)
	}
	if active, _ := ActiveInstallJobs(kubectl); !reflect.DeepEqual(active, wantRunning) {
		t.Errorf("ActiveInstallJobs() = %v, want %v", active, wantRunning)
	}
	if !jobs.IsStuck(Component{HelmChart: "storage"}) || jobs.IsStuck(Component{HelmChart: "cdi"}) {
		t.Error("IsStuck does not match the stuck list")
	}

	one, _ := json.Marshal(items[1])
	if stuck, err := InstallJobStuck(func(args ...string) ([]byte, error) { return one, nil }, "helm-install-storage"); err != nil || !stuck {
		t.Errorf("InstallJobStuck() = %v, %v, want true", stuck, err)
	}
	missing := func(args ...string) ([]byte, error) { return []byte("NotFound"), errors.New("exit 1") }
	if stuck, err := InstallJobStuck(missing, "helm-install-gone"); err != nil || stuck {
		t.Errorf("InstallJobStuck(missing) = %v, %v, want false, nil", stuck, err)
	}
}

func TestTargetNamespace(t *testing.T) {
	for key, want := range map[string]string{KubeVirt: "kubevirt", CDI: "cdi", KubeOVN: "kube-system", Multus: "kube-system", MultusCRD: "kube-system"} {
		if got := MustGet(key).TargetNamespace(); got != want {
			t.Errorf("%s TargetNamespace() = %q, want %q", key, got, want)
		}
	}
}
