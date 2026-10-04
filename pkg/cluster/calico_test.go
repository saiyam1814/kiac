package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saiyam1814/kiac/pkg/runtime"
)

func TestCalicoManifestsAreUpstreamVerbatim(t *testing.T) {
	// sha256 of raw.githubusercontent.com/projectcalico/calico/v3.32.2/manifests/<file>.
	want := map[string]string{
		"operator-crds.yaml":    "cb46786692404fb7955c6d31329c667d0dd8f1ff4821dc7869d0156c93d3a859",
		"tigera-operator.yaml":  "4e372754e4e1c3a61cf7c0ceb9bc9fff2f78aa6575dcadcb5ea4e716bb00dffa",
		"custom-resources.yaml": "4fb598a7fce1ad1f8bbfb9004f5efcdb835082e92e06323cb7b8ce60260ed891",
	}
	got := map[string]string{
		"operator-crds.yaml":    calicoCRDsManifest,
		"tigera-operator.yaml":  calicoOperatorManifest,
		"custom-resources.yaml": calicoCustomResourcesManifest,
	}
	for name, body := range got {
		sum := sha256.Sum256([]byte(body))
		if hex.EncodeToString(sum[:]) != want[name] {
			t.Errorf("assets/calico/%s sha256 = %x, want upstream %s %s", name, sum, CalicoVersion, want[name])
		}
	}
	if CalicoVersion != "v3.32.2" {
		t.Fatalf("CalicoVersion = %s; refresh the pinned hashes with the manifests", CalicoVersion)
	}
}

func TestCalicoCustomResources(t *testing.T) {
	got, err := calicoCustomResources(calicoCustomResourcesManifest, "10.244.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	want := `apiVersion: operator.tigera.io/v1
kind: Installation
metadata:
  name: default
spec:
  calicoNetwork:
    bgp: Disabled
    ipPools:
      - name: default-ipv4-ippool
        blockSize: 26
        cidr: 10.244.0.0/16
        encapsulation: VXLAN
        natOutgoing: Enabled
        nodeSelector: all()

---
# This section configures the Calico API server.
# For more information, see: https://docs.tigera.io/calico/latest/reference/installation/api#operator.tigera.io/v1.APIServer
apiVersion: operator.tigera.io/v1
kind: APIServer
metadata:
  name: default
spec: {}

---
# Configures the Calico Goldmane flow aggregator.
apiVersion: operator.tigera.io/v1
kind: Goldmane
metadata:
  name: default

---
# Configures the Calico Whisker observability UI.
apiVersion: operator.tigera.io/v1
kind: Whisker
metadata:
  name: default
`
	if got != want {
		t.Fatalf("calicoCustomResources =\n%s\nwant\n%s", got, want)
	}
}

func TestCalicoCustomResourcesNeedsExactlyOneInstallation(t *testing.T) {
	installation := "apiVersion: operator.tigera.io/v1\nkind: Installation\nmetadata:\n  name: default\n"
	apiServer := "apiVersion: operator.tigera.io/v1\nkind: APIServer\nmetadata:\n  name: default\n"
	for _, tc := range []struct {
		upstream string
		want     string
	}{
		{apiServer, "embedded calico custom-resources.yaml v3.32.2 has 0 Installation documents, want 1; the manifest changed shape and needs review"},
		{installation + "---\n" + installation, "embedded calico custom-resources.yaml v3.32.2 has 2 Installation documents, want 1; the manifest changed shape and needs review"},
	} {
		if _, err := calicoCustomResources(tc.upstream, "10.244.0.0/16"); err == nil || err.Error() != tc.want {
			t.Errorf("calicoCustomResources(%q) err = %v, want %q", tc.upstream, err, tc.want)
		}
	}
}

func TestInstallCalicoRejectsMissingKernel(t *testing.T) {
	err := NewManager().installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico"})
	want := "--cni calico needs the full node kernel: add --kernel full (or a --kernel path)"
	if err == nil || err.Error() != want {
		t.Fatalf("installCNI(calico) without kernel = %v, want %q", err, want)
	}
}

func tigeraStatusJSON(items ...string) string {
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func tigeraStatus(name, available, degradedMessage string) string {
	degraded := "False"
	if degradedMessage != "" {
		degraded = "True"
	}
	return `{"metadata":{"name":"` + name + `"},"status":{"conditions":[` +
		`{"type":"Available","status":"` + available + `","message":""},` +
		`{"type":"Degraded","status":"` + degraded + `","message":"` + degradedMessage + `"}]}}`
}

func allTigeraStatusesAvailable() string {
	var items []string
	for _, name := range calicoTigeraStatuses {
		items = append(items, tigeraStatus(name, "True", ""))
	}
	return tigeraStatusJSON(items...)
}

func TestPendingTigeraStatuses(t *testing.T) {
	raw := tigeraStatusJSON(
		tigeraStatus("calico", "False", "Failed to create ipset cali40this-host"),
		tigeraStatus("apiserver", "True", ""),
		tigeraStatus("extra", "False", ""),
	)
	got, err := pendingTigeraStatuses(raw, []string{"apiserver", "calico", "whisker"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"calico: not Available (Degraded: Failed to create ipset cali40this-host)",
		"extra: not Available",
		"whisker: not created yet",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("pending =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got, err = pendingTigeraStatuses(allTigeraStatusesAvailable(), calicoTigeraStatuses)
	if err != nil || len(got) != 0 {
		t.Fatalf("all Available: pending = %v, err = %v", got, err)
	}
	if _, err := pendingTigeraStatuses("not json", nil); err == nil || !strings.HasPrefix(err.Error(), "parsing tigerastatus: ") {
		t.Fatalf("bad JSON err = %v", err)
	}
}

type calicoRuntime struct {
	runtime.HostRuntime
	mu       sync.Mutex
	calls    []calicoCall
	statuses []string
	polls    int
	failing  string
	failOut  string
	slow     string
	delay    time.Duration
}

type calicoCall struct {
	timeout time.Duration
	command string
	payload string
}

func (r *calicoRuntime) exec(timeout time.Duration, payload string, command []string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	joined := strings.Join(command, " ")
	if r.slow != "" && strings.Contains(joined, r.slow) {
		time.Sleep(r.delay)
	}
	if r.failing != "" && strings.Contains(joined, r.failing) {
		r.calls = append(r.calls, calicoCall{timeout, joined, payload})
		return r.failOut, errors.New("exit status 1")
	}
	if strings.HasSuffix(joined, "get tigerastatus -o json") {
		out := r.statuses[min(r.polls, len(r.statuses)-1)]
		r.polls++
		return out, nil
	}
	r.calls = append(r.calls, calicoCall{timeout, joined, payload})
	return "diagnostic output for " + command[len(command)-1], nil
}

func (r *calicoRuntime) ExecStdinTimeout(_ string, timeout time.Duration, in io.Reader, command ...string) error {
	payload, _ := io.ReadAll(in)
	_, err := r.exec(timeout, string(payload), command)
	return err
}

func (r *calicoRuntime) ExecTimeout(_ string, timeout time.Duration, command ...string) (string, error) {
	return r.exec(timeout, "", command)
}

func shortCalicoPolls(t *testing.T) {
	t.Helper()
	saved := calicoPollInterval
	calicoPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { calicoPollInterval = saved })
}

func TestInstallCalicoAppliesUpstreamInOrderWithinWait(t *testing.T) {
	shortCalicoPolls(t)
	resources, err := calicoCustomResources(calicoCustomResourcesManifest, kubeadmPodCIDRv4)
	if err != nil {
		t.Fatal(err)
	}
	kubectl := "kubectl --kubeconfig /etc/kubernetes/admin.conf "
	rt := &calicoRuntime{statuses: []string{
		tigeraStatusJSON(),
		tigeraStatusJSON(tigeraStatus("calico", "False", "")),
		allTigeraStatusesAvailable(),
	}}
	wait := 5 * time.Minute
	if err := (&Manager{rt: rt}).installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico", Kernel: "/k/Image", WaitTimeout: wait}); err != nil {
		t.Fatal(err)
	}
	if len(rt.calls) != 5 || rt.polls != 3 {
		t.Fatalf("%d calls and %d TigeraStatus polls, want 5 calls and 3 polls", len(rt.calls), rt.polls)
	}
	probe := rt.calls[0]
	if probe.command != "sh -euc "+calicoKernelProbe(120) || probe.timeout != 130*time.Second {
		t.Errorf("probe = %q bounded by %s, want the probe with a 120s kube-proxy wait bounded by 2m10s", probe.command, probe.timeout)
	}
	crdWait := regexp.MustCompile(`^` + kubectl + `--request-timeout=(\d+)s wait --for=condition=Established --timeout=(\d+)s -f -$`)
	m := crdWait.FindStringSubmatch(rt.calls[2].command)
	if m == nil || m[1] != m[2] {
		t.Fatalf("CRD wait = %q, want matching --request-timeout and --timeout", rt.calls[2].command)
	}
	seconds, _ := strconv.Atoi(m[1])
	if seconds < 295 || seconds > 300 {
		t.Errorf("CRD wait --timeout=%ds, want about the 300s --wait", seconds)
	}
	if want := time.Duration(seconds+1) * time.Second; rt.calls[2].timeout != want {
		t.Errorf("CRD wait exec bounded by %s, want --timeout plus 1s grace = %s", rt.calls[2].timeout, want)
	}
	for i, w := range []struct {
		call             int
		command, payload string
	}{
		{1, kubectl + "apply --server-side --force-conflicts -f -", calicoCRDsManifest},
		{2, rt.calls[2].command, calicoCRDsManifest},
		{3, kubectl + "apply -f -", calicoOperatorManifest},
		{4, kubectl + "apply -f -", resources},
	} {
		got := rt.calls[w.call]
		if got.command != w.command || got.payload != w.payload {
			t.Errorf("call %d = %q (%d bytes), want %q with the expected payload", w.call, got.command, len(got.payload), w.command)
		}
		if i != 1 && (got.timeout > wait || got.timeout < wait-5*time.Second) {
			t.Errorf("call %d bounded by %s, want about the %s --wait", w.call, got.timeout, wait)
		}
	}
}

func TestInstallCalicoProbeWaitsNoLongerThanWait(t *testing.T) {
	shortCalicoPolls(t)
	rt := &calicoRuntime{statuses: []string{allTigeraStatusesAvailable()}}
	if err := (&Manager{rt: rt}).installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico", Kernel: "/k/Image", WaitTimeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if got := rt.calls[0]; got.command != "sh -euc "+calicoKernelProbe(29) || got.timeout != 39*time.Second {
		t.Errorf("probe = %q bounded by %s, want a 29s kube-proxy wait bounded by 39s", got.command, got.timeout)
	}
}

func TestCalicoKernelProbeScript(t *testing.T) {
	bin := t.TempDir()
	run := func(crictl string) (string, int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "crictl"), []byte("#!/bin/sh\n"+crictl), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-euc", calicoKernelProbe(1))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			t.Fatal(err)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	if out, code := run("exit 0\n"); out != "kiac-calico-probe: kube-proxy is not running\n" || code != 3 {
		t.Errorf("no kube-proxy: output %q, exit %d; want the kube-proxy marker and exit 3", out, code)
	}
	if out, code := run("echo 'crictl: connection refused' >&2; exit 1\n"); out != "crictl: connection refused\n" || code != 1 {
		t.Errorf("crictl ps fails: output %q, exit %d; want crictl's error without the kube-proxy marker", out, code)
	}
	if out, code := run(`[ "$1" = ps ] && echo 8d40b77a || echo "$@"` + "\n"); out != "exec 8d40b77a ipset -exist create kiac-calico-probe hash:ip,port\nexec 8d40b77a ipset destroy kiac-calico-probe\n" || code != 0 {
		t.Errorf("kube-proxy running: output %q, exit %d; want both ipset commands in container 8d40b77a and exit 0", out, code)
	}
}

func TestInstallCalicoFailuresNameTheirStage(t *testing.T) {
	for _, tc := range []struct {
		failing, failOut, want string
		calls                  int
	}{
		{
			"kube-proxy", "kiac-calico-probe: kube-proxy is not running\n",
			"kube-proxy did not start on kiac-x-control-plane within 2m0s; Calico's kernel probe runs in the kube-proxy container",
			1,
		},
		{
			"ipset", "ipset v7.17: Kernel error received: set type not supported\n" +
				`time="2026-10-04T21:12:22Z" level=fatal msg="execing command in container 8d40b77a: command terminated with exit code 1"` + "\n",
			"the selected node kernel cannot run Calico: it lacks CONFIG_IP_SET_HASH_IPPORT " +
				"(ipset create kiac-calico-probe hash:ip,port: Kernel error received: set type not supported), " +
				"and Felix needs hash:ip,port ipsets for the operator's own calico-system policies; " +
				"build a kernel from the current kernel/config-full and pass its path with --kernel",
			1,
		},
		{"--server-side", "", "applying calico CRDs: exit status 1", 2},
		{"--for=condition=Established", "", "waiting for calico CRDs to be Established: exit status 1", 3},
	} {
		rt := &calicoRuntime{failing: tc.failing, failOut: tc.failOut}
		err := (&Manager{rt: rt}).installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico", Kernel: "/k/Image", WaitTimeout: 5 * time.Minute})
		if err == nil || err.Error() != tc.want {
			t.Errorf("failing %q: err = %v, want %q", tc.failing, err, tc.want)
		}
		if len(rt.calls) != tc.calls || rt.polls != 0 {
			t.Errorf("failing %q: %d calls and %d polls, want %d calls and no polls", tc.failing, len(rt.calls), rt.polls, tc.calls)
		}
	}
}

func TestInstallCalicoStopsWhenWaitRunsOut(t *testing.T) {
	for _, tc := range []struct {
		slow, want string
		calls      int
	}{
		{"--server-side", "calico: --wait 50ms ran out before waiting for the CRDs to be Established; pass a longer --wait", 2},
		{"apply -f -", "calico: --wait 50ms ran out before applying calico custom resources; pass a longer --wait", 4},
	} {
		rt := &calicoRuntime{slow: tc.slow, delay: 100 * time.Millisecond}
		err := (&Manager{rt: rt}).installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico", Kernel: "/k/Image", WaitTimeout: 50 * time.Millisecond})
		if err == nil || err.Error() != tc.want {
			t.Errorf("slow %q: err = %v, want %q", tc.slow, err, tc.want)
		}
		if len(rt.calls) != tc.calls || rt.polls != 0 {
			t.Errorf("slow %q: %d calls and %d polls, want %d calls and no polls", tc.slow, len(rt.calls), rt.polls, tc.calls)
		}
		for i, call := range rt.calls {
			if call.timeout <= 0 {
				t.Errorf("slow %q: call %d %q ran with timeout %s", tc.slow, i, call.command, call.timeout)
			}
		}
	}
}

func TestInstallCalicoContinuesWhenTheProbeCannotRun(t *testing.T) {
	shortCalicoPolls(t)
	rt := &calicoRuntime{
		failing:  "ipset",
		failOut:  "crictl: connection refused\n",
		statuses: []string{allTigeraStatusesAvailable()},
	}
	if err := (&Manager{rt: rt}).installCNI("kiac-x-control-plane", Config{Name: "x", CNI: "calico", Kernel: "/k/Image", WaitTimeout: 5 * time.Minute}); err != nil {
		t.Fatalf("install failed on a probe that could not run: %v", err)
	}
	if len(rt.calls) != 5 || rt.polls != 1 {
		t.Fatalf("%d calls and %d polls, want the probe, four applies and waits, and one poll", len(rt.calls), rt.polls)
	}
}

func TestWaitCalicoReadyTimesOutWithDiagnostics(t *testing.T) {
	shortCalicoPolls(t)
	rt := &calicoRuntime{statuses: []string{tigeraStatusJSON(
		tigeraStatus("calico", "False", "error syncing ipsets"),
		tigeraStatus("apiserver", "True", ""),
	)}}
	err := waitCalicoReady("kiac-x-control-plane", 200*time.Millisecond, time.Now().Add(200*time.Millisecond), rt.ExecTimeout)
	if err == nil {
		t.Fatal("waitCalicoReady succeeded with calico Degraded")
	}
	want := `calico did not become ready within 200ms (a first install pulls every Calico image onto every node; pass a longer --wait on a slow link): pending:
calico: not Available (Degraded: error syncing ipsets)
goldmane: not created yet
ippools: not created yet
tiers: not created yet
whisker: not created yet
calico-system pods:
diagnostic output for wide
recent calico-system events:
diagnostic output for --sort-by=.metadata.creationTimestamp
tigera-operator logs:
diagnostic output for --tail=30
calico-node pod logs:
diagnostic output for --tail=10`
	if err.Error() != want {
		t.Fatalf("err =\n%s\nwant\n%s", err, want)
	}
}

func TestWaitCalicoReadyKeepsFailedPollOutput(t *testing.T) {
	shortCalicoPolls(t)
	rt := &calicoRuntime{failing: "get tigerastatus", failOut: "error: the server doesn't have a resource type\n  \"tigerastatus\"\n"}
	err := waitCalicoReady("cp", 50*time.Millisecond, time.Now().Add(50*time.Millisecond), rt.ExecTimeout)
	want := `calico did not become ready within 50ms (a first install pulls every Calico image onto every node; pass a longer --wait on a slow link): kubectl get tigerastatus: failed: exit status 1: error: the server doesn't have a resource type "tigerastatus"` + "\ncalico-system pods:\n"
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("err = %v, want prefix %q", err, want)
	}
}

func TestWaitCalicoReadyFailsWithoutWaitBudget(t *testing.T) {
	for _, past := range []time.Duration{0, time.Second} {
		rt := &calicoRuntime{}
		err := waitCalicoReady("cp", 5*time.Minute, time.Now().Add(-past), rt.ExecTimeout)
		want := "calico did not become ready within 5m0s (a first install pulls every Calico image onto every node; pass a longer --wait on a slow link): no wait budget left\n"
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("deadline %s ago: err = %v, want prefix %q", past, err, want)
		}
		if rt.polls != 0 {
			t.Fatalf("polled TigeraStatus %d times without a budget", rt.polls)
		}
	}
}
