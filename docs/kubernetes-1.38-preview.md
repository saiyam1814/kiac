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
run_id="$(basename "$scratch" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
image="localhost/kiac-node-$run_id:v1.38.0"
docker image ls "$image" --format '{{.Repository}}:{{.Tag}}'
container image list --quiet
```

Do not continue if either listing fails or already shows this exact image
reference. Then build and inspect the fresh image:

```bash
kind build node-image --type release --image "$image" v1.38.0
docker image inspect "$image" --format '{{.Os}}/{{.Architecture}}'
```

Continue only if the image reports `linux/arm64`. Save it using the same
Docker context, then convert the archive for Apple Container. This avoids
assuming that Skopeo and the Docker CLI use the same socket, and does not
push to a registry. Leave room for both archives in the temporary directory.

```bash
docker image save --output "$scratch/node.docker.tar" "$image" &&
  skopeo copy "docker-archive:$scratch/node.docker.tar:$image" "oci-archive:$scratch/node.tar:$image" &&
  container image load --input "$scratch/node.tar" &&
  container image list --quiet
```

Before proceeding, confirm Apple Container lists the image from this run.
If it has a different name, use the reference printed by the successful
import. Use the dedicated kubeconfig for create, verification, and cleanup:

```bash
export KUBECONFIG="$scratch/kubeconfig"
name="preview-138-$run_id"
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
After the lab, delete the cluster with the same temporary kubeconfig. This
does not remove either image copy or the temporary archives; those can be
removed separately after checking their exact references and paths.

```bash
kiac delete cluster --name "$name"
```

See [kind's release-tarball build documentation](https://kind.sigs.k8s.io/docs/user/quick-start/#building-images)
and the [Kubernetes v1.38.0 release](https://github.com/kubernetes/kubernetes/releases/tag/v1.38.0).
