// translates an export's generic set for another platform and writes the overlay into it, the steps setdrift translate runs, so the platform runs the same ones on a stored snapshot

package translate

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/untrusted"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// Options are the choices a translation of an export takes, the ones setdrift translate's flags make
type Options struct {
	// Mode is what the translation does with what the target profile leaves unsaid, ModeMatch, ModeTargetDefaults or ModeSourceFloor
	Mode string
	// Profile is the target profile, nil when none was given
	Profile *targetprofile.Profile
	// Earlier are the choices of an earlier run, nil reads them from the export's own decisions file, if it has one, and a non-nil empty slice means none
	Earlier []Decision
	// Unmatched is one choice for every undecided feature, KeepSource or LeaveOut, empty when none
	Unmatched string
	// AcceptUnenforced chooses AcceptUnenforced for the export's NetworkPolicies, for an emergency
	AcceptUnenforced bool
	// Map is the capability map, nil loads the one built into the binary
	Map *capability.Map
}

// Export is what a translation read from an export's cluster directory, WriteExport takes it to write the overlay
type Export struct {
	// Root is the cluster's directory in the export, clusters/<cluster>
	Root string
	// Info is what the export recorded about its source, nil for an export from before it was recorded
	Info *kustomize.ExportInfo
	// From is the platform the export came from, platform.Unknown when it recorded none
	From platform.Distribution
	// Shape is the source cluster's shape, read from the snapshot the export took
	Shape Shape
	// Warnings say when an option had nothing to act on, setdrift translate prints them on stderr
	Warnings []string
	// Hide hides every key that looks like a secret in the export's manifests, and the translation's equivalents, with the export's salt, in what's written about them
	Hide *redact.KeyHider
}

// FromExport takes the cluster's directory in an export, the platform to translate for and the options, and works out the translation as setdrift translate does
// it writes nothing, a Result with undecided decisions needs the user's choices, see Result.Undecided and WriteDecisions, else WriteExport writes the overlay
// the Export is given back with an error too when the options' warnings were found before it
func FromExport(root string, to platform.Distribution, opts Options) (*Result, *Export, error) {
	return fromExport(root, to, opts, nil)
}

// FromSnapshot takes a snapshot, an empty directory, the platform to translate for, the export's settings and the options, writes the export of the snapshot into the directory with e and translates it as FromExport does
// the result is the same as setdrift export then setdrift translate on the same objects, the export's directory holds the overlay once WriteExport writes it
// the caller owns dir and cleans it up on an error too, Emit writes its export whole or not at all but the steps after it dont
func FromSnapshot(snap *snapshotv1alpha1.Snapshot, dir string, to platform.Distribution, e kustomize.Emitter, opts Options) (*Result, *Export, error) {
	// invoking Emit to write the export, its defined in pkg/emit/kustomize/kustomize.go
	if err := e.Emit(snap, dir); err != nil {
		return nil, nil, err
	}
	// invoking verify.ClusterRoot to find the cluster's directory the export wrote, its defined in pkg/verify/dryrun.go
	root, err := verify.ClusterRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	return fromExport(root, to, opts, snap)
}

// fromExport is FromExport with the source's snapshot, nil reads the one the export took from its snapshots/ directory
func fromExport(root string, to platform.Distribution, opts Options, snap *snapshotv1alpha1.Snapshot) (*Result, *Export, error) {
	m := opts.Map
	// checking if a map was given, if not the built-in one is loaded, its defined in pkg/capability/capability.go
	if m == nil {
		var err error
		if m, err = capability.Load(); err != nil {
			return nil, nil, err
		}
	}
	// invoking kustomize.ReadExportInfo to learn which platform the export came from, its defined in pkg/emit/kustomize/exportinfo.go
	info, err := kustomize.ReadExportInfo(root)
	if err != nil {
		return nil, nil, err
	}
	// invoking kustomize.ExportHider for the keys of every manifest in the export, with its salt, its defined in pkg/emit/kustomize/hidekeys.go
	in := &Export{Root: root, Info: info, From: SourcePlatform(m, info), Hide: kustomize.ExportHider(root)}
	// invoking verify.Build to build the generic set the same way verify does, its defined in pkg/verify/dryrun.go
	objs, err := verify.Build(root, root)
	if err != nil {
		return nil, nil, err
	}
	// invoking untrusted.Objects to put each object through the redactor, an older version's export can hold a value it kept, so none reaches a note, a decision or the overlay, its defined in internal/untrusted/untrusted.go
	if err := untrusted.Objects(context.Background(), objs); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", root, err)
	}
	earlier := opts.Earlier
	// checking if earlier choices were given, if not the export's own decisions file carries them over, its defined in write.go
	if earlier == nil {
		if earlier, err = ReadDecisions(filepath.Join(root, filepath.FromSlash(m.TranslationDir(in.From, to)))); err != nil {
			return nil, nil, err
		}
	}
	// checking if the snapshot was given, if not its the one the export took, its defined in exportsource.go
	if snap == nil {
		snap = exportSnapshot(root, info)
		// invoking untrusted.Snapshot for the snapshot file too, its defined in internal/untrusted/untrusted.go
		if snap != nil {
			if err := untrusted.Snapshot(context.Background(), snap); err != nil {
				return nil, nil, fmt.Errorf("%s: the export's snapshot: %w", root, err)
			}
		}
	}
	in.Shape = ShapeOf(snap)
	// invoking exportSource to gather what the export recorded about its source, its defined in exportsource.go
	known, err := exportSource(root, info, in.Shape, objs, opts)
	if err != nil {
		return nil, nil, err
	}
	// invoking decide to work out the patches and decisions with the choices the options make, its defined below
	r, err := decide(in, objs, to, m, earlier, known, opts)
	if err != nil {
		return nil, in, err
	}
	// the equivalents the translation adds are written too, so their keys are hidden in what's said about them
	for _, a := range r.Added {
		in.Hide.AddObject(a.Object)
	}
	r.Hide = in.Hide
	return r, in, nil
}

// decide takes the generic set and what Translate needs, works out the patches and decisions, and applies the choices AcceptUnenforced and Unmatched make
// an option with nothing to choose adds a warning to in, an option that chooses something works the translation out again so the choice takes effect
func decide(in *Export, objs []*unstructured.Unstructured, to platform.Distribution, m *capability.Map, earlier []Decision, known Source, opts Options) (*Result, error) {
	// invoking Translate to work out the patches and decisions, its defined in translate.go
	r, err := Translate(objs, in.From, to, m, earlier, known)
	if err != nil {
		return nil, err
	}
	// checking if the NetworkPolicies were accepted unenforced, if so the decision records it, and an option with no policies to accept warns
	if opts.AcceptUnenforced {
		i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == NetworkPolicyFeature })
		// checking if theres a NetworkPolicy decision to record it in, if not the warning says why
		switch {
		case i >= 0:
			r.Decisions[i].Choose = AcceptUnenforced
		case r.NetworkPolicies == 0:
			in.Warnings = append(in.Warnings, "--accept-unenforced-network-policies: the export has no NetworkPolicies, so the flag has no effect")
		default:
			in.Warnings = append(in.Warnings, "--accept-unenforced-network-policies: the export doesn't say the source enforced its NetworkPolicies, so there's no decision to record")
		}
	}
	// checking if no choice was given for the undecided features and the NetworkPolicies werent accepted, if so the first translation stands
	if opts.Unmatched == "" && !opts.AcceptUnenforced {
		return r, nil
	}
	for i := range r.Decisions {
		// checking if Unmatched was given and the decision is open and offers a choice it answers, if so its chosen, its defined in translate.go
		if c := r.Decisions[i].Unmatched(opts.Unmatched); opts.Unmatched != "" && r.Decisions[i].Choose == "" && c != "" {
			r.Decisions[i].Choose = c
		}
	}
	// working the translation out again, so the choices take effect
	return Translate(objs, in.From, to, m, r.Decisions, known)
}

// WriteExport takes a translation with every decision made, what FromExport read and the setdrift version, and writes the overlay with its RESTORE.md into the export
func WriteExport(r *Result, in *Export, version string) error {
	// checking if a decision is still open, if so theres no overlay to write
	if und := r.Undecided(); len(und) > 0 {
		return fmt.Errorf("%d decisions still need a choice: write them with WriteDecisions for the user to fill in", len(und))
	}
	// invoking rootResources to read the generic set's directories from the cluster's kustomization, its defined in exportsource.go
	res, err := rootResources(in.Root)
	if err != nil {
		return err
	}
	// what RESTORE.md says about the source, the directory's name until the export says better
	ri := RestoreInfo{Cluster: filepath.Base(in.Root)}
	// checking if the export recorded the source, if so RESTORE.md names its cluster and version
	if in.Info != nil {
		ri.Cluster, ri.SourceVersion = in.Info.Cluster, in.Info.KubernetesVersion
	}
	// invoking volumeClaims to list the claims whose disks stay on the source cloud, its defined in exportsource.go
	if ri.Volumes, err = volumeClaims(in.Root); err != nil {
		return err
	}
	ri.Shape = in.Shape
	// invoking Write to write the overlay, its defined in write.go
	return Write(in.Root, r, res, version, ri)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
