package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/saiyam1814/kiac/pkg/runtime"
)

// VerificationStatus is the machine-readable outcome of one cluster check.
type VerificationStatus string

const (
	VerificationPass VerificationStatus = "pass"
	VerificationWarn VerificationStatus = "warn"
	VerificationFail VerificationStatus = "fail"
	VerificationSkip VerificationStatus = "skip"
)

// VerificationCheck is one stable, independently actionable health signal.
type VerificationCheck struct {
	ID     string             `json:"id"`
	Name   string             `json:"name"`
	Status VerificationStatus `json:"status"`
	Detail string             `json:"detail,omitempty"`
	Hint   string             `json:"hint,omitempty"`
}

// VerificationReport is emitted by `kiac verify cluster -o json` and embedded
// in support bundles. SchemaVersion changes only for incompatible JSON changes.
type VerificationReport struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Cluster       string              `json:"cluster"`
	Distro        string              `json:"distro,omitempty"`
	Healthy       bool                `json:"healthy"`
	CheckedAt     string              `json:"checkedAt"`
	Duration      string              `json:"duration"`
	Checks        []VerificationCheck `json:"checks"`
}

// FailureCount returns the number of required checks that failed.
func (r VerificationReport) FailureCount() int {
	n := 0
	for _, check := range r.Checks {
		if check.Status == VerificationFail {
			n++
		}
	}
	return n
}

// Verify inspects a cluster without changing it. timeout bounds each guest
// command independently so one wedged node cannot hang the whole diagnostic.
func (m *Manager) Verify(name string, timeout time.Duration) (VerificationReport, error) {
	started := time.Now()
	report := VerificationReport{
		SchemaVersion: 1,
		Cluster:       name,
		CheckedAt:     started.UTC().Format(time.RFC3339),
		Checks:        []VerificationCheck{},
	}
	finish := func() {
		report.Duration = time.Since(started).Round(time.Millisecond).String()
		report.Healthy = report.FailureCount() == 0
	}
	if !ValidName(name) {
		finish()
		return report, fmt.Errorf("invalid cluster name %q: use lowercase letters, digits, and dashes", name)
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	infos, err := m.Nodes(name)
	if err != nil {
		finish()
		return report, err
	}
	if len(infos) == 0 {
		finish()
		return report, fmt.Errorf("no cluster named %q found", name)
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	report.Distro = distroFromNodes(infos)

	cpName := ControlPlane(name)
	var cpInfo *runtime.Info
	running := 0
	for i := range infos {
		if strings.EqualFold(infos[i].Status, "running") {
			running++
		}
		if infos[i].Name == cpName {
			cpInfo = &infos[i]
		}
	}
	if cpInfo == nil {
		report.add(VerificationFail, "runtime.layout", "cluster layout",
			fmt.Sprintf("control plane %s is missing", cpName),
			"restore the missing VM or recreate the cluster")
	} else {
		report.add(VerificationPass, "runtime.layout", "cluster layout",
			fmt.Sprintf("control plane and %d worker(s) found", len(infos)-1), "")
	}
	vmStatus := VerificationPass
	vmHint := ""
	if running != len(infos) {
		vmStatus = VerificationFail
		vmHint = fmt.Sprintf("run: kiac resume cluster --name %s", name)
	}
	report.add(vmStatus, "runtime.nodes", "node VMs",
		fmt.Sprintf("%d/%d running", running, len(infos)), vmHint)

	for _, info := range infos {
		id := "runtime.node." + strings.TrimPrefix(info.Name, prefix(name))
		label := "node services: " + info.Name
		if !strings.EqualFold(info.Status, "running") {
			report.add(VerificationSkip, id, label, "VM is "+orUnknown(info.Status), "")
			continue
		}
		var command []string
		if report.Distro == "k3s" {
			if info.Backend == runtime.BackendKrunkit {
				command = []string{"systemctl", "is-active", "--quiet", "k3s.service"}
			} else {
				command = []string{"sh", "-ec", `test -r /proc/1/status && (test -x /bin/kubectl || test -x /usr/local/bin/kubectl)`}
			}
		} else {
			command = []string{"systemctl", "is-active", "--quiet", "containerd", "kubelet"}
		}
		if _, err := m.rt.ExecTimeout(info.Name, timeout, command...); err != nil {
			report.add(VerificationFail, id, label, "guest responds, but required node services are not healthy",
				nodeServiceLogHint(info, report.Distro))
		} else {
			report.add(VerificationPass, id, label, "guest and required node services are healthy", "")
		}
	}

	if cpInfo == nil || !strings.EqualFold(cpInfo.Status, "running") {
		report.skipKubernetesChecks("control-plane VM is not running")
		report.add(VerificationSkip, "host.api", "API reachability from Mac", "control-plane VM is not running", "")
		m.verifyGPUChecks(&report, infos, cpName, timeout, false)
		finish()
		return report, nil
	}

	apiReady := false
	if out, err := m.diagnosticKubectl(cpName, report.Distro, timeout, "get", "--raw=/readyz"); err != nil {
		hint := fmt.Sprintf("inspect from the VM: container exec %s kubectl get --raw=/readyz", cpName)
		if cpInfo.Backend == runtime.BackendKrunkit {
			hint = fmt.Sprintf("run: kiac support bundle --name %s", name)
		}
		report.add(VerificationFail, "kubernetes.api", "Kubernetes API", compactError(err),
			hint)
	} else if !strings.Contains(strings.ToLower(out), "ok") {
		report.add(VerificationFail, "kubernetes.api", "Kubernetes API", "readyz did not return ok: "+compact(out), "")
	} else {
		apiReady = true
		report.add(VerificationPass, "kubernetes.api", "Kubernetes API", "readyz returned ok", "")
	}

	if !apiReady {
		report.skipKubernetesDataChecks("API server is not ready")
	} else {
		m.verifyKubernetesData(&report, infos, cpName, timeout)
	}

	m.verifyNodeAddons(&report, infos, cpName, timeout)

	ip := cpInfo.IP
	// kubeadm's admin.conf retains the endpoint family chosen at create
	// time. This matters for IPv6-only clusters: the VM still has a vmnet
	// IPv4 address for egress, but the API server and host kubeconfig use
	// its IPv6 address. k3s writes loopback into its in-VM kubeconfig, so
	// that distro continues to use the runtime-reported node address.
	if report.Distro == "kubeadm" {
		if endpoint, err := m.diagnosticKubectl(cpName, report.Distro, timeout,
			"config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}"); err == nil {
			if host := endpointHostname(endpoint); host != "" {
				ip = host
			}
		}
	}
	if ip == "" {
		ip, _ = m.rt.IP(cpName)
	}
	if ip == "" {
		report.add(VerificationFail, "host.api", "API reachability from Mac", "control-plane API address is unavailable", "")
	} else {
		endpoint := net.JoinHostPort(ip, "6443")
		hostTimeout := timeout
		if hostTimeout > 5*time.Second {
			hostTimeout = 5 * time.Second
		}
		if hostReachAPI(ip, hostTimeout) {
			report.add(VerificationPass, "host.api", "API reachability from Mac", endpoint+" accepts TCP connections", "")
		} else {
			hint := fmt.Sprintf("reset vmnet, then run: kiac resume cluster --name %s", name)
			if parsed := net.ParseIP(ip); parsed != nil && parsed.To4() == nil {
				hint = "inspect: container network inspect default"
			}
			report.add(VerificationFail, "host.api", "API reachability from Mac", endpoint+" is unreachable", hint)
		}
	}
	m.verifyGPUChecks(&report, infos, cpName, timeout, apiReady)

	finish()
	return report, nil
}

func endpointHostname(endpoint string) string {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func (r *VerificationReport) add(status VerificationStatus, id, name, detail, hint string) {
	r.Checks = append(r.Checks, VerificationCheck{ID: id, Name: name, Status: status, Detail: detail, Hint: hint})
}

func (r *VerificationReport) skipKubernetesChecks(reason string) {
	r.add(VerificationSkip, "kubernetes.api", "Kubernetes API", reason, "")
	r.skipKubernetesDataChecks(reason)
	r.add(VerificationSkip, "network.edge-proxy", "edge proxy", reason, "")
	r.add(VerificationSkip, "network.load-balancer", "LoadBalancer controller", reason, "")
}

func (r *VerificationReport) skipKubernetesDataChecks(reason string) {
	for _, check := range []struct{ id, name string }{
		{"kubernetes.nodes", "Kubernetes nodes"},
		{"kubernetes.pods", "Kubernetes workloads"},
		{"kubernetes.dns", "cluster DNS"},
		{"network.cni", "pod network"},
		{"storage.default-class", "default storage"},
		{"metrics.api", "metrics API"},
		{"gateway.api", "Gateway API"},
		{"observability.stack", "observability"},
	} {
		r.add(VerificationSkip, check.id, check.name, reason, "")
	}
}

func (m *Manager) verifyKubernetesData(report *VerificationReport, infos []runtime.Info, cp string, timeout time.Duration) {
	out, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "nodes", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "kubernetes.nodes", "Kubernetes nodes", compactError(err), "kubectl get nodes")
	} else {
		var list kubeNodeList
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			report.add(VerificationFail, "kubernetes.nodes", "Kubernetes nodes", "cannot parse kubectl output: "+err.Error(), "")
		} else {
			registered := map[string]bool{}
			var unready []string
			for _, node := range list.Items {
				registered[node.Metadata.Name] = true
				if !conditionTrue(node.Status.Conditions, "Ready") {
					unready = append(unready, node.Metadata.Name)
				}
			}
			var missing []string
			for _, info := range infos {
				if !registered[info.Name] {
					missing = append(missing, info.Name)
				}
			}
			if len(missing)+len(unready) > 0 {
				detail := joinProblems(problem("missing", missing), problem("not Ready", unready))
				report.add(VerificationFail, "kubernetes.nodes", "Kubernetes nodes", detail, "kubectl get nodes -o wide")
			} else {
				report.add(VerificationPass, "kubernetes.nodes", "Kubernetes nodes",
					fmt.Sprintf("%d/%d registered nodes are Ready", len(list.Items), len(list.Items)), "")
			}
		}
	}

	out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "pods", "-A", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "kubernetes.pods", "Kubernetes workloads", compactError(err), "kubectl get pods -A")
	} else {
		var list kubePodList
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			report.add(VerificationFail, "kubernetes.pods", "Kubernetes workloads", "cannot parse kubectl output: "+err.Error(), "")
		} else {
			var unhealthy []string
			for _, pod := range list.Items {
				if pod.Metadata.DeletionTimestamp != "" || pod.Status.Phase == "Succeeded" {
					continue
				}
				ready := pod.Status.Phase == "Running" && len(pod.Status.ContainerStatuses) > 0
				for _, container := range pod.Status.ContainerStatuses {
					ready = ready && container.Ready
				}
				if !ready {
					unhealthy = append(unhealthy, pod.Metadata.Namespace+"/"+pod.Metadata.Name+" ("+orUnknown(pod.Status.Phase)+")")
				}
			}
			if len(unhealthy) > 0 {
				report.add(VerificationFail, "kubernetes.pods", "Kubernetes workloads",
					fmt.Sprintf("%d unhealthy: %s", len(unhealthy), limitedList(unhealthy, 6)), "kubectl get pods -A -o wide")
			} else {
				report.add(VerificationPass, "kubernetes.pods", "Kubernetes workloads",
					fmt.Sprintf("%d pod(s) Running/Ready or Succeeded", len(list.Items)), "")
			}
		}
	}

	out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "endpointslice", "-n", "kube-system", "-l", "k8s-app=kube-dns", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "kubernetes.dns", "cluster DNS", compactError(err), "kubectl -n kube-system get pods,svc,endpointslice -l k8s-app=kube-dns")
	} else {
		var list kubeEndpointSliceList
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			report.add(VerificationFail, "kubernetes.dns", "cluster DNS", "cannot parse kubectl output: "+err.Error(), "")
		} else {
			ready := 0
			for _, slice := range list.Items {
				for _, endpoint := range slice.Endpoints {
					if endpoint.Conditions.Ready == nil || *endpoint.Conditions.Ready {
						ready++
					}
				}
			}
			if ready == 0 {
				report.add(VerificationFail, "kubernetes.dns", "cluster DNS", "kube-dns has no ready endpoints", "kubectl -n kube-system get endpointslice -l k8s-app=kube-dns")
			} else {
				report.add(VerificationPass, "kubernetes.dns", "cluster DNS", fmt.Sprintf("%d ready endpoint(s)", ready), "")
			}
		}
	}

	m.verifyCNI(report, cp, timeout)
	m.verifyOptionalKubernetesAddons(report, cp, timeout)
}

// cniDaemonSet describes a pod network kiac can install by the DaemonSet
// it runs on every node.
type cniDaemonSet struct {
	name, namespace, daemonSet, selector string
	supportCommands                      []supportKubectlCommand
}

// cniDaemonSets lists the pod networks kiac installs. verify and the
// support bundle use the first one present; none present means --cni
// none, k3s's bundled Flannel (which is not a DaemonSet), or a custom
// CNI the user brought.
var cniDaemonSets = []cniDaemonSet{
	{name: "kindnet", namespace: "kube-system", daemonSet: "kindnet", selector: "app=kindnet"},
	{name: "cilium", namespace: "kube-system", daemonSet: "cilium", selector: "k8s-app=cilium"},
	{name: "flannel", namespace: "kube-flannel", daemonSet: "kube-flannel-ds", selector: "app=flannel"},
	{name: "calico", namespace: "calico-system", daemonSet: "calico-node", selector: "k8s-app=calico-node", supportCommands: []supportKubectlCommand{
		{file: "cni-calico-tigerastatus.yaml", args: []string{"get", "tigerastatus", "-o", "yaml"}, optional: true},
		{file: "cni-calico-operator.log", args: []string{"logs", "-n", "tigera-operator", "deployment/tigera-operator", "--tail=500"}, optional: true},
	}},
}

// detectCNI returns the installed pod network and its DaemonSet JSON.
// found is false when none of the known DaemonSets exists; err then
// aggregates any probe failures (nil when every probe simply returned
// empty).
func (m *Manager) detectCNI(cp, distro string, timeout time.Duration) (cni cniDaemonSet, raw string, found bool, err error) {
	var errs []error
	for _, candidate := range cniDaemonSets {
		out, probeErr := m.diagnosticKubectl(cp, distro, timeout, "get", "daemonset", candidate.daemonSet, "-n", candidate.namespace, "--ignore-not-found", "-o", "json")
		if probeErr != nil {
			// A transient error probing one candidate must not hide a
			// healthy install behind a later one; keep probing and only
			// surface the failures if nothing is found at all.
			errs = append(errs, fmt.Errorf("%s: %w", candidate.name, probeErr))
			continue
		}
		if strings.TrimSpace(out) != "" {
			return candidate, out, true, nil
		}
	}
	return cniDaemonSet{}, "", false, errors.Join(errs...)
}

// verifyCNI reports whether the installed pod network's DaemonSet has a
// ready pod on every node it is scheduled to. A CNI pod stuck in
// ImagePullBackOff or a crash loop is the most common reason a node
// stays NotReady, and this names it before anyone reads pod listings.
func (m *Manager) verifyCNI(report *VerificationReport, cp string, timeout time.Duration) {
	cni, raw, found, err := m.detectCNI(cp, report.Distro, timeout)
	if err != nil {
		report.add(VerificationWarn, "network.cni", "pod network", compactError(err), "kubectl get daemonsets -A")
		return
	}
	if !found {
		report.add(VerificationSkip, "network.cni", "pod network", "no kindnet, cilium, flannel, or calico DaemonSet (--cni none, k3s bundled Flannel, or a custom CNI)", "")
		return
	}
	hint := fmt.Sprintf("kubectl -n %s get pods -l %s -o wide", cni.namespace, cni.selector)
	var ds kubeDaemonSet
	if err := json.Unmarshal([]byte(raw), &ds); err != nil {
		report.add(VerificationFail, "network.cni", "pod network", "cannot parse kubectl output: "+err.Error(), "")
		return
	}
	desired, ready := ds.Status.DesiredNumberScheduled, ds.Status.NumberReady
	if desired == 0 || ready < desired {
		report.add(VerificationFail, "network.cni", "pod network",
			fmt.Sprintf("%s DaemonSet %s/%s has %d/%d pods ready", cni.name, cni.namespace, cni.daemonSet, ready, desired), hint)
		return
	}
	report.add(VerificationPass, "network.cni", "pod network", fmt.Sprintf("%s: %d/%d pods ready", cni.name, ready, desired), "")
}

func (m *Manager) verifyOptionalKubernetesAddons(report *VerificationReport, cp string, timeout time.Duration) {
	out, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "storageclass", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "storage.default-class", "default storage", compactError(err), "kubectl get storageclass")
	} else {
		var list kubeStorageClassList
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			report.add(VerificationFail, "storage.default-class", "default storage", "cannot parse kubectl output: "+err.Error(), "")
		} else if len(list.Items) == 0 {
			report.add(VerificationSkip, "storage.default-class", "default storage", "no StorageClass installed (--no-storage cluster)", "")
		} else {
			var defaults []string
			for _, item := range list.Items {
				if item.Metadata.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" ||
					item.Metadata.Annotations["storageclass.beta.kubernetes.io/is-default-class"] == "true" {
					defaults = append(defaults, item.Metadata.Name)
				}
			}
			if len(defaults) == 0 {
				report.add(VerificationWarn, "storage.default-class", "default storage", "StorageClass exists, but none is default", "kubectl get storageclass")
			} else {
				report.add(VerificationPass, "storage.default-class", "default storage", "default StorageClass: "+strings.Join(defaults, ", "), "")
			}
		}
	}

	out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "apiservice", "v1beta1.metrics.k8s.io", "--ignore-not-found", "-o", "json")
	if err != nil {
		report.add(VerificationWarn, "metrics.api", "metrics API", compactError(err), "kubectl get apiservice v1beta1.metrics.k8s.io")
	} else if strings.TrimSpace(out) == "" {
		report.add(VerificationSkip, "metrics.api", "metrics API", "not installed (--no-metrics cluster)", "")
	} else {
		var service kubeAPIService
		if err := json.Unmarshal([]byte(out), &service); err != nil {
			report.add(VerificationFail, "metrics.api", "metrics API", "cannot parse kubectl output: "+err.Error(), "")
		} else if conditionTrue(service.Status.Conditions, "Available") {
			report.add(VerificationPass, "metrics.api", "metrics API", "APIService is Available", "")
		} else {
			report.add(VerificationFail, "metrics.api", "metrics API", "APIService is not Available", "kubectl describe apiservice v1beta1.metrics.k8s.io")
		}
	}

	out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "crd", "gateways.gateway.networking.k8s.io", "--ignore-not-found", "-o", "name")
	if err != nil {
		report.add(VerificationWarn, "gateway.api", "Gateway API", compactError(err), "kubectl get crd gateways.gateway.networking.k8s.io")
	} else if strings.TrimSpace(out) == "" {
		report.add(VerificationSkip, "gateway.api", "Gateway API", "built-in Gateway is not installed", "")
	} else {
		out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "gateway", "kiac", "-n", "kiac-gateway", "--ignore-not-found", "-o", "json")
		var gateway kubeGateway
		if err != nil {
			report.add(VerificationFail, "gateway.api", "Gateway API", compactError(err), "kubectl get gateway -A")
		} else if strings.TrimSpace(out) == "" {
			report.add(VerificationFail, "gateway.api", "Gateway API", "Gateway API CRDs exist, but built-in Gateway kiac-gateway/kiac is missing", "kubectl get gateway -A")
		} else if err := json.Unmarshal([]byte(out), &gateway); err != nil {
			report.add(VerificationFail, "gateway.api", "Gateway API", "cannot parse kubectl output: "+err.Error(), "")
		} else if len(gateway.Status.Addresses) == 0 || conditionFalse(gateway.Status.Conditions, "Programmed") {
			report.add(VerificationFail, "gateway.api", "Gateway API", "Gateway kiac-gateway/kiac has no programmed address", "kubectl describe gateway -n kiac-gateway kiac")
		} else {
			report.add(VerificationPass, "gateway.api", "Gateway API", "Gateway address: "+gateway.Status.Addresses[0].Value, "")
		}
	}

	out, err = m.diagnosticKubectl(cp, report.Distro, timeout, "get", "namespace", obsNamespace, "--ignore-not-found", "-o", "name")
	if err != nil {
		report.add(VerificationWarn, "observability.stack", "observability", compactError(err), "kubectl get pods -n "+obsNamespace)
	} else if strings.TrimSpace(out) == "" {
		report.add(VerificationSkip, "observability.stack", "observability", "built-in observability is not installed", "")
	} else {
		access, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "service", "grafana", "-n", obsNamespace,
			"-o", "jsonpath={.spec.type}{' '}{.status.loadBalancer.ingress[0].ip}")
		fields := strings.Fields(access)
		switch {
		case err != nil || len(fields) == 0:
			report.add(VerificationFail, "observability.stack", "observability", "Grafana Service is unavailable", "kubectl get pods,svc -n "+obsNamespace)
		case fields[0] == "ClusterIP":
			report.add(VerificationPass, "observability.stack", "observability", "Grafana is cluster-internal (--no-lb)",
				"kubectl -n "+obsNamespace+" port-forward service/grafana 3000:3000")
		case fields[0] == "LoadBalancer" && len(fields) > 1:
			report.add(VerificationPass, "observability.stack", "observability", "Grafana: http://"+fields[1]+":3000", "")
		case fields[0] == "LoadBalancer":
			report.add(VerificationFail, "observability.stack", "observability", "Grafana has no LoadBalancer address", "kubectl get pods,svc -n "+obsNamespace)
		default:
			report.add(VerificationFail, "observability.stack", "observability", "Grafana has unsupported Service type "+fields[0], "kubectl get service grafana -n "+obsNamespace)
		}
	}
}

func (m *Manager) verifyNodeAddons(report *VerificationReport, infos []runtime.Info, cp string, timeout time.Duration) {
	var installed, missing, unhealthy []string
	for _, info := range infos {
		if !strings.EqualFold(info.Status, "running") {
			continue
		}
		if _, err := m.rt.ExecTimeout(info.Name, timeout, "test", "-x", edgeProxyNodePath); err != nil {
			missing = append(missing, info.Name)
			continue
		}
		installed = append(installed, info.Name)
		active := `PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/bin/aux:$PATH"; IPT="$(command -v iptables-legacy || command -v iptables)"; `
		if info.Backend == runtime.BackendKrunkit {
			active += `systemctl is-active --quiet kiac-edge-proxy.service; `
		} else if report.Distro == "k3s" {
			active += `found=; for p in /proc/[0-9]*; do [ "$(readlink "$p/exe" 2>/dev/null)" = "` + edgeProxyNodePath + `" ] && found=1 && break; done; [ -n "$found" ]; `
		} else {
			active += `systemctl is-active --quiet kiac-edge-proxy.service; `
		}
		active += `"$IPT" -w -t nat -C PREROUTING -j KIAC-EDGE && "$IPT" -w -t nat -C OUTPUT -j KIAC-EDGE-OUTPUT`
		if _, err := m.rt.ExecTimeout(info.Name, timeout, "sh", "-ec", active); err != nil {
			unhealthy = append(unhealthy, info.Name)
		}
	}
	if len(installed) == 0 {
		report.add(VerificationSkip, "network.edge-proxy", "edge proxy", "not installed (--no-edge-proxy cluster)", "")
	} else if len(missing) > 0 || len(unhealthy) > 0 {
		report.add(VerificationFail, "network.edge-proxy", "edge proxy",
			joinProblems(problem("missing", missing), problem("process/rules unhealthy", unhealthy)),
			"inspect journalctl -u kiac-edge-proxy on systemd nodes, or /var/log/kiac-edge-proxy.log on ordinary K3s nodes")
	} else {
		report.add(VerificationPass, "network.edge-proxy", "edge proxy",
			fmt.Sprintf("process and redirect rules healthy on %d node(s)", len(installed)), "")
	}

	if _, err := m.rt.ExecTimeout(cp, timeout, "test", "-x", kiacLBScriptPath); err != nil {
		report.add(VerificationSkip, "network.load-balancer", "LoadBalancer controller", "not installed (--no-lb cluster)", "")
		return
	}
	var err error
	cpBackend := ""
	for _, info := range infos {
		if info.Name == cp {
			cpBackend = info.Backend
			break
		}
	}
	if cpBackend == runtime.BackendKrunkit {
		_, err = m.rt.ExecTimeout(cp, timeout, "systemctl", "is-active", "--quiet", "kiac-lb.service")
	} else if report.Distro == "k3s" {
		_, err = m.rt.ExecTimeout(cp, timeout, "sh", "-ec", `pid="$(cat `+kiacLBK3sSupervisorPID+` 2>/dev/null)"; [ -n "$pid" ] && kill -0 "$pid"`)
	} else {
		_, err = m.rt.ExecTimeout(cp, timeout, "systemctl", "is-active", "--quiet", "kiac-lb.service")
	}
	if err != nil {
		report.add(VerificationFail, "network.load-balancer", "LoadBalancer controller", "controller process is not healthy", nodeLBLogHint(report.Distro, cpBackend, cp))
		return
	}
	out, svcErr := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "services", "-A", "-o", "json")
	if svcErr != nil {
		report.add(VerificationFail, "network.load-balancer", "LoadBalancer controller", compactError(svcErr), "kubectl get services -A")
		return
	}
	var services kubeServiceList
	if err := json.Unmarshal([]byte(out), &services); err != nil {
		report.add(VerificationFail, "network.load-balancer", "LoadBalancer controller", "cannot parse kubectl output: "+err.Error(), "")
		return
	}
	var pending []string
	count := 0
	for _, svc := range services.Items {
		if svc.Spec.Type != "LoadBalancer" {
			continue
		}
		count++
		if len(svc.Status.LoadBalancer.Ingress) == 0 {
			pending = append(pending, svc.Metadata.Namespace+"/"+svc.Metadata.Name)
		}
	}
	if len(pending) > 0 {
		report.add(VerificationFail, "network.load-balancer", "LoadBalancer controller", "pending Services: "+limitedList(pending, 6), nodeLBLogHint(report.Distro, cpBackend, cp))
	} else {
		report.add(VerificationPass, "network.load-balancer", "LoadBalancer controller", fmt.Sprintf("controller healthy; %d LoadBalancer Service(s) assigned", count), "")
	}
}

// verifyGPUChecks appends GPU checks after the original verification schema.
// A cluster without GPU nodes reports Skip, preserving verify as a useful
// command for both feature-enabled and ordinary clusters.
func (m *Manager) verifyGPUChecks(report *VerificationReport, infos []runtime.Info, cp string, timeout time.Duration, apiReady bool) {
	var gpuNodes []runtime.Info
	for _, info := range infos {
		if info.GPU || isGPUNode(info.Name) {
			gpuNodes = append(gpuNodes, info)
		}
	}
	if len(gpuNodes) == 0 {
		report.add(VerificationSkip, "gpu.device-plugin", "GPU resource driver", "real Apple GPU nodes are not configured", "")
		report.add(VerificationSkip, "gpu.nodes", "GPU scheduling", "real Apple GPU nodes are not configured", "")
		return
	}
	if !apiReady {
		report.add(VerificationSkip, "gpu.device-plugin", "GPU resource driver", "Kubernetes API is not ready", "")
		report.add(VerificationSkip, "gpu.nodes", "GPU scheduling", "Kubernetes API is not ready", "")
		for _, info := range gpuNodes {
			report.add(VerificationSkip, "gpu.node."+info.Name, "Apple GPU: "+info.Name, "Kubernetes API is not ready", "")
		}
		return
	}

	driverMode, driverHealthy, driverNodesReady := m.verifyGPUDriver(report, gpuNodes, cp, timeout)
	healthNodes, healthErr := m.gpuDriverHealthNodes(cp, report.Distro, driverMode, timeout)

	out, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "nodes", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "gpu.nodes", "GPU scheduling", compactError(err), "kubectl get nodes -L kiac.dev/gpu.present,kiac.dev/gpu.api")
		for _, info := range gpuNodes {
			report.add(VerificationSkip, "gpu.node."+info.Name, "Apple GPU: "+info.Name, "node capacity could not be read", "")
		}
		return
	}
	var list kubeNodeList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		report.add(VerificationFail, "gpu.nodes", "GPU scheduling", "cannot parse node state: "+err.Error(), "")
		for _, info := range gpuNodes {
			report.add(VerificationSkip, "gpu.node."+info.Name, "Apple GPU: "+info.Name, "node capacity could not be parsed", "")
		}
		return
	}
	nodesByName := make(map[string]kubeNode, len(list.Items))
	for _, node := range list.Items {
		nodesByName[node.Metadata.Name] = node
	}
	var invalid []string
	for _, info := range gpuNodes {
		node, ok := nodesByName[info.Name]
		valid := healthErr == nil && healthNodes[info.Name].State == "healthy" && driverHealthy && driverNodesReady[info.Name] && ok && node.Metadata.Labels[gpuResourceDomain+"/gpu.present"] == "true" &&
			node.Metadata.Labels[gpuResourceDomain+"/gpu.api"] == "venus" &&
			node.Status.Capacity["nvidia.com/gpu"] == "" && node.Status.Allocatable["nvidia.com/gpu"] == ""
		if driverMode == "device-plugin" {
			valid = valid && node.Status.Capacity[gpuResourceName] == "1" && node.Status.Allocatable[gpuResourceName] == "1"
		}
		if !valid {
			invalid = append(invalid, info.Name)
		}
	}
	if len(invalid) > 0 {
		report.add(VerificationFail, "gpu.nodes", "GPU scheduling", "invalid labels or capacity: "+limitedList(invalid, 6), "kubectl get nodes -o json")
	} else {
		detail := fmt.Sprintf("%d node(s) expose %s through %s; nvidia.com/gpu is absent", len(gpuNodes), gpuResourceName, driverMode)
		report.add(VerificationPass, "gpu.nodes", "GPU scheduling", detail, "")
	}

	for _, info := range gpuNodes {
		id := "gpu.node." + info.Name
		if !strings.EqualFold(info.Status, "running") {
			report.add(VerificationSkip, id, "Apple GPU: "+info.Name, "VM is "+orUnknown(info.Status), "")
			continue
		}
		if _, err := m.rt.ExecTimeout(info.Name, timeout, "test", "-c", "/dev/dri/renderD128"); err != nil {
			report.add(VerificationFail, id, "Apple GPU: "+info.Name, "Venus render device /dev/dri/renderD128 is missing", "inspect the krunkit GPU renderer and guest kernel")
			continue
		}
		_, nodeExists := nodesByName[info.Name]
		if !nodeExists || !driverHealthy || !driverNodesReady[info.Name] || healthErr != nil || healthNodes[info.Name].State != "healthy" {
			detail := "render device exists, but schedulable GPU capacity or live Vulkan transfer health is unavailable"
			if healthErr != nil {
				detail += ": " + compactError(healthErr)
			} else if health := healthNodes[info.Name]; health.Message != "" {
				detail += ": " + health.Message
			}
			report.add(VerificationFail, id, "Apple GPU: "+info.Name, detail, "kubectl describe node "+info.Name)
			continue
		}
		report.add(VerificationPass, id, "Apple GPU: "+info.Name, "Vulkan queue/transfer probe and schedulable capacity are healthy", "")
	}
}

func (m *Manager) verifyGPUDriver(report *VerificationReport, gpuNodes []runtime.Info, cp string, timeout time.Duration) (string, bool, map[string]bool) {
	readyNodes := make(map[string]bool, len(gpuNodes))
	expectedNodes := make(map[string]bool, len(gpuNodes))
	for _, node := range gpuNodes {
		expectedNodes[node.Name] = true
	}
	draOut, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "daemonset", "kiac-gpu-dra", "-n", "kube-system", "--ignore-not-found", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", compactError(err), "kubectl -n kube-system get daemonset kiac-gpu-dra")
		return "unknown", false, readyNodes
	}
	if strings.TrimSpace(draOut) != "" {
		var daemonset kubeDaemonSet
		if err := json.Unmarshal([]byte(draOut), &daemonset); err != nil {
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", "cannot parse DRA DaemonSet state: "+err.Error(), "")
			return "dra", false, readyNodes
		}
		if daemonset.Status.DesiredNumberScheduled != len(gpuNodes) || daemonset.Status.NumberReady != len(gpuNodes) {
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver",
				fmt.Sprintf("%d/%d DRA pods Ready; %d desired", daemonset.Status.NumberReady, len(gpuNodes), daemonset.Status.DesiredNumberScheduled),
				"kubectl -n kube-system get pods -l app.kubernetes.io/name=kiac-gpu-dra -o wide")
			return "dra", false, readyNodes
		}
		deviceClass, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "deviceclass", "gpu.kiac.dev", "-o", "jsonpath={.spec.extendedResourceName}")
		if err != nil || strings.TrimSpace(deviceClass) != gpuResourceName {
			detail := compactError(err)
			if err == nil {
				detail = fmt.Sprintf("DeviceClass maps to %q, want %s", strings.TrimSpace(deviceClass), gpuResourceName)
			}
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", detail, "kubectl get deviceclass gpu.kiac.dev -o yaml")
			return "dra", false, readyNodes
		}
		slicesOut, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "resourceslices.resource.k8s.io", "-o", "json")
		if err != nil {
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", compactError(err), "kubectl get resourceslices.resource.k8s.io")
			return "dra", false, readyNodes
		}
		var slices resourceSliceList
		if err := json.Unmarshal([]byte(slicesOut), &slices); err != nil {
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", "cannot parse ResourceSlices: "+err.Error(), "")
			return "dra", false, readyNodes
		}
		for _, slice := range slices.Items {
			if expectedNodes[slice.Spec.NodeName] && slice.Spec.Driver == "gpu.kiac.dev" && len(slice.Spec.Devices) == 1 && slice.Spec.Devices[0].Name == "venus-0" && gpuSliceDeviceSchedulable(slice.Spec.Devices[0].Taints) {
				readyNodes[slice.Spec.NodeName] = true
			}
		}
		if len(readyNodes) != len(gpuNodes) {
			report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver",
				fmt.Sprintf("%d/%d GPU nodes published a Venus ResourceSlice", len(readyNodes), len(gpuNodes)),
				"kubectl get resourceslices.resource.k8s.io -o wide")
			return "dra", false, readyNodes
		}
		report.add(VerificationPass, "gpu.device-plugin", "GPU resource driver", fmt.Sprintf("DRA agent and ResourceSlices Ready on %d node(s)", len(gpuNodes)), "")
		return "dra", true, readyNodes
	}

	pluginOut, err := m.diagnosticKubectl(cp, report.Distro, timeout, "get", "daemonset", "kiac-gpu-device-plugin", "-n", "kube-system", "--ignore-not-found", "-o", "json")
	if err != nil {
		report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", compactError(err), "kubectl -n kube-system get daemonset kiac-gpu-device-plugin")
		return "device-plugin", false, readyNodes
	}
	if strings.TrimSpace(pluginOut) == "" {
		report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", "no Apple GPU resource driver is installed", "reconcile the cluster GPU addon")
		return "unknown", false, readyNodes
	}
	var daemonset kubeDaemonSet
	if err := json.Unmarshal([]byte(pluginOut), &daemonset); err != nil {
		report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver", "cannot parse DaemonSet state: "+err.Error(), "")
		return "device-plugin", false, readyNodes
	}
	if daemonset.Status.DesiredNumberScheduled != len(gpuNodes) || daemonset.Status.NumberReady != len(gpuNodes) {
		report.add(VerificationFail, "gpu.device-plugin", "GPU resource driver",
			fmt.Sprintf("%d/%d plugin pods Ready; %d desired", daemonset.Status.NumberReady, len(gpuNodes), daemonset.Status.DesiredNumberScheduled),
			"kubectl -n kube-system get pods -l app.kubernetes.io/name=kiac-gpu-device-plugin -o wide")
		return "device-plugin", false, readyNodes
	}
	for _, node := range gpuNodes {
		readyNodes[node.Name] = true
	}
	report.add(VerificationPass, "gpu.device-plugin", "GPU resource driver", fmt.Sprintf("device plugin Ready on %d node(s)", len(gpuNodes)), "")
	return "device-plugin", true, readyNodes
}

func (m *Manager) diagnosticKubectl(cp, distro string, timeout time.Duration, args ...string) (string, error) {
	base := []string{"kubectl", "--kubeconfig", adminConf}
	if distro == "k3s" {
		base = []string{"kubectl", "--kubeconfig", k3sKubeconfig}
	}
	return m.rt.ExecTimeout(cp, timeout, append(base, args...)...)
}

func nodeLogHint(distro string) string {
	if distro == "k3s" {
		return "cat /proc/1/status"
	}
	return "journalctl -u containerd -u kubelet --no-pager -n 100"
}

func nodeServiceLogHint(info runtime.Info, distro string) string {
	if info.Backend == runtime.BackendKrunkit {
		if distro == "k3s" {
			return fmt.Sprintf("inspect: journalctl -u k3s on %s", info.Name)
		}
		return fmt.Sprintf("inspect: journalctl -u containerd -u kubelet on %s", info.Name)
	}
	return fmt.Sprintf("inspect: container exec %s %s", info.Name, nodeLogHint(distro))
}

func nodeLBLogHint(distro, backend, cp string) string {
	if backend == runtime.BackendKrunkit {
		return fmt.Sprintf("inspect: journalctl -u kiac-lb on %s", cp)
	}
	if distro == "k3s" {
		return fmt.Sprintf("inspect: container exec %s tail -100 %s", cp, kiacLBK3sLogPath)
	}
	return fmt.Sprintf("inspect: container exec %s journalctl -u kiac-lb --no-pager -n 100", cp)
}

func conditionTrue(conditions []kubeCondition, kind string) bool {
	for _, condition := range conditions {
		if condition.Type == kind {
			return strings.EqualFold(condition.Status, "true")
		}
	}
	return false
}

func conditionFalse(conditions []kubeCondition, kind string) bool {
	for _, condition := range conditions {
		if condition.Type == kind {
			return strings.EqualFold(condition.Status, "false")
		}
	}
	return false
}

func compactError(err error) string {
	if err == nil {
		return ""
	}
	msg := compact(err.Error())
	// Long executable paths and arguments can use all 300 bytes before
	// CommandError prints the cause. Keep that cause visible to an operator.
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, cause) && !strings.Contains(msg, cause.Error()) {
			return compact(cause.Error() + ": " + msg)
		}
	}
	return msg
}

func compact(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if len(s) > 300 {
		return s[:297] + "..."
	}
	return s
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}

func problem(label string, values []string) string {
	if len(values) == 0 {
		return ""
	}
	return label + ": " + limitedList(values, 6)
}

func joinProblems(values ...string) string {
	var nonempty []string
	for _, value := range values {
		if value != "" {
			nonempty = append(nonempty, value)
		}
	}
	return strings.Join(nonempty, "; ")
}

func limitedList(values []string, limit int) string {
	if len(values) <= limit {
		return strings.Join(values, ", ")
	}
	return strings.Join(values[:limit], ", ") + fmt.Sprintf(" (+%d more)", len(values)-limit)
}

type kubeMetadata struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	DeletionTimestamp string            `json:"deletionTimestamp"`
	Annotations       map[string]string `json:"annotations"`
}

type kubeCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type kubeNodeList struct {
	Items []kubeNode `json:"items"`
}

type kubeNode struct {
	Metadata struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
		Annotations       map[string]string `json:"annotations"`
		Labels            map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Unschedulable bool `json:"unschedulable"`
	} `json:"spec"`
	Status struct {
		Conditions  []kubeCondition   `json:"conditions"`
		Capacity    map[string]string `json:"capacity"`
		Allocatable map[string]string `json:"allocatable"`
	} `json:"status"`
}

type kubeDaemonSet struct {
	Status struct {
		DesiredNumberScheduled int `json:"desiredNumberScheduled"`
		NumberReady            int `json:"numberReady"`
	} `json:"status"`
}

type kubePodList struct {
	Items []struct {
		Metadata kubeMetadata `json:"metadata"`
		Status   struct {
			Phase             string `json:"phase"`
			ContainerStatuses []struct {
				Ready bool `json:"ready"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type kubeEndpointSliceList struct {
	Items []struct {
		Endpoints []struct {
			Conditions struct {
				Ready *bool `json:"ready"`
			} `json:"conditions"`
		} `json:"endpoints"`
	} `json:"items"`
}

type kubeStorageClassList struct {
	Items []struct {
		Metadata kubeMetadata `json:"metadata"`
	} `json:"items"`
}

type kubeAPIService struct {
	Status struct {
		Conditions []kubeCondition `json:"conditions"`
	} `json:"status"`
}

type kubeGateway struct {
	Status struct {
		Addresses []struct {
			Value string `json:"value"`
		} `json:"addresses"`
		Conditions []kubeCondition `json:"conditions"`
	} `json:"status"`
}

type kubeServiceList struct {
	Items []struct {
		Metadata kubeMetadata `json:"metadata"`
		Spec     struct {
			Type string `json:"type"`
		} `json:"spec"`
		Status struct {
			LoadBalancer struct {
				Ingress []map[string]any `json:"ingress"`
			} `json:"loadBalancer"`
		} `json:"status"`
	} `json:"items"`
}
