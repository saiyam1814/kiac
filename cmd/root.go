// Package cmd wires the kiac CLI. Commands stay thin; orchestration lives
// in pkg/cluster.
package cmd

import (
	"runtime/debug"

	"github.com/saiyam1814/kiac/pkg/ui"
	"github.com/spf13/cobra"
)

// Version is set by release builds via -ldflags. An un-stamped Go install
// uses the module version embedded by the Go toolchain instead.
var Version string

func versionFromBuildInfo(info *debug.BuildInfo) string {
	if info != nil && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

var rootCmd = &cobra.Command{
	Use:   "kiac",
	Short: "Kubernetes in Apple Containers",
	Long: `kiac runs Kubernetes clusters where every node is its own lightweight
virtual machine on Apple silicon. Ordinary clusters use Apple's open-source
container runtime; opt-in GPU clusters use krunkit to expose the Apple GPU
through virtio-gpu and Venus.

Think kind, but each node boots in its own lightweight VM with hardware-grade
isolation, direct node networking from your Mac, and metrics-server
working out of the box.`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

// Execute runs the CLI.
func Execute() error {
	err := rootCmd.Execute()
	if err != nil {
		_ = ui.Fail(err)
	}
	return err
}

func init() {
	if Version == "" {
		info, _ := debug.ReadBuildInfo()
		Version = versionFromBuildInfo(info)
	}
	rootCmd.AddCommand(createCmd, deleteCmd, getCmd, loadCmd, doctorCmd, gpuCmd, verifyCmd, supportCmd, versionCmd)
}
