package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/saiyam1814/kiac/pkg/cluster"
	"github.com/saiyam1814/kiac/pkg/runtime"
	"github.com/saiyam1814/kiac/pkg/ui"
	"github.com/spf13/cobra"
)

var createCfg = cluster.Config{}

var checkNestedVirtualization = runtime.CheckNestedVirtualization

var createCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a resource",
}

var createClusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Create a Kubernetes cluster of lightweight-VM nodes",
	Args:  cobra.NoArgs,
	Example: `  kiac create cluster
  kiac create cluster --name dev --workers 2
  kiac create cluster --memory 8G --cpus 4
  kiac create cluster --distro k3s --workers 1
  kiac create cluster --config cluster.yaml --dry-run
  kiac create cluster --distro k3s --workers 1 --gpu-workers 1
  kiac create cluster --distro k3s --k3s-controlplane-arg=--tls-san --k3s-controlplane-arg=api.dev.test
  kiac create cluster -p 127.0.0.1:8080:80
  kiac create cluster --virtualization
  kiac create cluster --mount type=bind,source="$PWD",target=/workspace,readonly`,
	RunE: func(cmd *cobra.Command, args []string) error {
		ui.Banner(Version)
		selectedDistro := createDistro
		selectedK8sVersion := k8sVersion
		requestedKernel := createKernel
		// Seed the typed family from the string flag (default ipv4) before
		// Merge, so a config-file value can still override it when the flag
		// was not set on the command line.
		createCfg.IPFamily = cluster.IPFamily(createIPFamily)
		if createConfigFile != "" {
			fc, err := cluster.LoadConfigFile(createConfigFile)
			if err != nil {
				return err
			}
			if err := fc.Merge(&createCfg, &selectedDistro, &selectedK8sVersion, cmd.Flags().Changed); err != nil {
				return err
			}
		}
		if createCfg.WaitTimeout <= 0 {
			return fmt.Errorf("--wait must be > 0")
		}
		if createCfg.Workers < 0 {
			return fmt.Errorf("--workers must be >= 0")
		}
		if createCfg.GPUWorkers < 0 {
			return fmt.Errorf("--gpu-workers must be >= 0")
		}
		if createCfg.LocalImage {
			if selectedDistro != "kubeadm" || createCfg.GPUWorkers > 0 {
				return fmt.Errorf("--local-image is only supported for kubeadm clusters on Apple Container")
			}
			if createCfg.Image == "" {
				return fmt.Errorf("--local-image requires an explicit --image (or image in --config)")
			}
		}
		createCfg.Distro = selectedDistro
		if err := createCfg.PrepareRegistryCAs(); err != nil {
			return err
		}
		if !createCfg.IPFamily.Valid() {
			return fmt.Errorf("invalid ip-family %q (supported: ipv4, dual, ipv6)", createCfg.IPFamily)
		}
		// A non-ipv4 family needs IPv6 netfilter, absent from older runtime
		// kernels. Auto-select the full kernel when the user did not name a
		// kernel, so --ip-family dual "just works" without the user
		// knowing which kernel carries IPv6; an explicit --kernel wins.
		if createCfg.GPUWorkers > 0 && createCfg.IPFamily != cluster.IPv4 {
			return fmt.Errorf("real GPU clusters currently require --ip-family ipv4; vmnet-helper does not provide the IPv6 node network yet")
		}
		if createCfg.GPUWorkers > 0 && requestedKernel != "" {
			return fmt.Errorf("--kernel applies to apple/container nodes; real GPU clusters boot the kernel in --gpu-image")
		}
		if createCfg.GPUWorkers > 0 && len(createCfg.Publish) > 0 {
			return fmt.Errorf("--publish is not supported on real GPU clusters (krunkit backend)")
		}
		if requestedKernel == "" && createCfg.IPFamily.WantsIPv6() {
			requestedKernel = "full"
			ui.Infof("--ip-family %s needs the full node kernel; using --kernel full", createCfg.IPFamily)
		}
		networkCfg := createCfg
		networkCfg.Kernel = requestedKernel
		if err := cluster.ValidateIPFamily(networkCfg); err != nil {
			return err
		}
		if msg := virtualizationKernelWarning(createCfg, requestedKernel); msg != "" {
			ui.Warnf("%s", msg)
		}
		// Reject a bad --cni before --kernel full can start a download:
		// a typo should cost a message, not a kernel download. Create re-checks.
		if selectedDistro == "kubeadm" && createCfg.GPUWorkers == 0 {
			if err := cluster.ValidateCNI(networkCfg); err != nil {
				return err
			}
		}
		if !cluster.ValidName(createCfg.Name) {
			return fmt.Errorf("invalid cluster name %q: use lowercase letters, digits, and dashes", createCfg.Name)
		}
		switch selectedDistro {
		case "kubeadm":
			if createCfg.GPUWorkers > 0 && createCfg.CNI != "" && createCfg.CNI != "kindnet" && createCfg.CNI != "cilium" {
				return fmt.Errorf("real GPU kubeadm clusters support --cni kindnet or cilium")
			}
			if len(createCfg.K3sControlPlaneArgs) > 0 || len(createCfg.K3sWorkerArgs) > 0 {
				return fmt.Errorf("--k3s-controlplane-arg and --k3s-worker-arg apply to --distro k3s only")
			}
			if createCfg.GPUWorkers > 0 && createCfg.Image != "" {
				return fmt.Errorf("--image is an OCI node image and cannot boot real GPU VMs; use --gpu-image for the Fedora disk")
			}
			if createCfg.GPUWorkers > 0 {
				version, err := cluster.ResolveGPUVersion(selectedDistro, selectedK8sVersion, createCfg.GPUDriver)
				if err != nil {
					return err
				}
				createCfg.K8sVersion = version
			} else if createCfg.Image == "" {
				if selectedK8sVersion == "" {
					selectedK8sVersion = defaultK8sVersion(selectedDistro)
				}
				img, err := cluster.ResolveImage(selectedK8sVersion)
				if err != nil {
					return err
				}
				createCfg.K8sVersion = cluster.K8sVersionFromImage(img)
				createCfg.Image = img
			} else {
				// --image owns the version contract for ordinary clusters. Do
				// not record an unrelated default Kubernetes version beside it.
				createCfg.K8sVersion = cluster.K8sVersionFromImage(createCfg.Image)
			}
		case "k3s":
			// Kiac selects K3s networking for the active VM backend: kindnet
			// on apple/container and bundled Flannel on Fedora GPU clusters.
			if cmd.Flags().Changed("cni") || (createConfigFile != "" && createCfg.CNI != "" && createCfg.CNI != "kindnet") {
				return fmt.Errorf("cni selection applies to --distro kubeadm only; ordinary K3s uses kindnet and GPU K3s uses bundled Flannel")
			}
			if createCfg.GPUWorkers > 0 && createCfg.Image != "" {
				return fmt.Errorf("--image is an OCI node image and cannot boot real GPU VMs; use --gpu-image for the Fedora disk")
			}
			if createCfg.GPUWorkers > 0 && (len(createCfg.K3sControlPlaneArgs) > 0 || len(createCfg.K3sWorkerArgs) > 0) {
				return fmt.Errorf("custom k3s args are not supported on real GPU clusters yet")
			}
			if createCfg.GPUWorkers > 0 {
				version, err := cluster.ResolveGPUVersion(selectedDistro, selectedK8sVersion, createCfg.GPUDriver)
				if err != nil {
					return err
				}
				createCfg.K8sVersion = version
			} else if createCfg.Image == "" {
				if selectedK8sVersion == "" {
					selectedK8sVersion = defaultK8sVersion(selectedDistro)
				}
				img, err := cluster.ResolveK3sImage(selectedK8sVersion)
				if err != nil {
					return err
				}
				createCfg.K8sVersion = cluster.K8sVersionFromImage(img)
				createCfg.Image = img
			} else {
				createCfg.K8sVersion = cluster.K8sVersionFromImage(createCfg.Image)
			}
		default:
			return fmt.Errorf("unknown --distro %q (supported: kubeadm, k3s)", selectedDistro)
		}
		if createDryRun {
			return printClusterPlan(cmd, createCfg, requestedKernel)
		}
		if createCfg.Virtualization {
			if err := checkNestedVirtualization(); err != nil {
				return err
			}
		}
		if requestedKernel != "" {
			kpath, err := cluster.ResolveKernel(requestedKernel)
			if err != nil {
				return err
			}
			createCfg.Kernel = kpath
		}
		manager := cluster.NewManager()
		if selectedDistro == "k3s" {
			return manager.CreateK3s(createCfg)
		}
		return manager.Create(createCfg)
	},
}

// printClusterPlan reports selected inputs, not a host or artifact readiness
// check. Do not inspect the runtime, fetch images, or resolve a kernel here.
func printClusterPlan(cmd *cobra.Command, cfg cluster.Config, kernel string) error {
	backend, imageLabel, image := "apple/container", "Node image", cfg.Image
	version, cni := cfg.K8sVersion, cfg.CNI
	if version == "" {
		version = "not inferred from image"
	}
	if kernel == "" {
		kernel = "runtime default"
	}
	if cni == "" || cfg.Distro == "k3s" {
		cni = "kindnet"
	}
	if cfg.GPUWorkers > 0 {
		backend, imageLabel, image = "krunkit", "GPU boot disk", cfg.GPUImage
		kernel = "from GPU boot disk"
		if cfg.Distro == "k3s" {
			cni = "bundled flannel"
		}
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), `Cluster plan (no resources created)
  Name: %s
  Distro: %s
  Backend: %s
  Kubernetes: %s
  %s: %s
  Nodes: 1 control plane, %d workers, %d GPU workers
  IP family: %s
  CNI: %s
  Kernel: %s
Host compatibility and artifact availability have not been checked.
`, cfg.Name, cfg.Distro, backend, version, imageLabel, image, cfg.Workers, cfg.GPUWorkers, cfg.IPFamily, cni, kernel)
	return err
}

func virtualizationKernelWarning(cfg cluster.Config, kernel string) string {
	if !cfg.Virtualization || cfg.GPUWorkers > 0 || kernel != "" {
		return ""
	}
	return "--virtualization without --kernel full: the default apple/container kernel has no KVM, so nodes will not get /dev/kvm; add --kernel full for nested virtualization"
}

func defaultK8sVersion(distro string) string {
	if distro == "k3s" {
		return cluster.DefaultK3sVersion
	}
	return cluster.DefaultK8sVersion
}

var (
	k8sVersion       string
	createDistro     string
	createConfigFile string
	createKernel     string
	createIPFamily   string
	createDryRun     bool
)

func init() {
	f := createClusterCmd.Flags()
	f.StringVar(&createConfigFile, "config", "", "cluster config YAML (see examples/cluster.yaml); flags set explicitly on the command line override file values")
	f.BoolVar(&createDryRun, "dry-run", false, "show the resolved cluster plan without downloading or starting VMs")
	f.StringVar(&createCfg.Name, "name", "dev", "cluster name")
	f.IntVar(&createCfg.Workers, "workers", 0, "number of worker nodes (control plane is untainted when 0)")
	f.IntVar(&createCfg.GPUWorkers, "gpu-workers", 0, "number of real Apple GPU worker VMs (beta; moves the whole cluster to the krunkit backend)")
	f.StringVar(&createCfg.GPUImage, "gpu-image", cluster.DefaultGPUImage, "GPU VM boot disk: fedora-44 (verified download) or a raw ARM64 disk path")
	f.StringVar(&createCfg.GPUDiskSize, "gpu-disk-size", "20G", "writable disk size for each krunkit-backed node")
	f.StringVar(&createCfg.GPUDriver, "gpu-resource-driver", "device-plugin", "Kubernetes GPU resource driver: device-plugin or dra")
	f.StringVar(&k8sVersion, "k8s-version", "",
		fmt.Sprintf("Kubernetes version (defaults: kubeadm %s, k3s %s). Built-in OCI image minors: kubeadm [%s]; k3s [%s]",
			cluster.DefaultK8sVersion, cluster.DefaultK3sVersion,
			strings.Join(cluster.SupportedVersions(), ", "), strings.Join(cluster.SupportedK3sVersions(), ", ")))
	f.StringVar(&createDistro, "distro", "kubeadm",
		"Kubernetes distribution: kubeadm or k3s (ordinary nodes use OCI images; GPU clusters provision Fedora VMs)")
	f.StringVar(&createCfg.Image, "image", "", "node image (overrides --k8s-version)")
	f.BoolVar(&createCfg.LocalImage, "local-image", false, "use an explicitly selected kubeadm node image already loaded into Apple Container")
	f.StringVar(&createCfg.CNI, "cni", "kindnet", "kubeadm pod network: kindnet, cilium (ordinary clusters need --kernel full), flannel (needs --kernel full), or none (bring your own)")
	f.StringVar(&createIPFamily, "ip-family", "ipv4", "IP family for pods, Services, and nodes: ipv4, dual (IPv4-primary + IPv6), or ipv6 (IPv6-primary; needs the full kernel, auto-selected)")
	f.StringVar(&createKernel, "kernel", "", "custom node kernel: 'full' (downloads the published kiac kernel with VXLAN/eBPF/br_netfilter) or a path to a kernel Image")
	f.StringSliceVar(&createCfg.DNS, "dns", nil, "nameserver IPs for the node VMs, repeatable up to 3; replaces runtime nameservers only (domain, search domains and options remain inherited on apple/container)")
	f.Var(&createCfg.Mounts, "mount", "bind a host directory into every node VM (type=bind,source=/host/path,target=/node/path[,readonly]); repeatable")
	f.VarP(&createCfg.Publish, "publish", "p", "publish a host port to the control-plane VM only ([host-ip:]host-port:container-port[/protocol]); omitted host IP binds all IPv4 interfaces; repeatable; does not add API-server TLS SANs")
	f.Var(&createCfg.RegistryCAs, "registry-ca", "trust a PEM CA bundle for HTTPS image pulls on every node (HOST[:PORT]=PEM_FILE); repeatable")
	f.BoolVar(&createCfg.Virtualization, "virtualization", false, "expose Apple container nested virtualization to every node VM (needs M3 or newer; ordinary clusters need --kernel full for /dev/kvm; GPU clusters use krunkit --nested)")
	f.StringArrayVar(&createCfg.K3sControlPlaneArgs, "k3s-controlplane-arg", nil, "extra k3s server argument (k3s distro only); repeatable, minimally validated, and conflicting values can break the cluster")
	f.StringArrayVar(&createCfg.K3sWorkerArgs, "k3s-worker-arg", nil, "extra k3s agent argument (k3s distro only); repeatable, minimally validated, and conflicting values can break the cluster")
	f.StringVar(&createCfg.CPUs, "cpus", "4", "vCPUs per node VM")
	f.StringVar(&createCfg.Memory, "memory", "2G", "memory per worker VM (idle workers use a few hundred MB)")
	f.StringVar(&createCfg.CPMemory, "cp-memory", "4G", "memory for the control-plane VM (etcd, apiserver, and on single-node clusters every addon)")
	f.BoolVar(&createCfg.NoMetrics, "no-metrics", false, "skip installing metrics-server")
	f.BoolVar(&createCfg.NoStorage, "no-storage", false, "skip installing the local-path default StorageClass")
	f.BoolVar(&createCfg.NoLB, "no-lb", false, "skip installing kiac-lb (type: LoadBalancer support)")
	f.BoolVar(&createCfg.NoEdgeProxy, "no-edge-proxy", false, "skip the node-local edge proxy that fixes large TCP uploads through NodePorts and LoadBalancers")
	f.BoolVar(&createCfg.Observability, "observability", false, "install Prometheus + Grafana + node-exporter, Grafana on a LoadBalancer IP")
	f.BoolVar(&createCfg.Gateway, "gateway", false, "install Gateway API CRDs + Traefik with a ready-to-use GatewayClass and Gateway")
	f.DurationVar(&createCfg.WaitTimeout, "wait", 5*time.Minute, "timeout for readiness and CNI steps; GPU package setup uses at least 10m")
	createCmd.AddCommand(createClusterCmd)
}
