package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestKubeconfigCrossProcessUpdates(t *testing.T) {
	const modeEnv = "KIAC_TEST_KUBECONFIG_PROCESS"
	if mode := os.Getenv(modeEnv); mode != "" {
		if mode == "probe" {
			// A nonblocking probe from another PID is a deterministic check
			// that the transaction, not just its final rename, owns the lock.
			f, err := os.OpenFile(os.Getenv("KUBECONFIG")+".kiac.lock", os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Fatalf("lock not held across update: %v", err)
			}
			return
		}
		// Parent holds a shared start gate until every process is running.
		ready := os.NewFile(3, "ready")
		if _, err := ready.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		ready.Close()
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		if _, err := mergeKubeconfig("new-"+mode, sampleAdminConf, "192.168.64.2"); err != nil {
			t.Fatal(err)
		}
		if err := removeKubeconfig("old-" + mode); err != nil {
			t.Fatal(err)
		}
		return
	}

	dir := t.TempDir()
	path, alias := filepath.Join(dir, "config"), filepath.Join(dir, "alias")
	t.Setenv("KUBECONFIG", path)
	if err := os.Symlink("config", alias); err != nil {
		t.Fatal(err)
	}
	original := []byte(sampleAdminConf)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	child := func(mode, config string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKubeconfigCrossProcessUpdates$")
		cmd.Env = append(os.Environ(), modeEnv+"="+mode, "KUBECONFIG="+config)
		return cmd
	}
	// Stop inside the mutation, after read but before replacement, and probe
	// the lock through the real file while the writer uses the symlink.
	t.Setenv("KUBECONFIG", alias)
	if _, err := updateKubeconfig(true, func(map[string]any) {
		if out, err := child("probe", path).CombinedOutput(); err != nil {
			t.Errorf("lock probe: %v: %s", err, out)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	const n = 6
	for i := range n {
		if _, err := mergeKubeconfig(fmt.Sprintf("old-%d", i), sampleAdminConf, "192.168.64.2"); err != nil {
			t.Fatal(err)
		}
	}
	gateR, gateW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gateR.Close()
	defer gateW.Close()
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyR.Close()
	defer readyW.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := readyR.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	var children []*exec.Cmd
	var logs [n]bytes.Buffer
	for i := range n {
		config := path
		if i%2 == 0 {
			config = alias
		}
		cmd := child(fmt.Sprint(i), config)
		cmd.Stdin, cmd.ExtraFiles = gateR, []*os.File{readyW}
		cmd.Stdout, cmd.Stderr = &logs[i], &logs[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, cmd)
	}
	readyW.Close()
	_, readyErr := io.ReadFull(readyR, make([]byte, n))
	gateW.Close() // release every child even if the barrier failed
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child %d: %v: %s", i, err, logs[i].String())
		}
	}
	if readyErr != nil {
		t.Fatal(readyErr)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"clusters", "contexts", "users"} {
		names := map[string]int{}
		for _, item := range listOf(cfg[section]) {
			names[nameOf(item)]++
		}
		if len(names) != n+1 { // includes one unrelated original entry
			t.Errorf("%s: %v", section, names)
		}
		for i := range n {
			if names[fmt.Sprintf("kiac-new-%d", i)] != 1 || names[fmt.Sprintf("kiac-old-%d", i)] != 0 {
				t.Errorf("lost update in %s: %v", section, names)
			}
		}
	}
	if cur, _ := cfg["current-context"].(string); !strings.HasPrefix(cur, "kiac-new-") {
		t.Errorf("wrong current context: %q", cur)
	}
	if got, err := os.ReadFile(alias + ".kiac.bak"); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("original backup at configured path changed: %v", err)
	}
	if got, err := os.Readlink(alias); err != nil || got != "config" {
		t.Fatalf("symlink replaced: %q, %v", got, err)
	}
}

func TestKubeconfigAtomicPrivateReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	t.Setenv("KUBECONFIG", path)
	if err := os.WriteFile(path, []byte(sampleAdminConf), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := mergeKubeconfig("new", sampleAdminConf, "192.168.64.2"); err != nil {
		t.Fatal(err)
	}
	// An existing reader continues to see the complete, original file.
	if got, err := io.ReadAll(first); err != nil || string(got) != sampleAdminConf {
		t.Fatalf("merge modified old inode in place: %v", err)
	}
	for _, filename := range []string{path, path + ".kiac.bak"} {
		info, err := os.Stat(filename)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file not private: %s: %v (%v)", filename, info, err)
		}
	}
	second, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := removeKubeconfig("new"); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(second); err != nil || !strings.Contains(string(got), "name: kiac-new") {
		t.Fatalf("remove modified old inode in place: %v", err)
	}
}

func TestKubeconfigDoesNotSplitHardLinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	t.Setenv("KUBECONFIG", path)
	if err := os.WriteFile(path, []byte(sampleAdminConf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	if _, err := mergeKubeconfig("new", sampleAdminConf, "192.168.64.2"); err == nil || !strings.Contains(err.Error(), "multiple hard links") {
		t.Fatalf("expected useful hard link error: %v", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != sampleAdminConf {
		t.Fatalf("hard link changed: %v", err)
	}
}

func TestKubeconfigErrorsDoNotReplaceFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	t.Setenv("KUBECONFIG", path)
	if err := os.WriteFile(path, []byte("broken: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mergeKubeconfig("new", sampleAdminConf, "192.168.64.2"); err == nil {
		t.Fatal("merge accepted invalid YAML")
	}
	if err := removeKubeconfig("new"); err == nil {
		t.Fatal("delete accepted invalid YAML")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "broken: [" {
		t.Fatalf("failed update changed source: %q, %v", got, err)
	}
	if _, err := os.Stat(path + ".kiac.bak"); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup: %v", err)
	}
	t.Setenv("KUBECONFIG", filepath.Join(dir, "missing", "config"))
	if err := removeKubeconfig("new"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("delete created state for a missing file: %v", err)
	}
}
