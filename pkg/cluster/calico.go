package cluster

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/saiyam1814/kiac/pkg/ui"
)

// CalicoVersion is the pinned upstream Calico release embedded in the
// binary.
const CalicoVersion = "v3.32.2"

var (
	//go:embed assets/calico/operator-crds.yaml
	calicoCRDsManifest string
	//go:embed assets/calico/tigera-operator.yaml
	calicoOperatorManifest string
	//go:embed assets/calico/custom-resources.yaml
	calicoCustomResourcesManifest string
)

// kiac nodes share one vmnet subnet, so upstream's VXLANCrossSubnet
// would route pod traffic unencapsulated onto vmnet's slow forwarded
// path; VXLAN keeps it in node-addressed packets on the fast path, as
// Cilium and flannel do.
func calicoInstallation(podCIDR string) string {
	return `apiVersion: operator.tigera.io/v1
kind: Installation
metadata:
  name: default
spec:
  calicoNetwork:
    bgp: Disabled
    ipPools:
      - name: default-ipv4-ippool
        blockSize: 26
        cidr: ` + podCIDR + `
        encapsulation: VXLAN
        natOutgoing: Enabled
        nodeSelector: all()
`
}

var installationKind = regexp.MustCompile(`(?m)^kind:\s*Installation\s*$`)

func calicoCustomResources(upstream, podCIDR string) (string, error) {
	docs := strings.Split(upstream, "\n---\n")
	replaced := 0
	for i, doc := range docs {
		if installationKind.MatchString(doc) {
			docs[i] = calicoInstallation(podCIDR)
			replaced++
		}
	}
	if replaced != 1 {
		return "", fmt.Errorf("embedded calico custom-resources.yaml %s has %d Installation documents, want 1; the manifest changed shape and needs review", CalicoVersion, replaced)
	}
	return strings.Join(docs, "\n---\n"), nil
}

var calicoTigeraStatuses = []string{"apiserver", "calico", "goldmane", "ippools", "tiers", "whisker"}

var calicoPollInterval = 2 * time.Second

// The node image preloads kube-proxy, so kubeadm has it running seconds
// after init. Two minutes without it means it is not coming, and the
// probe must not spend the rest of --wait finding that out.
const calicoProbeMaxWait = 2 * time.Minute

const calicoNoKubeProxy = "kiac-calico-probe: kube-proxy is not running"

// The probe loop polls once a second and then runs two crictl execs, so
// it can finish several seconds after its own deadline. The outer exec
// must outlive that, or it cuts off the kube-proxy marker.
const calicoProbeGrace = 10 * time.Second

// CalicoDefaultWait replaces the 5m --wait default on Calico clusters. A
// first install pulls every Calico image onto every node, which took
// 7m26s on a four-node cluster.
const CalicoDefaultWait = 15 * time.Minute

// kindest/node ships no ipset binary. The kube-proxy image does, and
// kubeadm runs it privileged on the host network before any CNI exists.
// A failing crictl ps exits through sh -e without the marker, because it
// says nothing about kube-proxy.
func calicoKernelProbe(seconds int) string {
	return fmt.Sprintf(`end=$(($(date +%%s) + %d))
while :; do
  ids=$(crictl ps --quiet --state running --name '^kube-proxy$')
  id=$(printf '%%s\n' "$ids" | head -n1)
  [ -z "$id" ] || break
  if [ "$(date +%%s)" -ge "$end" ]; then echo '%s'; exit 3; fi
  sleep 1
done
crictl exec "$id" ipset -exist create kiac-calico-probe hash:ip,port
crictl exec "$id" ipset destroy kiac-calico-probe`, seconds, calicoNoKubeProxy)
}

// Felix needs the full custom kernel for VXLAN and the ipset types its
// policy rules use.
func (m *Manager) installCalico(cp string, cfg Config) error {
	if cfg.Kernel == "" {
		return fmt.Errorf("--cni calico needs the full node kernel: add --kernel full (or a --kernel path)")
	}
	return ui.Step(fmt.Sprintf("Installing CNI (Calico %s)", CalicoVersion), func() error {
		resources, err := calicoCustomResources(calicoCustomResourcesManifest, kubeadmPodCIDRv4)
		if err != nil {
			return err
		}
		budget := cfg.WaitTimeout
		deadline := time.Now().Add(budget)
		// The runtime turns a non-positive timeout into a default, so no
		// stage may start once the budget is spent.
		remaining := func(stage string) (time.Duration, error) {
			left := time.Until(deadline)
			if left <= 0 {
				return 0, fmt.Errorf("calico: --wait %s ran out before %s; pass a longer --wait", budget, stage)
			}
			return left, nil
		}
		left, err := remaining("probing the node kernel")
		if err != nil {
			return err
		}
		probeSeconds := max(1, int(min(left, calicoProbeMaxWait).Seconds()))
		// Without hash:ip,port, create would report ready and Felix would
		// then panic in a loop programming calico-system's own policies.
		if out, err := m.rt.ExecTimeout(cp, time.Duration(probeSeconds)*time.Second+calicoProbeGrace, "sh", "-euc", calicoKernelProbe(probeSeconds)); err != nil {
			switch {
			case strings.Contains(out, calicoNoKubeProxy):
				return fmt.Errorf("kube-proxy did not start on %s within %s; Calico's kernel probe runs in the kube-proxy container", cp, time.Duration(probeSeconds)*time.Second)
			case strings.Contains(out, "set type not supported"):
				return fmt.Errorf("the selected node kernel cannot run Calico: it lacks CONFIG_IP_SET_HASH_IPPORT " +
					"(ipset create kiac-calico-probe hash:ip,port: Kernel error received: set type not supported), " +
					"and Felix needs hash:ip,port ipsets for the operator's own calico-system policies; " +
					"build a kernel from the current kernel/config-full and pass its path with --kernel")
			}
			// A probe that cannot run says nothing about the kernel.
			reason := compact(out)
			if reason == "" {
				reason = diagnosticError(err)
			}
			ui.Warnf("could not probe the node kernel for hash:ip,port ipsets (%s); continuing. If calico-node logs \"set type not supported\", the kernel lacks CONFIG_IP_SET_HASH_IPPORT", reason)
		}
		if left, err = remaining("applying the CRDs"); err != nil {
			return err
		}
		// The CRD bundle exceeds the 256KiB last-applied annotation that
		// client-side apply writes, so it goes server-side.
		if err := m.rt.ExecStdinTimeout(cp, left, strings.NewReader(calicoCRDsManifest),
			"kubectl", "--kubeconfig", adminConf, "apply", "--server-side", "--force-conflicts", "-f", "-"); err != nil {
			return fmt.Errorf("applying calico CRDs: %w", err)
		}
		if left, err = remaining("waiting for the CRDs to be Established"); err != nil {
			return err
		}
		// Bounded like flannel's rollout: kubectl's own --timeout fires
		// first and prints its own message.
		seconds := max(1, int(left.Seconds()))
		if err := m.rt.ExecStdinTimeout(cp, time.Duration(seconds)*time.Second+cniExecGrace, strings.NewReader(calicoCRDsManifest),
			"kubectl", "--kubeconfig", adminConf, fmt.Sprintf("--request-timeout=%ds", seconds),
			"wait", "--for=condition=Established", fmt.Sprintf("--timeout=%ds", seconds), "-f", "-"); err != nil {
			return fmt.Errorf("waiting for calico CRDs to be Established: %w", err)
		}
		for _, manifest := range []struct{ name, body string }{
			{"tigera-operator.yaml", calicoOperatorManifest},
			{"custom resources", resources},
		} {
			if left, err = remaining("applying calico " + manifest.name); err != nil {
				return err
			}
			if err := m.rt.ExecStdinTimeout(cp, left, strings.NewReader(manifest.body),
				"kubectl", "--kubeconfig", adminConf, "apply", "-f", "-"); err != nil {
				return fmt.Errorf("applying calico %s: %w", manifest.name, err)
			}
		}
		if _, err := remaining("waiting for Calico to become ready"); err != nil {
			return err
		}
		return waitCalicoReady(cp, budget, deadline, m.rt.ExecTimeout)
	})
}

func waitCalicoReady(cp string, budget time.Duration, deadline time.Time, exec execFunc) error {
	last := "no wait budget left"
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		out, err := exec(cp, remaining, "kubectl", "--kubeconfig", adminConf,
			fmt.Sprintf("--request-timeout=%ds", max(1, int(min(remaining, 15*time.Second).Seconds()))),
			"get", "tigerastatus", "-o", "json")
		if err != nil {
			last = "kubectl get tigerastatus: " + diagnosticError(err)
			if out := compact(out); out != "" {
				last += ": " + out
			}
		} else if pending, err := pendingTigeraStatuses(out, calicoTigeraStatuses); err != nil {
			last = err.Error()
		} else if len(pending) == 0 {
			return nil
		} else {
			last = "pending:\n" + strings.Join(pending, "\n")
		}
		if time.Until(deadline) <= calicoPollInterval {
			break
		}
		time.Sleep(calicoPollInterval)
	}
	return fmt.Errorf("calico did not become ready within %s (a first install pulls every Calico image onto every node; pass a longer --wait on a slow link): %s\n%s", budget, last, calicoDiagnostics(cp, exec))
}

type tigeraStatusList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"conditions"`
		} `json:"status"`
	} `json:"items"`
}

func pendingTigeraStatuses(raw string, required []string) ([]string, error) {
	var list tigeraStatusList
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("parsing tigerastatus: %w", err)
	}
	pending := map[string]string{}
	for _, name := range required {
		pending[name] = name + ": not created yet"
	}
	for _, item := range list.Items {
		name := item.Metadata.Name
		delete(pending, name)
		available := false
		var reasons []string
		for _, c := range item.Status.Conditions {
			if c.Type == "Available" && c.Status == "True" {
				available = true
			}
			if c.Status == "True" && c.Message != "" {
				reasons = append(reasons, c.Type+": "+c.Message)
			}
		}
		if available {
			continue
		}
		line := name + ": not Available"
		if len(reasons) > 0 {
			line += " (" + strings.Join(reasons, "; ") + ")"
		}
		pending[name] = line
	}
	lines := make([]string, 0, len(pending))
	for _, line := range pending {
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return lines, nil
}

func calicoDiagnostics(cp string, exec execFunc) string {
	return boundedDiagnostics(cp, exec, []diagnosticSection{
		{"calico-system pods", 0, []string{"-n", "calico-system", "get", "pods", "-o", "wide"}},
		{"recent calico-system events", 20, []string{"-n", "calico-system", "get", "events", "--sort-by=.metadata.creationTimestamp"}},
		{"tigera-operator logs", 30, []string{"-n", "tigera-operator", "logs", "deployment/tigera-operator", "--tail=30"}},
		{"calico-node pod logs", 200, []string{"-n", "calico-system", "logs", "-l", "k8s-app=calico-node", "--all-containers", "--prefix", "--ignore-errors", "--tail=10"}},
	})
}
