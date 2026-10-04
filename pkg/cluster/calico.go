package cluster

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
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
