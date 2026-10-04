package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestCalicoManifestsAreUpstreamVerbatim(t *testing.T) {
	// sha256 of raw.githubusercontent.com/projectcalico/calico/v3.32.2/manifests/<file>.
	want := map[string]string{
		"operator-crds.yaml":    "cb46786692404fb7955c6d31329c667d0dd8f1ff4821dc7869d0156c93d3a859",
		"tigera-operator.yaml":  "4e372754e4e1c3a61cf7c0ceb9bc9fff2f78aa6575dcadcb5ea4e716bb00dffa",
		"custom-resources.yaml": "4fb598a7fce1ad1f8bbfb9004f5efcdb835082e92e06323cb7b8ce60260ed891",
	}
	got := map[string]string{
		"operator-crds.yaml":    calicoCRDsManifest,
		"tigera-operator.yaml":  calicoOperatorManifest,
		"custom-resources.yaml": calicoCustomResourcesManifest,
	}
	for name, body := range got {
		sum := sha256.Sum256([]byte(body))
		if hex.EncodeToString(sum[:]) != want[name] {
			t.Errorf("assets/calico/%s sha256 = %x, want upstream %s %s", name, sum, CalicoVersion, want[name])
		}
	}
	if CalicoVersion != "v3.32.2" {
		t.Fatalf("CalicoVersion = %s; refresh the pinned hashes with the manifests", CalicoVersion)
	}
}

func TestCalicoCustomResources(t *testing.T) {
	got, err := calicoCustomResources(calicoCustomResourcesManifest, "10.244.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	want := `apiVersion: operator.tigera.io/v1
kind: Installation
metadata:
  name: default
spec:
  calicoNetwork:
    bgp: Disabled
    ipPools:
      - name: default-ipv4-ippool
        blockSize: 26
        cidr: 10.244.0.0/16
        encapsulation: VXLAN
        natOutgoing: Enabled
        nodeSelector: all()

---
# This section configures the Calico API server.
# For more information, see: https://docs.tigera.io/calico/latest/reference/installation/api#operator.tigera.io/v1.APIServer
apiVersion: operator.tigera.io/v1
kind: APIServer
metadata:
  name: default
spec: {}

---
# Configures the Calico Goldmane flow aggregator.
apiVersion: operator.tigera.io/v1
kind: Goldmane
metadata:
  name: default

---
# Configures the Calico Whisker observability UI.
apiVersion: operator.tigera.io/v1
kind: Whisker
metadata:
  name: default
`
	if got != want {
		t.Fatalf("calicoCustomResources =\n%s\nwant\n%s", got, want)
	}
}

func TestCalicoCustomResourcesNeedsExactlyOneInstallation(t *testing.T) {
	installation := "apiVersion: operator.tigera.io/v1\nkind: Installation\nmetadata:\n  name: default\n"
	apiServer := "apiVersion: operator.tigera.io/v1\nkind: APIServer\nmetadata:\n  name: default\n"
	for _, tc := range []struct {
		upstream string
		want     string
	}{
		{apiServer, "embedded calico custom-resources.yaml v3.32.2 has 0 Installation documents, want 1; the manifest changed shape and needs review"},
		{installation + "---\n" + installation, "embedded calico custom-resources.yaml v3.32.2 has 2 Installation documents, want 1; the manifest changed shape and needs review"},
	} {
		if _, err := calicoCustomResources(tc.upstream, "10.244.0.0/16"); err == nil || err.Error() != tc.want {
			t.Errorf("calicoCustomResources(%q) err = %v, want %q", tc.upstream, err, tc.want)
		}
	}
}
