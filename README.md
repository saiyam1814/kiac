<p align="center">
  <img src="assets/banner.png" alt="kiac - Kubernetes in Apple Containers" width="100%">
</p>

<p align="center">
  <b>Local Kubernetes clusters where every node is its own lightweight VM.</b><br>
  Native on Apple silicon: fast everyday clusters on <a href="https://github.com/apple/container">apple/container</a>, plus opt-in real Apple GPU clusters through krunkit and Venus. No Docker Desktop. No Lima. No QEMU.
</p>

<p align="center">
  <a href="https://github.com/saiyam1814/kiac/releases"><img src="https://img.shields.io/github/v/release/saiyam1814/kiac?color=326CE5&label=release" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-326CE5" alt="MIT"></a>
  <img src="https://img.shields.io/badge/platform-Apple%20silicon-555" alt="Apple silicon">
  <img src="https://img.shields.io/badge/Kubernetes-1.32–1.37-326CE5" alt="Kubernetes 1.32-1.37">
  <a href="https://kiac.dev/"><img src="https://img.shields.io/badge/website-kiac-326CE5" alt="website"></a>
  <a href="https://landscape.cncf.io/?search=kiac&amp;item=platform--certified-kubernetes-installer--kiac"><img src="https://img.shields.io/badge/CNCF%20Landscape-listed-0086FF" alt="Listed in the CNCF Landscape"></a>
</p>

<p align="center">
  kiac is listed in the <a href="https://landscape.cncf.io/?search=kiac&amp;item=platform--certified-kubernetes-installer--kiac">CNCF Cloud Native Landscape</a> under <b>Platform / Certified Kubernetes - Installer</b>.
</p>

<p align="center">
  <img src="assets/kiac-demo.gif" alt="kiac creating a 3-node cluster" width="80%">
</p>

```bash
brew install --cask saiyam1814/tap/kiac
kiac create cluster --workers 2
```

---

## Why this matters

Running a local Kubernetes cluster on a Mac has always meant a quiet compromise. Your "nodes" were containers sharing one kernel inside one hidden Linux VM, all pretending to be separate machines. It worked until you tried to test a node failure, or `kubectl top`, or a `type: LoadBalancer` service, and the illusion cracked.

A Kubernetes node wants to *be* a machine: its own kernel, its own kubelet, its own cgroups, its own IP that can come and go on its own. **kiac gives every node exactly that** by booting each one as its own lightweight virtual machine on Apple's native runtime. The result is a local cluster that behaves like a real one, created with a single command in a couple of minutes.

## Why Apple containers

When Apple shipped `container` 1.0, most people read it as "Docker, but from Apple." It is something more interesting underneath: **every container is its own lightweight virtual machine.**

<p align="center">
  <img src="assets/apple-container-anatomy.png" alt="How one Apple container works" width="92%">
</p>

The [Containerization](https://github.com/apple/containerization) framework boots a separate, minimal Linux VM for each container on Apple's `Virtualization.framework`:

- **The image becomes a disk.** The OCI image is turned into an EXT4 filesystem and handed to the VM as its root block device. No overlay mount layered on a shared host kernel.
- **A dedicated kernel boots.** Each container gets its own minimal, optimized Linux kernel. It is not shared with the host or any other container.
- **`vminitd` is PID 1.** A tiny Swift init system comes up first, then launches and supervises your process. The host drives it through a gRPC API over `vsock`.
- **virtio devices, direct networking.** No BIOS, no legacy device emulation, so the VM boots in about a second and gets its own IP you can reach from your Mac.

You get the developer experience of containers with the isolation boundary of a virtual machine. That combination is exactly what a Kubernetes node wants.

## Why Kubernetes on Apple containers: real isolation

When local Kubernetes tools run "nodes" as Docker containers, those nodes are processes sharing one Linux kernel, separated only by namespaces. Namespaces are a software boundary *inside* a single shared kernel. With kiac, the boundary between nodes is the **hypervisor** itself.

<p align="center">
  <img src="assets/isolation.png" alt="Where the isolation boundary sits" width="100%">
</p>

That difference is not academic. It changes what the cluster can actually do:

- **Blast radius.** A container escape that reaches the shared kernel reaches every node on it. With a VM per node, an escape is contained to one VM.
- **Failure domains.** A shared kernel is a shared fate: one panic or runaway sysctl takes everything down together. With kiac, a kernel problem stays inside the VM that caused it.
- **Real node failure.** Stop one node VM and it behaves like an actual node going offline: NotReady detection, eviction, rescheduling. You cannot meaningfully test that when "stopping a node" means killing one of several processes that share a kernel.
- **Per-node kernel reality.** Each node has its own `/proc`, `/sys`, modules, and sysctls. Node-level behavior is real, not simulated.

Containers are great for packaging software, and kiac depends on them. The point is narrower: when the workload you are isolating is itself a machine, a machine-grade boundary is the right tool.

## Features

- 🔒 **Hardware-grade isolation** — each node is one lightweight VM with its own kernel and cgroups, not namespaces sharing a daemon.
- 📊 **Metrics out of the box** — `kubectl top nodes` works the moment the cluster is up. metrics-server ships preconfigured.
- 💾 **PVCs that just bind** — a default StorageClass (local-path-provisioner) is installed on create, so StatefulSets and `volumeClaimTemplates` work immediately.
- **Host bind mounts** — repeatable `--mount` options expose macOS directories at matching paths in every kubeadm or k3s node, ready for Kubernetes `hostPath` volumes.
- ⚖️ **`type: LoadBalancer` works** — kiac-lb ships by default: a tiny systemd loop inside the control-plane VM assigns node IPs to Services in about two seconds, shares one IP across Services when ports don't collide, and heals itself after node restarts. No pods, no webhooks, no `<pending>`, no tunnels.
- 🌐 **Direct networking** — every node gets a routable IP on macOS 26+. Hit NodePorts directly with no required port mapping; a tiny embedded node-local edge proxy terminates external TCP first so large uploads from sibling VMs do not hit vmnet's TSO forwarding bug.
- 🧱 **Multi-node, day one** — `--workers N` gives a real topology: scheduling, cross-node pod networking, node failures you can practice on.
- ⚡ **Two distros** — kubeadm on `kindest/node` by default, or `--distro k3s` for `rancher/k3s` under a lightweight supervisor in every VM: sqlite datastore, a 2-node cluster in 22-54 seconds, about 3.7GB of host memory total.
- 🐝 **Cilium and eBPF, one flag pair** — `--cni cilium --kernel full` downloads a published, sha-pinned kernel build (VXLAN, eBPF, br_netfilter) and drives the official Cilium installer. Cross-node pod traffic runs at ~285MB/s and Mac-to-pod at ~1GB/s on Cilium's vxlan datapath.
- **Real Apple GPU nodes (beta)** — `--gpu-workers N` creates krunkit-backed worker VMs with the Mac's Apple GPU exposed through virtio-gpu/Venus. The workers publish `kiac.dev/gpu` through a device plugin or DRA. `kiac gpu bench` verifies the Vulkan path with a pinned llama.cpp workload and can compare it with native Metal.
- **Native Metal service (alpha)** — Pods on ordinary Apple/container nodes can use a DRA claim to request fixed Metal compute or llama.cpp inference on the Mac. See [the native Metal walkthrough](#run-native-apple-gpu-inference-alpha).
- **External K3s worker (alpha)** — `kiac join worker` joins one owned Fedora/krunkit VM to an existing IPv4 K3s/Flannel VXLAN cluster through an operator-prepared WireGuard peer. It uses a CA-pinned token, separate management and advertised node addresses, and a default scheduling taint. See [the requirements and local-only lifecycle](docs/external-worker-alpha.md).
- 🔁 **Clusters survive reboots** — `kiac resume cluster` restarts kubeadm or k3s VMs after a host reboot and heals every stale control-plane, node, kubeconfig, and networking address. It is idempotent and upgrades existing k3s clusters in place.
- 📈 **Observability built in** — `--observability` installs Prometheus and Grafana on a real LoadBalancer IP, with Cluster Overview and Nodes dashboards already provisioned.
- 🌍 **IPv6 and dual-stack** — `--ip-family dual` (or `ipv6`) gives pods, Services, and nodes real IPv6, with kube-proxy programming IPv6 ClusterIP/NodePort/LoadBalancer rules on the full kernel. kiac-lb hands out both families, the edge proxy fixes v6 large uploads too, and `kiac resume` heals both. See [docs/design/ipv6-dual-stack.md](docs/design/ipv6-dual-stack.md).
- 🚪 **Gateway API built in** — `--gateway` installs the Gateway API CRDs and Traefik with a ready-to-use GatewayClass and Gateway, so an HTTPRoute works out of the box.
- 💥 **Node chaos you can trust** — `kiac stop node` / `kiac start node` stop and restart a real node VM: NotReady detection, eviction, rescheduling, rejoin.
- **Diagnostics with an exit code** — `kiac verify cluster` checks the VM, Kubernetes, pod network, DNS, storage, metrics, edge proxy, LoadBalancer, Gateway, observability, and host API paths without changing the cluster. JSON output is stable for automation; `kiac support bundle` writes a bounded, redacted archive for issue reports.
- 📄 **Declarative clusters** — `kiac create cluster --config cluster.yaml` describes the whole cluster in one file; explicit flags override it.
- 🖥️ **A console when you want one** — `kiac ui` opens a local web console: cluster cards, Kubernetes resource bars, separate Apple/container CPU and memory samples, node stop/start buttons, Grafana and Gateway links, a create form, and a per-cluster kubectl Console drawer (loopback-only, no shell). Works on every distro. Same engine as the CLI.
- 🍎 **Native stack** — one Swift runtime from Apple, one Go binary from us. Coexists with Docker Desktop, kind, and k3d; never touches the Docker socket.

## Quickstart

### Requirements

- An Apple silicon Mac
- macOS 26+ for multi-node clusters (single-node works on macOS 15, with limitations)
- [apple/container](https://github.com/apple/container/releases) 1.6.0+ for ordinary clusters (1.6.1 recommended; versions below 1.6.0 do not reliably verify pinned image digests)
- `kubectl`

GPU clusters and the external-worker alpha use a separate backend and do not require apple/container. They require [krunkit](https://github.com/libkrun/krunkit) 1.3.2+ and [vmnet-helper](https://github.com/nirs/vmnet-helper) 0.13.0+. These are loaded only for those opt-in paths, so ordinary cluster startup and resource use are unchanged.

### Install

```bash
brew install --cask saiyam1814/tap/kiac
```

<details>
<summary>Other install methods</summary>

```bash
# With Go
go install github.com/saiyam1814/kiac@latest

# From source
git clone https://github.com/saiyam1814/kiac && cd kiac && make build
```
</details>

### Verify a release

Every release includes SHA-256 checksums and an SPDX SBOM. GitHub also signs build provenance for each artifact, and published releases are immutable.

```bash
gh release download vX.Y.Z --repo saiyam1814/kiac --dir kiac-release
(cd kiac-release && shasum -a 256 -c checksums.txt)
gh attestation verify kiac-release/kiac_X.Y.Z_darwin_arm64.tar.gz --repo saiyam1814/kiac
gh release verify vX.Y.Z --repo saiyam1814/kiac
```

### Create your first cluster

```bash
kiac doctor                                  # check your setup
kiac create cluster --name dev --workers 2   # 1 control plane + 2 workers
```

```text
⬢ kiac · Kubernetes in Apple Containers
 ✓ Preflight checks (0.3s)
 ✓ Pulling node image kindest/node:v1.37.0 (8.4s)
 ✓ Booting 3 node VM(s) (9.8s)
 ✓ Initializing Kubernetes control plane (49.6s)
 ✓ Joining 2 worker(s) (13.5s)
 ✓ Installing CNI (kindnet) (0.4s)
 ✓ Installing addons (storage, metrics-server) (0.5s)
 ✓ Installing LoadBalancer (kiac-lb) (1.1s)
 ✓ Waiting for nodes to be Ready (10.7s)
 ✓ Labeling LoadBalancer primary node (0.3s)
 ✓ Installing edge proxy (large upload fix) (0.8s)
 ✓ Writing kubeconfig (0.2s)

Cluster "dev" is ready in 1m35s. Every node is its own lightweight VM.
```

By default, Kiac adds `kiac-dev` to `~/.kube/config` and makes it the current context. To leave your usual kubeconfig alone, set `KUBECONFIG` to **one absolute file path** before creating the cluster, then use that same path for resume and delete. For concurrent jobs, give each job its own file and cluster name. See [the isolated lab example](https://kiac.dev/docs/getting-started.html#isolated-kubeconfig).

### Pick a flavor

```bash
# k3s nodes: supervised rancher/k3s in every VM, a 2-node cluster in under a minute
kiac create cluster --name quick --distro k3s --workers 1

# Cilium with eBPF on the full node kernel (needs the Cilium CLI: brew install cilium-cli)
kiac create cluster --name ebpf --workers 2 --cni cilium --kernel full
```

`--kernel full` downloads a published, sha-pinned kernel build once (cached in `~/.kiac/kernels`) and boots every node on it. A full Cilium cluster with `--observability --gateway` comes up in about 1m37s.

### Try Kubernetes 1.38 with a locally built node image

For kubeadm on Apple Container, see [the Kubernetes 1.38 preview](docs/kubernetes-1.38-preview.md).
The preview does not change KIAC's pinned image defaults or upgrade existing clusters.

### Turn everything on

```bash
kiac create cluster --name dev --workers 2 --observability --gateway
```

One command later you have Grafana at port 3000 on a real LoadBalancer IP (anonymous admin, local-only, two dashboards already provisioned) and a Gateway serving HTTP on port 80, also on a LoadBalancer IP. Point an HTTPRoute at `parentRefs: [{name: kiac, namespace: kiac-gateway}]` and it routes with zero extra setup; see [`examples/gateway-api-lab.md`](examples/gateway-api-lab.md), [`examples/observability-lab.md`](examples/observability-lab.md), and [`examples/httproute.yaml`](examples/httproute.yaml). The same two flags work on kubeadm, k3s, and Cilium clusters.

### Run a real Apple GPU workload (beta)

```bash
brew tap libkrun/krun
brew trust libkrun/krun
brew install krunkit

# vmnet-helper on macOS 26+
brew tap nirs/vmnet-helper
brew trust nirs/vmnet-helper
brew install vmnet-helper
kiac gpu doctor
kiac create cluster --name gpu-lab --distro k3s --workers 1 \
  --gpu-workers 1 --gpu-resource-driver dra --memory 4G
kubectl apply -f examples/gpu-vulkan.yaml
kubectl logs -f pod/kiac-gpu-vulkan
```

On macOS 14 or 15, install vmnet-helper with its [upstream installer and sudoers setup](https://github.com/nirs/vmnet-helper#installation) instead of Homebrew. If krunkit was previously installed from `slp/krunkit` or `slp/krun`, remove that legacy tap first by following the [current driver migration instructions](https://minikube.sigs.k8s.io/docs/drivers/krunkit/). Kiac still recognizes a working legacy `slp/krun` renderer installation, but new installs should use `libkrun/krun`.

A GPU cluster uses krunkit for its complete VM topology so every node shares one reliable network. Only `-gpu-N` workers publish a schedulable GPU resource and mount `/dev/dri` into GPU pods; ordinary clusters continue to use the faster apple/container backend. LoadBalancer Services, Gateway API, observability, storage, node stop/start, resume, verify, and support bundles use the same Kiac lifecycle paths.

This is real Apple GPU access through virtio-gpu/Venus and Vulkan, not CUDA compatibility. Krunkit currently exposes Venus to every VM in a GPU cluster, but Kiac publishes schedulable inventory and mounts `/dev/dri` into allocated workloads only for `-gpu-N` workers. Kiac does not advertise `nvidia.com/gpu`, and CUDA, NVML, `nvidia-smi`, Metal, and MLX are unavailable inside Linux pods. Follow the [complete GPU and inference lab](examples/gpu-lab.md) for DRA memory requests, pinned inference workloads, compatibility rewrites, and a native Metal-versus-Venus benchmark.

GPU mode is beta. See the [tested profiles and limitations](https://kiac.dev/docs/gpu.html#beta-validation) for live health and recovery coverage on M1 Max/macOS 27.0.1; host sleep/wake is untested. The transfer health check does not prove shader correctness, and memory requests provide VM-window accounting rather than physical GPU memory isolation.

`kiac gpu bench` uses four CPU threads for both backends and records the reported llama.cpp build IDs, GPU identity, and timing variability. The host binary is not version-pinned: differing build IDs mean the comparison cannot isolate virtualization overhead. Each run owns a temporary, uniquely labelled pod in the `default` namespace; cleanup does not target another run's pod.

### Run native Apple GPU inference (alpha)

The native Metal service ships in [Kiac v0.13.0](https://github.com/saiyam1814/kiac/releases/tag/v0.13.0) and is available through Homebrew. The `metal.kiac.dev` DRA driver grants Linux Pods on ordinary Apple/container nodes a short-lived HTTPS credential for fixed Metal compute or native llama.cpp inference. GPU execution and model memory stay on macOS, outside the Pod's Linux isolation and resource limits.

Use Kiac v0.13.0 or later. If you already installed Kiac through Homebrew, run `brew update && brew upgrade --cask kiac`.

```bash
kiac create cluster --name native-lab --distro k3s \
  --k8s-version 1.37 --workers 1 --cpus 2 --memory 2G

# Discover the worker's gateway; confirm that IP is assigned to your Mac.
container exec kiac-native-lab-worker-1 ip -4 route show default
ifconfig

# In a separate terminal, keep the service running. Replace both example values.
MAC_VM_GATEWAY=192.168.64.1
MODEL_GGUF=/absolute/path/to/your/model.gguf
kiac gpu native serve --listen "${MAC_VM_GATEWAY}:5181" \
  --model "$MODEL_GGUF" --server-binary llama-server
```

The gateway varies by network; `192.168.64.1` is an example. Provide an existing local GGUF model and Metal-enabled `llama-server`; omit both inference flags for compute-only mode. The service also needs Xcode command line tools with `xcrun swiftc`.

```bash
# From another terminal, before allocating a Kubernetes claim:
kiac gpu native status
kiac gpu native self-test --count 65536
kiac gpu native chat --prompt "Explain local Kubernetes." --max-tokens 32 --stream
kiac gpu native install --name native-lab --node worker-1

KIAC_NATIVE_EXAMPLE=https://raw.githubusercontent.com/saiyam1814/kiac/v0.13.0/examples/gpu-native-inference.yaml
kubectl --context kiac-native-lab apply -f "$KIAC_NATIVE_EXAMPLE"
kubectl --context kiac-native-lab wait \
  --for=jsonpath='{.status.phase}'=Succeeded pod/kiac-native-inference --timeout=5m
kubectl --context kiac-native-lab logs kiac-native-inference

# Keep the host service running until uninstall confirms lease cleanup.
kubectl --context kiac-native-lab delete -f "$KIAC_NATIVE_EXAMPLE"
kiac gpu native uninstall --name native-lab
```

One exclusive lease covers Kiac's host service across attached clusters; other Mac applications still share the physical GPU. The completed M1 Max/macOS 27.0.1 profile verified 65,536 Metal results with zero error, TinyLlama 23/23 layer offload, a non-root DRA client Pod, driver replacement, broker restart credential rotation and VM recovery with a separate restartable consumer. The bundled one-shot Pod must be recreated after worker loss. Read the [native Metal alpha guide](https://kiac.dev/docs/gpu-native.html) for architecture, credentials, limits and recovery scope.

### Run Portainer CE on kiac

This example installs Portainer Community Edition as an optional application inside a kiac Kubernetes cluster. Portainer is not bundled with kiac and adds nothing to normal cluster startup or idle resource use. Community Edition does not require a license key; Portainer Business Edition does.

```bash
./examples/portainer.sh up
./examples/portainer.sh verify
./examples/portainer.sh cleanup
```

The script pins Portainer CE `2.39.5` and chart `239.5.0`, waits for its PVC and LoadBalancer address, authenticates with the generated admin credential, registers the kiac cluster in Portainer, and reads the cluster's nodes through Portainer's Kubernetes API proxy. The complete workflow was rerun against the released `kiac v0.5.0`; see [Run Portainer CE on kiac](https://kiac.dev/docs/portainer.html) or [`examples/portainer-lab.md`](examples/portainer-lab.md).

### Run Rancher on kiac

This example installs open-source Rancher Manager on a dedicated kiac cluster. Rancher is optional and requires no license key. The script uses kiac's Gateway API addon, generates local TLS and protected bootstrap credentials, and keeps Rancher's cluster-wide resources inside an isolated cluster with unambiguous cleanup.

```bash
./examples/rancher.sh up
./examples/rancher.sh verify
./examples/rancher.sh cleanup
```

Rancher Manager and its stable chart are pinned to `2.14.3` on Kubernetes `1.34`. The verifier reaches the dashboard through the HTTPS Gateway, authenticates to the live API, confirms the server version, waits for Rancher's local cluster to become active, and lists its node. See [Run Rancher on kiac](https://kiac.dev/docs/rancher.html) or [`examples/rancher-lab.md`](examples/rancher-lab.md).

The [integration labs](https://kiac.dev/docs/labs.html) also cover Gateway API, observability, k8gb failover, OpenChoreo, node failure, and reboot recovery.

### See the isolation pay off

```bash
$ kubectl get nodes -o wide
NAME                     STATUS   ROLES           VERSION   INTERNAL-IP    KERNEL-VERSION    CONTAINER-RUNTIME
kiac-dev-control-plane   Ready    control-plane   v1.37.0   192.168.64.2   6.12.28 (arm64)   containerd://2.3.1
kiac-dev-worker-1        Ready    <none>          v1.37.0   192.168.64.3   6.12.28 (arm64)   containerd://2.3.1
kiac-dev-worker-2        Ready    <none>          v1.37.0   192.168.64.4   6.12.28 (arm64)   containerd://2.3.1

$ kubectl top nodes
NAME                     CPU(cores)   CPU(%)   MEMORY(bytes)   MEMORY(%)
kiac-dev-control-plane   269m         5%       828Mi           20%
kiac-dev-worker-1        35m          0%       288Mi           7%
kiac-dev-worker-2        52m          1%       359Mi           9%

$ kubectl expose deploy web --port=80 --type=LoadBalancer
$ kubectl get svc web
NAME   TYPE           EXTERNAL-IP    PORT(S)        AGE
web    LoadBalancer   192.168.64.3   80:30495/TCP   15s
$ curl http://192.168.64.3       # HTTP 200, straight from your Mac
```

## Usage

```bash
kiac doctor                                  # check your setup
kiac doctor --fix                            # ...and auto-start the container service
kiac doctor --dns                            # show merged Apple runtime DNS defaults (read-only)
kiac create cluster                          # single node, everything included
kiac create cluster --name dev --workers 2   # 1 control plane + 2 workers
kiac create cluster --k8s-version 1.34       # pick your Kubernetes (kubeadm 1.32-1.37 pinned)
kiac create cluster --distro k3s --workers 1 # rancher/k3s nodes: sqlite datastore, up in under a minute
kiac create cluster --distro k3s --k3s-controlplane-arg=--tls-san --k3s-controlplane-arg=api.dev.test # append custom k3s server args
kiac create cluster --cni cilium --kernel full --workers 2   # Cilium eBPF on the full node kernel
kiac create cluster --cni flannel --kernel full --workers 2  # flannel VXLAN on the full node kernel, no host CLI needed
kiac create cluster --distro k3s --workers 1 --gpu-workers 1 --gpu-resource-driver dra # real Apple GPU worker (beta)
kiac create cluster --config cluster.yaml    # declarative; explicit flags override the file (see examples/cluster.yaml)
kiac create cluster --mount type=bind,source="$PWD",target=/workspace,readonly # host directory in every node
kiac create cluster -p 127.0.0.1:8080:80    # publish localhost:8080 to control-plane VM port 80 (NodePorts on workers are still direct-IP only)
kiac ui                                      # local web console: manage clusters, kubectl Console per cluster
kiac get clusters                            # -o wide for versions/age, -o json for scripts
kiac get nodes --name dev
client_config=$(mktemp)                      # new private file for cluster-admin credentials
kiac get kubeconfig --name dev > "$client_config"  # standalone copy; remove when done
kiac stop node worker-1 --name dev           # real node failure: NotReady, eviction, rescheduling
kiac start node worker-1 --name dev          # node rejoins; idempotent
kiac resume cluster --name dev               # bring a cluster back after a host reboot; idempotent
kiac verify cluster --name dev               # read-only end-to-end health checks
kiac verify cluster --name dev -o json       # stable schema + nonzero exit on required failures
kiac support bundle --name dev               # redacted diagnostic archive for an issue
kiac gpu doctor                              # check the optional krunkit/Venus toolchain
kiac gpu status --name gpu-lab               # inspect GPU nodes, resources, and driver health
kiac gpu bench --name gpu-lab                # compare pinned Venus inference with host Metal
kiac gpu values vllm                         # print scheduling values, with compatibility caveats
kiac gpu compat enable --name gpu-lab --namespace demo # opt-in legacy resource rewrite
container build -t myapp:dev .               # build with apple/container
kiac load image myapp:dev --name dev         # push it into every node
kiac completion zsh                          # bash|zsh|fish|powershell; see kiac completion -h
kiac delete cluster --name dev
```

One honest caveat is tracked upstream in apple/container's vmnet layer: after `kiac stop node` + `kiac start node`, new TCP connections from your Mac to that one restarted VM can drop. In-cluster traffic keeps working, reboot plus `kiac resume` is unaffected, and the default edge proxy handles the separate large-upload TSO path for NodePort and LoadBalancer traffic. Details and workarounds live in the docs troubleshooting page.

Full guides and command reference live on the [docs site](https://kiac.dev/).

`create cluster`, `delete cluster`, `get clusters`, and `get nodes` reject extra positional arguments. Select a cluster with `--name` where supported, for example `kiac delete cluster --name dev`, rather than `kiac delete cluster dev`. Creation requires a positive `--wait` duration. K3s also accepts full release versions such as `v1.36.4+k3s1` or `v1.36.4-k3s1`, preserving an explicit K3s build revision.

To preview a config before creating it, run `kiac create cluster --config cluster.yaml --dry-run`. KIAC shows the selected backend, image or GPU boot disk, Kubernetes version, node counts, network, and kernel without downloads or VM creation. A plan does not check runtime compatibility or whether an artifact is available.

### Flags for `create cluster`

| Flag | Default | Description |
|---|---|---|
| `--name` | `dev` | cluster name |
| `--workers` | `0` | worker count; control plane is untainted when 0 |
| `--gpu-workers` | `0` | real Apple GPU workers (beta); switches the complete cluster topology to krunkit while only `-gpu-N` workers publish GPU inventory |
| `--gpu-image` | `fedora-44` | verified GPU VM base image alias or a local raw ARM64 cloud-disk path |
| `--gpu-disk-size` | `20G` | persistent disk size for each krunkit-backed node |
| `--gpu-resource-driver` | `device-plugin` | Kubernetes resource publication: `device-plugin`, or `dra` on Kubernetes 1.36+ |
| `--k8s-version` | distro latest | Kubernetes minor; kubeadm defaults to 1.37 (pins 1.32-1.37), k3s defaults to 1.37 (pins 1.32-1.37) |
| `--distro` | `kubeadm` | `kubeadm` or `k3s`; ordinary k3s replaces Flannel with kindnet, while GPU k3s uses bundled Flannel on krunkit's capable kernel; `--cni` does not apply to k3s |
| `--image` | resolved from `--k8s-version` | explicit node image override |
| `--local-image` | off | use an explicit, already loaded kubeadm node image on Apple Container |
| `--cni` | `kindnet` | kubeadm pod network: `kindnet`, `cilium`, `flannel`, or `none`; Cilium needs the host CLI and, on ordinary apple/container clusters, `--kernel full`; Flannel (v0.28.9 embedded, VXLAN, no host CLI) needs `--kernel full` and is not available on GPU clusters. Only Cilium enforces NetworkPolicy |
| `--kernel` | Apple's stock kernel | `full` downloads the published kiac kernel (VXLAN, Geneve, br_netfilter, eBPF, WireGuard; sha-pinned, cached in `~/.kiac/kernels`), or pass a path to a kernel Image |
| `--dns` | runtime default | nameserver IPs for the node VMs, repeatable up to 3; replaces runtime nameservers only. On apple/container, configured domain, search domains and resolver options remain inherited |
| `--mount` | | bind a host directory into every node VM; repeat `type=bind,source=/host/path,target=/node/path[,readonly]`. Explicit CLI mounts replace config-file mounts |
| `-p`, `--publish` | | publish host traffic to the control-plane VM only using `[host-ip:]host-port:container-port[/protocol]`; omitted host IP binds all IPv4 interfaces, so use `127.0.0.1` for loopback only; repeatable; does not add API-server TLS SANs |
| `--registry-ca` | | repeatable `HOST[:PORT]=PEM_FILE`; configure registry-specific HTTPS CA trust on every node for workload image pulls; kubeadm and K3s, including GPU clusters |
| `--k3s-controlplane-arg` | | extra k3s server argv token; repeatable (`--distro k3s` only). Values are only minimally validated and conflicting flags can break the cluster |
| `--k3s-worker-arg` | | extra k3s agent argv token; repeatable (`--distro k3s` only). Values are only minimally validated and conflicting flags can break the cluster |
| `--cpus` | `4` | vCPUs per node VM |
| `--memory` | `2G` | memory per worker VM (idle workers use a few hundred MB) |
| `--cp-memory` | `4G` | memory for the control-plane VM (etcd, apiserver, and on single-node clusters every addon) |
| `--no-metrics` | `false` | skip metrics-server |
| `--no-storage` | `false` | skip the local-path default StorageClass |
| `--ip-family` | `ipv4` | address families: `ipv4`, `dual` (IPv4+IPv6), or `ipv6` (v6-primary, kubeadm only). Non-ipv4 auto-selects `--kernel full` and needs macOS 26+ |
| `--no-lb` | `false` | skip kiac-lb (`type: LoadBalancer` support) |
| `--no-edge-proxy` | `false` | skip the node-local edge proxy that fixes large TCP uploads through NodePorts and LoadBalancers |
| `--observability` | `false` | install Prometheus + Grafana + node-exporter; Grafana uses a LoadBalancer IP or ClusterIP with `--no-lb` |
| `--gateway` | `false` | install Gateway API CRDs + Traefik with a ready-to-use GatewayClass and Gateway |
| `--config` | | cluster config YAML (see [`examples/cluster.yaml`](examples/cluster.yaml)); flags set explicitly on the command line override file values (`--kernel` is flag-only) |
| `--dry-run` | `false` | show the resolved cluster plan without downloads or VM creation |
| `--wait` | `5m` | positive timeout for each readiness step, including CNI installation; zero and negative values are rejected |

`--publish` is supported on ordinary apple/container clusters and forwards only to the control-plane VM. Publishing port 6443 does not add certificate SANs. For kubeadm, a client connecting through a published endpoint can retain verified TLS by setting `tls-server-name` to the existing certificate identity `kiac-<name>-control-plane`, while retaining the generated CA and client credentials. The generated kubeconfig still uses the node address; changing its endpoint is a separate client configuration step. See [connecting from a trusted LAN](https://kiac.dev/docs/networking.html#lan-api) for both distros.

## How it works

<p align="center">
  <img src="assets/architecture.png" alt="How kiac builds a cluster" width="100%">
</p>

For ordinary clusters, Kiac drives the `apple/container` CLI to boot one lightweight VM per node from the standard `kindest/node` image (systemd, containerd, kubeadm preinstalled), initializes the control plane with `kubeadm`, joins workers over the `vmnet` network, and installs the selected CNI and addons. With `--distro k3s`, the VMs run `rancher/k3s` under a lightweight supervisor instead. `--kernel full` boots apple/container nodes on a published kernel build with the features overlay and eBPF CNIs need.

On systemd-backed nodes, `kiac resume cluster` repairs stale edge-proxy API credentials without replacing the tunnel token. Healthy proxies with current credentials stay running; interrupted updates remain retryable. Support bundles collect these proxies' journald logs, while ordinary K3s proxies keep their file-based logs.

GPU mode is deliberately opt-in. When `--gpu-workers` is nonzero, Kiac builds the complete cluster on krunkit and vmnet-helper so control-plane, ordinary-worker, and GPU-worker traffic stays on one reliable VM network. Only `-gpu-N` workers expose `/dev/dri` to selected pods and publish `kiac.dev/gpu`, through either a device plugin or Kubernetes DRA. The same cluster manager owns inventory, delete, stop/start, resume, networking, storage, LoadBalancer, Gateway, observability, verify, and support operations across both backends. Neither mode touches the Docker socket, so Kiac coexists with Docker Desktop, Rancher Desktop, kind, and k3d.

Host bind mounts use ordinary `container run`, not `container machine`; `/Users` is therefore not shared automatically. A configured mount is attached independently to every node and remains attached when that container is stopped and started or resumed. See [Storage & metrics](https://kiac.dev/docs/storage-and-metrics.html#host-bind-mounts) for the required Kubernetes `hostPath` layer and security implications.

## Contributing

Issues and PRs are welcome, from typo fixes to new addons. A good way in: try the configs in [`examples/`](examples/), read the [docs site](https://kiac.dev/), and open an issue for anything that surprised you. If you want to build something bigger, open an issue first so we can agree on the shape.

## Credits

kiac stands on other people's work: the [`apple/container`](https://github.com/apple/container) and [Containerization](https://github.com/apple/containerization) teams at Apple built the everyday runtime; Akihiro Suda's [`kina`](https://github.com/AkihiroSuda/kina) proved Kubernetes on `apple/container` was viable; and the node experience reuses the [`kindest/node`](https://github.com/kubernetes-sigs/kind) image from the kind project. Real Apple GPU nodes build on [`libkrun`](https://github.com/libkrun/libkrun), [`krunkit`](https://github.com/libkrun/krunkit), [`vmnet-helper`](https://github.com/nirs/vmnet-helper), virglrenderer, Mesa's Venus driver, and MoltenVK.

## License

[MIT](LICENSE)
