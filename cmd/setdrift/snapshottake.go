// the snapshot take command, it reads a cluster or a directory the way export does and writes only the snapshot files, no repository
// a light step before an upgrade or a change, to compare with the cluster after it with setdrift diff

package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/provenance"
)

// newSnapshotTakeCmd builds snapshot take, it shares export's options and its reading, capture and snapshot writing, so the snapshot is the one export would write
func newSnapshotTakeCmd() *cobra.Command {
	// the export options with no output directory, so the default snapshot directory is snapshots/ here
	// the Argo CD label is set as export's default is, so the snapshot classifies as export's would
	o := &exportOptions{argoInstanceLabel: provenance.DefaultArgoInstanceLabel}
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
	// the context read, empty for a directory
	ctx := ""
	// checking if a cluster was read, if so the hint compares with its context
	if src.kc != nil {
		ctx = src.kc.name
	}
	// invoking diffHint for the diff command to run later, its defined below
	fmt.Fprintf(out, "Compare it later: %s\n", diffHint(pb, o.fromDir, ctx, o.kubeconfig, o.namespaces))
	return nil
}

// diffHint takes the snapshot file and the source take read, a directory or a context, and gives back the setdrift diff command that compares them later
// it carries --kubeconfig and each -n so diff reads the same cluster the same way, a context always gets context: and a path a ./ when it has no slash, so diff cant read either as the other, and every word is shell-quoted
func diffHint(pb, fromDir, context, kubeconfig string, namespaces []string) string {
	words := []string{"setdrift", "diff", asPath(pb)}
	// checking if a directory was read, if not its the context
	if fromDir != "" {
		words = append(words, asPath(fromDir))
	} else {
		words = append(words, contextPrefix+context)
	}
	// checking if --kubeconfig was given, if so diff needs it to find the same context
	if kubeconfig != "" {
		words = append(words, "--kubeconfig", kubeconfig)
	}
	// going over the namespaces, each one repeated as -n
	for _, ns := range namespaces {
		words = append(words, "-n", ns)
	}
	// invoking text.ShellQuoteAll to quote each word, its defined in internal/text/text.go
	return strings.Join(text.ShellQuoteAll(words), " ")
}

// asPath takes a path and gives it back with ./ in front when it has no slash, so diff reads it as a path and never as a context
func asPath(p string) string {
	// checking if it already has a separator, if so diff reads it as a path
	if strings.ContainsAny(p, `/\`) {
		return p
	}
	return "./" + p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
