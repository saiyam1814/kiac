package cluster

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// kubeconfigPath returns the file kiac merges contexts into, honoring a
// single-path KUBECONFIG when set.
func kubeconfigPath() (string, error) {
	if env := os.Getenv("KUBECONFIG"); env != "" && !strings.Contains(env, string(os.PathListSeparator)) {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".kube", "config"), nil
}

// rewriteAdminConf renames admin.conf's first cluster/user/context to
// kiac-<name> and points the server at the node's reachable IP.
func rewriteAdminConf(name, adminConf, serverIP string) (cluster0, user0, context map[string]any, err error) {
	entry := "kiac-" + name

	var admin map[string]any
	if err := yaml.Unmarshal([]byte(adminConf), &admin); err != nil {
		return nil, nil, nil, fmt.Errorf("parsing admin.conf: %w", err)
	}

	clusters, _ := admin["clusters"].([]any)
	users, _ := admin["users"].([]any)
	if len(clusters) == 0 || len(users) == 0 {
		return nil, nil, nil, fmt.Errorf("admin.conf missing clusters or users")
	}

	cluster0, _ = clusters[0].(map[string]any)
	clusterBody, _ := cluster0["cluster"].(map[string]any)
	cluster0["name"] = entry
	if clusterBody != nil {
		// net.JoinHostPort brackets an IPv6 literal ([fd00::1]:6443) and
		// leaves IPv4 untouched, so the ipv6-only server URL is valid.
		clusterBody["server"] = "https://" + net.JoinHostPort(serverIP, "6443")
	}

	user0, _ = users[0].(map[string]any)
	user0["name"] = entry

	context = map[string]any{
		"name": entry,
		"context": map[string]any{
			"cluster": entry,
			"user":    entry,
		},
	}
	return cluster0, user0, context, nil
}

// writeTempKubeconfig materializes a standalone kubeconfig for host
// tools (like the cilium installer) that need the cluster before its
// context is merged into ~/.kube/config at the end of Create. The
// caller removes the file.
func writeTempKubeconfig(name, adminConf, serverIP string) (string, error) {
	content, err := standaloneKubeconfig(name, adminConf, serverIP)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "kiac-kubeconfig-*")
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), f.Close()
}

// standaloneKubeconfig renders a self-contained kubeconfig for one
// cluster, e.g. for download from the UI.
func standaloneKubeconfig(name, adminConf, serverIP string) (string, error) {
	cluster0, user0, context, err := rewriteAdminConf(name, adminConf, serverIP)
	if err != nil {
		return "", err
	}
	out, err := yaml.Marshal(map[string]any{
		"apiVersion":      "v1",
		"kind":            "Config",
		"clusters":        []any{cluster0},
		"users":           []any{user0},
		"contexts":        []any{context},
		"current-context": "kiac-" + name,
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// serviceAccountKubeconfig keeps the cluster CA and reachable API server
// from admin.conf but replaces its administrator client certificate with a
// narrowly scoped service-account token used only by the node edge proxy.
func serviceAccountKubeconfig(name, adminConf, serverIP, token string) (string, error) {
	entry := "kiac-" + name + "-edge-proxy"
	cluster0, _, _, err := rewriteAdminConf(name+"-edge-proxy", adminConf, serverIP)
	if err != nil {
		return "", err
	}
	user := map[string]any{
		"name": entry,
		"user": map[string]any{"token": token},
	}
	context := map[string]any{
		"name": entry,
		"context": map[string]any{
			"cluster": entry,
			"user":    entry,
		},
	}
	out, err := yaml.Marshal(map[string]any{
		"apiVersion":      "v1",
		"kind":            "Config",
		"clusters":        []any{cluster0},
		"users":           []any{user},
		"contexts":        []any{context},
		"current-context": entry,
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// mergeKubeconfig rewrites the cluster's admin.conf to use kiac-<name>
// entry names and the node's reachable IP, merges it into the user's
// kubeconfig, and switches current-context. Returns the merged file path.
func mergeKubeconfig(name, adminConf, serverIP string) (string, error) {
	entry := "kiac-" + name
	cluster0, user0, context, err := rewriteAdminConf(name, adminConf, serverIP)
	if err != nil {
		return "", err
	}

	return updateKubeconfig(true, func(dest map[string]any) {
		dest["clusters"] = upsert(listOf(dest["clusters"]), entry, cluster0)
		dest["users"] = upsert(listOf(dest["users"]), entry, user0)
		dest["contexts"] = upsert(listOf(dest["contexts"]), entry, context)
		dest["current-context"] = entry
	})
}

// removeKubeconfig strips the cluster's entries and clears
// current-context if it pointed at the deleted cluster.
func removeKubeconfig(name string) error {
	entry := "kiac-" + name
	_, err := updateKubeconfig(false, func(dest map[string]any) {
		dest["clusters"] = drop(listOf(dest["clusters"]), entry)
		dest["users"] = drop(listOf(dest["users"]), entry)
		dest["contexts"] = drop(listOf(dest["contexts"]), entry)
		if dest["current-context"] == entry {
			dest["current-context"] = ""
		}
	})
	return err
}

// updateKubeconfig serializes cooperating Kiac processes, including operations
// that reach the same file through a symlink. Lock a stable sibling, not the
// kubeconfig inode: publishing a new inode is what keeps readers from seeing a
// partially written file. Never unlink the lock: waiters may still hold it.
func updateKubeconfig(merge bool, edit func(map[string]any)) (string, error) {
	path, err := kubeconfigPath()
	if err != nil {
		return "", err
	}
	if merge {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
	}
	target, err := kubeconfigTarget(path)
	if err != nil {
		if !merge && os.IsNotExist(err) {
			return path, nil
		}
		return "", err
	}
	// A missing file has no entries to remove. No directory, file or lock
	// needs creating in this case; this is ordered before a concurrent create.
	if !merge {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}

	lock, err := os.OpenFile(target+".kiac.lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return "", fmt.Errorf("opening kubeconfig lock: %w", err)
	}
	defer lock.Close() // also releases flock, including on process exit
	if info, err := lock.Stat(); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", fmt.Errorf("kubeconfig lock %s is not a regular file", lock.Name())
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("locking kubeconfig: %w", err)
	}

	// Preserve the permission check of updating an existing config and reject
	// special files rather than blocking or replacing them.
	var raw []byte
	f, err := os.OpenFile(target, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	switch {
	case err == nil:
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("kubeconfig %s is not a regular file", path)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
			return "", fmt.Errorf("kubeconfig %s has multiple hard links; use a single regular file or a symbolic link for atomic updates", path)
		}
		raw, err = io.ReadAll(f)
		if err != nil {
			return "", fmt.Errorf("reading kubeconfig %s: %w", path, err)
		}
	case os.IsNotExist(err):
		if !merge {
			return path, nil
		}
	default:
		return "", fmt.Errorf("opening kubeconfig %s: %w", path, err)
	}
	var dest map[string]any
	if merge {
		dest = map[string]any{"apiVersion": "v1", "kind": "Config"}
	}
	if len(raw) > 0 {
		if err := yaml.Unmarshal(raw, &dest); err != nil {
			return "", fmt.Errorf("parsing kubeconfig %s: %w", path, err)
		}
	}
	if dest == nil {
		if !merge {
			return path, nil
		}
		dest = map[string]any{"apiVersion": "v1", "kind": "Config"}
	}

	edit(dest)
	out, err := yaml.Marshal(dest)
	if err != nil {
		return "", err
	}
	// Preserve the previous backup location, even if the selected path is a
	// symlink. A preexisting backup is never overwritten.
	if merge && len(raw) > 0 {
		backup := path + ".kiac.bak"
		if _, err := os.Lstat(backup); os.IsNotExist(err) {
			if err := publishKubeconfig(backup, raw, os.Link); err != nil && !os.IsExist(err) {
				return "", fmt.Errorf("writing kubeconfig backup: %w", err)
			}
		} else if err != nil {
			return "", err
		}
	}
	if err := publishKubeconfig(target, out, os.Rename); err != nil {
		return "", fmt.Errorf("writing kubeconfig %s: %w", path, err)
	}
	return path, nil
}

// Follow final symlinks (including relative or not-yet-created targets) before
// choosing the lock name and the rename destination. Directory symlinks are
// followed by the filesystem normally.
func kubeconfigTarget(path string) (string, error) {
	for range 40 {
		dir, base := filepath.Split(path) // Split does not clean ".." through a symlink
		if dir == "" {
			dir = "."
		}
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		path = filepath.Join(dir, base)
		next, err := os.Readlink(path)
		if os.IsNotExist(err) || errors.Is(err, syscall.EINVAL) { // missing or not a symlink
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			next = dir + string(os.PathSeparator) + next
		}
		path = next
	}
	return "", fmt.Errorf("resolving kubeconfig %s: %w", path, syscall.ELOOP)
}

func publishKubeconfig(path string, data []byte, publish func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".kiac-kubeconfig-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return publish(f.Name(), path)
}

func listOf(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

func nameOf(item any) string {
	m, ok := item.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["name"].(string)
	return s
}

// upsert replaces the named entry or appends it.
func upsert(list []any, name string, item any) []any {
	for i, existing := range list {
		if nameOf(existing) == name {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func drop(list []any, name string) []any {
	out := make([]any, 0, len(list))
	for _, existing := range list {
		if nameOf(existing) != name {
			out = append(out, existing)
		}
	}
	return out
}
