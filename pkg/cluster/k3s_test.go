package cluster

import (
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/saiyam1814/kiac/pkg/runtime"
)

func TestResolveK3sImage(t *testing.T) {
	cases := []struct {
		in      string
		want    string // substring of resolved image
		wantErr bool
	}{
		{in: "1.37", want: "rancher/k3s:v1.37.3-k3s1@sha256:80bfd663457d6bab8f12c97a6023bd681ceca2a3e9de8279e995665a33a2b956"},
		{in: "v1.37", want: "rancher/k3s:v1.37.3-k3s1@sha256:80bfd663457d6bab8f12c97a6023bd681ceca2a3e9de8279e995665a33a2b956"},
		{in: "1.36", want: "rancher/k3s:v1.36.4-k3s1@sha256:"},
		{in: "v1.36", want: "rancher/k3s:v1.36.4-k3s1@sha256:"},
		{in: "1.32", want: "rancher/k3s:v1.32.13-k3s1@sha256:"},
		{in: "1.34.11", want: "rancher/k3s:v1.34.11-k3s1@sha256:"},
		{in: "1.34.2", want: "rancher/k3s:v1.34.2-k3s1"}, // unpinned patch fallback
		{in: "1.19", wantErr: true},
		{in: "latest", wantErr: true},
	}
	for _, c := range cases {
		got, err := ResolveK3sImage(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ResolveK3sImage(%q): expected error, got %q", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ResolveK3sImage(%q): %v", c.in, err)
			continue
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("ResolveK3sImage(%q) = %q, want substring %q", c.in, got, c.want)
		}
	}
	if def := SupportedK3sVersions()[0]; def != DefaultK3sVersion {
		t.Errorf("newest k3s-supported version %q should equal default %q", def, DefaultK3sVersion)
	}
}

func TestResolveK3sImageFullRelease(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "v1.37.3", want: k3sImages["1.37"]},
		{in: "v1.37.0", want: "docker.io/rancher/k3s:v1.37.0-k3s1@sha256:d33b1973401a60410681d66c007f5c3a51d565a7c03608904764aef3321fee4d"},
		{in: "v1.37.0+k3s1", want: "docker.io/rancher/k3s:v1.37.0-k3s1@sha256:d33b1973401a60410681d66c007f5c3a51d565a7c03608904764aef3321fee4d"},
		{in: "v1.37.0-k3s1", want: "docker.io/rancher/k3s:v1.37.0-k3s1@sha256:d33b1973401a60410681d66c007f5c3a51d565a7c03608904764aef3321fee4d"},
		{in: "v1.37.3+k3s1", want: k3sImages["1.37"]},
		{in: "v1.37.3-k3s1", want: k3sImages["1.37"]},
		{in: "v1.37.0+k3s2", want: "docker.io/rancher/k3s:v1.37.0-k3s2"},
		{in: "v1.36.4+k3s1", want: k3sImages["1.36"]},
		{in: "v1.36.4-k3s1", want: k3sImages["1.36"]},
		{in: "1.36.4+k3s1", want: k3sImages["1.36"]},
		{in: "1.36.4-k3s1", want: k3sImages["1.36"]},
		{in: " \tv1.36.4+k3s1\n", want: k3sImages["1.36"]},
		{in: "v1.36.4+k3s2", want: "docker.io/rancher/k3s:v1.36.4-k3s2"},
		{in: "v1.36.4-k3s2", want: "docker.io/rancher/k3s:v1.36.4-k3s2"},
		{in: "v1.36.4+k3s10", want: "docker.io/rancher/k3s:v1.36.4-k3s10"},
		{in: "v1.36.4-k3s10", want: "docker.io/rancher/k3s:v1.36.4-k3s10"},
		{in: "v1.36.3+k3s1", want: "docker.io/rancher/k3s:v1.36.3-k3s1"},
		{in: "v1.36.3-k3s2", want: "docker.io/rancher/k3s:v1.36.3-k3s2"},
		{in: "v1.19.1+k3s2", want: "docker.io/rancher/k3s:v1.19.1-k3s2"},
		{in: "v1.36.4", want: k3sImages["1.36"]},
		{in: "v1.36.3", want: "docker.io/rancher/k3s:v1.36.3-k3s1"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, err := ResolveK3sImage(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("ResolveK3sImage(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestResolveK3sImageRejectsMalformedVersions(t *testing.T) {
	for _, version := range []string{
		"",
		"latest",
		"v1.36+k3s1",
		"v1.36-k3s1",
		"v1.36.4+k3s",
		"v1.36.4-k3s",
		"v1.36.4+k3sx",
		"v1.36.4-k3s-1",
		"v1.36.4-k3s1-k3s1",
		"v1.36.4+k3s1+k3s2",
		"v1.36.4+k3s1-k3s1",
		"v1.36.4-k3s1+extra",
		"v1.36.4+other1",
		"v1.36.4-rc1+k3s1",
		"v1.36.x+k3s1",
		"v1.x.4-k3s1",
		"vX.36.4",
		"1..4",
		"1.36.",
		"v1.36.4.1",
		"v1.36.4-k3s1@sha256:abc",
		"v1.36.4 -k3s1",
	} {
		t.Run(version, func(t *testing.T) {
			if got, err := ResolveK3sImage(version); err == nil {
				t.Errorf("ResolveK3sImage(%q) = %q, want an error", version, got)
			}
		})
	}
}

// Every pinned k3s image must be fully pinned: registry-qualified,
// digest-pinned, and a real k3s tag.
func TestK3sImagePins(t *testing.T) {
	for minor, img := range k3sImages {
		if !strings.HasPrefix(img, "docker.io/rancher/k3s:v"+minor+".") {
			t.Errorf("k3sImages[%q] = %q: tag does not match the minor", minor, img)
		}
		if !strings.Contains(img, "-k3s") {
			t.Errorf("k3sImages[%q] = %q: missing -k3sN tag suffix", minor, img)
		}
		if !strings.Contains(img, "@sha256:") {
			t.Errorf("k3sImages[%q] = %q: not digest-pinned", minor, img)
		}
	}
}

func TestK3sControlPlaneArgs(t *testing.T) {
	args := k3sServerArgs(Config{}, "kiac-dev-control-plane")
	if args[0] != "server" {
		t.Fatalf("first arg = %q, want server", args[0])
	}
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" --flannel-backend=none ",   // kiac applies kindnet instead (no br_netfilter in the kernel)
		" --disable-network-policy ", // k3s netpol controller targets the flannel bridge
		" --tls-san kiac-dev-control-plane ",
		" --node-name kiac-dev-control-plane ",
		" --disable=traefik ",         // never fight --gateway Traefik for 80/443
		" --disable=gateway-api-crd ", // KIAC installs its own compatible CRDs
		" --disable=servicelb ",       // kiac-lb publishes endpoint-local LoadBalancer IPs
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("server args %q missing %q", joined, want)
		}
	}
	for _, banned := range []string{"metrics-server", "local-storage"} {
		if strings.Contains(joined, banned) {
			t.Errorf("default server args must not disable %s: %q", banned, joined)
		}
	}

	all := k3sServerArgs(Config{NoMetrics: true, NoStorage: true, NoLB: true}, "cp")
	joined = strings.Join(all, " ")
	for _, want := range []string{"--disable=metrics-server", "--disable=local-storage", "--disable=servicelb"} {
		if !strings.Contains(joined, want) {
			t.Errorf("No* server args %q missing %q", joined, want)
		}
	}

	withExtra := k3sServerArgs(Config{K3sControlPlaneArgs: []string{"--tls-san", "api.dev.test"}}, "cp")
	joined = " " + strings.Join(withExtra, " ") + " "
	if !strings.Contains(joined, " --tls-san api.dev.test ") {
		t.Errorf("server args %q missing custom args", joined)
	}
}

func TestK3sWorkerArgsAndEnv(t *testing.T) {
	args := k3sAgentArgs(Config{}, "kiac-dev-worker-1")
	if len(args) != 3 || args[0] != "agent" || args[1] != "--node-name" || args[2] != "kiac-dev-worker-1" {
		t.Errorf("agent args = %q", args)
	}
	extra := k3sAgentArgs(Config{K3sWorkerArgs: []string{"--kubelet-arg=event-qps=100"}}, "kiac-dev-worker-1")
	if got := strings.Join(extra, " "); !strings.Contains(got, "--kubelet-arg=event-qps=100") {
		t.Errorf("agent args = %q, missing custom arg", got)
	}
	env := k3sAgentEnv("192.168.64.5", "tok123")
	if len(env) != 2 || env[0] != "K3S_URL=https://192.168.64.5:6443" || env[1] != "K3S_TOKEN=tok123" {
		t.Errorf("agent env = %q", env)
	}
}

func TestValidateK3sArgs(t *testing.T) {
	if err := validateK3sArgs([]string{"--tls-san", "api.dev.test"}, "--k3s-controlplane-arg"); err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
	if err := validateK3sArgs([]string{"--disable=helm-controller"}, "--k3s-controlplane-arg"); err != nil {
		t.Fatalf("valid --disable value rejected: %v", err)
	}
	if err := validateK3sArgs([]string{"", "api.dev.test"}, "--k3s-controlplane-arg"); err == nil {
		t.Fatal("empty k3s arg accepted")
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "managed cluster-cidr", args: []string{"--cluster-cidr=10.123.0.0/16"}},
		{name: "managed service-cidr", args: []string{"--service-cidr=10.96.0.0/12"}},
		{name: "managed node-name", args: []string{"--node-name", "custom-node"}},
		{name: "managed flannel-backend", args: []string{"--flannel-backend=vxlan"}},
		{name: "managed network-policy toggle", args: []string{"--disable-network-policy"}},
		{name: "managed disable equals", args: []string{"--disable=traefik"}},
		{name: "managed disable split", args: []string{"--disable", "servicelb"}},
		{name: "managed disable list", args: []string{"--disable=foo,local-storage,bar"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateK3sArgs(tc.args, "--k3s-controlplane-arg"); err == nil {
				t.Fatalf("managed k3s args accepted: %q", tc.args)
			}
		})
	}
}

func TestK3sManagedArgsRejectBothLongOptionSpellings(t *testing.T) {
	for _, prefix := range []string{"-", "--"} {
		for _, name := range []string{"cluster-cidr", "service-cidr", "node-name", "flannel-backend", "disable-network-policy"} {
			for _, args := range [][]string{{prefix + name + "=value"}, {prefix + name, "value"}} {
				if err := validateK3sArgs(args, "--k3s-controlplane-arg"); err == nil {
					t.Errorf("accepted managed option: %q", args)
				}
			}
		}
		for _, args := range [][]string{{prefix + "disable=traefik"}, {prefix + "disable", "gateway-api-crd"}, {prefix + "disable=other,servicelb"}} {
			if err := validateK3sArgs(args, "--k3s-controlplane-arg"); err == nil {
				t.Errorf("accepted managed addon override: %q", args)
			}
		}
		if err := validateK3sArgs([]string{prefix + "tls-san", "node-name"}, "--k3s-controlplane-arg"); err != nil {
			t.Errorf("rejected an ordinary option value: %v", err)
		}
	}
}

func TestK3sRunOptsCarryKernel(t *testing.T) {
	cfg := Config{
		Name:     "dev",
		Image:    "docker.io/rancher/k3s:v1.36.2-k3s1",
		CPUs:     "4",
		Memory:   "2G",
		CPMemory: "4G",
		Kernel:   "/tmp/kiac-kernel-full",
		Mounts:   runtime.Mounts{{Source: "/host", Target: "/workspace", ReadOnly: true}},
		Publish:  runtime.Publishes{"127.0.0.1:8080:80"},
	}
	dns := []string{"192.168.64.1", "1.1.1.1"}
	server := k3sServerRunOpts(cfg, "kiac-dev-control-plane", "tok123", dns)
	if server.Kernel != cfg.Kernel {
		t.Errorf("server Kernel = %q, want %q", server.Kernel, cfg.Kernel)
	}
	if server.Memory != cfg.CPMemory || server.Entrypoint == "" || len(server.Args) == 0 {
		t.Errorf("server opts lost k3s boot settings: %+v", server)
	}
	if len(server.Env) != 1 || server.Env[0] != "K3S_TOKEN=tok123" {
		t.Errorf("server Env = %q", server.Env)
	}
	if strings.Join(server.DNS, ",") != "192.168.64.1,1.1.1.1" {
		t.Errorf("server DNS = %q", server.DNS)
	}
	if !slices.Equal(server.Mounts, cfg.Mounts) {
		t.Errorf("server Mounts = %+v, want %+v", server.Mounts, cfg.Mounts)
	}
	if !slices.Equal(server.Publish, []string{"127.0.0.1:8080:80"}) {
		t.Errorf("server Publish = %q, want %q", server.Publish, []string{"127.0.0.1:8080:80"})
	}

	env := k3sAgentEnv("192.168.64.5", "tok123")
	agent := k3sAgentRunOpts(cfg, "kiac-dev-worker-1", env, dns)
	if agent.Kernel != cfg.Kernel {
		t.Errorf("agent Kernel = %q, want %q", agent.Kernel, cfg.Kernel)
	}
	if agent.Memory != cfg.Memory || agent.Entrypoint == "" || len(agent.Args) == 0 {
		t.Errorf("agent opts lost k3s boot settings: %+v", agent)
	}
	if strings.Join(agent.DNS, ",") != "192.168.64.1,1.1.1.1" {
		t.Errorf("agent DNS = %q", agent.DNS)
	}
	if strings.Join(agent.Env, "\n") != strings.Join(env, "\n") {
		t.Errorf("agent Env = %q, want %q", agent.Env, env)
	}
	if !slices.Equal(agent.Mounts, cfg.Mounts) {
		t.Errorf("agent Mounts = %+v, want %+v", agent.Mounts, cfg.Mounts)
	}
	if len(agent.Publish) != 0 {
		t.Errorf("agent Publish = %q, want empty", agent.Publish)
	}
}

func TestK3sToken(t *testing.T) {
	a, err := k3sToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := k3sToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 32 || a == b {
		t.Errorf("tokens should be 32 hex chars and unique, got %q, %q", a, b)
	}
}

func TestK3sResumeLauncher(t *testing.T) {
	for _, want := range []string{
		"Installed by kiac: refresh the k3s agent endpoint",
		`[ "${1:-}" = "agent" ]`,
		"K3S_URL=\"$(cat /etc/kiac/k3s-server-url)\"",
		"exec /bin/k3s \"$@\"",
	} {
		if !strings.Contains(k3sResumeLauncher, want) {
			t.Errorf("resume launcher missing %q:\n%s", want, k3sResumeLauncher)
		}
	}
	if strings.Contains(k3sResumeLauncher, "K3S_TOKEN") {
		t.Errorf("resume launcher must not read or rewrite the agent token:\n%s", k3sResumeLauncher)
	}
}

func TestInstallK3sResumeHookScript(t *testing.T) {
	for _, want := range []string{
		"https://*:6443",
		"install -d -m 0755 /usr/local/bin",
		`target="$(readlink -f /usr/local/bin/k3s`,
		"already exists and is not kiac-managed",
		"chmod 0755",
		"chmod 0600",
		"mv \"$urltmp\" /etc/kiac/k3s-server-url",
	} {
		if !strings.Contains(installK3sResumeHookScript, want) {
			t.Errorf("hook install script missing %q:\n%s", want, installK3sResumeHookScript)
		}
	}
}

func TestHealK3sEdgeProxyScript(t *testing.T) {
	for _, want := range []string{
		edgeProxyKubeconfigPath,
		edgeProxySupervisorPID,
		edgeProxyNodePath,
		"server:[[:space:]]*",
		"KIAC-EDGE-OUTPUT",
	} {
		if !strings.Contains(healK3sEdgeProxyScript, want) {
			t.Errorf("edge-proxy heal script missing %q:\n%s", want, healK3sEdgeProxyScript)
		}
	}
	for _, forbidden := range []string{edgeProxyTokenPath, "client-key-data", "token:"} {
		if strings.Contains(healK3sEdgeProxyScript, forbidden) {
			t.Errorf("edge-proxy heal script should not touch %q:\n%s", forbidden, healK3sEdgeProxyScript)
		}
	}
}

func TestNormalizeServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.168.64.2:6443":     "https://192.168.64.2:6443",
		" https://192.168.64.2:6443/\n": "https://192.168.64.2:6443",
		"":                              "",
	} {
		if got := normalizeServerURL(in); got != want {
			t.Errorf("normalizeServerURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestK3sNodeAddressesCurrent(t *testing.T) {
	state := k3sNodeStateList{Items: []k3sNodeState{{}}}
	node := &state.Items[0]
	node.Metadata.Name = "kiac-dev-worker-1"
	node.Status.Addresses = []k3sNodeAddress{{Type: "InternalIP", Address: "192.168.64.3"}}
	node.Status.Conditions = []k3sNodeCondition{{Type: "Ready", Status: "True"}}

	if ok, _ := k3sNodeAddressesCurrent(state, map[string]string{"kiac-dev-worker-1": "192.168.64.4"}); ok {
		t.Fatal("stale InternalIP reported current")
	}
	if ok, detail := k3sNodeAddressesCurrent(state, map[string]string{"kiac-dev-worker-1": "192.168.64.3"}); !ok {
		t.Fatalf("current Ready node rejected: %s", detail)
	}
	node.Status.Conditions[0].Status = "False"
	if ok, _ := k3sNodeAddressesCurrent(state, map[string]string{"kiac-dev-worker-1": "192.168.64.3"}); ok {
		t.Fatal("NotReady node reported current")
	}
}

func TestK3sNodesReady(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want int
		ok   bool
	}{
		{name: "empty output", out: "", want: 1, ok: false},
		{name: "one ready", out: "kiac-dev-control-plane   Ready   control-plane,master   1m   v1.36.2+k3s1\n", want: 1, ok: true},
		{name: "not ready", out: "kiac-dev-control-plane   NotReady   control-plane,master   1m   v1.36.2+k3s1\n", want: 1, ok: false},
		{name: "waiting for second node", out: "kiac-dev-control-plane   Ready   control-plane,master   1m   v1.36.2+k3s1\n", want: 2, ok: false},
		{
			name: "server ready worker not",
			out:  "kiac-dev-control-plane   Ready   control-plane,master   2m   v1.36.2+k3s1\nkiac-dev-worker-1   NotReady   <none>   1s   v1.36.2+k3s1\n",
			want: 2, ok: false,
		},
		{
			name: "all ready",
			out:  "kiac-dev-control-plane   Ready   control-plane,master   2m   v1.36.2+k3s1\nkiac-dev-worker-1   Ready   <none>   30s   v1.36.2+k3s1\n",
			want: 2, ok: true,
		},
		{name: "cordoned still ready", out: "n1   Ready,SchedulingDisabled   <none>   1m   v1.36.2+k3s1\n", want: 1, ok: true},
		{name: "extra nodes count", out: "n1   Ready   <none>   1m   x\nn2   Ready   <none>   1m   x\n", want: 1, ok: true},
	}
	for _, c := range cases {
		if got := k3sNodesReady(c.out, c.want); got != c.ok {
			t.Errorf("%s: k3sNodesReady(want=%d) = %v, want %v", c.name, c.want, got, c.ok)
		}
	}
}

// Every supported K3s image must also have the matching binary for Fedora
// GPU nodes; otherwise a default-version bump silently breaks --gpu-workers.
func TestK3sGPUArtifactsMatchImagePins(t *testing.T) {
	for minor, img := range k3sImages {
		t.Run(minor, func(t *testing.T) {
			tag := strings.Split(strings.TrimPrefix(img, "docker.io/rancher/k3s:"), "@")[0]
			asset, ok := k3sARM64Assets[tag]
			if !ok {
				t.Fatalf("no GPU binary pinned for image %s", img)
			}
			if want := strings.Replace(tag, "-k3s", "+k3s", 1); asset.Release != want {
				t.Errorf("GPU release = %q, want %q", asset.Release, want)
			}
			if digest, err := hex.DecodeString(asset.SHA256); err != nil || len(digest) != 32 {
				t.Errorf("invalid GPU binary SHA256 %q", asset.SHA256)
			}
		})
	}
}
