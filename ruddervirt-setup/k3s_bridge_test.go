// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec/exectest"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/storage"
	versionspkg "ruddervirt-setup/internal/versions"
)

// drainStrings collects each stepOutputMsg sent to ch and does not block the
// caller. Callers still keep ch open, so it reads only the messages that are
// already in the buffer. adopt_test.go and other package main tests that run
// functions with the installsteps.Step shape directly use it.
func drainStrings(ch chan installsteps.StepMsg) []string {
	var out []string
	for {
		select {
		case msg := <-ch:
			if s, ok := msg.(stepOutputMsg); ok {
				out = append(out, string(s))
			}
		default:
			return out
		}
	}
}

func TestResolveK3sVersion(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{"unset falls back to default", config.Config{}, versionspkg.DefaultK3sVersion},
		{"whitespace-only falls back to default", config.Config{Versions: config.VersionsConfig{K3s: "   "}}, versionspkg.DefaultK3sVersion},
		{"explicit value is trimmed and passed through", config.Config{Versions: config.VersionsConfig{K3s: "  v1.30.0+k3s1  "}}, "v1.30.0+k3s1"},
	}
	for _, c := range cases {
		if got := resolveK3sVersion(c.cfg); got != c.want {
			t.Errorf("%s: resolveK3sVersion() = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestJoinPlanHelpersOnANodeWithNoK3sConfig tests the default (single-node)
// branch of the join-detection previews, which each existing install gets.
// The tests of the join branches are where their logic is, with a fake
// reader (see TestNodeMembership and TestConfigIsOperatorOwned in
// internal/k3s). These helpers use os.ReadFile and the real /etc paths, on
// purpose.
func TestJoinPlanHelpersOnANodeWithNoK3sConfig(t *testing.T) {
	if _, err := os.Stat(k3s.ClusterConfigPath); err == nil {
		t.Skipf("%s exists on this host: the no-config branch isn't reachable", k3s.ClusterConfigPath)
	}

	if line, ok := planConfigReadProblem(); ok {
		t.Errorf("planConfigReadProblem() = (%q, true), want no problem reported for an absent config", line)
	}
	if line, ok := planJoinSkip(config.Config{}, prepareK3sStepKeys...); ok {
		t.Errorf("planJoinSkip() = (%q, true), want a node with no k3s config to preview its steps normally", line)
	}
	if got := planRenderK3sConfig(config.Config{}); !strings.Contains(got, "will render") {
		t.Errorf("planRenderK3sConfig() = %q, want it to say the config will be rendered", got)
	}
	if got := planApplyKubeOvn(config.Config{}); !strings.Contains(got, "kube-ovn") {
		t.Errorf("planApplyKubeOvn() = %q, want the normal kube-ovn preview", got)
	}
}

// TestSkipWhenJoiningIsANoOpWithoutAJoinTarget: the check must never skip a
// step on a node that starts its own cluster.
func TestSkipWhenJoiningIsANoOpWithoutAJoinTarget(t *testing.T) {
	if _, err := os.Stat(k3s.ClusterConfigPath); err == nil {
		t.Skipf("%s exists on this host: the no-config branch isn't reachable", k3s.ClusterConfigPath)
	}
	ch := make(chan installsteps.StepMsg, 8)
	if skipWhenJoining("Applying manifests", prepareK3sStepKeys, config.Config{}, nil, ch) {
		t.Fatal("skipWhenJoining() = true, want false with no cluster to join")
	}
	if lines := drainStrings(ch); len(lines) != 0 {
		t.Errorf("skipWhenJoining() logged %v, want nothing", lines)
	}
}

// TestJoinPlanHelpersOnAJoiningNode is the opposite of the test above. It
// runs on a node that is configured to join a cluster. This includes `make
// test-container` with a manually placed /etc/rancher/k3s/config.yaml, which
// tests the join path on a real file system and not with a fake reader.
// Exactly one of the two tests runs in each environment.
func TestJoinPlanHelpersOnAJoiningNode(t *testing.T) {
	server := k3s.NodeMembership(os.ReadFile).JoinServer
	if server == "" {
		t.Skip("this host isn't configured to join a cluster")
	}

	line, ok := planJoinSkip(config.Config{}, prepareK3sStepKeys...)
	if !ok {
		t.Fatalf("planJoinSkip() = (%q, false), want the cluster-wide steps previewed as skipped", line)
	}
	if !strings.Contains(line, server) {
		t.Errorf("planJoinSkip() = %q, want it to name the cluster at %s", line, server)
	}
	if got := planRenderK3sConfig(config.Config{}); !strings.Contains(got, "leaving it as-is") {
		t.Errorf("planRenderK3sConfig() = %q, want it to say the operator's config is left alone", got)
	}
	if got := planApplyManifests(config.Config{}); !strings.Contains(got, "skip - joining") {
		t.Errorf("planApplyManifests() = %q, want a skip line", got)
	}

	// "Applying kube-ovn" is the one cluster-wide step with no join skip. It
	// labels this node kube-ovn/role=master and puts it in the NODE_IPS of
	// ovn-central. Thus the preview must show it as running, also on a
	// joining node with nothing to upgrade.
	if got := planApplyKubeOvn(config.Config{}); !strings.Contains(got, "will run") || !strings.Contains(got, "ovn-central") {
		t.Errorf("planApplyKubeOvn() = %q, want it to say kube-ovn runs and joins ovn-central", got)
	}

	ch := make(chan installsteps.StepMsg, 8)
	if !skipWhenJoining("Applying manifests", prepareK3sStepKeys, config.Config{}, nil, ch) {
		t.Fatal("skipWhenJoining() = false, want true on a joining node")
	}
	lines := drainStrings(ch)
	if len(lines) != 1 || !strings.Contains(lines[0], server) {
		t.Errorf("skipWhenJoining() logged %v, want one line naming the cluster", lines)
	}
}

// TestJoinPlanHelpersOnAnUnreadableConfig: a configuration with mode 0600
// from sudo must show as a clear plan line, not as a quiet "new cluster"
// preview, because the pipeline then refuses to render over it (see
// internal/k3s.RenderK3sConfigStep). It runs under `make test-container`
// with such a configuration. It is skipped in all other places.
func TestJoinPlanHelpersOnAnUnreadableConfig(t *testing.T) {
	if _, err := os.ReadFile(k3s.ClusterConfigPath); !errors.Is(err, os.ErrPermission) {
		t.Skipf("%s is readable or absent on this host", k3s.ClusterConfigPath)
	}

	line, ok := planConfigReadProblem()
	if !ok {
		t.Fatal("planConfigReadProblem() reported no problem, want the unreadable config called out")
	}
	if !strings.Contains(line, "cannot read") || !strings.Contains(line, "0644") {
		t.Errorf("planConfigReadProblem() = %q, want it to name the problem and the fix", line)
	}
	for name, got := range map[string]string{
		"planRenderK3sConfig": planRenderK3sConfig(config.Config{}),
		"planApplyKubeOvn":    planApplyKubeOvn(config.Config{}),
		"planApplyManifests":  planApplyManifests(config.Config{}),
	} {
		if !strings.Contains(got, "cannot read") {
			t.Errorf("%s() = %q, want the unreadable-config warning, not a normal preview", name, got)
		}
	}
}

// TestPrepareStorageStepRefusesAnEngineMismatch: the engine applies to the
// full cluster, but the disk preparation applies to this host. Thus a
// joining node whose configuration does not agree must stop before
// PrepareStorageDevice writes the engine marker. After that, storage.engine
// is locked, and only an OS reinstall can change it.
func TestPrepareStorageStepRefusesAnEngineMismatch(t *testing.T) {
	fake := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		// k3s is up, so the kubectl results are correct.
		if exectest.CmdContains(name, args, "is-active", "k3s.service") {
			return exectest.Outcome{}
		}
		// A cluster that already runs longhorn.
		if exectest.CmdContains(name, args, "get", "csidriver", "driver.longhorn.io") {
			return exectest.Outcome{}
		}
		return exectest.Outcome{Err: exectest.ErrFake}
	}}

	ch := make(chan installsteps.StepMsg, 16)
	exectest.WithFakeRunner(fake, func() {
		prepareStorageStep(config.Config{Storage: config.StorageConfig{Engine: "openebs"}}, ch)
	})

	var done *stepDoneMsg
	for len(ch) > 0 {
		if msg, ok := (<-ch).(stepDoneMsg); ok {
			done = &msg
		}
	}
	if done == nil {
		t.Fatal("prepareStorageStep sent no stepDoneMsg")
	}
	if done.Err == nil {
		t.Fatal("prepareStorageStep err = nil, want a refusal on an engine mismatch")
	}
	for _, want := range []string{"longhorn", "openebs", "Storage engine"} {
		if !strings.Contains(done.Err.Error(), want) {
			t.Errorf("prepareStorageStep err = %q, want it to mention %q", done.Err, want)
		}
	}
}

// TestPrepareStorageStepProceedsWhenNoClusterEngineExists tests the install
// of the first node, where a later step applies the engine. The detection
// must use the configured engine and must not block.
func TestPrepareStorageStepProceedsWhenNoClusterEngineExists(t *testing.T) {
	fake := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		return exectest.Outcome{Err: exectest.ErrFake}
	}}
	var detected string
	var ok bool
	exectest.WithFakeRunner(fake, func() {
		detected, ok = storage.DetectClusterEngine(kubectlBinPath)
	})
	if ok {
		t.Fatalf("DetectClusterEngine() = (%q, true), want no engine detected", detected)
	}
	// When nothing is detected, prepareStorageStep goes on to
	// storage.PrepareStorageDevice, which internal/storage tests. A call
	// here uses the real disks of this machine.
}

// TestPrepareStorageStepIgnoresKubectlUntilK3sIsUp tests the ENOEXEC problem
// that internal/status documents. Before k3s is installed,
// /usr/local/bin/k3s is a placeholder with no shebang, and the kubectl
// wrapper runs it. Thus each kubectl call exits with 0. If the code trusted
// that, DetectClusterEngine names an engine from a false success and refuses
// a good first node.
func TestPrepareStorageStepIgnoresKubectlUntilK3sIsUp(t *testing.T) {
	fake := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		if exectest.CmdContains(name, args, "is-active", "k3s.service") {
			return exectest.Outcome{Err: exectest.ErrFake} // k3s not running
		}
		return exectest.Outcome{} // Each other command "succeeds", like the placeholder does.
	}}

	ch := make(chan installsteps.StepMsg, 16)
	exectest.WithFakeRunner(fake, func() {
		prepareStorageStep(config.Config{Storage: config.StorageConfig{Engine: "openebs"}}, ch)
	})

	for _, call := range fake.Calls {
		if strings.Contains(call, "csidriver") || strings.Contains(call, "get node") {
			t.Errorf("probed the cluster before k3s was active: %q", call)
		}
	}
}

// TestPrepareStorageStepRefusesAnUnlabelledNode: the CSI node plugin of each
// storage engine selects on ruddervirt=metal, so a joining node without the
// label gets no plugin. Nothing later shows the problem, because the pods of
// the engine are Ready on each other node, and the install reports success.
func TestPrepareStorageStepRefusesAnUnlabelledNode(t *testing.T) {
	fake := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		if exectest.CmdContains(name, args, "is-active", "k3s.service") {
			return exectest.Outcome{}
		}
		// The cluster engine matches the configuration of this node, so only
		// the label is wrong.
		if exectest.CmdContains(name, args, "get", "csidriver", "local.csi.openebs.io") {
			return exectest.Outcome{}
		}
		if exectest.CmdContains(name, args, "get", "node") {
			return exectest.Outcome{Out: []byte("")} // registered, but unlabelled
		}
		return exectest.Outcome{Err: exectest.ErrFake}
	}}

	ch := make(chan installsteps.StepMsg, 16)
	exectest.WithFakeRunner(fake, func() {
		prepareStorageStep(config.Config{Storage: config.StorageConfig{Engine: "openebs"}}, ch)
	})

	var done *stepDoneMsg
	for len(ch) > 0 {
		if msg, ok := (<-ch).(stepDoneMsg); ok {
			done = &msg
		}
	}
	if done == nil || done.Err == nil {
		t.Fatal("prepareStorageStep succeeded, want a refusal for a node missing ruddervirt=metal")
	}
	for _, want := range []string{"ruddervirt=metal", "label node"} {
		if !strings.Contains(done.Err.Error(), want) {
			t.Errorf("prepareStorageStep err = %q, want it to mention %q", done.Err, want)
		}
	}
}

// TestPrepareStorageStepAcceptsALabelledNode is the other side. A node with
// the correct label and a matching engine must go on to the real disk
// preparation.
func TestPrepareStorageStepAcceptsALabelledNode(t *testing.T) {
	probed := false
	fake := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		if exectest.CmdContains(name, args, "is-active", "k3s.service") {
			return exectest.Outcome{}
		}
		if exectest.CmdContains(name, args, "get", "csidriver", "local.csi.openebs.io") {
			return exectest.Outcome{}
		}
		if exectest.CmdContains(name, args, "get", "node") {
			probed = true
			return exectest.Outcome{Out: []byte("metal\n")}
		}
		return exectest.Outcome{Err: exectest.ErrFake}
	}}

	ch := make(chan installsteps.StepMsg, 16)
	exectest.WithFakeRunner(fake, func() {
		prepareStorageStep(config.Config{Storage: config.StorageConfig{Engine: "openebs"}}, ch)
	})

	if !probed {
		t.Fatal("never checked the node's label")
	}
	var done *stepDoneMsg
	for len(ch) > 0 {
		if msg, ok := (<-ch).(stepDoneMsg); ok {
			done = &msg
		}
	}
	if done == nil {
		t.Fatal("prepareStorageStep sent no stepDoneMsg")
	}
	// It goes on to PrepareStorageDevice, which fails on the disk commands
	// of the fake. The purpose is to show that it passed both cluster
	// checks.
	if done.Err != nil && strings.Contains(done.Err.Error(), "ruddervirt=metal") {
		t.Errorf("prepareStorageStep err = %q, want it past the label guard", done.Err)
	}
}

// TestClusterUpgradePending tests the check that decides whether a joining
// node skips a cluster-wide step or runs it to apply an upgrade. Two
// properties are important, and they pull in opposite directions. The check
// must find a real version difference, or an upgrade from this node does
// nothing with no message. An unknown value must never count as a
// difference, or a failed probe applies the CNI or the KubeVirt CR again to
// a live production cluster.
func TestClusterUpgradePending(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Versions.KubeOVN = "v1.15.32"
	cfg.Versions.Multus = "v4.3.118"
	cfg.Versions.KubeVirt = "v1.9.1"
	cfg.Versions.CDI = "v1.65.0"
	cfg.Versions.Aileron = "v0.0.55"

	cases := []struct {
		name     string
		live     map[string]string
		keys     []string
		want     bool
		wantName string
	}{
		{
			name: "cluster agrees - nothing to do",
			live: map[string]string{"versions.multus": "v4.3.118"},
			keys: prepareK3sStepKeys,
			want: false,
		},
		{
			name:     "cluster is behind this node's desired version",
			live:     map[string]string{"versions.multus": "v4.3.117"},
			keys:     prepareK3sStepKeys,
			want:     true,
			wantName: "multus",
		},
		{
			// The regression: a node whose configuration was older than an
			// upgrade from another node counted "different" as "pending" and
			// rolled the cluster back.
			name: "cluster is AHEAD of this node's stale config - not an upgrade",
			live: map[string]string{"versions.multus": "v4.4.0"},
			keys: prepareK3sStepKeys,
			want: false,
		},
		{
			name: "unknown is never pending - a failed probe must not re-apply",
			live: map[string]string{},
			keys: prepareK3sStepKeys,
			want: false,
		},
		{
			name: "empty string is unknown, not a version",
			live: map[string]string{"versions.multus": ""},
			keys: prepareK3sStepKeys,
			want: false,
		},
		{
			name: "one component of a multi-component step differing is enough",
			live: map[string]string{
				"versions.multus":   "v4.3.118",
				"versions.kubevirt": "v1.9.1",
				"versions.cdi":      "v1.64.0",
				"versions.aileron":  "v0.0.55",
			},
			keys:     prepareK3sStepKeys,
			want:     true,
			wantName: "cdi",
		},
		{
			name: "a whole step's worth of agreement",
			live: map[string]string{
				"versions.multus":   "v4.3.118",
				"versions.kubevirt": "v1.9.1",
				"versions.cdi":      "v1.65.0",
				"versions.aileron":  "v0.0.55",
			},
			keys: prepareK3sStepKeys,
			want: false,
		},
		{
			name: "kube-ovn's own key is not consulted by the manifests step",
			live: map[string]string{"versions.kubeovn": "v1.0.0"},
			keys: prepareK3sStepKeys,
			want: false,
		},
	}

	for _, c := range cases {
		desc, ok := clusterUpgradePending(cfg, c.live, c.keys...)
		if ok != c.want {
			t.Errorf("%s: clusterUpgradePending() = (%q, %v), want ok=%v", c.name, desc, ok, c.want)
			continue
		}
		if ok && !strings.Contains(desc, c.wantName) {
			t.Errorf("%s: clusterUpgradePending() = %q, want it to name %q", c.name, desc, c.wantName)
		}
	}
}

// TestDesiredClusterVersionMatchesWhatTheStepsApply: the answer of
// clusterUpgradePending is correct only if "desired" is the same string that
// the step gives to the apply functions. If a fallback differs from the
// version that a step uses, a joining node skips a real upgrade or applies
// again forever.
func TestDesiredClusterVersionMatchesWhatTheStepsApply(t *testing.T) {
	empty := config.Config{}
	cases := map[string]string{
		"versions.kubeovn":  versionspkg.DefaultKubeOVNVersion,
		"versions.multus":   versionspkg.DefaultMultusVersion,
		"versions.kubevirt": versionspkg.DefaultKubeVirtVersion,
		"versions.cdi":      versionspkg.DefaultCDIVersion,
		"versions.aileron":  versionspkg.DefaultAileronVersion,
	}
	for key, want := range cases {
		if got := desiredClusterVersion(empty, key); got != want {
			t.Errorf("desiredClusterVersion(empty cfg, %q) = %q, want the build default %q", key, got, want)
		}
	}

	// Each key that the step checks must resolve to a value. If not,
	// clusterUpgradePending ignores that component with no message.
	for _, key := range prepareK3sStepKeys {
		if desiredClusterVersion(config.DefaultConfig(), key) == "" {
			t.Errorf("desiredClusterVersion(%q) = \"\", so clusterUpgradePending can never see it change", key)
		}
	}

	// Each cluster-scoped field that internal/config merges must also be
	// here. If not, a version can be merged into the configuration that no
	// pending check of a step looks at.
	for _, key := range config.ClusterScopedVersionFields {
		if desiredClusterVersion(config.DefaultConfig(), key) == "" {
			t.Errorf("config.ClusterScopedVersionFields names %q but desiredClusterVersion has no case for it", key)
		}
	}
}

// TestClusterVersionConflict tests the check that each cluster-wide step
// runs before it writes. For Aileron, it must fail when the cluster is no
// longer at the version that this session saw (another node upgraded during
// the session), and use the "never downgrade" check when the session never
// saw a version. It must never block on unknown values, or on a component
// that already matches. The components that stabilizer also upgrades are
// never a conflict: their live HelmChart is the truth, and the step itself
// refuses a downgrade.
func TestClusterVersionConflict(t *testing.T) {
	base := config.DefaultConfig()
	base.Versions.Aileron = "v0.0.70" // what this node is about to apply
	keys := []string{"versions.aileron"}

	cases := []struct {
		name     string
		baseline map[string]string
		live     map[string]string
		wantErr  string // substring; "" means no error
	}{
		{
			name:     "cluster unchanged since session start - this node's upgrade proceeds",
			baseline: map[string]string{"versions.aileron": "v0.0.63"},
			live:     map[string]string{"versions.aileron": "v0.0.63"},
		},
		{
			name:     "another node upgraded mid-session - fail",
			baseline: map[string]string{"versions.aileron": "v0.0.63"},
			live:     map[string]string{"versions.aileron": "v0.0.65"},
			wantErr:  "changed on the cluster from v0.0.63 to v0.0.65 while this session was open",
		},
		{
			name:     "cluster already runs exactly what this node applies - no conflict",
			baseline: map[string]string{"versions.aileron": "v0.0.63"},
			live:     map[string]string{"versions.aileron": "v0.0.70"},
		},
		{
			name:    "no baseline, cluster newer - refuse the downgrade",
			live:    map[string]string{"versions.aileron": "v0.0.80"},
			wantErr: "does not downgrade",
		},
		{
			name: "no baseline, cluster older - a real upgrade, proceed",
			live: map[string]string{"versions.aileron": "v0.0.63"},
		},
		{
			name:     "probe failed / not installed yet - unknown never blocks",
			baseline: map[string]string{"versions.aileron": "v0.0.63"},
			live:     map[string]string{},
		},
	}
	for _, c := range cases {
		cfg := base
		cfg.ClusterBaseline = c.baseline
		err := clusterVersionConflict(cfg, c.live, keys...)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: clusterVersionConflict() = %v, want nil", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: clusterVersionConflict() = %v, want an error containing %q", c.name, err, c.wantErr)
		}
	}
}

// TestClusterVersionConflictIgnoresComponents: stabilizer can move a
// component HelmChart while this session is open. That is not a conflict,
// in either direction, and it must not fail Apply.
func TestClusterVersionConflictIgnoresComponents(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Versions.Multus = "4.3.204"
	cfg.Versions.KubeVirt = "1.9.1"
	cfg.ClusterBaseline = map[string]string{"versions.multus": "v4.3.017", "versions.kubevirt": "1.8.2"}
	live := map[string]string{"versions.multus": "v4.3.118", "versions.kubevirt": "1.9.1+fix.1"}
	if err := clusterVersionConflict(cfg, live, "versions.multus", "versions.kubevirt"); err != nil {
		t.Errorf("clusterVersionConflict() = %v, want nil for components that stabilizer also upgrades", err)
	}
}
