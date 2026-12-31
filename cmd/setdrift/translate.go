// writes an export's set for another platform, like an EKS export for GKE, as an overlay beside the export's own sets, for setdrift translate
// reading the export and the translation itself live in pkg/translate, this file handles the flags and the printed result

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/translate"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// translateOptions holds the flags translate was given, so run reads them from one place
type translateOptions struct {
	// the platform to translate for, as --to gave it
	to string
	// one choice for every undecided feature, keep-source or leave-out, empty when not given
	unmatched string
	// acceptUnenforced chooses accept-unenforced for the export's NetworkPolicies, for an emergency
	acceptUnenforced bool
	// profile is the target profile's path, as --target-profile gave it, empty when not given
	profile string
	// mode is what the translation does with what the target profile leaves unsaid, match by default
	mode string
}

// newTranslateCmd builds the translate command, main.go adds it to the command tree
func newTranslateCmd() *cobra.Command {
	o := &translateOptions{}
	cmd := &cobra.Command{
		Use:   "translate <path-to-export> --to <platform>",
		Short: "Write an export's set for another platform",
		Long: "Writes the export's generic set for another platform, like an EKS export for GKE, as an overlay in translations/<code>, like translations/te2g for EKS to GKE: " +
			"storage classes, load balancers and node placement are rewritten for it, and what has no 1:1 equivalent is a decision in translate-decisions.yaml.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// invoking run with the export directory, its defined below
			return o.run(cmd, args[0])
		},
	}
	// the platforms the help names are the capability map's, so a new platform is named without a change here
	to := "the platform to translate for"
	// invoking capability.Load and checking if it loads, if so the help lists its platforms, its defined in pkg/capability/capability.go
	if m, err := capability.Load(); err == nil {
		to += ": " + m.Names("or")
	}
	// registering the flags, each one fills a field of translateOptions above
	cmd.Flags().StringVar(&o.to, "to", "", to)
	cmd.Flags().StringVar(&o.unmatched, "unmatched", "", "one choice for every undecided feature with no 1:1 equivalent: keep-source or leave-out")
	cmd.Flags().BoolVar(&o.acceptUnenforced, "accept-unenforced-network-policies", false,
		"choose accept-unenforced for the export's NetworkPolicies, so setdrift verify passes on a target that doesn't enforce them (for an emergency; recorded in translate-decisions.yaml)")
	cmd.Flags().StringVar(&o.mode, "mode", translate.ModeMatch, "what the translation does with what the target profile leaves unsaid: match (the default), the closest the target has; target-defaults, the target's own defaults; or source-floor, never below what the source had")
	cmd.Flags().StringVar(&o.profile, "target-profile", "", "a target profile, the file that says what the target cluster is; its platform is the target when --to isn't given (copied into the translation with its hash)")
	// invoking acceptSingular so the singular is the same flag, like --to gcp for gke, its defined in verifynetpol.go
	cmd.Flags().SetNormalizeFunc(acceptSingular)
	return cmd
}

// run takes the export directory, translates its generic set for the --to platform and writes the overlay
// it stops and writes the decisions file when a feature with no equivalent still needs the user's choice
// each step is a function below, in the order run calls them
func (o *translateOptions) run(cmd *cobra.Command, dir string) error {
	// invoking capability.Load to read the capability map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		return err
	}
	// invoking target to read --to and --target-profile, its defined below
	// --to is checked before the directory, so the error messages below can name the platform
	to, prof, err := o.target(m)
	if err != nil {
		return err
	}
	// invoking checkSource to say plainly when dir isnt an export, or --unmatched was given wrong, its defined below
	if err := o.checkSource(dir, to); err != nil {
		return err
	}
	// invoking verify.ClusterRoot to find the cluster's directory in the export, its defined in pkg/verify/dryrun.go
	root, err := verify.ClusterRoot(dir)
	if err != nil {
		return err
	}
	// invoking translate.FromExport to read the export and work out the translation with the choices the flags make, its defined in pkg/translate/export.go
	r, in, err := translate.FromExport(root, to, translate.Options{Mode: o.mode, Profile: prof, Unmatched: o.unmatched, AcceptUnenforced: o.acceptUnenforced, Map: m})
	// checking if the export was read, if so everything printed from now on shows its keys that look like secrets as their stand-ins, hideOutput is defined in hidekeys.go
	// an export that couldnt be read whole still gets its keys hidden in the error, with the hider verify reads it with
	// invoking kustomize.ExportHider, its defined in pkg/emit/kustomize/hidekeys.go
	if in != nil {
		hideOutput(cmd, in.Hide)
	} else if err != nil {
		hideOutput(cmd, kustomize.ExportHider(root))
	}
	// checking if a flag had nothing to act on, if so its said on stderr, also when the translation then failed
	if in != nil {
		for _, w := range in.Warnings {
			fmt.Fprintln(cmd.ErrOrStderr(), w)
		}
	}
	if err != nil {
		return err
	}
	from := in.From
	tgt := m.For(to)
	// the overlay's directory, like translations/te2g
	outDir := filepath.Join(root, filepath.FromSlash(r.Dir))
	// checking if any feature still has no choice and no default, if so translate stops and writes the decisions for the user to fill in
	if und := r.Undecided(); len(und) > 0 {
		// invoking askDecisions to write the file and say what needs choosing, its defined below
		return askDecisions(cmd.OutOrStdout(), outDir, tgt.Name, r.Decisions, und, r.Hide)
	}
	// checking if earlier decisions name what the export no longer has, if so theyre dropped and said
	if len(r.Stale) > 0 {
		printStale(cmd.ErrOrStderr(), r.Stale)
	}
	// invoking translate.WriteExport to write the overlay with its RESTORE.md into the export, its defined in pkg/translate/export.go
	if err := translate.WriteExport(r, in, version.Version); err != nil {
		return err
	}
	src := "a cluster on no known cloud"
	// checking if the source platform is known, if so the result names it
	if from != platform.Unknown {
		src = m.For(from).Name
	}
	// invoking printTranslated to say what was written and how to apply it, its defined below
	printTranslated(cmd.OutOrStdout(), root, outDir, src, tgt.Name, r)
	return nil
}

// target takes the capability map and gives back the platform to translate for and the target profile, nil when none was given
// a profile given without --to names the target, a profile for another platform than --to is a terminal error
func (o *translateOptions) target(m *capability.Map) (platform.Distribution, *targetprofile.Profile, error) {
	// invoking loadProfile to read and check --target-profile, nil when it wasnt given, its defined below
	prof, err := loadProfile(m, o.profile)
	if err != nil {
		return platform.Unknown, nil, err
	}
	// checking if a profile was given without --to, if so its platform is the target
	if prof != nil && strings.TrimSpace(o.to) == "" {
		o.to = string(prof.Distribution(m))
	}
	// invoking targetPlatform to read --to, a platform or its cloud's name, its defined below
	to, err := targetPlatform(m, o.to)
	if err != nil {
		return platform.Unknown, nil, err
	}
	// checking if the profile is for another platform than --to, if so neither is guessed
	if prof != nil && prof.Distribution(m) != to {
		return platform.Unknown, nil, fmt.Errorf("--to is %s but the target profile %s is for %s: give the profile for %s, or leave out --to", to, o.profile, prof.Distribution(m), to)
	}
	return to, prof, nil
}

// checkSource takes the directory and the target platform and says plainly when the directory isnt an export, or --unmatched isnt a choice it knows
func (o *translateOptions) checkSource(dir string, to platform.Distribution) error {
	// invoking checkExportPath to say plainly when dir isnt an export, its defined below
	if err := checkExportPath(dir); err != nil {
		return err
	}
	// invoking folderKind to tell a translation or a platform set from an export, its defined in folders.go
	// checking if its either, if so the error points to the export it belongs to
	switch f := folderKind(dir); f.kind {
	case folderTranslation:
		return fmt.Errorf("%s is %s of the export at %s, not an export: translate the export, setdrift translate %s --to %s", dir, f.describe(), f.root, f.root, to)
	case folderPlatformSet:
		return fmt.Errorf("%s is the export's own platform set (%s), not an export: translate the export, setdrift translate %s --to %s", dir, f.rel, f.root, to)
	}
	// checking if --unmatched was given something other than keep-source or leave-out
	if o.unmatched != "" && o.unmatched != translate.KeepSource && o.unmatched != translate.LeaveOut {
		return fmt.Errorf("--unmatched must be keep-source or leave-out, not %q", o.unmatched)
	}
	return nil
}

// askDecisions takes the overlay's directory, the target's name, every decision and the undecided ones, writes the decisions file and says what needs choosing
// it gives back the terminal error translate stops with
// hide shows each key that looks like a secret as its stand-in in the file
func askDecisions(w io.Writer, outDir, target string, decisions, und []translate.Decision, hide *redact.KeyHider) error {
	// invoking translate.WriteDecisions to write the file the user fills in, its defined in pkg/translate/write.go
	if err := translate.WriteDecisions(outDir, decisions, hide); err != nil {
		return err
	}
	var fresh, again []translate.Decision
	// sorting the new questions from the choices to make again, the source changed under them, each group gets its own heading
	for _, d := range und {
		// invoking Waiting and checking if the decision had a choice the source changed under, its defined in pkg/translate/translate.go
		if d.Waiting() {
			again = append(again, d)
		} else {
			fresh = append(fresh, d)
		}
	}
	// checking if there are new questions, if so theyre listed first
	if len(fresh) > 0 {
		fmt.Fprintf(w, "%s no equivalent on %s and %s your decision:\n", text.Plural(len(fresh), "feature has", "features have"), target, text.Word(len(fresh), "needs", "need"))
		for _, d := range fresh {
			fmt.Fprintf(w, "  %s\n      %s\n", shellmd.Comment(d.Feature), shellmd.Comment(d.What))
		}
	}
	// checking if there are choices to make again, if so theyre listed under their own heading
	if len(again) > 0 {
		// checking if the new questions were printed, if so a blank line separates the two groups
		if len(fresh) > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s on the source since you chose, and %s choosing again:\n", text.Plural(len(again), "decision changed", "decisions changed"), text.Word(len(again), "needs", "need"))
		for _, d := range again {
			fmt.Fprintf(w, "  %s\n      Earlier you chose %s. It has changed on the source since then, so translate needs you to choose again. Your earlier choice is kept in the file as previous.\n      %s\n", shellmd.Comment(d.Feature), shellmd.Comment(d.Describe(d.Previous)), shellmd.Comment(d.What))
		}
	}
	// saying where the file is and how to finish, then stopping with a terminal error
	fmt.Fprintf(w, "\nWrote %s: set choose for each (%s), then run translate again%s.\n", filepath.Join(outDir, translate.DecisionsFile), strings.Join(und[0].Options, ", "), unmatchedHint(und))
	return errors.New("translation stopped: decisions needed")
}

// printStale takes the dropped decisions and says them on one line, shellmd.Comment keeps control and bidi characters off the terminal, it's defined in internal/shellmd
func printStale(w io.Writer, stale []string) {
	names := make([]string, len(stale))
	for i, f := range stale {
		names[i] = shellmd.Comment(f)
	}
	fmt.Fprintf(w, "Dropped %s from %s, for what the export no longer has: %s\n", text.Plural(len(stale), "decision", "decisions"), translate.DecisionsFile, strings.Join(names, ", "))
}

// printTranslated takes what was translated and says what changed, each note, a loud warning for each policy kind accepted unenforced, and how to apply the overlay
func printTranslated(w io.Writer, root, outDir, source, target string, r *translate.Result) {
	fmt.Fprintf(w, "Translated %s from %s for %s: %s, %s.\n", root, source, target, text.Plural(len(r.Patches), "object changed", "objects changed"), text.Plural(len(r.Decisions), "decision", "decisions"))
	fmt.Fprintf(w, "Overlay: %s (README.md says what changed)\n", outDir)
	// printing each note, shellmd.Comment keeps cluster control and bidi characters off the terminal, it's defined in internal/shellmd
	for _, n := range r.Notes {
		fmt.Fprintf(w, "  - %s\n", shellmd.Comment(n))
	}
	// checking if the NetworkPolicies were accepted unenforced, if so its said loudly, every run
	if r.NetworkPolicyEngine != "" && translate.NetworkPolicyChoice(r.Decisions) == translate.AcceptUnenforced {
		fmt.Fprintf(w, "WARNING: %s accepted unenforced (%s): on %s cluster that doesn't enforce them, they apply but aren't enforced.\n",
			text.Plural(r.NetworkPolicies, "NetworkPolicy is", "NetworkPolicies are"), translate.DecisionsFile, text.A(target))
	}
	// checking if another policy kind was accepted unenforced, if so its said loudly too, every run
	for _, k := range r.PolicyKinds {
		// checking if this kind was accepted unenforced
		if k.Choice == translate.AcceptUnenforced {
			fmt.Fprintf(w, "WARNING: %s accepted unenforced (%s): on %s cluster without %s, they apply but aren't enforced.\n",
				text.Plural(k.Count, k.Key+" object is", k.Key+" objects are"), translate.DecisionsFile, text.A(target), k.Engines)
		}
	}
	fmt.Fprintf(w, "Apply it on %s with: kubectl apply --server-side -k %s\n", target, outDir)
}

// loadProfile takes the capability map and --target-profile, and reads and checks the profile so a translation never runs on one it misread, nil when none was given
func loadProfile(m *capability.Map, path string) (*targetprofile.Profile, error) {
	// checking if a profile was given
	if path == "" {
		return nil, nil
	}
	// invoking targetprofile.Load to read it and check it against the map, its defined in pkg/targetprofile/targetprofile.go
	return targetprofile.Load(path, m)
}

// targetPlatform takes the capability map and --to, and reads it as a platform's distribution or an alias the map gives it, like gke or gcp, without regard to case
func targetPlatform(m *capability.Map, s string) (platform.Distribution, error) {
	// checking if --to is empty, if so its required and the error lists the platforms
	if strings.TrimSpace(s) == "" {
		return platform.Unknown, errors.New("--to is required: the platform to translate for, " + m.Names("or"))
	}
	// checking if the map knows the name, if so its the platform
	if d, ok := m.Distribution(s); ok {
		return d, nil
	}
	return platform.Unknown, fmt.Errorf("--to must be %s (or %s), not %q", m.Names("or"), m.AliasNames(), s)
}

// checkExportPath takes the path translate was given and says plainly what it is when its no export, missing, a snapshot file or another file
func checkExportPath(dir string) error {
	fi, err := os.Stat(dir)
	// checking if the path doesnt exist, if so the error says what to give
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s doesn't exist: give the directory setdrift export wrote", dir)
	}
	if err != nil {
		return err
	}
	// checking if its a directory, if so it passes and the later checks read it
	if fi.IsDir() {
		return nil
	}
	// checking if its a snapshot, by its name, if so it says what to use instead
	if strings.HasSuffix(dir, ".pb") || strings.HasSuffix(dir, ".json") {
		return fmt.Errorf("%s is a snapshot, and translate works on an export, the directory setdrift export writes (setdrift export -o <directory>). A snapshot can be compared with setdrift diff", dir)
	}
	return fmt.Errorf("%s is a file: give the directory setdrift export wrote", dir)
}

// unmatchedHint gives back the end of the stopping line that offers --unmatched, only with the values that answer every open decision, empty when none does
func unmatchedHint(und []translate.Decision) string {
	var vals []string
	for _, v := range []string{translate.KeepSource, translate.LeaveOut} {
		// checking if every open decision offers a choice v answers, its defined in pkg/translate/translate.go
		if !slices.ContainsFunc(und, func(d translate.Decision) bool { return d.Unmatched(v) == "" }) {
			vals = append(vals, "--unmatched "+v)
		}
	}
	if len(vals) == 0 {
		return ""
	}
	return ", or pass " + strings.Join(vals, " or ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
