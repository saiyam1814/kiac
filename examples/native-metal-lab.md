# Native Metal inference across a broker restart

On an Apple silicon Mac with macOS 26+, run a real inference request from a
Kubernetes Pod, restart the Mac service, then run the same request from the
same Pod and ResourceClaim. This is native Metal **on the host**, not a
Metal device inside a Linux VM. It does not test host sleep or VM recovery.

Bring a local GGUF model that fits in your Mac's available memory, a
Metal-enabled `llama-server` on PATH, Xcode command-line tools, Python 3.8+,
`kubectl`, a working Apple `container` service and Kiac v0.13.0+.
Use the script and its sibling `gpu-native-inference.yaml` from the **same
checkout**. The script does not download models or install software; cluster
creation and the digest-pinned Pod image may require network access.

```sh
python3 examples/native-metal-lab.py --model /absolute/path/to/model.gguf
```

The lab creates a disposable K3s control plane and worker (two CPUs/2G each),
with a random name and a private kubeconfig. It binds its own broker to the
worker's private VM gateway on an ephemeral port. It uses the bundled
non-root example's exact probe and pinned container image; the container
stays up so the probe can run twice. Each pass requires 65,536 correct Metal
results and a nonempty inference response of at most 16 tokens. The check
restarts **only the broker it launched**, on the same address and port with
the same private state, and waits for the driver's lease recovery. A pass
requires unchanged Pod **and** ResourceClaim UIDs. It does not claim to
test rejection of an old token or GPU performance.

On success it deletes the Pod and claim, uninstalls the DRA driver while the
broker can still revoke leases, removes the disposable VMs, stops its own
broker, and removes the private files. Kiac/container image caches can remain.
If cleanup fails it stops its broker, preserves the private lab state, and prints
commands scoped to the run. Do not share that directory: it can hold a CA
private key, an admin token and a kubeconfig. Follow the printed recovery
steps, stopping any manually restored broker before removing the directory.

To test the orchestration without a Mac or model:

```sh
python3 test/e2e/native-metal-lab-test.py
```

The mock test does not exercise Metal, DRA, a live kubelet, or the network.
