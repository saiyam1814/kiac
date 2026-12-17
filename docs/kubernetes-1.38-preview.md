# Try Kubernetes 1.38 on KIAC

This is an opt-in kubeadm preview for Apple silicon. Kubernetes 1.38 is
stable upstream, but kind v0.33.0 does not ship a prebuilt 1.38 node image.
Build one from the upstream release tarball. KIAC's default images stay
unchanged, and this procedure does not upgrade or reuse an existing cluster.
It does not apply to K3s or GPU-backed VMs.

Use an Apple silicon Mac with a running Apple Container service, a separate
running ARM64 Docker engine, kind v0.33.0, Skopeo, and kubectl v1.38.0.
Use a KIAC build that includes `--local-image`. Confirm Docker is targeting
your intended local ARM64 engine before building.

```bash
scratch=$(mktemp -d "${TMPDIR:-/tmp}/kiac138.XXXXXX")
image=localhost/kiac-node:v1.38.0
kind build node-image --type release --image "$image" v1.38.0
docker image inspect "$image" --format '{{.Os}}/{{.Architecture}}'
```

Continue only if the image reports `linux/arm64`. Export it as an OCI archive
and load it into Apple Container. This does not push to a registry.

```bash
skopeo copy "docker-daemon:$image" "oci-archive:$scratch/node.tar:$image"
container image load --input "$scratch/node.tar"
container image list --quiet
```

If the loaded name differs, set `image` to the exact name shown by Apple Container. Choose a fresh
cluster name and use the dedicated kubeconfig for create, verification, and
cleanup:

```bash
export KUBECONFIG="$scratch/kubeconfig"
name="preview-138-$(basename "$scratch" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
kiac create cluster --name "$name" --distro kubeadm --workers 1 \
  --image "$image" --local-image
kubectl --context "kiac-$name" version
kubectl --context "kiac-$name" get nodes -o wide
```

Check that the server and the two Ready nodes report v1.38.0 before running
a 1.38 demo. For a quick Pod-level resources example, give two containers
a shared Pod CPU and memory budget:

```bash
kubectl --context "kiac-$name" apply -f - <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: shared-budget
spec:
  resources:
    requests:
      cpu: 100m
      memory: 64Mi
    limits:
      cpu: 250m
      memory: 128Mi
  containers:
    - name: first
      image: busybox:1.37.0
      command: ["sleep", "3600"]
    - name: second
      image: busybox:1.37.0
      command: ["sleep", "3600"]
YAML
kubectl --context "kiac-$name" wait --for=condition=Ready pod/shared-budget --timeout=120s
kubectl --context "kiac-$name" get pod shared-budget -o jsonpath='{.spec.resources}{"\n"}'
```

This checks that the API accepted the budget and the Pod is Ready; it does
not measure enforcement under load. `kuberc` aliases and defaults are a
kubectl feature, so use an explicit v1.38 client for that demonstration.
After the lab:

```bash
kiac delete cluster --name "$name"
```

See [kind's release-tarball build documentation](https://kind.sigs.k8s.io/docs/user/quick-start/#building-images)
and the [Kubernetes v1.38.0 release](https://github.com/kubernetes/kubernetes/releases/tag/v1.38.0).
