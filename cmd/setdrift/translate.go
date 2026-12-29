// writes an export's set for another platform, like an EKS export for GKE, as an overlay beside the export's own sets, for setdrift translate
// the translation itself lives in pkg/translate, this file handles the flags, the export's files and the printed result

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/imageref"
	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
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
		Long: "Writes the export's generic set for another platform, like an EKS export for GKE, as an overlay at that platform's directory (platform/gcp/gke): " +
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
	cmd.Flags().StringVar(&o.mode, "mode", translate.ModeMatch, "what the translation does with what the target profile leaves unsaid: match, the closest the target has, as before; target-defaults, the target's own defaults; or source-floor, never below what the source had")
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
	// invoking kustomize.ReadExportInfo to learn which platform the export came from, its defined in pkg/emit/kustomize/exportinfo.go
	info, err := kustomize.ReadExportInfo(root)
	if err != nil {
		return err
	}
	// invoking sourcePlatform to tell which platform the export came from, its defined below
	from := sourcePlatform(m, info)
	// invoking verify.Build to build the generic set the same way verify does, its defined in pkg/verify/dryrun.go
	objs, err := verify.Build(root, root)
	if err != nil {
		return err
	}
	// invoking translate.ReadDecisions to carry over the choices of an earlier run, its defined in pkg/translate/write.go
	earlier, err := translate.ReadDecisions(filepath.Join(root, filepath.FromSlash(m.TranslationDir(from, to))))
	if err != nil {
		return err
	}
	// invoking source to gather what the export recorded about its source, its defined below
	known, shape, err := o.source(root, info, prof)
	if err != nil {
		return err
	}
	// invoking decide to work out the patches and decisions with the choices the flags make, its defined below
	r, err := o.decide(cmd, objs, from, to, m, earlier, known)
	if err != nil {
		return err
	}
	tgt := m.For(to)
	// the overlay's directory, like translations/te2g
	outDir := filepath.Join(root, filepath.FromSlash(r.Dir))
	// checking if any feature still has no choice and no default, if so translate stops and writes the decisions for the user to fill in
	if und := r.Undecided(); len(und) > 0 {
		// invoking askDecisions to write the file and say what needs choosing, its defined below
		return askDecisions(cmd.OutOrStdout(), outDir, tgt.Name, r.Decisions, und)
	}
	// invoking writeOverlay to write the translation into the export, its defined below
	if err := writeOverlay(cmd, root, r, info, shape); err != nil {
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

// sourcePlatform takes the capability map and what the export recorded, and gives back the platform whose directory the export's platform set is, Unknown when it recorded none
func sourcePlatform(m *capability.Map, info *kustomize.ExportInfo) platform.Distribution {
	from := platform.Unknown
	// checking if the export recorded its platform set, if not the source is unknown
	if info == nil || info.PlatformDir == "" {
		return from
	}
	// going through the map's platforms for the one with that directory
	for _, p := range m.Platforms {
		// checking if its directory is the export's platform set, if so its the source
		if p.Translate.Dir == info.PlatformDir {
			from = p.Distribution
		}
	}
	return from
}

// source takes the cluster's directory, what the export recorded and the target profile, and gathers what the translation knows about the source
// it also gives back the source's shape, its ranges go to the translation and its nodes to the target's create command
func (o *translateOptions) source(root string, info *kustomize.ExportInfo, prof *targetprofile.Profile) (translate.Source, translate.Shape, error) {
	known := translate.Source{}
	// checking if the export recorded the source's region and network policy engine, if so the translation uses them
	if info != nil {
		known.Region, known.NetworkPolicy, known.CloudRead = info.Region, info.NetworkPolicy, info.CloudRead
		known.NetworkPolicyVersions, known.NetworkPolicySettings = info.NetworkPolicyVersions, info.NetworkPolicySettings
	}
	known.Profile, known.Mode = prof, o.mode
	// invoking sourceShape to read the source cluster's shape from the export's snapshot, its defined below
	shape := sourceShape(root, info)
	known.Ranges = translate.Ranges{Pods: shape.PodCIDRs, Services: shape.ServiceCIDRs, Nodes: shape.NodeCIDRs}
	known.Components, known.WorkloadIdentity, known.ComponentVersions = shape.Components, shape.WorkloadIdentity, shape.ComponentVersions
	var err error
	// invoking heldObjects to read the cloud-resource objects export held back, its defined below
	if known.Held, err = heldObjects(root); err != nil {
		return known, shape, err
	}
	// invoking identityReports to read what each identity may do, from the export's platform/<cloud>/identities/, its defined below
	if known.Identities, err = identityReports(root); err != nil {
		return known, shape, err
	}
	// checking if the export holds identity reports, if so it read the cloud, which an export from before cloudRead was recorded doesnt say
	known.CloudRead = known.CloudRead || len(known.Identities) > 0
	return known, shape, nil
}

// decide takes the generic set and what translate.Translate needs, works out the patches and decisions, and applies the choices --accept-unenforced-network-policies and --unmatched make
// a flag with nothing to choose warns, a flag that chooses something works the translation out again so the choice takes effect
func (o *translateOptions) decide(cmd *cobra.Command, objs []*unstructured.Unstructured, from, to platform.Distribution, m *capability.Map, earlier []translate.Decision, known translate.Source) (*translate.Result, error) {
	// invoking translate.Translate to work out the patches and decisions, its defined in pkg/translate/translate.go
	r, err := translate.Translate(objs, from, to, m, earlier, known)
	if err != nil {
		return nil, err
	}
	// checking if the NetworkPolicies were accepted unenforced, if so the decision records it, and a flag with no policies to accept warns
	if o.acceptUnenforced {
		i := slices.IndexFunc(r.Decisions, func(d translate.Decision) bool { return d.Feature == translate.NetworkPolicyFeature })
		// checking if theres a NetworkPolicy decision to record it in, if not the warning says why
		switch {
		case i >= 0:
			r.Decisions[i].Choose = translate.AcceptUnenforced
		case r.NetworkPolicies == 0:
			fmt.Fprintln(cmd.ErrOrStderr(), "--accept-unenforced-network-policies: the export has no NetworkPolicies, so the flag has no effect")
		default:
			fmt.Fprintln(cmd.ErrOrStderr(), "--accept-unenforced-network-policies: the export doesn't say the source enforced its NetworkPolicies, so there's no decision to record")
		}
	}
	// checking if no choice was given for the undecided features and the NetworkPolicies werent accepted, if so the first translation stands
	if o.unmatched == "" && !o.acceptUnenforced {
		return r, nil
	}
	for i := range r.Decisions {
		// checking if --unmatched was given and the decision is open and offers a choice it answers, if so its chosen, its defined in pkg/translate/translate.go
		if c := r.Decisions[i].Unmatched(o.unmatched); o.unmatched != "" && r.Decisions[i].Choose == "" && c != "" {
			r.Decisions[i].Choose = c
		}
	}
	// working the translation out again, so the choices take effect
	return translate.Translate(objs, from, to, m, r.Decisions, known)
}

// askDecisions takes the overlay's directory, the target's name, every decision and the undecided ones, writes the decisions file and says what needs choosing
// it gives back the terminal error translate stops with
func askDecisions(w io.Writer, outDir, target string, decisions, und []translate.Decision) error {
	// invoking translate.WriteDecisions to write the file the user fills in, its defined in pkg/translate/write.go
	if err := translate.WriteDecisions(outDir, decisions); err != nil {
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

// writeOverlay takes the cluster's directory, the translation, what the export recorded and the source's shape, and writes the overlay with its RESTORE.md
func writeOverlay(cmd *cobra.Command, root string, r *translate.Result, info *kustomize.ExportInfo, shape translate.Shape) error {
	// invoking rootResources to read the generic set's directories from the cluster's kustomization, its defined below
	res, err := rootResources(root)
	if err != nil {
		return err
	}
	// checking if earlier decisions name what the export no longer has, if so theyre dropped and said
	if len(r.Stale) > 0 {
		printStale(cmd.ErrOrStderr(), r.Stale)
	}
	// what RESTORE.md says about the source, the directory's name until the export says better
	ri := translate.RestoreInfo{Cluster: filepath.Base(root)}
	// checking if the export recorded the source, if so RESTORE.md names its cluster and version
	if info != nil {
		ri.Cluster, ri.SourceVersion = info.Cluster, info.KubernetesVersion
	}
	// invoking volumeClaims to list the claims whose disks stay on the source cloud, its defined below
	if ri.Volumes, err = volumeClaims(root); err != nil {
		return err
	}
	ri.Shape = shape
	// invoking translate.Write to write the overlay, its defined in pkg/translate/write.go
	return translate.Write(root, r, res, version.Version, ri)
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

// heldObjects takes the cluster's directory and reads the cloud-resource objects export held back in cloud-resources/, none for an export without it
// translate gives each one a decision, theyre not in the generic set it builds
func heldObjects(root string) ([]*unstructured.Unstructured, error) {
	var out []*unstructured.Unstructured
	dir := filepath.Join(root, "cloud-resources")
	// walking cloud-resources/ for its yaml files
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		// checking if cloud-resources/ doesnt exist, if so the walk ends with none
		if errors.Is(err, os.ErrNotExist) && path == dir {
			return filepath.SkipDir
		}
		// checking if the walk failed here, or its a directory or another file, if so its passed over or the error given back
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yaml") {
			return err
		}
		// checking if its a regular file, a link could point outside the export, at a file that isnt the export's to read, like verify's sealed build refuses
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s isn't a regular file: an export holds only files, so a link here isn't followed", path)
		}
		b, err := os.ReadFile(path) //#nosec G304,G122 -- a regular file inside the export directory the user named
		if err != nil {
			return err
		}
		var m map[string]any
		// checking if the file is a readable object, if not its named in the error
		if err := yaml.Unmarshal(b, &m); err != nil || m == nil {
			return fmt.Errorf("%s isn't a readable Kubernetes object: fix it, or export again", path)
		}
		out = append(out, &unstructured.Unstructured{Object: m})
		return nil
	})
	return out, err
}

// volumeClaims takes the cluster's directory and lists the claims the export pre-binds a volume for, restore/volumes/<namespace>/<claim>.yaml, as namespace/claim
// an export without volumes has no restore/volumes
// any other read error is given back, since otherwise RESTORE.md would leave out data that doesnt come over
func volumeClaims(root string) ([]string, error) {
	var out []string
	dir := filepath.Join(root, "restore", "volumes")
	nss, err := os.ReadDir(dir)
	// checking if theres no restore/volumes, if so the export pre-binds no volume
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// going through each namespace directory
	for _, ns := range nss {
		// checking if its a file, if so its skipped
		if !ns.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, ns.Name()))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			// checking if its a yaml file, if so its name is the claim
			if name, ok := strings.CutSuffix(f.Name(), ".yaml"); ok {
				out = append(out, ns.Name()+"/"+name)
			}
		}
	}
	return out, nil
}

// rootResources takes the cluster's directory and reads the resources its kustomization.yaml lists, the generic set's directories, for the overlay to build on
func rootResources(root string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(root, "kustomization.yaml")) //#nosec G304 -- the export directory the user named
	if err != nil {
		return nil, err
	}
	// the one part of the kustomization read here
	var k struct {
		// the paths the kustomization lists
		Resources []string `json:"resources"`
	}
	// invoking redact.ParseError so yaml's message never quotes the file, its defined in pkg/redact/parse.go
	if err := yaml.Unmarshal(b, &k); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(root, "kustomization.yaml"), redact.ParseError(err))
	}
	return k.Resources, nil
}

// imageVersions takes a snapshot and gives back the versions its Deployments, DaemonSets and StatefulSets run each component at, by component name
// the profile keeps only its first workload's version, so a component run at two versions shows here, and the objects are decoded only for the workload kinds, read from each resource's apiVersion and kind
func imageVersions(s *snapshotv1alpha1.Snapshot) map[string][]string {
	var objs []*resource.Object
	for _, r := range s.GetResources() {
		// the group is the apiVersion's part before its slash, empty for the core group, whose apiVersion has none
		group, _, ok := strings.Cut(r.GetApiVersion(), "/")
		if !ok {
			group = ""
		}
		// checking if its a workload, by group and kind, the rest arent decoded
		if !slices.Contains(profile.WorkloadKinds, group+"/"+r.GetKind()) {
			continue
		}
		var m map[string]any
		// checking if the manifest decodes, one that doesnt is left out, and its component then shows no version
		if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil {
			continue
		}
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: m}))
	}
	// invoking profile.ImageVersions to read the versions, its defined in pkg/profile/components.go
	return profile.ImageVersions(objs)
}

// oneVersion takes the versions a component's workloads run and the version the profile listed it with, and gives back its version when theres one, empty when its unknown
// its unknown when no workload in the snapshot runs it, when its workloads run more than one, or when a tag isnt a version, and the profile's own, when it has one, must agree, so a gap gated on a version is said whenever the snapshot cant settle it
func oneVersion(versions []string, listed string) string {
	if len(versions) == 0 {
		return ""
	}
	// checking if the profile listed a version, if so its one of the values, empty when its tag isnt a version
	if listed != "" {
		if _, ok := imageref.ParseVersion(listed); !ok {
			listed = ""
		}
		versions = append(slices.Clone(versions), listed)
	}
	if v := versions[0]; v != "" && !slices.ContainsFunc(versions, func(o string) bool { return o != v }) {
		return v
	}
	return ""
}

// sourceShape takes the cluster's directory and the export info, and reads the source cluster's shape from the snapshot the export took, its ranges and nodes
// it gives back an empty shape when theres no snapshot or it cant be read, the target's create command then leaves those out
func sourceShape(root string, info *kustomize.ExportInfo) translate.Shape {
	var sh translate.Shape
	// invoking exportSnapshot to find the snapshot taken with the export, its defined in difftranslation.go
	path, err := exportSnapshot(root, info)
	// checking if theres no snapshot to find, if so the shape stays empty
	if err != nil {
		return sh
	}
	// checking if its a regular file, a link could point outside the export
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return sh
	}
	raw, err := os.ReadFile(path) //#nosec G304 -- the export's own snapshot, a regular file found by the time the export recorded
	// checking if it cant be read, if so the shape stays empty
	if err != nil {
		return sh
	}
	// invoking snapshot.Parse to decode it, its defined in pkg/snapshot/snapshot.go
	s, err := snapshot.Parse(raw)
	// checking if it doesnt decode, if so the shape stays empty
	if err != nil {
		return sh
	}
	net := s.GetInventory().GetProfile().GetNetwork()
	sh.PodCIDRs, sh.ServiceCIDRs = net.GetPodCidrs(), net.GetServiceCidrs()
	for _, n := range net.GetNodeRanges() {
		if c := n.GetCidr(); c != "" {
			sh.NodeCIDRs = append(sh.NodeCIDRs, c)
		}
	}
	// invoking imageVersions for the versions the snapshot's workloads run each component at, its defined below
	versions := imageVersions(s)
	// going through the profile's components for their names and versions, translate's feature notes read them
	for _, c := range s.GetInventory().GetProfile().GetComponents() {
		sh.Components = append(sh.Components, c.GetName())
		// invoking oneVersion for the single version the component runs at, its defined below
		if v := oneVersion(versions[c.GetName()], c.GetVersion()); v != "" {
			if sh.ComponentVersions == nil {
				sh.ComponentVersions = map[string]string{}
			}
			sh.ComponentVersions[c.GetName()] = v
		}
	}
	sh.WorkloadIdentity = s.GetInventory().GetProfile().GetWorkloadIdentity()
	n := s.GetInventory().GetNodes()
	sh.Nodes, sh.Zones = int(n.GetCount()), len(n.GetZones())
	// checking if the allocatable totals read as quantities, if so theyre kept as millicores and bytes
	if q, err := apiresource.ParseQuantity(n.GetCpu()); err == nil {
		sh.MilliCPU = q.MilliValue()
	}
	if q, err := apiresource.ParseQuantity(n.GetMemory()); err == nil {
		sh.MemoryBytes = q.Value()
	}
	// going through the nodes' platforms for arm64
	for p := range n.GetPlatforms() {
		// checking if its arm64, if so the shape needs arm nodes
		if strings.HasSuffix(p, "/arm64") {
			sh.Arm = true
		}
	}
	return sh
}

// identityReports takes the cluster's directory and reads the identity reports export wrote in platform/<cloud>/identities/, none when --cloud read no permissions
// translate maps each identity on another cloud to the target cloud's equivalent
func identityReports(root string) ([]identity.Report, error) {
	paths, err := filepath.Glob(filepath.Join(root, "platform", "*", "identities", "*.json"))
	if err != nil {
		return nil, err
	}
	var out []identity.Report
	// reading each report
	for _, path := range paths {
		// checking if its a regular file, a link could point outside the export
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s isn't a regular file: an export holds only files, so a link here isn't followed", path)
		}
		b, err := os.ReadFile(path) //#nosec G304 -- a regular file inside the export directory the user named
		if err != nil {
			return nil, err
		}
		var r identity.Report
		// checking if the file is a report, if not its named in the error
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s isn't an identity report SetDrift wrote: %w", path, err)
		}
		if r.ServiceAccount == "" || r.Cloud == "" {
			return nil, fmt.Errorf("%s isn't an identity report SetDrift wrote: fix it, or export again", path)
		}
		out = append(out, r)
	}
	return out, nil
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
