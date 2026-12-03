package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const releaseStatus = `{"client":{"version":"1.7.1","appName":"container"},"status":"running","server":{"version":"1.7.1","appName":"container-apiserver"},"paths":{"appRoot":"/private/DO-NOT-PRINT"},"resources":{"containersTotal":42}}`

func TestParseServiceVersions(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        ServiceVersions
	}{
		{"released", releaseStatus, ServiceVersions{"1.7.1", "1.7.1"}},
		{"older schema sample", strings.ReplaceAll(releaseStatus, "1.7.1", "1.6.1"), ServiceVersions{"1.6.1", "1.6.1"}},
		{"skew stays visible", strings.Replace(releaseStatus, "1.7.1", "1.7.1+review", 1), ServiceVersions{"1.7.1+review", "1.7.1"}},
		{"future semantic version", strings.ReplaceAll(releaseStatus, "1.7.1", "2.1.3-rc.1"), ServiceVersions{"2.1.3-rc.1", "2.1.3-rc.1"}},
		{"unknown schema", `{"client":"DO-NOT-PRINT"}`, ServiceVersions{}},
		{"status missing", strings.Replace(releaseStatus, `"status":"running"`, `"other":"running"`, 1), ServiceVersions{}},
		{"stopped", `{"status":"unregistered"}`, ServiceVersions{}},
		{"missing server", `{"status":"running","client":{"version":"1.7.1","appName":"container"}}`, ServiceVersions{}},
		{"wrong identity", strings.Replace(releaseStatus, "container-apiserver", "DO-NOT-PRINT", 1), ServiceVersions{}},
		{"no arbitrary output", strings.Replace(releaseStatus, "1.7.1", "DO-NOT-PRINT", 1), ServiceVersions{}},
		{"multiple documents", releaseStatus + "{}", ServiceVersions{}},
		{"too large", releaseStatus + strings.Repeat(" ", privateOutputLimit), ServiceVersions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseServiceVersions([]byte(tc.input))
			if got != tc.want || (err == nil) != (tc.want.Client != "") {
				t.Fatalf("got %+v, %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "DO-NOT-PRINT") {
				t.Fatal("exposed untrusted fields")
			}
		})
	}
}

func TestServiceVersionsReadOnlyFailures(t *testing.T) {
	d := t.TempDir()
	cmd := filepath.Join(d, "container")
	calls := filepath.Join(d, "calls")
	t.Setenv("KIAC_CALLS", calls)
	t.Setenv("TEST_STATUS", releaseStatus)
	s := `#!/bin/sh
printf '%s\n' "$*" >> "$KIAC_CALLS"
test "$*" = 'system status --format json' || exit 2
printf 'DO-NOT-PRINT stderr\n' >&2
case "$KIAC_CASE" in fail) exit 1;; wait) exec /bin/sleep 5;; huge) while printf '%s\n' "$TEST_STATUS"; do :; done;; esac
printf '%s\n' "$TEST_STATUS"
`
	if err := os.WriteFile(cmd, []byte(s), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ok", "fail", "huge", "wait"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KIAC_CASE", name)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if name == "wait" {
				var c context.CancelFunc
				ctx, c = context.WithTimeout(ctx, 100*time.Millisecond)
				defer c()
			}
			got, err := (&Client{Bin: cmd}).ServiceVersions(ctx)
			if (err == nil) != (name == "ok") || (err == nil && got.Client != "1.7.1") {
				t.Fatalf("got %+v, %v", got, err)
			}
			if name == "huge" && !errors.Is(err, errPrivateOutputLimit) || name == "wait" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("wrong bounded failure: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "DO-NOT-PRINT") {
				t.Fatal("stderr leaked")
			}
		})
	}
	got, err := os.ReadFile(calls)
	if err != nil || string(got) != strings.Repeat("system status --format json\n", 4) {
		t.Fatalf("unexpected calls: %q, %v", got, err)
	}
}
