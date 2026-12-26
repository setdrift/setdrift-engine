// the snapshot take command, it reads a cluster or a directory the way export does and writes only the snapshot files, no repository
// a light step before an upgrade or a change, to compare with the cluster after it with setdrift diff

package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// newSnapshotTakeCmd builds snapshot take, it shares export's options and its reading, capture and snapshot writing, so the snapshot is the one export would write
func newSnapshotTakeCmd() *cobra.Command {
	// the export options with no output directory, so the default snapshot directory is snapshots/ here
	o := &exportOptions{}
	cmd := &cobra.Command{
		Use:   "take",
		Short: "Save a snapshot of a cluster, without an export, to compare with it later (read-only)",
		Long: `Take reads a cluster (or a directory of manifests) the way export does and
writes only its snapshot, a .pb and a readable .json, without the Kustomize
repository. It's the same snapshot export saves in snapshots/, normalized and
redacted the same way, so it holds no Secret values.

Take one before an upgrade or a change, then compare it with the cluster
after: setdrift diff <snapshot> <context>.`,
		Example: `  setdrift snapshot take                         # current context, into ./snapshots/
  setdrift snapshot take --context prod -n shop
  setdrift snapshot take --context prod --snapshot ~/snapshots/ --snapshot-json ~/snapshots/
  setdrift diff snapshots/2026-11-16T090000Z-prod.pb prod   # after the upgrade`,
		Args: cobra.NoArgs,
		// invoking take, its defined below
		RunE: func(cmd *cobra.Command, _ []string) error { return take(cmd, o) },
	}
	// registering the flags, the same names and meaning as export's
	f := cmd.Flags()
	f.StringVar(&o.kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	f.StringVar(&o.context, "context", "", "kubeconfig context (default: current context)")
	namespaceFlag(f, &o.namespaces, "limit to these namespaces; skips cluster-scoped resources (repeatable)")
	f.StringVar(&o.fromDir, "from-dir", "", "read manifests from a directory instead of a cluster (not with the cluster flags, e.g. -n)")
	f.StringVar(&o.clusterName, "cluster-name", "", "cluster name the snapshot records (default: derived from the context)")
	f.StringVar(&o.snapshotPath, "snapshot", "", "file or directory for the protobuf snapshot (default: snapshots/<time>-<cluster>.pb)")
	f.StringVar(&o.snapshotJSON, "snapshot-json", "", "file or directory for the snapshot as readable JSON (default: snapshots/<time>-<cluster>.json)")
	f.BoolVar(&o.force, "force", false, "replace a snapshot file that exists")
	f.BoolVar(&o.fullList, "full-list", false, "list every resource in full instead of listing high-volume types metadata-only first")
	// going through the flags about reading a cluster, none of them means anything for a directory, checkFlags in flagrules.go enforces it
	for _, name := range []string{"kubeconfig", "context", "namespace", "full-list"} {
		cannotUseWith(f, "applies to reading a cluster", name, "from-dir")
	}
	return cmd
}

// take checks the flags, reads the source and writes its snapshot files, then says how to compare them with the cluster later
func take(cmd *cobra.Command, o *exportOptions) error {
	// invoking checkExportFolders to refuse a translation or a platform set as --from-dir, its defined in folders.go
	if err := checkExportFolders("", o.fromDir); err != nil {
		return err
	}
	// invoking open to connect to the cluster or the directory, its defined in export.go
	src, err := o.open(cmd)
	if err != nil {
		return err
	}
	// now is the clock export stamps snapshots with, its defined in export.go
	at := now().UTC()
	// invoking snapshotPaths to work out the files before the read, so a bad path fails at once, its defined in export.go
	pb, js, err := o.snapshotPaths(cmd, src.cluster.Name, at)
	if err != nil {
		return err
	}
	// invoking capture to read the source into a snapshot with the settings export uses by default, its defined in export.go
	snap, err := capture(cmd.Context(), src, o.settings(), at)
	if err != nil {
		return err
	}
	// invoking writeSnapshotFiles to write both files private, its defined in export.go
	if err := writeSnapshotFiles(snap, pb, js); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Snapshot of %s: %d resources\n", snap.GetCluster().GetName(), len(snap.GetResources()))
	fmt.Fprintf(out, "Snapshot: %s\n", strings.Join([]string{pb, js}, ", "))
	// the side to compare with later, the directory read or the context
	later := o.fromDir
	// checking if a cluster was read, if so its the context, with context: when the name looks like a path to diff, like an EKS ARN
	if src.kc != nil {
		later = src.kc.name
		// invoking pathLike to tell if diff would read the name as a path, its defined in diff.go
		if pathLike(later) {
			later = contextPrefix + later
		}
	}
	fmt.Fprintf(out, "Compare it later: setdrift diff %s %s\n", pb, later)
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
