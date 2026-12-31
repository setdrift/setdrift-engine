// works with snapshot files, for now that means printing a protobuf snapshot as readable json

package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/internal/untrusted"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// newSnapshotCmd builds the snapshot command and its json subcommand, which prints a protobuf snapshot as readable json, main.go adds it to the command tree
func newSnapshotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Work with snapshot files",
	}
	// adding the json subcommand
	cmd.AddCommand(&cobra.Command{
		Use:   "json <snapshot-file>",
		Short: "Print a protobuf snapshot (.pb or the agent's .pb.zst) as readable JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// reading the snapshot file that was given
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			// invoking snapshot.Parse to decode the protobuf, or the agent's .pb.zst, its defined in pkg/snapshot/snapshot.go
			s, err := snapshot.Parse(b)
			if err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			// invoking checkSignature to check its hashes and the .sig beside it, notes go to stderr so stdout stays JSON, its defined in signature.go
			if err := checkSignature(cmd.ErrOrStderr(), args[0], b, s); err != nil {
				return err
			}
			// invoking redactFile to put every value in it through the redactor, as an older version or anyone may have written it, its defined in internal/untrusted/untrusted.go
			if err := untrusted.Snapshot(cmd.Context(), s); err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			// invoking snapshot.MarshalInspectJSON to turn it into the readable json, its defined in pkg/snapshot/snapshot.go
			out, err := snapshot.MarshalInspectJSON(s)
			if err != nil {
				return err
			}
			// writing the json to stdout
			_, err = cmd.OutOrStdout().Write(out)
			return err
		},
	})
	// adding the scan subcommand, its defined in snapshotscan.go
	cmd.AddCommand(newSnapshotScanCmd())
	return cmd
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
