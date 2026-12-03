package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorRuntime(t *testing.T) {
	dir := t.TempDir()
	s := `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
test "$*" = 'system status --format json' || exit 1
printf '%s\n' "$STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "container"), []byte(s), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	calls := filepath.Join(dir, "calls")
	t.Setenv("CALLS", calls)
	cmd, rest, err := rootCmd.Find([]string{"doctor", "runtime"})
	if err != nil || len(rest) != 0 || cmd.CommandPath() != "kiac doctor runtime" {
		t.Fatalf("command not registered: %v %v", rest, err)
	}
	oldCtx := cmd.Context()
	cmd.SetContext(context.Background())
	t.Cleanup(func() { cmd.SetContext(oldCtx); cmd.SetOut(nil) })
	for _, tc := range []struct {
		cli, server, text string
		ok                bool
	}{
		{"1.7.1", "1.7.1", "No cluster was tested", true},
		{"1.6.0", "1.6.0", "No cluster was tested", true},
		{"1.7.1", "1.6.1", "versions differ", false},
		{"1.4.1", "1.4.1", "upgrade", false},
	} {
		t.Run(tc.cli+"-"+tc.server, func(t *testing.T) {
			var out bytes.Buffer
			cmd.SetOut(&out)
			t.Setenv("STATUS", fmt.Sprintf(`{"status":"running","client":{"appName":"container","version":%q},"server":{"appName":"container-apiserver","version":%q},"paths":{"home":"DO-NOT-PRINT"}}`, tc.cli, tc.server))
			err := cmd.RunE(cmd, nil)
			all := out.String() + fmt.Sprint(err)
			if (err == nil) != tc.ok || !strings.Contains(all, "CLI: "+tc.cli) || !strings.Contains(all, "server: "+tc.server) || !strings.Contains(all, tc.text) || strings.Contains(all, "DO-NOT-PRINT") {
				t.Fatalf("unexpected output: %s", all)
			}
		})
	}
	log, err := os.ReadFile(calls)
	if err != nil || string(log) != strings.Repeat("system status --format json\n", 4) {
		t.Fatalf("unexpected calls: %q, %v", log, err)
	}
}
