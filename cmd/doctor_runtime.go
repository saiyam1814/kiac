package cmd

import (
	"errors"
	"fmt"

	"github.com/saiyam1814/kiac/pkg/runtime"
	"github.com/spf13/cobra"
)

func init() {
	doctorCmd.AddCommand(&cobra.Command{
		Use:   "runtime",
		Short: "Compare the Apple container CLI and running API server versions (read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			versions, err := runtime.New().ServiceVersions(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Apple container CLI: %s\nRunning API server: %s\n", versions.Client, versions.Server)
			if versions.Client != versions.Server {
				return errors.New("Apple runtime versions differ; finish the runtime upgrade before using ordinary clusters (nothing was restarted)")
			}
			if err := runtime.ValidateNodeRuntimeVersion(versions.Server); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Versions match and meet Kiac's minimum for ordinary nodes. No cluster was tested.")
			return nil
		},
	})
}
