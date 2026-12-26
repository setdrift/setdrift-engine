// works with snapshot files, printing a protobuf snapshot as readable json, scanning for credentials, and taking one without an export

package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// newSnapshotCmd builds the snapshot command with its json, scan and take subcommands, main.go adds it to the command tree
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
	// adding the take subcommand, its defined in snapshottake.go
	cmd.AddCommand(newSnapshotTakeCmd())
	return cmd
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
