package cluster

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/saiyam1814/kiac/pkg/runtime"
)

// Use an in-memory inventory. No host container service or live kubeconfig is involved.
type inventoryTestRuntime struct {
	runtime.HostRuntime
	rows        []runtime.Info
	listErr     error
	prefix      string
	removeCalls int
	removed     []string
}

func (r *inventoryTestRuntime) List(prefix string) ([]runtime.Info, error) {
	r.prefix = prefix
	return r.rows, r.listErr
}

func (r *inventoryTestRuntime) Remove(names ...string) error {
	r.removeCalls++
	r.removed = append(r.removed, names...)
	return nil
}

func TestNodesResolveExactClusterMembership(t *testing.T) {
	owned := []runtime.Info{
		{Name: ControlPlane("lab"), Status: "running"},
		{Name: worker("lab", 2), Status: "stopped"},
		{Name: gpuWorker("lab", 1), Status: "running"},
	}
	siblingControlPlane := runtime.Info{Name: ControlPlane("lab-blue")}
	siblingWorker := runtime.Info{Name: worker("lab-blue", 1)}
	nestedWorker := runtime.Info{Name: worker("lab-worker-2", 1)}
	nestedGPU := runtime.Info{Name: gpuWorker("lab-gpu-1", 2)}
	rt := &inventoryTestRuntime{rows: []runtime.Info{
		siblingControlPlane, siblingWorker,
		owned[0], nestedWorker, owned[1],
		{Name: "kiac-lab-worker-01"}, {Name: "kiac-lab-cache"},
		owned[2], nestedGPU,
	}}
	for _, tc := range []struct {
		name string
		want []runtime.Info
	}{
		{"lab", owned},
		{"lab-blue", []runtime.Info{siblingControlPlane, siblingWorker}},
		{"lab-worker-2", []runtime.Info{nestedWorker}},
		{"lab-gpu-1", []runtime.Info{nestedGPU}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&Manager{rt: rt}).Nodes(tc.name)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Nodes returned %v, want %v in runtime order; error: %v", got, tc.want, err)
			}
			if rt.prefix != prefix(tc.name) {
				t.Fatalf("runtime query = %q, want %q", rt.prefix, prefix(tc.name))
			}
		})
	}
}

func TestDeleteAndCleanupTargetOnlyMembers(t *testing.T) {
	// Keep fixture kubeconfig local to the test; Remove only logs names.
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "config"))
	for _, tc := range []struct {
		label string
		call  func(*Manager) error
	}{
		{"delete", func(m *Manager) error { return m.Delete("lab") }},
		{"failed-create cleanup", func(m *Manager) error { m.cleanupOnFailure("lab"); return nil }},
	} {
		t.Run(tc.label, func(t *testing.T) {
			rt := &inventoryTestRuntime{rows: []runtime.Info{
				{Name: worker("lab-blue", 1)}, {Name: worker("lab", 1)}, {Name: "kiac-lab-helper"},
			}}
			if err := tc.call(&Manager{rt: rt}); err != nil {
				t.Fatal(err)
			}
			if want := []string{worker("lab", 1)}; rt.removeCalls != 1 || !reflect.DeepEqual(rt.removed, want) {
				t.Fatalf("Remove ran %d times with %v, want one call with %v", rt.removeCalls, rt.removed, want)
			}
		})
	}
}

func TestNodesPropagateInventoryFailure(t *testing.T) {
	failure := errors.New("inventory unavailable")
	rt := &inventoryTestRuntime{rows: []runtime.Info{{Name: ControlPlane("lab")}}, listErr: failure}
	nodes, err := (&Manager{rt: rt}).Nodes("lab")
	if !errors.Is(err, failure) || len(nodes) != 0 {
		t.Fatalf("got %v, %v; want only the inventory error", nodes, err)
	}
}

func TestOverlappingClusterDoesNotCountAsAnExistingTarget(t *testing.T) {
	// If a regression makes Delete get past inventory, it must still only
	// have access to a disposable kubeconfig, never the developer's config.
	path := filepath.Join(t.TempDir(), "config")
	t.Setenv("KUBECONFIG", path)
	const original = "apiVersion: v1\nkind: Config\ncurrent-context: kiac-lab\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := &inventoryTestRuntime{rows: []runtime.Info{{Name: ControlPlane("lab-blue")}}}
	m := &Manager{rt: rt}
	if err := m.Delete("lab"); err == nil || err.Error() != `no cluster named "lab" found` {
		t.Errorf("Delete error = %v, want missing-cluster error", err)
	}
	if rt.removeCalls != 0 {
		t.Errorf("Delete called Remove %d times with %v, want zero calls", rt.removeCalls, rt.removed)
	}
	rt.removeCalls, rt.removed = 0, nil
	m.cleanupOnFailure("lab")
	if rt.removeCalls != 0 {
		t.Errorf("cleanup called Remove %d times with %v, want zero calls", rt.removeCalls, rt.removed)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != original {
		t.Errorf("fixture kubeconfig changed to %q (read error: %v)", got, err)
	}
}
