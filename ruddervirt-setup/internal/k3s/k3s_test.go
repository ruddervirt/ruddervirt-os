// SPDX-License-Identifier: GPL-3.0-only

package k3s

import (
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/exec/exectest"
	"ruddervirt-setup/internal/network"
)

func TestParseInstalledK3sVersionOutput(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"normal two-line output", "k3s version v1.34.5+k3s1 (abcdef12)\ngo version go1.23.4\n", "v1.34.5+k3s1", true},
		{"unparseable version token", "k3s version garbage\n", "", false},
		{"empty output", "", "", false},
		{"no k3s version line", "go version go1.23.4\n", "", false},
	}
	for _, c := range cases {
		got, ok := parseInstalledK3sVersionOutput(c.in)
		if ok != c.ok {
			t.Errorf("%s: parseInstalledK3sVersionOutput(%q) ok = %v, want %v", c.name, c.in, ok, c.ok)
			continue
		}
		if ok && got != c.want {
			t.Errorf("%s: parseInstalledK3sVersionOutput(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestParseK3sVersion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want parsedK3sVersion
		ok   bool
	}{
		{"final release", "v1.34.5+k3s1", parsedK3sVersion{major: 1, minor: 34, patch: 5, build: 1}, true},
		{"release candidate", "v1.34.5-rc1+k3s1", parsedK3sVersion{major: 1, minor: 34, patch: 5, hasRC: true, rc: 1, build: 1}, true},
		{"unparseable", "garbage", parsedK3sVersion{}, false},
		{"missing +k3sN suffix", "v1.34.5", parsedK3sVersion{}, false},
	}
	for _, c := range cases {
		got, ok := ParseK3sVersion(c.in)
		if ok != c.ok {
			t.Errorf("%s: ParseK3sVersion(%q) ok = %v, want %v", c.name, c.in, ok, c.ok)
			continue
		}
		if ok && got != c.want {
			t.Errorf("%s: ParseK3sVersion(%q) = %+v, want %+v", c.name, c.in, got, c.want)
		}
	}
}

func TestCompareK3sVersions(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want int // sign only
		ok   bool
	}{
		{"equal", "v1.34.5+k3s1", "v1.34.5+k3s1", 0, true},
		{"a newer minor", "v1.35.0+k3s1", "v1.34.5+k3s1", 1, true},
		{"a older patch", "v1.34.4+k3s1", "v1.34.5+k3s1", -1, true},
		{"rc sorts below final of same version", "v1.34.5-rc1+k3s1", "v1.34.5+k3s1", -1, true},
		{"final sorts above rc of same version", "v1.34.5+k3s1", "v1.34.5-rc1+k3s1", 1, true},
		{"higher build sorts above", "v1.34.5+k3s2", "v1.34.5+k3s1", 1, true},
		{"unparseable a", "garbage", "v1.34.5+k3s1", 0, false},
		{"unparseable b", "v1.34.5+k3s1", "garbage", 0, false},
	}
	for _, c := range cases {
		got, ok := CompareK3sVersions(c.a, c.b)
		if ok != c.ok {
			t.Errorf("%s: CompareK3sVersions(%q, %q) ok = %v, want %v", c.name, c.a, c.b, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		sign := 0
		if got > 0 {
			sign = 1
		} else if got < 0 {
			sign = -1
		}
		if sign != c.want {
			t.Errorf("%s: CompareK3sVersions(%q, %q) = %d (sign %d), want sign %d", c.name, c.a, c.b, got, sign, c.want)
		}
	}
}

// testOutputMsg replaces stepOutputMsg of package main, which this package
// cannot see. It comes through the wrap parameter of the step functions.
type testOutputMsg string

func testWrap(l string) exec.StepMsg { return testOutputMsg(l) }

// drainStrings collects each testOutputMsg sent to ch, and does not block.
// Callers still keep ch open, so it reads only the messages that are already
// in the buffer.
func drainStrings(ch chan exec.StepMsg) []string {
	var out []string
	for {
		select {
		case msg := <-ch:
			if s, ok := msg.(testOutputMsg); ok {
				out = append(out, string(s))
			}
		default:
			return out
		}
	}
}

func TestApplyStorageEngine(t *testing.T) {
	t.Run("unknown engine errors without touching the runner", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			t.Errorf("unexpected command for unknown engine: %s %v", name, args)
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() {
			err = applyStorageEngine(ch, testWrap, func(string, []byte) error { return nil }, "/usr/local/bin/kubectl", "made-up-engine")
		})
		if err == nil {
			t.Fatal("applyStorageEngine(made-up-engine) err = nil, want an error")
		}
	})

	t.Run("longhorn dispatches to applyGenericStorageEngine", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() {
			err = applyStorageEngine(ch, testWrap, func(string, []byte) error { return nil }, "/usr/local/bin/kubectl", "longhorn")
		})
		if err != nil {
			t.Fatalf("applyStorageEngine(longhorn) err = %v, want nil", err)
		}
		lines := strings.Join(drainStrings(ch), "\n")
		if !strings.Contains(lines, "Applying longhorn") {
			t.Errorf("output = %q, want it to mention applying longhorn", lines)
		}
	})
}

var rookCephTestPaths = []string{
	"/etc/ruddervirt/manifests/rook-ceph-operator-helmchart.yaml",
	"/etc/ruddervirt/manifests/rook-ceph-cluster-helmchart.yaml",
}

func TestApplyRookCeph(t *testing.T) {
	t.Run("success path applies, waits for the CRD, then waits for Ready", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = applyRookCeph(ch, testWrap, "/usr/local/bin/kubectl", rookCephTestPaths) })
		if err != nil {
			t.Fatalf("applyRookCeph() err = %v, want nil", err)
		}
	})

	t.Run("apply failure short-circuits before any wait", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			if exectest.CmdContains(name, args, "apply", "-f") {
				return exectest.Outcome{Err: exectest.ErrFake}
			}
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = applyRookCeph(ch, testWrap, "/usr/local/bin/kubectl", rookCephTestPaths) })
		if err == nil {
			t.Fatal("applyRookCeph() err = nil, want an error")
		}
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "cephcluster") {
				t.Errorf("expected no cephcluster wait after apply failed, but saw call %q", c)
			}
		}
	})
}

func TestApplyGenericStorageEngine(t *testing.T) {
	t.Run("success path", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() {
			err = applyGenericStorageEngine(ch, testWrap, "/usr/local/bin/kubectl", "openebs", []string{"/etc/ruddervirt/manifests/openebs-helmchart.yaml"}, "openebs", "local.csi.openebs.io")
		})
		if err != nil {
			t.Fatalf("applyGenericStorageEngine() err = %v, want nil", err)
		}
	})

	t.Run("apply failure short-circuits before CSI-driver polling", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			if exectest.CmdContains(name, args, "apply", "-f") {
				return exectest.Outcome{Err: exectest.ErrFake}
			}
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() {
			err = applyGenericStorageEngine(ch, testWrap, "/usr/local/bin/kubectl", "longhorn", []string{"/etc/ruddervirt/manifests/longhorn-helmchart.yaml"}, "longhorn-system", "driver.longhorn.io")
		})
		if err == nil {
			t.Fatal("applyGenericStorageEngine() err = nil, want an error")
		}
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "csidriver") {
				t.Errorf("expected no CSI-driver poll after apply failed, but saw call %q", c)
			}
		}
	})
}

func TestWaitForKubeOvnHealthy(t *testing.T) {
	t.Run("success path waits for every core workload", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = waitForKubeOvnHealthy(ch, testWrap, "/usr/local/bin/kubectl") })
		if err != nil {
			t.Fatalf("waitForKubeOvnHealthy() err = %v, want nil", err)
		}
		for _, w := range KubeOvnCoreWorkloads {
			found := false
			for _, c := range r.Calls {
				if exectest.CmdContains("", strings.Fields(c), "rollout", "status", w.Kind+"/"+w.Name) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected a rollout-status check for %s/%s, calls = %v", w.Kind, w.Name, r.Calls)
			}
		}
	})

	t.Run("first workload failing to roll out stops the wait immediately", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			if exectest.CmdContains(name, args, "rollout", "status", "ovs-ovn") {
				return exectest.Outcome{Err: exectest.ErrFake}
			}
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = waitForKubeOvnHealthy(ch, testWrap, "/usr/local/bin/kubectl") })
		if err == nil {
			t.Fatal("waitForKubeOvnHealthy() err = nil, want an error")
		}
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "kube-ovn-cni") {
				t.Errorf("expected no check for later workloads after ovs-ovn failed, but saw call %q", c)
			}
		}
	})
}

// recordApplies returns a fake runner that records the content of each
// temporary file that kubectl apply -f received, in call order.
// RenderAndApply removes the file after the apply, so the fake reads it
// while it handles the call. If fail returns true for a content, that apply
// fails.
func recordApplies(fail func(content string) bool) (*exectest.FakeRunner, *[]string) {
	var applied []string
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		if exectest.CmdContains(name, args, "apply", "-f") {
			data, err := os.ReadFile(args[len(args)-1])
			if err == nil {
				applied = append(applied, string(data))
				if fail != nil && fail(string(data)) {
					return exectest.Outcome{Err: exectest.ErrFake}
				}
			}
		}
		return exectest.Outcome{}
	}}
	return r, &applied
}

func TestApplyRuddervirtStorage(t *testing.T) {
	noWrite := func(string, []byte) error { return nil }

	for _, tc := range []struct {
		profiles             bool
		release              string
		wantClasses, wantPro string
	}{
		{false, "ruddervirt-storage", "classes: true", "profiles: false"},
		{true, "ruddervirt-storage-profiles", "classes: false", "profiles: true"},
	} {
		t.Run(tc.release, func(t *testing.T) {
			f := newFakeCluster()
			ch := make(chan exec.StepMsg, 100)
			var err error
			r := f.run(t, func() {
				err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", tc.profiles)
			})
			if err != nil {
				t.Fatalf("applyRuddervirtStorage() err = %v, want nil", err)
			}
			if len(f.applied) != 1 {
				t.Fatalf("applied %d manifests, want 1", len(f.applied))
			}
			got := f.applied[0]
			for _, want := range []string{"name: " + tc.release, `engine: "openebs"`, tc.wantClasses, tc.wantPro, "chartContent: H4sI", "forceConflicts: true"} {
				if !strings.Contains(got, want) {
					t.Errorf("HelmChart does not contain %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "__") {
				t.Errorf("HelmChart has a placeholder left:\n%s", got)
			}
			found := false
			for _, c := range r.Calls {
				if strings.Contains(c, "-n kube-system delete secret -l owner=helm,name="+tc.release+",status=failed --ignore-not-found") {
					found = true
				}
			}
			if !found {
				t.Errorf("no delete of the failed release records of %s; calls = %v", tc.release, r.Calls)
			}
			// A new HelmChart waits for its new install Job.
			if out := drain(ch); !strings.Contains(out, "Waiting for a new helm-install-"+tc.release+" job to complete") {
				t.Errorf("no wait for the new helm-install-%s job; calls = %v\n%s", tc.release, r.Calls, out)
			}
		})
	}

	t.Run("a changed chart waits for the new job, not the old Complete one", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		f.run(t, func() { _ = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", false) })
		_ = drain(ch)
		// Another engine renders other bytes: the HelmChart changes.
		ch = make(chan exec.StepMsg, 100)
		before := f.jobUIDs["ruddervirt-storage"]
		var err error
		f.run(t, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "longhorn", false)
		})
		out := drain(ch)
		if err != nil || f.jobUIDs["ruddervirt-storage"] != before+1 || !strings.Contains(out, "Waiting for a new helm-install-ruddervirt-storage job") {
			t.Errorf("err = %v; want a wait for the replaced job:\n%s", err, out)
		}
	})

	t.Run("an unchanged chart waits on the existing job", func(t *testing.T) {
		f := newFakeCluster()
		ch := make(chan exec.StepMsg, 100)
		f.run(t, func() { _ = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", false) })
		_ = drain(ch)
		ch = make(chan exec.StepMsg, 100)
		var err error
		r := f.run(t, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", false)
		})
		out := drain(ch)
		if err != nil || strings.Contains(out, "Waiting for a new") {
			t.Errorf("err = %v; want no wait for a new job:\n%s", err, out)
		}
		found := false
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "wait", "job/helm-install-ruddervirt-storage") {
				found = true
			}
		}
		if !found {
			t.Errorf("no wait on job/helm-install-ruddervirt-storage; calls = %v", r.Calls)
		}
	})

	t.Run("a failed release under abort is cleared and installed again", func(t *testing.T) {
		f := newFakeCluster()
		f.stuckJobs = []string{"helm-install-ruddervirt-storage-profiles"}
		f.failedReleases = map[string]bool{"ruddervirt-storage-profiles": true}
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", true)
		})
		out := drain(ch)
		if err != nil || len(f.applied) != 1 || len(f.failedReleases) != 0 {
			t.Errorf("err = %v, applied %d, failed = %v; want the release cleared and applied", err, len(f.applied), f.failedReleases)
		}
		if !strings.Contains(out, "Removed the failed release records of ruddervirt-storage-profiles") {
			t.Errorf("no message about the cleared release:\n%s", out)
		}
	})

	t.Run("a k3s without spec.forceConflicts gives a warning", func(t *testing.T) {
		f := newFakeCluster()
		f.noForce = true
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", true)
		})
		if out := drain(ch); err != nil || !strings.Contains(out, "WARNING: the HelmChart CRD of this k3s has no spec.forceConflicts") {
			t.Errorf("err = %v; want a warning:\n%s", err, out)
		}
	})

	t.Run("a stuck job with no failed release fails at once with the recovery", func(t *testing.T) {
		f := newFakeCluster()
		f.stuckJobs = []string{"helm-install-ruddervirt-storage-profiles"}
		ch := make(chan exec.StepMsg, 100)
		var err error
		f.run(t, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "openebs", true)
		})
		if err == nil || !strings.Contains(err.Error(), "waits for operator intervention") || len(f.applied) != 0 {
			t.Errorf("err = %v, applied %d; want the failed-release error and no apply", err, len(f.applied))
		}
	})

	t.Run("unknown engine applies nothing", func(t *testing.T) {
		r, applied := recordApplies(nil)
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() {
			err = applyRuddervirtStorage(ch, testWrap, noWrite, "/usr/local/bin/kubectl", "made-up", false)
		})
		if err == nil || len(*applied) != 0 {
			t.Errorf("err = %v, applied = %d; want an error and no apply", err, len(*applied))
		}
	})
}

// fakeFiles makes a fake readFile over a set of files in memory.
// ReadMembership and RenderK3sConfigStep take a readFile, so these tests
// never use /etc. A path mapped to nil gives a permission error (like a mode
// 0600 configuration from sudo). A path that is not in the map gives a
// not-exist error.
func fakeFiles(files map[string][]byte) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		data, ok := files[path]
		if !ok {
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		if data == nil {
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return data, nil
	}
}

// templateConfig is the default server.bu template. Its server and
// cluster-init lines are comments, so it declares no membership.
const templateConfig = `# server: https://192.168.1.5:6443
# token: MYTOKEN
# cluster-init: true
bind-address: __LOCAL_IP__
node-ip: __LOCAL_IP__
tls-san:
  - "__LOCAL_IP__"
flannel-backend: none
disable:
  - "local-storage"
`

func TestReadMembership(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
		want    Membership
		wantErr bool
	}{
		{"stock template declares nothing", []byte(templateConfig), Membership{}, false},
		{"joining node", []byte("server: https://10.0.0.5:6443\ntoken: sekrit\n"), Membership{JoinServer: "https://10.0.0.5:6443"}, false},
		{"server url is trimmed", []byte("server: \"  https://10.0.0.5:6443  \"\n"), Membership{JoinServer: "https://10.0.0.5:6443"}, false},
		{"joinable first node", []byte("cluster-init: true\n" + templateConfig), Membership{ClusterInit: true}, false},
		{"cluster-init explicitly false", []byte("cluster-init: false\n"), Membership{}, false},
		{"both keys", []byte("server: https://10.0.0.5:6443\ncluster-init: true\n"), Membership{JoinServer: "https://10.0.0.5:6443", ClusterInit: true}, false},
		{"empty file", []byte(""), Membership{}, false},
		{"malformed yaml", []byte("server: [unclosed\n"), Membership{}, true},
		{"wrong type for cluster-init", []byte("cluster-init: yesplease\n"), Membership{}, true},
	}
	for _, c := range cases {
		got, err := ReadMembership(fakeFiles(map[string][]byte{ClusterConfigPath: c.content}), ClusterConfigPath)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: ReadMembership() err = %v, wantErr %v", c.name, err, c.wantErr)
			continue
		}
		if got != c.want {
			t.Errorf("%s: ReadMembership() = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestReadMembershipMissingFile tests the "nothing declared yet" case. A
// node that did not render a k3s configuration must not give an error,
// because each caller then treats it like a damaged file.
func TestReadMembershipMissingFile(t *testing.T) {
	got, err := ReadMembership(fakeFiles(nil), ClusterConfigPath)
	if err != nil {
		t.Fatalf("ReadMembership() err = %v, want nil for a missing file", err)
	}
	if got.Declared() {
		t.Errorf("ReadMembership() = %+v, want nothing declared", got)
	}
}

func TestNodeMembership(t *testing.T) {
	joining := []byte("server: https://10.0.0.5:6443\ntoken: sekrit\n")
	cases := []struct {
		name  string
		files map[string][]byte
		want  Membership
	}{
		{
			"live config wins over the template",
			map[string][]byte{ClusterConfigPath: joining, ConfigTemplatePath: []byte(templateConfig)},
			Membership{JoinServer: "https://10.0.0.5:6443"},
		},
		{
			"falls back to the template when the live config declares nothing",
			map[string][]byte{ClusterConfigPath: []byte(templateConfig), ConfigTemplatePath: []byte("cluster-init: true\n")},
			Membership{ClusterInit: true},
		},
		{
			"template-declared join, before the first render",
			map[string][]byte{ConfigTemplatePath: joining},
			Membership{JoinServer: "https://10.0.0.5:6443"},
		},
		{
			"nothing anywhere - today's single-node default",
			map[string][]byte{ClusterConfigPath: []byte(templateConfig), ConfigTemplatePath: []byte(templateConfig)},
			Membership{},
		},
		{
			"unreadable live config falls back rather than guessing from it",
			map[string][]byte{ClusterConfigPath: nil, ConfigTemplatePath: []byte("cluster-init: true\n")},
			Membership{ClusterInit: true},
		},
		{
			"malformed template reads as nothing declared",
			map[string][]byte{ConfigTemplatePath: []byte("server: [unclosed\n")},
			Membership{},
		},
	}
	for _, c := range cases {
		if got := NodeMembership(fakeFiles(c.files)); got != c.want {
			t.Errorf("%s: NodeMembership() = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestConfigIsOperatorOwned(t *testing.T) {
	joining := []byte("server: https://10.0.0.5:6443\ntoken: sekrit\n")
	cases := []struct {
		name       string
		files      map[string][]byte
		want       bool
		wantReason string
	}{
		{
			"hand-placed joining config",
			map[string][]byte{ClusterConfigPath: joining, ConfigTemplatePath: []byte(templateConfig)},
			true, "server: is set (joining https://10.0.0.5:6443)",
		},
		{
			"hand-placed cluster-init config",
			map[string][]byte{ClusterConfigPath: []byte("cluster-init: true\n"), ConfigTemplatePath: []byte(templateConfig)},
			true, "cluster-init: is set",
		},
		{
			// The operator declared membership in the template, so the
			// render still owns the live configuration. That is the purpose
			// of this method (__LOCAL_IP__ continues to follow the DHCP
			// lease).
			"template declares membership too",
			map[string][]byte{ClusterConfigPath: joining, ConfigTemplatePath: joining},
			false, "",
		},
		{
			"stock single-node install",
			map[string][]byte{ClusterConfigPath: []byte(templateConfig), ConfigTemplatePath: []byte(templateConfig)},
			false, "",
		},
		{
			"no live config yet",
			map[string][]byte{ConfigTemplatePath: []byte(templateConfig)},
			false, "",
		},
		{
			"malformed live config is not claimed as the operator's",
			map[string][]byte{ClusterConfigPath: []byte("server: [unclosed\n"), ConfigTemplatePath: []byte(templateConfig)},
			false, "",
		},
	}
	for _, c := range cases {
		got, reason := ConfigIsOperatorOwned(fakeFiles(c.files))
		if got != c.want || reason != c.wantReason {
			t.Errorf("%s: ConfigIsOperatorOwned() = (%v, %q), want (%v, %q)", c.name, got, reason, c.want, c.wantReason)
		}
	}
}

// TestRenderK3sConfigStepSkipsOperatorOwnedConfig is the most important case
// for a join. A render over a configuration that a person put there manually
// removes the server: and token: lines that make this node a cluster member.
func TestRenderK3sConfigStepSkipsOperatorOwnedConfig(t *testing.T) {
	files := map[string][]byte{
		ClusterConfigPath:  []byte("server: https://10.0.0.5:6443\ntoken: sekrit\n"),
		ConfigTemplatePath: []byte(templateConfig),
	}
	ch := make(chan exec.StepMsg, 16)
	wrote := false
	err := RenderK3sConfigStep(
		network.NetworkConfig{Addressing: "static", StaticIP: "10.0.0.6", SvcCIDR: "10.43.0.0/16", PodCIDR: "10.42.0.0/16"},
		ch, func(line string) exec.StepMsg { return line },
		fakeFiles(files),
		func(path string, data []byte) error { wrote = true; return nil },
	)
	if err != nil {
		t.Fatalf("RenderK3sConfigStep() err = %v, want nil", err)
	}
	if wrote {
		t.Fatal("RenderK3sConfigStep() wrote the k3s config, want the operator-provided one left in place")
	}
	close(ch)
	var log []string
	for msg := range ch {
		log = append(log, msg.(string))
	}
	joined := strings.Join(log, "\n")
	if !strings.Contains(joined, "https://10.0.0.5:6443") || !strings.Contains(joined, "leaving the operator-provided config in place") {
		t.Errorf("RenderK3sConfigStep() log = %q, want it to say which cluster and that the config was left alone", joined)
	}
}

// TestRenderK3sConfigStepRendersTemplate is the other side of the same
// branch. With no membership from the operator, the placeholders are
// replaced as before.
func TestRenderK3sConfigStepRendersTemplate(t *testing.T) {
	files := map[string][]byte{ConfigTemplatePath: []byte(templateConfig)}
	ch := make(chan exec.StepMsg, 16)
	var gotPath string
	var gotData []byte
	err := RenderK3sConfigStep(
		network.NetworkConfig{Addressing: "static", StaticIP: "10.0.0.6", SvcCIDR: "10.43.0.0/16", PodCIDR: "10.42.0.0/16"},
		ch, func(line string) exec.StepMsg { return line },
		fakeFiles(files),
		func(path string, data []byte) error { gotPath, gotData = path, data; return nil },
	)
	if err != nil {
		t.Fatalf("RenderK3sConfigStep() err = %v, want nil", err)
	}
	if gotPath != ClusterConfigPath {
		t.Errorf("RenderK3sConfigStep() wrote %q, want %q", gotPath, ClusterConfigPath)
	}
	if strings.Contains(string(gotData), "__LOCAL_IP__") {
		t.Errorf("RenderK3sConfigStep() output = %q, want __LOCAL_IP__ substituted", gotData)
	}
	if !strings.Contains(string(gotData), "10.0.0.6") {
		t.Errorf("RenderK3sConfigStep() output = %q, want the local IP rendered in", gotData)
	}
}

// TestRenderK3sConfigStepTemplateDeclaredJoin tests the template method. An
// operator who removes the comment marks from server: and token: in the
// template still gets the usual render, and the join keys go into the live
// configuration.
func TestRenderK3sConfigStepTemplateDeclaredJoin(t *testing.T) {
	tmpl := "server: https://10.0.0.5:6443\ntoken: sekrit\n" + templateConfig
	files := map[string][]byte{
		ConfigTemplatePath: []byte(tmpl),
		ClusterConfigPath:  []byte(tmpl),
	}
	ch := make(chan exec.StepMsg, 16)
	var gotData []byte
	err := RenderK3sConfigStep(
		network.NetworkConfig{Addressing: "static", StaticIP: "10.0.0.6", SvcCIDR: "10.43.0.0/16", PodCIDR: "10.42.0.0/16"},
		ch, func(line string) exec.StepMsg { return line },
		fakeFiles(files),
		func(path string, data []byte) error { gotData = data; return nil },
	)
	if err != nil {
		t.Fatalf("RenderK3sConfigStep() err = %v, want nil", err)
	}
	if !strings.Contains(string(gotData), "server: https://10.0.0.5:6443") {
		t.Errorf("RenderK3sConfigStep() output = %q, want the template's join keys carried through", gotData)
	}
	if strings.Contains(string(gotData), "__LOCAL_IP__") {
		t.Errorf("RenderK3sConfigStep() output = %q, want __LOCAL_IP__ substituted", gotData)
	}
}

// TestRenderK3sConfigStepRefusesUnreadableConfig: an operator almost always
// wrote a live configuration that cannot be read or parsed manually. An
// overwrite removes what they set up, with no message.
func TestRenderK3sConfigStepRefusesUnreadableConfig(t *testing.T) {
	cases := []struct {
		name string
		live []byte
	}{
		// nil means that the reader reports a permission error. This is like
		// a mode 0600 configuration from sudo, which the TUI cannot read
		// without privilege.
		{"unreadable", nil},
		{"malformed", []byte("server: [unclosed\n")},
	}
	for _, c := range cases {
		files := map[string][]byte{ClusterConfigPath: c.live, ConfigTemplatePath: []byte(templateConfig)}
		ch := make(chan exec.StepMsg, 16)
		wrote := false
		err := RenderK3sConfigStep(
			network.NetworkConfig{Addressing: "static", StaticIP: "10.0.0.6", SvcCIDR: "10.43.0.0/16", PodCIDR: "10.42.0.0/16"},
			ch, func(line string) exec.StepMsg { return line },
			fakeFiles(files),
			func(path string, data []byte) error { wrote = true; return nil },
		)
		if err == nil {
			t.Errorf("%s: RenderK3sConfigStep() err = nil, want a refusal", c.name)
		} else if !strings.Contains(err.Error(), "did not overwrite") {
			t.Errorf("%s: RenderK3sConfigStep() err = %v, want it to say it did not overwrite", c.name, err)
		}
		if wrote {
			t.Errorf("%s: RenderK3sConfigStep() wrote the config anyway", c.name)
		}
	}
}

// TestParseMasterNodes tests the source of the masterNodes value of
// kube-ovn. Both halves are important. The first is the IPv4 filter, because
// kube-ovn.yaml sets networking.stack to IPv4, and a NODE_IPS list with
// mixed address families breaks ovs-ovn. The second is the node names.
// ApplyKubeOvnStep uses them to make sure that this node registered before
// the render. Without that, it can render masterNodes without the joining
// node and then label that node master. That leaves an ovn-central replica
// that is not a raft member.
func TestParseMasterNodes(t *testing.T) {
	const nodes = `{"items":[
		{"metadata":{"name":"node-a"},"status":{"addresses":[
			{"type":"Hostname","address":"node-a"},
			{"type":"InternalIP","address":"10.0.0.1"}]}},
		{"metadata":{"name":"node-b"},"status":{"addresses":[
			{"type":"InternalIP","address":"fd00::2"},
			{"type":"InternalIP","address":"10.0.0.2"},
			{"type":"ExternalIP","address":"203.0.113.9"}]}}
	]}`

	got, err := parseMasterNodes([]byte(nodes), "node-role.kubernetes.io/control-plane")
	if err != nil {
		t.Fatalf("parseMasterNodes() err = %v, want nil", err)
	}
	if want := []string{"10.0.0.1", "10.0.0.2"}; !reflect.DeepEqual(got.IPs, want) {
		t.Errorf("parseMasterNodes().IPs = %v, want %v (IPv4 InternalIPs only)", got.IPs, want)
	}
	if want := []string{"node-a", "node-b"}; !reflect.DeepEqual(got.Names, want) {
		t.Errorf("parseMasterNodes().Names = %v, want %v", got.Names, want)
	}
	if got.Selector != "node-role.kubernetes.io/control-plane" {
		t.Errorf("parseMasterNodes().Selector = %q, want the selector it was given", got.Selector)
	}

	if _, err := parseMasterNodes([]byte("not json"), "x"); err == nil {
		t.Error("parseMasterNodes(garbage) err = nil, want an error so the caller tries the next selector")
	}

	empty, err := parseMasterNodes([]byte(`{"items":[]}`), "x")
	if err != nil {
		t.Fatalf("parseMasterNodes(empty) err = %v, want nil", err)
	}
	if len(empty.IPs) != 0 {
		t.Errorf("parseMasterNodes(empty).IPs = %v, want none", empty.IPs)
	}
}

// TestMasterNodesIncludes: k3s registers a node with its hostname in
// lowercase. A host with an uppercase letter in /etc/hostname never matches
// itself with a case-sensitive compare. Then ApplyKubeOvnStep waits for its
// full poll and uses the warning path on a node that is healthy.
func TestMasterNodesIncludes(t *testing.T) {
	m := masterNodes{Names: []string{"node-a", "node-b"}}
	cases := []struct {
		name string
		want bool
	}{
		{"node-a", true},
		{"node-b", true},
		{"NODE-A", true},
		{"node-c", false},
		{"", false},
		{"node", false},
	}
	for _, c := range cases {
		if got := m.includes(c.name); got != c.want {
			t.Errorf("masterNodes{%v}.includes(%q) = %v, want %v", m.Names, c.name, got, c.want)
		}
	}
	if (masterNodes{}).includes("node-a") {
		t.Error("an empty masterNodes includes nothing")
	}
}
