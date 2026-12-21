package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saiyam1814/kiac/pkg/cluster"
	"github.com/spf13/cobra"
)

func TestDefaultK8sVersionUsesDistroReleaseStream(t *testing.T) {
	if got := defaultK8sVersion("kubeadm"); got != cluster.DefaultK8sVersion {
		t.Fatalf("kubeadm default = %q, want %q", got, cluster.DefaultK8sVersion)
	}
	if got := defaultK8sVersion("k3s"); got != cluster.DefaultK3sVersion {
		t.Fatalf("k3s default = %q, want %q", got, cluster.DefaultK3sVersion)
	}
}

func TestFlagOnlyClusterCommandsRejectArgs(t *testing.T) {
	for _, command := range []*cobra.Command{createClusterCmd, deleteClusterCmd, getClustersCmd, getNodesCmd, getKubeconfigCmd} {
		t.Run(command.CommandPath(), func(t *testing.T) {
			if err := command.ValidateArgs(nil); err != nil {
				t.Fatalf("ValidateArgs(nil): %v", err)
			}
			for _, args := range [][]string{{"prod"}, {"prod", "extra"}} {
				if err := command.ValidateArgs(args); err == nil {
					t.Errorf("ValidateArgs(%q) accepted unexpected positional arguments", args)
				}
			}
		})
	}
}

func TestCreateClusterWaitValidation(t *testing.T) {
	cases := []struct {
		name       string
		configWait string
		flagWait   string
		wantWait   time.Duration
		wantErr    string
	}{
		{name: "default wait", wantWait: 5 * time.Minute, wantErr: "kernel file"},
		{name: "positive flag", flagWait: "1ns", wantWait: time.Nanosecond, wantErr: "kernel file"},
		{name: "zero flag", flagWait: "0", wantErr: "--wait must be > 0"},
		{name: "negative flag", flagWait: "-1s", wantWait: -time.Second, wantErr: "--wait must be > 0"},
		{name: "positive config", configWait: "2m", wantWait: 2 * time.Minute, wantErr: "kernel file"},
		{name: "zero config", configWait: "0s", wantWait: 5 * time.Minute, wantErr: `invalid wait "0s" in config file (must be > 0)`},
		{name: "negative config", configWait: "-1s", wantWait: 5 * time.Minute, wantErr: `invalid wait "-1s" in config file (must be > 0)`},
		{name: "zero flag overrides positive config", configWait: "2m", flagWait: "0s", wantErr: "--wait must be > 0"},
		{name: "negative flag overrides positive config", configWait: "2m", flagWait: "-1s", wantWait: -time.Second, wantErr: "--wait must be > 0"},
		{name: "positive flag overrides zero config", configWait: "0s", flagWait: "3m", wantWait: 3 * time.Minute, wantErr: "kernel file"},
		{name: "positive flag overrides negative config", configWait: "-1s", flagWait: "3m", wantWait: 3 * time.Minute, wantErr: "kernel file"},
		{name: "positive flag overrides malformed config", configWait: "banana", flagWait: "3m", wantWait: 3 * time.Minute, wantErr: "kernel file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldCfg, oldConfigFile := createCfg, createConfigFile
			oldKernel, oldIPFamily, oldDistro, oldVersion := createKernel, createIPFamily, createDistro, k8sVersion
			t.Cleanup(func() {
				createCfg, createConfigFile = oldCfg, oldConfigFile
				createKernel, createIPFamily, createDistro, k8sVersion = oldKernel, oldIPFamily, oldDistro, oldVersion
			})
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			createCfg = cluster.Config{Name: "test"}
			createDistro, k8sVersion = "kubeadm", ""
			createConfigFile = ""
			createKernel = filepath.Join(dir, "missing-kernel")
			createIPFamily = "ipv4"
			command := &cobra.Command{}
			command.Flags().DurationVar(&createCfg.WaitTimeout, "wait", 5*time.Minute, "")
			if tc.configWait != "" {
				createConfigFile = filepath.Join(dir, "cluster.yaml")
				if err := os.WriteFile(createConfigFile, []byte("wait: "+tc.configWait+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.flagWait != "" {
				if err := command.ParseFlags([]string{"--wait=" + tc.flagWait}); err != nil {
					t.Fatal(err)
				}
			}
			err := createClusterCmd.RunE(command, nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("RunE error = %v, want substring %q", err, tc.wantErr)
			}
			if createCfg.WaitTimeout != tc.wantWait {
				t.Errorf("WaitTimeout = %s, want %s", createCfg.WaitTimeout, tc.wantWait)
			}
		})
	}
}

func TestCreateClusterRejectsK3sArgsOnKubeadm(t *testing.T) {
	oldCfg, oldDistro := createCfg, createDistro
	oldConfigFile, oldKernel, oldIPFamily := createConfigFile, createKernel, createIPFamily
	oldVersion := k8sVersion
	t.Cleanup(func() {
		createCfg, createDistro = oldCfg, oldDistro
		createConfigFile, createKernel, createIPFamily = oldConfigFile, oldKernel, oldIPFamily
		k8sVersion = oldVersion
	})

	createCfg = cluster.Config{
		Name:                "dev",
		WaitTimeout:         5 * time.Minute,
		K3sControlPlaneArgs: []string{"--tls-san", "api.dev.test"},
	}
	createDistro = "kubeadm"
	createConfigFile = ""
	createKernel = ""
	createIPFamily = "ipv4"
	k8sVersion = cluster.DefaultK8sVersion

	err := createClusterCmd.RunE(createClusterCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "apply to --distro k3s only") {
		t.Fatalf("RunE error = %v, want k3s-args-on-kubeadm rejection", err)
	}
}

func TestCreateClusterRejectsK3sArgsOnGPUK3s(t *testing.T) {
	oldCfg, oldDistro := createCfg, createDistro
	oldConfigFile, oldKernel, oldIPFamily := createConfigFile, createKernel, createIPFamily
	oldVersion := k8sVersion
	t.Cleanup(func() {
		createCfg, createDistro = oldCfg, oldDistro
		createConfigFile, createKernel, createIPFamily = oldConfigFile, oldKernel, oldIPFamily
		k8sVersion = oldVersion
	})

	createCfg = cluster.Config{
		Name:          "dev",
		Workers:       0,
		GPUWorkers:    1,
		GPUImage:      cluster.DefaultGPUImage,
		GPUDriver:     "device-plugin",
		GPUDiskSize:   "20G",
		WaitTimeout:   5 * time.Minute,
		K3sWorkerArgs: []string{"--kubelet-arg=event-qps=100"},
	}
	createDistro = "k3s"
	createConfigFile = ""
	createKernel = ""
	createIPFamily = "ipv4"
	k8sVersion = cluster.DefaultK3sVersion

	err := createClusterCmd.RunE(createClusterCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "not supported on real GPU clusters yet") {
		t.Fatalf("RunE error = %v, want gpu-k3s-args rejection", err)
	}
}

func TestCreateClusterGPUCapabilitiesFailBeforeHostWork(t *testing.T) {
	for _, tc := range []struct {
		name, distro, version, driver, config, want string
	}{
		{name: "unavailable kubeadm minor", distro: "kubeadm", version: "1.36", want: "no pinned kubeadm GPU-node binaries"},
		{name: "unavailable k3s patch", distro: "k3s", version: "1.37.99", want: "no pinned k3s GPU-node binaries"},
		{name: "old DRA", distro: "k3s", version: "1.35", driver: "dra", want: "requires Kubernetes 1.36 or newer"},
		{name: "unknown driver", distro: "kubeadm", version: "1.37", driver: "fake", want: "unknown --gpu-resource-driver"},
		{name: "config file old minor", distro: "kubeadm", config: "gpuWorkers: 1\nk8sVersion: '1.36'\n", want: "no pinned kubeadm GPU-node binaries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldCfg, oldDistro, oldVersion := createCfg, createDistro, k8sVersion
			oldConfigFile, oldKernel, oldIPFamily := createConfigFile, createKernel, createIPFamily
			t.Cleanup(func() {
				createCfg, createDistro, k8sVersion = oldCfg, oldDistro, oldVersion
				createConfigFile, createKernel, createIPFamily = oldConfigFile, oldKernel, oldIPFamily
			})
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("PATH", dir)
			createCfg = cluster.Config{Name: "gpu", GPUWorkers: 1, GPUImage: "missing.raw", WaitTimeout: time.Minute, GPUDriver: tc.driver}
			createDistro, k8sVersion = tc.distro, tc.version
			createConfigFile, createKernel, createIPFamily = "", "", "ipv4"
			if tc.config != "" {
				createConfigFile = filepath.Join(t.TempDir(), "cluster.yaml")
				if err := os.WriteFile(createConfigFile, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := createClusterCmd.RunE(&cobra.Command{}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RunE error = %v, want %q before missing tools/image errors", err, tc.want)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("invalid create modified host/cache files: %v, %v", entries, err)
			}
		})
	}
}

// TestCreateClusterCNIPrechecksFailFast covers the --cni mistakes users
// most often make. Every one must fail before a VM boots or a download
// starts, with a message that names the fix. PATH is emptied so the
// runtime lookup fails immediately instead of reaching a real
// `container` binary.
func TestCreateClusterCNIPrechecksFailFast(t *testing.T) {
	cases := []struct {
		name     string
		cfg      cluster.Config
		flags    []string
		config   string
		distro   string
		kernel   string // "" none, "file" a fake kernel image, else literal
		ipFamily string
		want     string
	}{
		{name: "flannel without kernel", flags: []string{"--cni=flannel"}, want: "--cni flannel needs the full node kernel"},
		{name: "config file flannel without kernel", config: "cni: flannel\n", want: "--cni flannel needs the full node kernel"},
		{name: "cilium without kernel", flags: []string{"--cni=cilium"}, want: "--cni cilium needs the full node kernel"},
		{name: "k3s rejects cni", distro: "k3s", flags: []string{"--cni=flannel"}, want: "cni selection applies to --distro kubeadm only"},
		{name: "gpu rejects custom kernel", cfg: cluster.Config{GPUWorkers: 1}, flags: []string{"--cni=flannel"}, kernel: "file", want: "--kernel applies to apple/container nodes"},
		{name: "gpu rejects flannel", cfg: cluster.Config{GPUWorkers: 1}, flags: []string{"--cni=flannel"}, want: "support --cni kindnet or cilium"},
		{name: "dual-stack rejects flannel", ipFamily: "dual", kernel: "file", flags: []string{"--cni=flannel"}, want: "does not support --cni flannel"},
		{name: "cni names are lowercase", kernel: "file", flags: []string{"--cni=Flannel"}, want: "unknown --cni"},
		{name: "calico fails before boot", kernel: "file", flags: []string{"--cni=calico"}, want: "calico is not bundled"},
		{name: "typo fails before boot", kernel: "file", flags: []string{"--cni=flanel"}, want: "unknown --cni"},
		{name: "typo fails before the kernel download", kernel: "full", flags: []string{"--cni=flanel"}, want: "unknown --cni"},
		{name: "calico fails before the kernel download", kernel: "full", flags: []string{"--cni=calico"}, want: "calico is not bundled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldCfg, oldConfigFile := createCfg, createConfigFile
			oldKernel, oldIPFamily, oldDistro := createKernel, createIPFamily, createDistro
			t.Cleanup(func() {
				createCfg, createConfigFile = oldCfg, oldConfigFile
				createKernel, createIPFamily, createDistro = oldKernel, oldIPFamily, oldDistro
			})
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("PATH", dir)
			createCfg = tc.cfg
			createCfg.Name = "dev"
			createCfg.WaitTimeout = time.Minute
			createCfg.GPUImage = cluster.DefaultGPUImage
			createCfg.GPUDiskSize = "20G"
			createCfg.GPUDriver = "device-plugin"
			createConfigFile = ""
			createDistro = "kubeadm"
			if tc.distro != "" {
				createDistro = tc.distro
			}
			createIPFamily = "ipv4"
			if tc.ipFamily != "" {
				createIPFamily = tc.ipFamily
			}
			createKernel = tc.kernel
			if tc.kernel == "file" {
				createKernel = filepath.Join(dir, "Image")
				if err := os.WriteFile(createKernel, []byte("not a kernel"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.config != "" {
				createConfigFile = filepath.Join(dir, "cluster.yaml")
				if err := os.WriteFile(createConfigFile, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := &cobra.Command{}
			command.Flags().StringVar(&createCfg.CNI, "cni", "kindnet", "")
			if err := command.ParseFlags(tc.flags); err != nil {
				t.Fatal(err)
			}
			err := createClusterCmd.RunE(command, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RunE error = %v, want substring %q", err, tc.want)
			}
			// No kernel or plugin archive may have been downloaded on the
			// way to the error (state directories and locks are fine).
			filepath.WalkDir(filepath.Join(dir, ".kiac"), func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if strings.Contains(path, "/kernels/") || strings.HasSuffix(path, ".tgz") {
					t.Errorf("download happened before the precheck failed: %s", path)
				}
				return nil
			})
		})
	}
}

func TestVirtualizationKernelWarning(t *testing.T) {
	cases := []struct {
		name   string
		cfg    cluster.Config
		kernel string
		warn   bool
	}{
		{name: "default kernel", cfg: cluster.Config{Virtualization: true}, warn: true},
		{name: "full kernel", cfg: cluster.Config{Virtualization: true}, kernel: "full"},
		{name: "custom kernel path", cfg: cluster.Config{Virtualization: true}, kernel: "/tmp/Image"},
		{name: "gpu cluster", cfg: cluster.Config{Virtualization: true, GPUWorkers: 1}},
		{name: "virtualization off", cfg: cluster.Config{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := virtualizationKernelWarning(tc.cfg, tc.kernel)
			if got := msg != ""; got != tc.warn {
				t.Fatalf("warning = %q, want warning %v", msg, tc.warn)
			}
			if tc.warn && !strings.Contains(msg, "--kernel full") {
				t.Fatalf("warning %q does not name --kernel full", msg)
			}
		})
	}
}

func TestCreateClusterChecksNestedHostBeforeKernelResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		gpuWorkers int
		config     string
		flag       string
		wantProbe  bool
	}{
		{name: "ordinary flag", flag: "true", wantProbe: true},
		{name: "GPU flag", gpuWorkers: 1, flag: "true", wantProbe: true},
		{name: "config file", config: "virtualization: true\n", wantProbe: true},
		{name: "explicit false overrides config", config: "virtualization: true\n", flag: "false"},
		{name: "default disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldCfg, oldConfigFile := createCfg, createConfigFile
			oldKernel, oldIPFamily, oldDistro := createKernel, createIPFamily, createDistro
			oldCheck := checkNestedVirtualization
			t.Cleanup(func() {
				createCfg, createConfigFile = oldCfg, oldConfigFile
				createKernel, createIPFamily, createDistro = oldKernel, oldIPFamily, oldDistro
				checkNestedVirtualization = oldCheck
			})
			dir := t.TempDir()
			createCfg = cluster.Config{Name: "dev", GPUWorkers: tc.gpuWorkers, WaitTimeout: time.Minute}
			createDistro, createIPFamily = "kubeadm", "ipv4"
			createConfigFile = ""
			// A nonexistent kernel proves a rejected host is checked before
			// kernel resolution can download or reach the runtime.
			createKernel = filepath.Join(dir, "missing-kernel")
			if tc.gpuWorkers > 0 {
				createKernel = ""
			}
			if tc.config != "" {
				createConfigFile = filepath.Join(dir, "cluster.yaml")
				if err := os.WriteFile(createConfigFile, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := &cobra.Command{}
			command.Flags().BoolVar(&createCfg.Virtualization, "virtualization", false, "")
			if tc.flag != "" {
				if err := command.ParseFlags([]string{"--virtualization=" + tc.flag}); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			unsupported := errors.New("nested host capability is unavailable")
			checkNestedVirtualization = func() error { calls++; return unsupported }
			err := createClusterCmd.RunE(command, nil)
			if tc.wantProbe {
				if calls != 1 || !errors.Is(err, unsupported) {
					t.Fatalf("RunE = %v, host probe calls = %d, want rejection before kernel resolution", err, calls)
				}
			} else if calls != 0 || err == nil || !strings.Contains(err.Error(), "kernel file") {
				t.Fatalf("RunE = %v, host probe calls = %d, want kernel resolution without a host check", err, calls)
			}
		})
	}
}

func TestCreateClusterDryRun(t *testing.T) {
	for _, tc := range []struct {
		name, config, distro, version, kernel string
		cfg                                   cluster.Config
		want                                  []string
		wantErr                               string
	}{
		{
			name: "kubeadm selects pin and IPv6 kernel without resolving it", distro: "kubeadm",
			config: "name: yaml-name\nworkers: 3\nipFamily: dual\n",
			want:   []string{"Name: yaml-name", "Backend: apple/container", "Node image: docker.io/kindest/node:", "@sha256:", "3 workers", "IP family: dual", "Kernel: full"},
		},
		{
			name: "k3s config pin and CLI precedence", distro: "kubeadm",
			config: "name: yaml-name\ndistro: k3s\nworkers: 3\nk8sVersion: '1.36'\n",
			want:   []string{"Name: cli-name", "Distro: k3s", "Node image: docker.io/rancher/k3s:v1.36.", "@sha256:", "3 workers", "CNI: kindnet"},
		},
		{
			name: "custom artifact stays unresolved", distro: "kubeadm", version: "1.32", kernel: "/not/a/kernel",
			cfg:  cluster.Config{Image: "localhost:5555/lab/custom:fixture", Virtualization: true},
			want: []string{"Kubernetes: not inferred from image", "Node image: localhost:5555/lab/custom:fixture", "Kernel: /not/a/kernel"},
		},
		{
			name: "GPU k3s distinguishes boot disk from node image", distro: "k3s",
			cfg:  cluster.Config{GPUWorkers: 1, GPUDriver: "device-plugin", GPUImage: "/not/a/disk.raw"},
			want: []string{"Backend: krunkit", "GPU boot disk: /not/a/disk.raw", "1 GPU workers", "CNI: bundled flannel", "Kernel: from GPU boot disk"},
		},
		{
			name: "unknown minor fails before checking kernel", distro: "kubeadm", version: "999.999", kernel: "/not/a/kernel",
			wantErr: "unsupported Kubernetes version",
		},
		{
			name: "k3s IPv6-only fails before auto-selected kernel", distro: "k3s", config: "ipFamily: ipv6\n",
			wantErr: "--ip-family ipv6 is not supported on --distro k3s",
		},
		{
			name: "dual stack IPv4-only flannel fails before auto-selected kernel", distro: "kubeadm",
			config:  "ipFamily: dual\ncni: flannel\n",
			wantErr: "does not support --cni flannel",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldCfg, oldConfigFile := createCfg, createConfigFile
			oldKernel, oldIPFamily, oldDistro, oldVersion, oldDryRun := createKernel, createIPFamily, createDistro, k8sVersion, createDryRun
			oldVirtualization := checkNestedVirtualization
			t.Cleanup(func() {
				createCfg, createConfigFile = oldCfg, oldConfigFile
				createKernel, createIPFamily, createDistro, k8sVersion, createDryRun = oldKernel, oldIPFamily, oldDistro, oldVersion, oldDryRun
				checkNestedVirtualization = oldVirtualization
			})
			checkNestedVirtualization = func() error {
				t.Fatal("dry run checked host virtualization")
				return nil
			}
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("PATH", dir)
			createCfg = tc.cfg
			createCfg.Name, createCfg.WaitTimeout = "dev", time.Minute
			createConfigFile = ""
			createDistro, k8sVersion = tc.distro, tc.version
			createKernel, createIPFamily, createDryRun = tc.kernel, "ipv4", true
			if tc.config != "" {
				createConfigFile = filepath.Join(t.TempDir(), "cluster.yaml")
				if err := os.WriteFile(createConfigFile, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			cmd.Flags().StringVar(&createCfg.Name, "name", "dev", "")
			if tc.name == "k3s config pin and CLI precedence" {
				if err := cmd.ParseFlags([]string{"--name", "cli-name"}); err != nil {
					t.Fatal(err)
				}
			}
			err := createClusterCmd.RunE(cmd, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("dry run error = %v, want %q", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range append(tc.want, "Host compatibility and artifact availability have not been checked.") {
					if !strings.Contains(out.String(), want) {
						t.Errorf("plan missing %q:\n%s", want, &out)
					}
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("dry run modified host/cache files: %v, %v", entries, err)
			}
		})
	}
}
