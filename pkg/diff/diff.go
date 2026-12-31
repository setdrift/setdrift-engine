// Package diff compares two snapshots, two clusters or one cluster at two times, pairing resources by group, kind, namespace and name and comparing their normalized manifests field by field
// for each difference it says what it can tell from the snapshots, who manages the resource on each side, whether only the clusters' own values (name, region, account) differ, and whether a Helm chart version or API version does
// both snapshots are normalized and redacted, so server defaults, status and secret values never show up as differences, Secrets compare by key
package diff

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/api/resource"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	"setdrift.io/setdrift-engine/pkg/normalize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/portability"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Options holds what tunes the comparison, the diff command fills it from its flags
type Options struct {
	// NamespaceMap pairs a namespace in the first snapshot with its name in the second, for environments that name them differently, like web-staging in A and web in B
	// unmapped namespaces pair by name
	NamespaceMap map[string]string
	// ValueMap pairs any other string of the first cluster's with the second's, set apart as the clusters' own values, like a registry host harbor-a.acme.com in A and harbor-b.acme.com in B
	ValueMap map[string]string
	// LabelA and LabelB name the sides in the result and its reasons, by default the cluster names, with the capture times when they match
	LabelA, LabelB string
	// Capability is the capability map, each side's objects are checked against its own platform with it, nil skips the check
	Capability *capability.Map
	// Translated is set when the differences are sorted through a translation after, with ApplyTranslation, its decisions say how each ServiceAccount's identity moved, so the identity pairing is left out
	Translated bool
}

// Key identifies a resource across the two snapshots, by its namespace in the first
// the API version isnt part of it, two clusters can serve the same kind at different versions
type Key struct {
	// the API group, empty for the core group
	Group string `json:"group,omitempty"`
	// the kind, like Deployment
	Kind string `json:"kind"`
	// the namespace in the first snapshot, empty for a cluster-scoped resource
	Namespace string `json:"namespace,omitempty"`
	// the resource's name
	Name string `json:"name"`
}

// Side describes one snapshot, the cluster it was taken of and when
type Side struct {
	// Label names the side in output, the cluster name, with the capture time when both snapshots are of the same cluster
	Label string `json:"label"`
	// the cluster's name as the snapshot recorded it
	Cluster string `json:"cluster"`
	// when the snapshot was taken, in UTC
	CapturedAt string `json:"capturedAt,omitempty"`
	// the server's kubernetes version
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	// the platform the cluster runs on, like eks or gke
	Platform string `json:"platform,omitempty"`
	// the cloud region, when known
	Region string `json:"region,omitempty"`
	// the cloud account, GCP project or Azure subscription, when known
	Account string `json:"account,omitempty"`
	// AccountKind words what Account is on its cloud, account (AWS), project (GCP) or subscription (Azure)
	AccountKind string `json:"accountKind,omitempty"`
	// ImageAccount and ImageRegion are the AWS account and region the side's ECR image hosts name, read only when the cluster's metadata is missing either
	// theyre the registry's, not the cluster's, so theyre used only to compare image hosts
	ImageAccount string `json:"imageAccount,omitempty"`
	ImageRegion  string `json:"imageRegion,omitempty"`
	// PlatformObjects counts the platform's own objects (EKS's, kind's), which arent compared since each platform creates its own
	PlatformObjects int `json:"platformObjects"`
}

// Object is one side of a resource, as the result shows it
type Object struct {
	// the key the resource is paired by
	Key Key `json:"key"`
	// the API version the snapshot read it at
	APIVersion string `json:"apiVersion"`
	// Namespace is the resource's namespace in this snapshot, which differs from Key.Namespace in the second snapshot under NamespaceMap
	Namespace string `json:"namespace,omitempty"`
	// Manager says who manages it, like "Argo CD payments", "Helm shop/web", "Flux flux-system/apps", "operator Kafka/main" or "applied by hand"
	Manager string `json:"manager"`
	// Source is the provenance source in lower case, like helm or unmanaged
	Source string `json:"source"`
}

// Field is one differing field, A or B is nil where the field is absent
type Field struct {
	// the dotted path to the field, like spec.replicas
	Path string `json:"path"`
	// the value on the first side
	A any `json:"a,omitempty"`
	// the value on the second side
	B any `json:"b,omitempty"`
	// Keys are Path's steps as managedFields names them, "f:spec" for a map key, "n:web" for the item named web of a list, "v:\"get\"" for the string get of a set, "i:0" for an index
	Keys []string `json:"-"`
}

// Change is a resource in both snapshots whose manifests differ
type Change struct {
	// the resource in the first snapshot
	A Object `json:"a"`
	// the resource in the second snapshot
	B Object `json:"b"`
	// Fields differ even with each cluster's own values (its name, region, account, mapped namespaces) set aside
	Fields []Field `json:"fields,omitempty"`
	// EnvFields differ only in those values
	EnvFields []Field `json:"envFields,omitempty"`
	// Reasons are what the snapshots tell about why it differs
	Reasons []string `json:"reasons,omitempty"`
}

// EnvOnly tells if the resource differs only in the clusters' own values
func (c Change) EnvOnly() bool { return len(c.Fields) == 0 }

// Result is the comparison of two snapshots, what Compare gives back
type Result struct {
	// the first snapshot's side
	A Side `json:"a"`
	// the second snapshot's side
	B Side `json:"b"`
	// Identical counts the resources in both with the same manifest
	Identical int `json:"identical"`
	// the resources in both whose manifests differ
	Changed []Change `json:"changed,omitempty"`
	// the resources only the first snapshot has
	OnlyA []Object `json:"onlyA,omitempty"`
	// the resources only the second snapshot has
	OnlyB []Object `json:"onlyB,omitempty"`
	// Nodes lists how the clusters' nodes differ in shape (count, instance types, zones, allocatable capacity)
	// nodes come and go with autoscaling, so these dont count as differences for Same
	Nodes []NodeChange `json:"nodes,omitempty"`
	// NodesUnknown names the sides whose nodes the snapshot lacks, read from a directory or with credentials that cant list nodes
	NodesUnknown []string `json:"nodesUnknown,omitempty"`
	// Profile lists how the clusters differ as infrastructure (cloud, region, network, components, ingress and gateway classes, CSI drivers, workload identity, node pools), shown and not counted, since each cluster has its own
	Profile []NodeChange `json:"profile,omitempty"`
	// Limited says what the comparison left out because a side read only some namespaces
	// only what both read is compared, so no resource shows as in one side only for not having been read in the other
	Limited []string `json:"limited,omitempty"`
	// UnreadGroups are an agent side's UNREAD_GROUPS and UNREAD_AGGREGATED_RESOURCE findings, each with its side's label: the API groups the agent couldn't read and how to grant them
	UnreadGroups []string `json:"unreadGroups,omitempty"`
	// LostAccess are the types one side listed and the later side was refused, left out like any unread type, shown and not counted
	LostAccess []LostAccess `json:"lostAccess,omitempty"`
	// NotCompared are the cluster-scoped types a side didnt read because it read only some namespaces, left out of both sides
	NotCompared []Type `json:"notCompared,omitempty"`
	// WontWork are the resources that name another platform's features than their own side's, like an EKS load balancer class in a GKE cluster
	// a migration can look identical and not work, so they count as differences for Same
	WontWork []WontWork `json:"wontWork,omitempty"`
	// NoCounterpart are the features one side runs, like GKE's managed Prometheus, whose counterpart on the other side's cloud the other side doesnt run, from the feature table
	// a feature and its counterpart are a pair and no difference, a missing one counts for Same, like WontWork
	NoCounterpart []FeatureGap `json:"noCounterpart,omitempty"`
	// CounterpartUnknown are the features whose counterpart the other side's snapshot may not show, like one that runs outside the cluster, shown and not counted
	CounterpartUnknown []FeatureGap `json:"counterpartUnknown,omitempty"`
	// Translation is the code of the translation compared through, like te2g, empty without one, see ApplyTranslation in translation.go
	Translation string `json:"translation,omitempty"`
	// AsTranslated counts the resources in both whose every difference the translation sorted out
	AsTranslated int `json:"asTranslated,omitempty"`
	// Translated, Decided and NotMoved are the differences sorted out through it, shown and not counted
	Translated []Sorted `json:"translated,omitempty"`
	Decided    []Sorted `json:"decided,omitempty"`
	NotMoved   []Sorted `json:"notMoved,omitempty"`
	// RanOnce are the bare Pods that run once, applied by the translation and gone from the target, since a finished Pod isnt read, shown and not counted
	RanOnce []Sorted `json:"ranOnce,omitempty"`
	// OnSource are the source's own objects that name another platform's features, already true of it before the translation, shown and not counted
	OnSource []Sorted `json:"onSource,omitempty"`
	// Images says how images were compared, by the digests the Pods run when both snapshots recorded them, else by the reference each spec names
	Images ImageComparison `json:"images"`
}

// the ways images are compared
const (
	// ImagesByDigest compares the digests the Pods run as well as the spec's reference, both snapshots recorded them
	ImagesByDigest = "digest"
	// ImagesByReference compares only the reference each spec names, a tag or a digest, as a snapshot recorded no running digests
	ImagesByReference = "reference"
)

// ImageComparison says how images were compared and why
type ImageComparison struct {
	// By is ImagesByDigest or ImagesByReference
	By string `json:"by"`
	// Why says what made it so, like the side that recorded no running digests
	Why string `json:"why"`
}

// WontWork is a resource on one side that names features its side's platform doesnt have, from the capability map
type WontWork struct {
	// Side is the label of the side its on
	Side string `json:"side"`
	// the resource that wont work
	Object Object `json:"object"`
	// why, one per platform feature it names
	Reasons []string `json:"reasons"`
}

// NodeChange is one way the clusters' nodes differ, what differs and its value on each side
type NodeChange struct {
	// the property that differs, like zones
	What string `json:"what"`
	// its value on the first side
	A string `json:"a"`
	// its value on the second side
	B string `json:"b"`
}

// Same tells if the snapshots match, apart from the clusters' own values
func (r Result) Same() bool {
	// checking if any resource is in one side only, or wont work on its side, or a feature has no counterpart on the other, if so they dont match
	if len(r.OnlyA) > 0 || len(r.OnlyB) > 0 || len(r.WontWork) > 0 || len(r.NoCounterpart) > 0 {
		return false
	}
	// going through the changed resources, looking for one that differs beyond the clusters' own values
	for _, c := range r.Changed {
		// invoking EnvOnly and checking if this one differs in more than those, its defined above
		if !c.EnvOnly() {
			return false
		}
	}
	return true
}

// Counts gives back how many resources differ beyond the clusters' own values, and how many only in them
func (r Result) Counts() (differ, envOnly int) {
	// going through the changed resources, counting each in one of the two
	for _, c := range r.Changed {
		// invoking EnvOnly to tell which of the two this one is, its defined above
		if c.EnvOnly() {
			envOnly++
		} else {
			differ++
		}
	}
	return differ, envOnly
}

// entry is one resource of a snapshot with what the comparison needs about it besides its manifest
type entry struct {
	// the resource as the result shows it
	obj Object
	// the manifest json, decode gives it back decoded, its kept as json so only the manifests that differ are decoded at once
	manifest string
	// the Helm release that installed it, for the chart version in the reasons
	helm *snapshotv1alpha1.HelmRelease
	// volume is a claim's bound volume, from the snapshot's inventory
	volume *snapshotv1alpha1.Volume
	// set when a HorizontalPodAutoscaler scales it, so its replicas are left out
	hpa bool
}

// indexed is a snapshot's resources by key, and what they need from each other
type indexed struct {
	// the resources by key
	entries map[Key]entry
	// how many of the platform's own objects were left out
	platform int
	// mounts lists the workloads mounting each claim, by "namespace/claim"
	mounts map[string][]string
}

// Compare takes snapshot a and snapshot b and compares them, giving back every resource that changed, is in one side only or is identical, and how the nodes differ
// it fails when a snapshot cant be indexed, like a manifest that doesnt parse or two namespaces --map-namespace pairs with the same one
func Compare(a, b *snapshotv1alpha1.Snapshot, opts Options) (Result, error) {
	// invoking side to describe each snapshot, its defined below
	res := Result{A: side(a), B: side(b)}
	// invoking labelSides to settle what each side is called, its defined below
	labelSides(&res, opts)
	back := map[string]string{}
	// turning the namespace map around, so the second snapshot's namespaces can be keyed by the first's names
	for from, to := range opts.NamespaceMap {
		back[to] = from
	}
	// invoking index to key each snapshot's resources, the second one through the turned around map, its defined below
	ia, err := index(a, nil)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", res.A.Label, err)
	}
	ib, err := index(b, back)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", res.B.Label, err)
	}
	as, bs := ia.entries, ib.entries
	// invoking pruneToCommon to keep only the namespaces both sides read, its defined below
	res.Limited = pruneToCommon(a.GetScope(), b.GetScope(), back, res.A.Label, res.B.Label, as, bs)
	// invoking lostAccess to find the types a later side was refused that the earlier one listed, its defined in coverage.go
	res.LostAccess = lostAccess(a, b, back, res.A.Label, res.B.Label)
	// invoking pruneUnread and checking if it left out types a side couldnt list, if so its note is added, its defined below
	if n := pruneUnread(a.GetScope(), b.GetScope(), back, as, bs, res.LostAccess); n != "" {
		res.Limited = append(res.Limited, n)
	}
	// naming each side's API groups its agent couldn't read, so a gap in its RBAC isn't read as nothing being there
	for _, side := range []struct {
		label string
		s     *snapshotv1alpha1.Snapshot
	}{{res.A.Label, a}, {res.B.Label, b}} {
		for _, f := range side.s.GetFindings() {
			if f.GetCode() == snapshot.UnreadGroups || f.GetCode() == snapshot.UnreadAggregatedResource || f.GetCode() == snapshot.UnreadCRDNeedsOptIn {
				res.UnreadGroups = append(res.UnreadGroups, side.label+": "+f.GetMessage())
			}
		}
	}
	// invoking pruneSkipped and checking if it left out cluster-scoped types a side didnt read, if so its note is added, its defined in coverage.go
	var n string
	if res.NotCompared, n = pruneSkipped(a.GetScope(), b.GetScope(), res.A.Label, res.B.Label, as, bs); n != "" {
		res.Limited = append(res.Limited, n)
	}
	res.A.PlatformObjects, res.B.PlatformObjects = ia.platform, ib.platform
	// invoking compareNodes to say how the node summaries differ, its defined below
	res.Nodes, res.NodesUnknown = compareNodes(a.GetInventory().GetNodes(), b.GetInventory().GetNodes(), res.A.Label, res.B.Label)
	// invoking compareFeatures to pair the features of clusters on two clouds, its defined in features.go
	// a side that read only some namespaces, or couldnt list some types, may hold a counterpart in what it didnt read
	partial := len(res.Limited) > 0 || readNamespaces(a.GetScope(), nil) != nil || readNamespaces(b.GetScope(), back) != nil
	fp := compareFeatures(opts.Capability, a, b, res.A.Label, res.B.Label, kinds(as), kinds(bs), partial)
	res.NoCounterpart, res.CounterpartUnknown = fp.gaps, fp.unknown
	leaveOut := fp.leaveOut
	pa, pb := a.GetInventory().GetProfile(), b.GetInventory().GetProfile()
	// checking if a side is from a release before features were recorded, if so every component that release never listed is left out, its absence there says nothing
	if !recordsFeatures(a) || !recordsFeatures(b) {
		// invoking profile.NewComponents for the components the profile lists that release never did, its defined in pkg/profile/since.go
		leaveOut = profile.NewComponents()
		// invoking sinceOld for each side's profile as its compared with that release's, its defined below
		pa, pb = sinceOld(a, pa, leaveOut), sinceOld(b, pb, leaveOut)
	}
	// invoking compareProfiles to say how the clusters differ as infrastructure, leaving out the features the pairing says, its defined below
	res.Profile = compareProfiles(opts.Capability, pa, pb, leaveOut)

	// invoking substitutions to set aside each side's own values, so fields differing only in them count as env fields, its defined below
	subA, subB := substitutions(res.A, opts.NamespaceMap, opts.ValueMap, true), substitutions(res.B, opts.NamespaceMap, opts.ValueMap, false)
	var ids *identities
	var cps *cloudPairs
	// checking if theres no translation to sort the differences through, if so the identities, classes and load balancer settings pair here
	// invoking pairIdentities for what pairs the two sides' workload identity, and pairClouds for their classes and load balancer settings, nil unless theyre on two clouds, theyre defined in identity.go and classes.go
	if !opts.Translated {
		ids = pairIdentities(opts.Capability, a, b, as, bs, res.A.Label, res.B.Label)
		cps = pairClouds(opts.Capability, a, b, res.A.Label, res.B.Label)
	}
	fs := fieldSort{
		nsMap: opts.NamespaceMap,
		subA:  subA,
		subB:  subB,
		ids:   ids,
		// the sides are in different regions or accounts, so values bound to each one differ by design
		apart: res.A.Region != res.B.Region || res.A.Account != res.B.Account,
	}
	fs.hostA[0], fs.hostA[1] = res.A.imageHost()
	fs.hostB[0], fs.hostB[1] = res.B.imageHost()
	// invoking compareImagesBy to settle how images are compared and read each side's running digests, its defined in images.go
	var runA, runB runningImages
	res.Images, runA, runB = compareImagesBy(a, b, back, res.A.Label, res.B.Label)
	// going through the first side's resources in sorted order, sortedKeys is defined below
	for _, k := range sortedKeys(as) {
		ea := as[k]
		eb, ok := bs[k]
		// checking if the second side lacks it, if so its in the first side only
		if !ok {
			res.OnlyA = append(res.OnlyA, ea.obj)
			continue
		}
		var raw []Field
		// checking if the manifests differ as json, if not no field differs, the same json decodes the same
		if ea.manifest != eb.manifest {
			// invoking decode for both and compareKeys to list the fields that differ, theyre defined below
			// invoking WithoutTranslationMark on both, so a translation's stamp isnt a difference, its defined below
			raw = compareKeys("", nil, WithoutTranslationMark(ea.decode()), WithoutTranslationMark(eb.decode()), nil)
		}
		// invoking compareVolumes to compare a claim's bound volumes too, with the workloads that mount it, its defined below
		vol, volWhy := compareVolumes(ea, eb, raw, ia.mounts[ea.obj.Namespace+"/"+ea.obj.Key.Name], res.A.Label, res.B.Label)
		// invoking heldBinding for a ServiceAccount bound in one side's cloud only, which its manifest doesnt show, its defined in identity.go
		var identity []string
		if f, why := ids.heldBinding(k, ea, eb); f != nil {
			vol, identity = append(vol, *f), append(identity, why)
		}
		// invoking digestFields for the containers whose running digests differ, when both sides recorded them, its defined in images.go
		digests := digestFields(k, runA, runB)
		// checking if neither the manifests, the volumes nor the running digests differ, if so its identical
		if len(raw) == 0 && len(vol) == 0 && len(digests) == 0 {
			res.Identical++
			continue
		}
		// invoking change for the pairing of what each cloud names its own way, nil unless the sides are on two clouds, its defined in classes.go
		cc := cps.change(k, ea, eb)
		c := Change{A: ea.obj, B: eb.obj}
		// invoking volumes to set apart a claim's volume class and driver when its classes are the same tier, its defined in classes.go
		c.Fields, c.EnvFields = cc.volumes(vol)
		// invoking split so an annotations map on one side only sorts annotation by annotation, its defined in classes.go
		raw = cc.split(raw)
		// invoking sortFields to sort each differing field into the real differences and those only in the clusters' own values, its defined below
		bound, identity := fs.sortFields(k, ea, eb, cc, raw, &c, identity)
		// invoking exposure for a load balancer whose settings were set apart and whose exposure differs, which always counts, its defined in classes.go
		var exposed []string
		if f, why := cc.exposure(); f != nil {
			c.Fields, exposed = append(c.Fields, *f), []string{why}
		}
		// a running digest that differs always counts, the same reference can name two images
		var ran []string
		if len(digests) > 0 {
			c.Fields, ran = append(c.Fields, digests...), []string{"the running image digests differ, so the same reference names different images on each side"}
		}
		// checking if the only difference was the mapped namespace, if so its identical
		if len(c.Fields) == 0 && len(c.EnvFields) == 0 {
			res.Identical++
			continue
		}
		// invoking reasons to say what the snapshots tell about why it differs, its defined below
		c.Reasons = slices.Concat(reasons(ea, eb, res.A.Label, res.B.Label), volWhy, bound, identity, cc.reasons(), exposed, ran)
		res.Changed = append(res.Changed, c)
	}
	// going through the second side's resources in sorted order, for those the first side lacks
	for _, k := range sortedKeys(bs) {
		// checking if the first side lacks it, if so its in the second side only
		if _, ok := as[k]; !ok {
			res.OnlyB = append(res.OnlyB, bs[k].obj)
		}
	}
	// invoking wontWork to check each side's resources against its own platform, its defined below
	res.WontWork = append(wontWork(opts.Capability, a, as, res.A.Label), wontWork(opts.Capability, b, bs, res.B.Label)...)
	return res, nil
}

// labelSides takes the result and the options, and settles what each side is called
// the same label on both sides, the same cluster twice, gets each side's capture time, and a label given in the options replaces the snapshot's
func labelSides(res *Result, opts Options) {
	// checking if both sides have the same label, the same cluster twice, if so the capture times tell them apart
	if res.A.Label == res.B.Label {
		res.A.Label += " (" + res.A.CapturedAt + ")"
		res.B.Label += " (" + res.B.CapturedAt + ")"
	}
	// checking if labels were given, if so they replace the ones from the snapshots
	if opts.LabelA != "" {
		res.A.Label = opts.LabelA
	}
	// checking if a label was given for side B, if so it replaces the default
	if opts.LabelB != "" {
		res.B.Label = opts.LabelB
	}
}

// fieldSort is what Compare sorts a changed resource's fields by
type fieldSort struct {
	// nsMap pairs the first side's namespaces with the second's, from --map-namespace
	nsMap map[string]string
	// subA and subB set aside each side's own values
	subA, subB substitution
	// ids pairs the two sides' workload identity, nil unless theyre on two clouds
	ids *identities
	// apart is set when the sides are in different regions or accounts
	apart bool
	// hostA and hostB are each side's own ECR registry, account and region, empty when unknown
	hostA, hostB [2]string
}

// sortFields takes a changed resource's differing fields and puts each in c.Fields, a real difference, or c.EnvFields, one only in the clusters' own values
// it gives back the region-bound notes and the identity notes, identity holding what heldBinding said already, for the change's reasons
func (s fieldSort) sortFields(k Key, ea, eb entry, cc *cloudChange, raw []Field, c *Change, identity []string) ([]string, []string) {
	var bound []string
	for _, f := range raw {
		// checking if its the namespace and the map pairs the two, if so thats no difference at all
		if f.Path == "metadata.namespace" && s.nsMap[ea.obj.Namespace] == eb.obj.Namespace {
			continue
		}
		// invoking apply on both values and checking if they match once each side's own values are set aside, its defined below
		if reflect.DeepEqual(s.subA.apply(f.A), s.subB.apply(f.B)) {
			c.EnvFields = append(c.EnvFields, f)
			continue
		}
		// invoking sort to tell if its a side's own identity binding, its defined in identity.go
		paired, why := s.ids.sort(k, f, ea, eb)
		// checking if it said anything, if so the change carries it once, appendOnce is defined in translation.go
		if why != "" {
			identity = appendOnce(identity, why)
		}
		switch {
		case paired:
			// bound to a cloud identity on both sides, each the way its own cloud names one, so its the clusters' own values
			c.EnvFields = append(c.EnvFields, f)
		// invoking sort to tell if its each cloud's own name for the same thing, a storage class of one tier, a counterpart class or a side's own load balancer setting, its defined in classes.go
		case cc.sort(f):
			c.EnvFields = append(c.EnvFields, f)
		case s.apart && regionBound(f.A, f.B):
			// both values are bound to their own region or account, like each cluster's subnet IDs, so its the clusters' own infrastructure
			c.EnvFields = append(c.EnvFields, f)
			bound = append(bound, "region-bound, differs by design: "+f.Path)
		// invoking ownImage to tell if both are the same image in each side's own ECR registry, its defined below
		case s.ownImage(f.A, f.B):
			c.EnvFields = append(c.EnvFields, f)
			bound = append(bound, "region-bound, differs by design: "+f.Path)
		default:
			c.Fields = append(c.Fields, f)
		}
	}
	return bound, identity
}

// wontWork checks one side's resources against its own platform, classified with confidence, and gives back those naming another platform's features
func wontWork(m *capability.Map, s *snapshotv1alpha1.Snapshot, es map[Key]entry, label string) []WontWork {
	// checking if theres no capability map, if so the check is skipped
	if m == nil {
		return nil
	}
	// invoking platform.FromProto to read the side's classification, its defined in pkg/platform/probe.go
	cls := platform.FromProto(s.GetCluster().GetClassification())
	// checking if the platform is known with confidence, a guess would flag the user's objects
	if !cls.Is(cls.Distribution) || cls.Distribution == platform.Unknown {
		return nil
	}
	var objs []capability.Object
	byRef := map[string]Object{}
	// turning each resource into the form the capability map checks, keyed by a ref to find it again
	for _, k := range sortedKeys(es) {
		e := es[k]
		// invoking decode for the decoded manifest, its defined below
		c, _ := e.decode().(map[string]any)
		ref := k.Kind + " " + k.Name
		// checking if its namespaced, if so the ref names its namespace
		if e.obj.Namespace != "" {
			ref = k.Kind + " " + e.obj.Namespace + "/" + k.Name
		}
		objs = append(objs, capability.Object{Ref: ref, Group: k.Group, Kind: k.Kind, Content: c})
		byRef[ref] = e.obj
	}
	var out []WontWork
	// invoking Misfits to find what names another platform's features, its defined in pkg/capability/capability.go
	for _, mf := range m.Misfits(objs, cls.Distribution) {
		out = append(out, WontWork{Side: label, Object: byRef[mf.Ref], Reasons: mf.Reasons})
	}
	return out
}

// side takes a snapshot and describes it, its cluster, when it was taken, platform, region and account
// the region and account come from the classification first, then the AWS inventory, then the cluster's EKS ARN, then the profile
// when either is still unknown, the account and region its ECR image hosts name are kept apart, for comparing image hosts only
func side(s *snapshotv1alpha1.Snapshot) Side {
	c := s.GetCluster()
	sd := Side{
		Label:             c.GetName(),
		Cluster:           c.GetName(),
		KubernetesVersion: c.GetKubernetesVersion(),
		Platform:          c.GetClassification().GetDistribution(),
		Region:            c.GetClassification().GetRegion(),
	}
	// checking if the classification named no distribution, if so the recorded platform is used
	if sd.Platform == "" {
		sd.Platform = c.GetPlatform()
	}
	// checking if the capture time was recorded, if so its shown in UTC
	if t := s.GetCapturedAt(); t != nil {
		sd.CapturedAt = t.AsTime().UTC().Format("2006-01-02 15:04:05Z")
	}
	// checking if the inventory has AWS details, if so they give the account and, when still unknown, the region
	if aws := s.GetInventory().GetAws(); aws != nil {
		sd.Account = aws.GetAccountId()
		// checking if the region is still unknown
		if sd.Region == "" {
			sd.Region = aws.GetRegion()
		}
	}
	// checking if the provider id is an ARN, arn:aws:eks:<region>:<account>:cluster/<name>, if so it fills in what is still unknown
	if parts := strings.Split(c.GetProviderId(), ":"); len(parts) >= 6 && parts[0] == "arn" {
		// checking if the region is still unknown
		if sd.Region == "" {
			sd.Region = parts[3]
		}
		// checking if the account is still unknown
		if sd.Account == "" {
			sd.Account = parts[4]
		}
	}
	cloud := s.GetInventory().GetProfile().GetCloud()
	// checking if the account is still unknown, if so the profile's is used, the GCP project or Azure subscription read from the nodes
	if sd.Account == "" {
		sd.Account = cloud.GetAccount()
	}
	// checking if the account is known, if so its kind is worded by the cloud
	if sd.Account != "" {
		sd.AccountKind = map[string]string{"gcp": "project", "azure": "subscription"}[cloud.GetProvider()]
		// checking if its another cloud, if so its an account, like AWS's
		if sd.AccountKind == "" {
			sd.AccountKind = "account"
		}
	}
	// checking if the region is still unknown, if so the profile's is used
	if sd.Region == "" {
		sd.Region = cloud.GetRegion()
	}
	// checking if the account or region is still unknown, like on a snapshot read from files, if so the one account and region its ECR image hosts agree on are kept, ecrHost is defined below
	if sd.Account == "" || sd.Region == "" {
		sd.ImageAccount, sd.ImageRegion = ecrHost(s)
	}
	return sd
}

// imageHost gives back the account and region of the side's own ECR registry, its metadata's when both are known, else what its image hosts agree on
func (sd Side) imageHost() (account, region string) {
	// checking if the metadata knows both, if so theyre the registry's too
	if sd.Account != "" && sd.Region != "" {
		return sd.Account, sd.Region
	}
	return sd.ImageAccount, sd.ImageRegion
}

// ecrRe matches an ECR registry host, <account>.dkr.ecr.<region>.amazonaws.com, its FIPS form and its China form
var ecrRe = regexp.MustCompile(`\b(\d{12})\.dkr\.ecr(?:-fips)?\.([a-z]{2}(?:-[a-z]+)+-\d)\.amazonaws\.com(?:\.cn)?\b`)

// awsRegistries are the accounts of AWS's own ECR registries, AWS Marketplace's and each region's EKS add-on registry, theyre never a cluster's own
// Marketplace's is in https://docs.aws.amazon.com/marketplace/latest/userguide/container-product-policies.html
// the add-on registries are in https://docs.aws.amazon.com/eks/latest/userguide/add-ons-images.html, eusc-de-east-1's left out since its host is under amazonaws.eu, which ecrRe doesnt match
var awsRegistries = map[string]bool{
	"709825985650": true, "602401143452": true, "877085696533": true, "800184023465": true, "900889452093": true,
	"296578399912": true, "491585149902": true, "761377655185": true, "918309763551": true, "961992271922": true,
	"900612956339": true, "590381155156": true, "455263428931": true, "066635153087": true, "759879836304": true,
	"558608220178": true, "151742754352": true, "013241004608": true, "533267051163": true, "151610086707": true,
	"333609536671": true, "121268973566": true, "730335286997": true,
}

// ecrHost takes a snapshot and gives back the account and region its ECR image hosts name, when every one names the same, or nothing
// the platform's own resources and AWS's own registries are left out, theyre not the cluster's
func ecrHost(s *snapshotv1alpha1.Snapshot) (account, region string) {
	// going through each resource of the snapshot
	for _, r := range s.GetResources() {
		// checking if the platform created it, if so its left out
		if r.GetProvenance().GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			continue
		}
		// going through each ECR host in its manifest
		for _, m := range ecrRe.FindAllStringSubmatch(r.GetManifestJson(), -1) {
			// checking if its one of AWS's own registries, if so its left out
			if awsRegistries[m[1]] {
				continue
			}
			// checking if its the first host
			if account == "" {
				account, region = m[1], m[2]
				continue
			}
			// checking if it names another account or region, if so nothing is inferred
			if m[1] != account || m[2] != region {
				return "", ""
			}
		}
	}
	return account, region
}

// index takes a snapshot and keys its resources, leaving out the platform's own, with the Helm release, bound volume and autoscaling each one needs
// back maps the second snapshot's namespaces to the first's, its nil for the first snapshot
func index(s *snapshotv1alpha1.Snapshot, back map[string]string) (indexed, error) {
	helm := map[string]*snapshotv1alpha1.HelmRelease{}
	// keying the inventory's Helm releases by namespace/name, as a Helm resource's provenance manager names them
	for _, h := range s.GetInventory().GetHelmReleases() {
		helm[h.GetNamespace()+"/"+h.GetName()] = h
	}
	volumes := map[string]*snapshotv1alpha1.Volume{}
	// keying the inventory's volumes by namespace/claim
	for _, v := range s.GetInventory().GetVolumes() {
		volumes[v.GetNamespace()+"/"+v.GetClaim()] = v
	}
	ix := indexed{entries: map[Key]entry{}, mounts: map[string][]string{}}
	// going through each resource of the snapshot
	for _, r := range s.GetResources() {
		p := r.GetProvenance()
		// checking if the platform created it, if so its only counted, each platform creates its own
		if p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			ix.platform++
			continue
		}
		// checking if its being deleted, if so its left out, its on its way out of the cluster, lifecycle.Deleting is in pkg/lifecycle/lifecycle.go
		if lifecycle.Deleting(r) {
			continue
		}
		var m any
		// decoding the manifest, one that doesnt parse is a terminal error naming the resource
		// its decoded again when its compared or checked, keeping every one decoded would hold both snapshots' manifests at once
		if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil {
			return indexed{}, fmt.Errorf("%s %s/%s: %w", r.GetKind(), r.GetNamespace(), r.GetName(), err)
		}
		// invoking kube.Group to take the group out of the API version, its defined in internal/kube/kube.go
		k := Key{Group: kube.Group(r.GetApiVersion()), Kind: r.GetKind(), Namespace: r.GetNamespace(), Name: r.GetName()}
		// checking if the namespace is mapped, if so its keyed by the first snapshot's name
		if ns, ok := back[k.Namespace]; ok {
			k.Namespace = ns
		}
		// checking if its a Namespace object of a mapped namespace, if so its name is keyed by the first snapshot's name too
		if ns, ok := back[k.Name]; ok && k.Group == "" && k.Kind == "Namespace" {
			k.Name = ns
		}
		// checking if the key is already taken, if so thats a terminal error
		if prev, dup := ix.entries[k]; dup {
			// namespace x is mapped to y, and this snapshot has both x and y
			x, y := prev.obj.Namespace, r.GetNamespace()
			// checking if its the Namespace objects themselves, the earlier one's own name is in its manifest
			if k.Kind == "Namespace" && k.Group == "" {
				// invoking mapKey to read that name, its defined below
				name, _ := mapKey(prev.decode(), "metadata", "name")
				x, _ = name.(string)
				y = r.GetName()
			}
			return indexed{}, fmt.Errorf("it has both namespace %s and namespace %s, which --map-namespace pairs with the same one: "+
				"limit the comparison to the mapped namespaces with -n", x, y)
		}
		// invoking Manager and source to say who manages it, theyre defined below
		e := entry{
			obj:      Object{Key: k, APIVersion: r.GetApiVersion(), Namespace: r.GetNamespace(), Manager: Manager(p), Source: source(p.GetSource())},
			manifest: r.GetManifestJson(),
		}
		// checking if Helm manages it, if so its release is looked up by the provenance manager
		if p.GetSource() == snapshotv1alpha1.Source_SOURCE_HELM {
			e.helm = helm[p.GetManager()]
		}
		// checking if its a claim, if so its bound volume is looked up
		if k.Group == "" && k.Kind == "PersistentVolumeClaim" {
			e.volume = volumes[r.GetNamespace()+"/"+r.GetName()]
		}
		// going through its findings, looking for the one saying an autoscaler sets its replicas
		for _, f := range r.GetFindings() {
			// checking if its the finding normalize.ReplicasFromHPA names, its defined in pkg/normalize/normalize.go
			if f.GetCode() == normalize.ReplicasFromHPA {
				e.hpa = true
			}
		}
		// invoking claims to list the claims its pods mount, each one records it as a workload mounting it, its defined below
		for _, claim := range claims(m) {
			key := r.GetNamespace() + "/" + claim
			ix.mounts[key] = append(ix.mounts[key], r.GetKind()+" "+r.GetName())
		}
		ix.entries[k] = e
	}
	return ix, nil
}

// decode gives back the entry's manifest decoded, index checked that it parses
func (e entry) decode() any {
	var m any
	// decoding the manifest, the error is dropped, index gave it back already for any manifest that doesnt parse
	_ = json.Unmarshal([]byte(e.manifest), &m)
	return m
}

// claims takes a decoded manifest and lists the claims its pods mount, for workloads, CronJobs and Pods
func claims(m any) []string {
	var out []string
	// trying each place the pod volumes can be, by kind
	for _, path := range [][]string{
		{"spec", "template", "spec", "volumes"},                        // Deployment, StatefulSet, DaemonSet, Job, ReplicaSet
		{"spec", "jobTemplate", "spec", "template", "spec", "volumes"}, // CronJob
		{"spec", "volumes"}, // Pod
	} {
		v := m
		// stepping down the path, a missing step leaves v nil
		for _, p := range path {
			mm, _ := v.(map[string]any)
			v = mm[p]
		}
		vols, _ := v.([]any)
		// going through the volumes for the ones backed by a claim
		for _, vol := range vols {
			vm, _ := vol.(map[string]any)
			pvc, _ := vm["persistentVolumeClaim"].(map[string]any)
			// checking if this volume names a claim
			if name, _ := pvc["claimName"].(string); name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

// compareVolumes takes two claims' entries, the fields their manifests differ in and the workloads mounting the claim, and compares their bound volumes as the inventory recorded them
// the claim's manifest leaves out what a cluster's defaults set, such as the default storage class, so two claims can match while their volumes dont
// it gives back the differing fields, as "(volume) ..." paths, and why
func compareVolumes(a, b entry, manifestFields []Field, mountedBy []string, la, lb string) ([]Field, []string) {
	va, vb := a.volume, b.volume
	// checking if either side has no bound volume recorded, if so theres no volume to compare
	if va == nil || vb == nil {
		return nil, nil
	}
	named := false
	// checking if the manifests already differ in the storage class they name, so the volume's class isnt reported twice
	for _, f := range manifestFields {
		// checking if this is the storage class field
		if f.Path == "spec.storageClassName" {
			named = true
		}
	}
	var fields []Field
	var why []string
	// add records one volume field when the two sides differ, an empty value shows as absent
	add := func(what, x, y string) {
		// checking if the two values differ
		if x != y {
			// invoking orNil so an empty value shows as absent, its defined below
			fields = append(fields, Field{Path: "(volume) " + what, A: orNil(x), B: orNil(y)})
		}
	}
	// checking if the manifests dont already show a storage class difference, if so the volumes' classes are compared
	if !named {
		add("storageClass", va.GetStorageClass(), vb.GetStorageClass())
		// checking if the volumes' classes differ, if so the reason may be each cluster's default
		if va.GetStorageClass() != vb.GetStorageClass() {
			// invoking mapKey to tell if either claim names a class, its defined below
			_, setA := mapKey(a.decode(), "spec", "storageClassName")
			_, setB := mapKey(b.decode(), "spec", "storageClassName")
			// checking if neither claim names one, if so each cluster's default applied
			if !setA && !setB {
				w := fmt.Sprintf("the claim names no storage class, so each cluster's default applied: %s in %s, %s in %s",
					va.GetStorageClass(), la, vb.GetStorageClass(), lb)
				why = append(why, w)
			}
		}
	}
	add("capacity", va.GetCapacity(), vb.GetCapacity())
	add("driver", va.GetDriver(), vb.GetDriver())
	add("reclaimPolicy", va.GetReclaimPolicy(), vb.GetReclaimPolicy())
	add("volumeMode", va.GetVolumeMode(), vb.GetVolumeMode())
	add("fsType", va.GetFsType(), vb.GetFsType())
	// checking if the volume or its storage class differs and workloads mount it, if so the reasons name them
	if (len(fields) > 0 || named) && len(mountedBy) > 0 {
		why = append(why, "mounted by "+strings.Join(mountedBy, ", "))
	}
	return fields, why
}

// orNil gives back nil for an empty string and the string otherwise, so an empty volume field shows as absent
func orNil(s string) any {
	// checking if the string is empty
	if s == "" {
		return nil
	}
	return s
}

// mapKey takes a decoded document and a path of map keys and gives back the value there, and whether the path exists at all
func mapKey(m any, path ...string) (any, bool) {
	v := m
	// stepping down the path one key at a time
	for _, p := range path {
		mm, ok := v.(map[string]any)
		// checking if this step isnt a map, if so the path doesnt exist
		if !ok {
			return nil, false
		}
		// checking if the map lacks the key, if so the path doesnt exist
		if v, ok = mm[p]; !ok {
			return nil, false
		}
	}
	return v, true
}

// compareNodes takes two node summaries and their sides' labels, and lists how they differ
// a side without a summary is named in the second list instead, and the nodes arent compared
func compareNodes(a, b *snapshotv1alpha1.NodeSummary, la, lb string) ([]NodeChange, []string) {
	var unknown []string
	// checking if side A didnt read its nodes, if so its listed as unknown
	if a == nil {
		unknown = append(unknown, la)
	}
	// checking if side B didnt read its nodes, if so its listed as unknown too
	if b == nil {
		unknown = append(unknown, lb)
	}
	// checking if either side is unknown, if so the nodes arent compared
	if unknown != nil {
		return nil, unknown
	}
	var out []NodeChange
	// add records one node property when the two sides differ
	add := func(what, x, y string) {
		// checking if the two values differ
		if x != y {
			out = append(out, NodeChange{What: what, A: x, B: y})
		}
	}
	// invoking counts and gib to render each property the same way on both sides, theyre defined below
	add("nodes", strconv.Itoa(int(a.GetCount())), strconv.Itoa(int(b.GetCount())))
	add("instance types", counts(a.GetInstanceTypes()), counts(b.GetInstanceTypes()))
	add("node groups", counts(a.GetPools()), counts(b.GetPools()))
	add("zones", counts(a.GetZones()), counts(b.GetZones()))
	add("OS/architecture", counts(a.GetPlatforms()), counts(b.GetPlatforms()))
	add("kubelet versions", counts(a.GetKubeletVersions()), counts(b.GetKubeletVersions()))
	add("allocatable CPU", a.GetCpu(), b.GetCpu())
	add("allocatable memory", gib(a.GetMemory()), gib(b.GetMemory()))
	add("allocatable pods", strconv.FormatInt(a.GetPods(), 10), strconv.FormatInt(b.GetPods(), 10))
	return out, nil
}

// regionBound tells if two field values are both strings holding region- or account-bound values of the same kinds, like two subnet IDs or two ARNs
// values holding an image reference must also match once their registry hosts are taken out, so an image's tag or digest still counts
func regionBound(a, b any) bool {
	sa, okA := a.(string)
	sb, okB := b.(string)
	// invoking portability.SameKinds to compare what each value is bound to, its defined in pkg/portability/portability.go, and imageRest to compare the rest of an image reference, its defined below
	if !okA || !okB || !portability.SameKinds(sa, sb) {
		return false
	}
	ra, imgA := imageRest(sa)
	rb, imgB := imageRest(sb)
	// checking if neither holds an image reference, if so the rest isnt compared, it can name each cluster's own resource, like a Key Vault
	return !imgA && !imgB || ra == rb
}

// imageKinds are the bound kinds that are an image's registry host, the rest of the reference names the image itself
var imageKinds = map[string]bool{"ECR image": true, "Artifact Registry image": true}

// imageRest takes a string and gives it back with its image registry hosts taken out, and whether it held one
func imageRest(s string) (string, bool) {
	found := false
	// invoking portability.Find for each bound value, its defined in pkg/portability/portability.go
	for _, m := range portability.Find(s) {
		// checking if its an image registry host, if so its taken out
		if imageKinds[m.Kind] {
			s, found = strings.ReplaceAll(s, m.Value, ""), true
		}
	}
	return s, found
}

// ownImage tells if two field values are both strings that match once each side's own ECR registry host is taken out, like one image pulled from each cluster's registry
func (s fieldSort) ownImage(a, b any) bool {
	sa, okA := a.(string)
	sb, okB := b.(string)
	// checking if both are strings and both sides' registries are known and differ
	if !okA || !okB || s.hostA[0] == "" || s.hostB[0] == "" || s.hostA == s.hostB {
		return false
	}
	// invoking ownHost to take out each side's own registry host, its defined below
	ra, rb := ownHost(sa, s.hostA), ownHost(sb, s.hostB)
	return ra != sa && rb != sb && ra == rb
}

// ownHost takes a string and a registry's account and region, and gives it back with that registry's ECR hosts taken out
func ownHost(s string, host [2]string) string {
	return ecrRe.ReplaceAllStringFunc(s, func(h string) string {
		// checking if its this registry's host, if so its taken out
		if m := ecrRe.FindStringSubmatch(h); m[1] == host[0] && m[2] == host[1] {
			return ""
		}
		return h
	})
}

// sinceOld takes a side's snapshot, its profile and the components a release before features were recorded never listed, and gives back the profile to compare against a snapshot of that release
// an old side's cloud components are named as the current profile names them, and neither side's network plugin lists one that release never did, like azure-cni-cilium
func sinceOld(s *snapshotv1alpha1.Snapshot, p *snapshotv1alpha1.Profile, leaveOut map[string]bool) *snapshotv1alpha1.Profile {
	// checking if theres no profile, if so theres nothing to compare
	if p == nil {
		return nil
	}
	// checking if its the old side, if so its components are renamed, else its copied so the snapshot keeps its own
	if !recordsFeatures(s) {
		// invoking profile.AsCurrent for the names the current profile gives its components, its defined in pkg/profile/since.go
		p = profile.AsCurrent(p)
	} else {
		p = proto.Clone(p).(*snapshotv1alpha1.Profile)
	}
	// checking if theres a network, if so the network plugins that release never listed are left out
	if p.Network != nil {
		var cni []string
		for _, n := range strings.Split(p.Network.Cni, ", ") {
			if !leaveOut[n] {
				cni = append(cni, n)
			}
		}
		p.Network.Cni = strings.Join(cni, ", ")
	}
	return p
}

// builtIn is the embedded capability map read once, for a compare with no map passed in
var builtIn = sync.OnceValues(capability.Load)

// compareProfiles takes the capability map, two cluster profiles and the components to leave out, and lists how they differ as infrastructure, nil when either is missing
// the map says which node pool taints mark the same capacity on two clouds, nil loads the one built in
func compareProfiles(m *capability.Map, a, b *snapshotv1alpha1.Profile, leaveOut map[string]bool) []NodeChange {
	// checking if either side has no profile, if so the profiles arent compared
	if a == nil || b == nil {
		return nil
	}
	var out []NodeChange
	// add records one property when the two sides differ, "-" standing for a value thats unknown
	add := func(what, x, y string) {
		// checking if the two values differ
		if x != y {
			out = append(out, NodeChange{What: what, A: orDash(x), B: orDash(y)})
		}
	}
	na, nb := a.GetNetwork(), b.GetNetwork()
	add("cloud", a.GetCloud().GetProvider(), b.GetCloud().GetProvider())
	add("region", a.GetCloud().GetRegion(), b.GetCloud().GetRegion())
	add("network plugin", na.GetCni(), nb.GetCni())
	add("network settings", strings.Join(na.GetCniSettings(), ", "), strings.Join(nb.GetCniSettings(), ", "))
	add("pod ranges", strings.Join(na.GetPodCidrs(), ", "), strings.Join(nb.GetPodCidrs(), ", "))
	add("service ranges", strings.Join(na.GetServiceCidrs(), ", "), strings.Join(nb.GetServiceCidrs(), ", "))
	add("kube-proxy mode", na.GetKubeProxyMode(), nb.GetKubeProxyMode())
	add("IP families", strings.Join(na.GetIpFamilies(), ", "), strings.Join(nb.GetIpFamilies(), ", "))
	add("cluster domain", a.GetDns().GetClusterDomain(), b.GetDns().GetClusterDomain())
	// invoking components to render each side's components by role, its defined below
	add("components", components(a.GetComponents(), leaveOut), components(b.GetComponents(), leaveOut))
	// checking if both sides recorded the classes, drivers and identities, a snapshot from before they were read has none of them and isnt compared on them
	if recordsClasses(a) && recordsClasses(b) {
		// invoking classNames to list each side's classes by name and defaultIngress to name its default, theyre defined below
		add("ingress classes", classNames(a.GetIngressClasses()), classNames(b.GetIngressClasses()))
		add("default ingress class", defaultIngress(a), defaultIngress(b))
		add("gateway classes", classNames(a.GetGatewayClasses()), classNames(b.GetGatewayClasses()))
		add("CSI drivers", sorted(a.GetCsiDrivers()), sorted(b.GetCsiDrivers()))
		add("workload identity", sorted(a.GetWorkloadIdentity()), sorted(b.GetWorkloadIdentity()))
	}
	// checking if theres no capability map, if so the one built in is loaded so library callers compare pools as the CLI does
	if m == nil {
		// invoking builtIn to read the embedded map once, its defined above, on an error taints compare as they are
		if l, err := builtIn(); err == nil {
			m = l
		}
	}
	var meaning func(string) string
	// checking if theres a capability map, if so it says what each taint marks
	if m != nil {
		meaning = m.TaintMeaning
	}
	// invoking comparePools to list how the node pools differ, its defined in pools.go
	out = append(out, comparePools(a, b, meaning)...)
	return out
}

// recordsClasses tells if a profile holds any ingress or gateway class, CSI driver or workload identity, which a snapshot from an older version never does
func recordsClasses(p *snapshotv1alpha1.Profile) bool {
	return len(p.GetIngressClasses()) > 0 || len(p.GetGatewayClasses()) > 0 || len(p.GetCsiDrivers()) > 0 || len(p.GetWorkloadIdentity()) > 0
}

// classNames renders ingress or gateway classes by name, sorted, like "alb, nginx"
func classNames(cs []*snapshotv1alpha1.ProfileClass) string {
	names := make([]string, 0, len(cs))
	// collecting each class's name
	for _, c := range cs {
		names = append(names, c.GetName())
	}
	return sorted(names)
}

// defaultIngress names a profile's default IngressClass, empty when it has none
func defaultIngress(p *snapshotv1alpha1.Profile) string {
	// going through the ingress classes, looking for the default
	for _, c := range p.GetIngressClasses() {
		// checking if its the default, if so its named
		if c.GetDefault() {
			return c.GetName()
		}
	}
	return ""
}

// sorted renders values sorted and comma separated, leaving the given slice as it was
func sorted(vs []string) string {
	vs = append([]string(nil), vs...)
	sort.Strings(vs)
	return strings.Join(vs, ", ")
}

// components renders a profile's components by role, sorted, like "cni: cilium, dns: coredns", without those named in leaveOut
func components(cs []*snapshotv1alpha1.ProfileComponent, leaveOut map[string]bool) string {
	parts := make([]string, 0, len(cs))
	// rendering each component as its role, a colon and its name
	for _, c := range cs {
		// checking if its left out, a feature the pairing says
		if leaveOut[c.GetName()] {
			continue
		}
		parts = append(parts, c.GetRole()+": "+c.GetName())
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// kinds gives back the kinds a side's resources have, as kind.group, for the feature table's gaps
func kinds(es map[Key]entry) map[string]bool {
	out := map[string]bool{}
	for k := range es {
		out[k.Kind+"."+k.Group] = true
	}
	return out
}

// orDash gives back s, or "-" when its empty
func orDash(s string) string {
	// checking if its empty, if so its shown as a dash
	if s == "" {
		return "-"
	}
	return s
}

// gib takes a memory quantity and renders it in GiB, like "7.7Gi"
func gib(q string) string {
	v, err := resource.ParseQuantity(q)
	// checking if its not a quantity, if so its shown as it was
	if err != nil {
		return q
	}
	return strconv.FormatFloat(float64(v.Value())/(1<<30), 'f', 1, 64) + "Gi"
}

// counts takes how many nodes have each value and renders it sorted, like "m5.large x3, m5.xlarge x1", or "-" when theres none
func counts(m map[string]int32) string {
	keys := make([]string, 0, len(m))
	// collecting the values so they can be sorted
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	// rendering each value with its count
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s x%d", k, m[k]))
	}
	// checking if no value was rendered, if so its a dash
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

// readNamespaces takes a snapshot's read scope and gives back the set of namespaces it read, by the first snapshot's names (back maps the second's)
// nil means every namespace, the side read the full cluster
func readNamespaces(sc *snapshotv1alpha1.ReadScope, back map[string]string) map[string]bool {
	// checking if the scope is one of the namespace-limited modes from pkg/snapshot/snapshot.go, any other means the full cluster
	switch sc.GetMode() {
	case snapshot.ScopeNamespaces, snapshot.ScopeContextNamespace, snapshot.ScopeReadableNamespaces:
	default:
		return nil
	}
	out := map[string]bool{}
	// adding each namespace read, under the first snapshot's name
	for _, ns := range sc.GetNamespaces() {
		// checking if the namespace is mapped, if so its the first snapshot's name that goes in
		if from, ok := back[ns]; ok {
			ns = from
		}
		out[ns] = true
	}
	return out
}

// pruneToCommon takes both read scopes and both sides' entries and deletes from as and bs what only one side read, giving back notes on what was left out
// when a side read only some namespaces, cluster-scoped resources are left out too, except the Namespace objects of namespaces both read
func pruneToCommon(sa, sb *snapshotv1alpha1.ReadScope, back map[string]string, la, lb string, as, bs map[Key]entry) []string {
	// invoking readNamespaces for each side, its defined above
	na, nb := readNamespaces(sa, nil), readNamespaces(sb, back)
	// checking if both sides read the full cluster, if so theres no resource to prune
	if na == nil && nb == nil {
		return nil
	}
	common := map[string]bool{}
	// checking which sides read only some namespaces, the common ones are those of the limited side, or those both read
	switch {
	case na == nil:
		common = nb
	case nb == nil:
		common = na
	default:
		// keeping the namespaces the second side read too
		for ns := range na {
			// checking if the second side read this one
			if nb[ns] {
				common[ns] = true
			}
		}
	}
	// keep tells if a resource is in what both sides read
	keep := func(k Key) bool {
		// checking if its cluster-scoped
		if k.Namespace == "" {
			// a Namespace object of a namespace both read stays, other cluster-scoped resources need the full cluster on both sides
			return k.Group == "" && k.Kind == "Namespace" && common[k.Name]
		}
		return common[k.Namespace]
	}
	dropped := 0
	// deleting from both sides what isnt kept, counting it for the note
	for _, m := range []map[Key]entry{as, bs} {
		// going through each resource of this side
		for k := range m {
			// checking if its outside what both read
			if !keep(k) {
				delete(m, k)
				dropped++
			}
		}
	}
	// limitedBy tells if a side was limited by its credentials rather than by -n
	// -n on both sides alike is what was asked, so it gets no note
	limitedBy := func(sc *snapshotv1alpha1.ReadScope) bool {
		return sc.GetMode() == snapshot.ScopeContextNamespace || sc.GetMode() == snapshot.ScopeReadableNamespaces
	}
	// both sides read the same namespaces only when both were limited to the same set, a full side against a limited one always leaves something out
	sameSets := na != nil && nb != nil && len(na) == len(nb) && len(common) == len(na)
	// checking if neither side was limited by its credentials and they read the same namespaces, if so theres no note
	if !limitedBy(sa) && !limitedBy(sb) && sameSets {
		return nil
	}
	var notes []string
	// writing a note for each side that read only some namespaces, with why and what it couldnt read
	for _, side := range []struct {
		label string
		sc    *snapshotv1alpha1.ReadScope
		read  map[string]bool
	}{{la, sa, na}, {lb, sb, nb}} {
		// checking if this side read the full cluster, if so it gets no note
		if side.read == nil {
			continue
		}
		// invoking scopeReason to say why this side read only those, its defined below
		n := fmt.Sprintf("%s read only namespaces %s (%s)", side.label, strings.Join(slices.Sorted(maps.Keys(side.read)), ", "), scopeReason(side.sc.GetMode()))
		// checking if some namespaces werent readable there, if so the note names them
		if len(side.sc.GetUnreadable()) > 0 {
			n += fmt.Sprintf("; not readable there: %s", strings.Join(side.sc.GetUnreadable(), ", "))
		}
		notes = append(notes, n)
	}
	// checking if the sides have no namespace in common, if so the note says no resource was compared, otherwise it says what was
	if len(common) == 0 {
		notes = append(notes, "the two sides read no namespace in common, so no objects were compared")
	} else {
		notes = append(notes, fmt.Sprintf("compared namespaces %s only, and no cluster-scoped resources; %d resources outside them were left out",
			strings.Join(slices.Sorted(maps.Keys(common)), ", "), dropped))
	}
	return notes
}

// scopeReason takes a read scope mode and says why a side read only some namespaces, for the notes
func scopeReason(mode string) string {
	// checking which namespace-limited mode it is
	switch mode {
	case snapshot.ScopeNamespaces:
		return "as asked (-n)"
	case snapshot.ScopeContextNamespace:
		return "its credentials may not list namespaces, so its kubeconfig context's namespace"
	case snapshot.ScopeReadableNamespaces:
		return "the ones its credentials can read"
	}
	return ""
}

// pruneUnread takes both read scopes and both sides' entries and deletes from as and bs the resources of a type either side couldnt list, where it couldnt
// that way they dont show as in one side only, and it gives back a note on what was dropped, empty when no resource was
// the resources of a type lost holds are counted in it, not in the note
func pruneUnread(sa, sb *snapshotv1alpha1.ReadScope, back map[string]string, as, bs map[Key]entry, lost []LostAccess) string {
	// gk is a resource type, its group and kind
	type gk struct{ group, kind string }
	// all holds the types a side couldnt list anywhere, in holds the namespaces where a side couldnt list a type
	all := map[gk]bool{}
	in := map[gk]map[string]bool{}
	// whole holds the namespaces a side read nothing in, excluded by its settings
	whole := map[string]bool{}
	// groups holds the API groups a side couldnt discover, so none of their types were listed
	groups := map[string]bool{}
	// add records one unread type, b says its from the second side, so its namespace goes through back
	add := func(u *snapshotv1alpha1.Unread, b bool) {
		k := gk{u.GetGroup(), u.GetKind()}
		// checking if its a whole group, an entry with no kind, if so every type of the group is left out
		if u.GetKind() == "" {
			groups[u.GetGroup()] = true
			return
		}
		// checking if it couldnt be listed anywhere, if so the type is left out everywhere
		if u.GetNamespace() == "" {
			all[k] = true
			return
		}
		ns := u.GetNamespace()
		// checking if its the second side and the namespace is mapped, if so its the first snapshot's name that goes in
		if from, ok := back[ns]; b && ok {
			ns = from
		}
		// checking if its every type in the namespace, if so the whole namespace is left out, its Namespace object too
		if u.GetKind() == snapshot.UnreadAllKinds {
			whole[ns] = true
			return
		}
		// checking if this type has no namespace recorded yet
		if in[k] == nil {
			in[k] = map[string]bool{}
		}
		in[k][ns] = true
	}
	// recording the first side's unread types, then the second's
	for _, u := range sa.GetUnread() {
		add(u, false)
	}
	// adding what side B couldnt read, marked as side B
	for _, u := range sb.GetUnread() {
		add(u, true)
	}
	// checking if both sides could list every type, if so theres no resource to drop
	if len(all)+len(in)+len(whole)+len(groups) == 0 {
		return ""
	}
	dropped := map[string]int{}
	// deleting from both sides the resources of an unread type, counting them by kind
	for _, m := range []map[Key]entry{as, bs} {
		// going through each resource of this side
		for k := range m {
			t := gk{k.Group, k.Kind}
			// checking if its type couldnt be listed anywhere or in its namespace
			// or its in a namespace left out whole, or is that namespace's Namespace object, or its group couldnt be discovered
			if all[t] || in[t][k.Namespace] || whole[k.Namespace] || (t == gk{"", "Namespace"} && whole[k.Name]) || groups[k.Group] {
				delete(m, k)
				// invoking countLost and checking if a lost access covers it, if so its counted there, its defined in coverage.go
				if !countLost(lost, k) {
					dropped[k.Kind]++
				}
			}
		}
	}
	// checking if no resource was dropped, if so theres no note
	if len(dropped) == 0 {
		return ""
	}
	var kinds []string
	// listing each kind dropped with how many
	for kind, n := range dropped {
		kinds = append(kinds, fmt.Sprintf("%s (%d)", kind, n))
	}
	sort.Strings(kinds)
	return "left out where a side could not list them: " + strings.Join(kinds, ", ")
}

// Manager takes a resource's provenance and names who manages it, for people, like "Helm shop/web" or "applied by hand"
func Manager(p *snapshotv1alpha1.Provenance) string {
	var name string
	// checking which source manages it, anything not listed was applied by hand
	switch p.GetSource() {
	case snapshotv1alpha1.Source_SOURCE_ARGO_CD:
		name = "Argo CD"
	case snapshotv1alpha1.Source_SOURCE_FLUX:
		name = "Flux"
	case snapshotv1alpha1.Source_SOURCE_HELM:
		name = "Helm"
	case snapshotv1alpha1.Source_SOURCE_OPERATOR:
		name = "operator"
	case snapshotv1alpha1.Source_SOURCE_PLATFORM:
		name = "platform"
	case snapshotv1alpha1.Source_SOURCE_CI_CD:
		name = "CI/CD"
	case snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC:
		name = "Config Sync"
	default:
		return "applied by hand"
	}
	// checking if the provenance names the manager, if so it follows the source
	if m := p.GetManager(); m != "" {
		return name + " " + m
	}
	return name
}

// source takes a provenance source and gives back its name in lower case without the SOURCE_ prefix, an unspecified one counts as unmanaged
func source(s snapshotv1alpha1.Source) string {
	// checking if no source was recorded, if so its unmanaged
	if s == snapshotv1alpha1.Source_SOURCE_UNSPECIFIED {
		s = snapshotv1alpha1.Source_SOURCE_UNMANAGED
	}
	return strings.ToLower(strings.TrimPrefix(s.String(), "SOURCE_"))
}

// reasons takes both sides of a changed resource and their labels and says what the snapshots tell about why it differs
func reasons(a, b entry, la, lb string) []string {
	var out []string
	// checking if different managers manage it
	if a.obj.Manager != b.obj.Manager {
		out = append(out, fmt.Sprintf("managed differently: %s in %s, %s in %s", a.obj.Manager, la, b.obj.Manager, lb))
	}
	// checking if an autoscaler scales it on one side only, so its replicas were left out there
	if a.hpa != b.hpa {
		in := la
		// checking if its the second side the autoscaler is on
		if b.hpa {
			in = lb
		}
		out = append(out, fmt.Sprintf("a HorizontalPodAutoscaler scales it in %s only, so its replicas are left out there", in))
	}
	// checking if the two clusters served it at different API versions
	if a.obj.APIVersion != b.obj.APIVersion {
		out = append(out, fmt.Sprintf("read as %s in %s, %s in %s", a.obj.APIVersion, la, b.obj.APIVersion, lb))
	}
	// checking if Helm installed it on both sides, if so the chart versions are compared
	if a.helm != nil && b.helm != nil {
		ca, cb := a.helm.GetChart()+" "+a.helm.GetChartVersion(), b.helm.GetChart()+" "+b.helm.GetChartVersion()
		// checking if the charts differ, if not its the release values or a change after install
		if ca != cb {
			out = append(out, fmt.Sprintf("Helm chart %s in %s, %s in %s", ca, la, cb, lb))
		} else {
			out = append(out, fmt.Sprintf("same Helm chart (%s): the release values differ, or the resource was changed after install", ca))
		}
	}
	return out
}

// Fields takes two decoded JSON documents and lists the fields that differ between them, in path order, pairing the items of named lists (containers, env, ports, volumes) by name
// compareKeys does the work, its defined below, and pkg/verify/dryrun.go uses it to compare a dry-run result with the live object
func Fields(a, b any) []Field { return compareKeys("", nil, a, b, nil) }

// WithoutTranslationMark gives back a manifest without the annotations a translation keeps for itself, the one it stamps on every object it applies, on the object and on its Pod template, and a class's record of its original
// it copies only the maps it changes, the manifest itself is left as it is
func WithoutTranslationMark(m any) any {
	// strip takes a value and the path to an annotations map below it, and gives back the value with the translation's annotations removed there
	var strip func(v any, path []string) any
	strip = func(v any, path []string) any {
		// checking if the value isnt a map, if so theres no annotation below it
		mv, ok := v.(map[string]any)
		if !ok {
			return v
		}
		// checking if the path is used up, if so this is the annotations map
		if len(path) == 0 {
			_, a := mv[capability.TranslationAnnotation]
			_, b := mv[capability.SourceClassAnnotation]
			// checking if neither annotation is set, if so the map is kept as it is
			if !a && !b {
				return v
			}
			out := maps.Clone(mv)
			delete(out, capability.TranslationAnnotation)
			delete(out, capability.SourceClassAnnotation)
			// checking if the annotations were the only ones, if so the map goes too
			if len(out) == 0 {
				return nil
			}
			return out
		}
		// stepping down to the next key of the path
		child, has := mv[path[0]]
		// checking if the key is missing, if so the value is kept as it is
		if !has {
			return v
		}
		nc := strip(child, path[1:])
		// checking if the child came back unchanged, if so the value is kept as it is
		if reflect.DeepEqual(nc, child) {
			return v
		}
		out := maps.Clone(mv)
		// checking if the child was removed, if so its key goes too
		if nc == nil {
			delete(out, path[0])
			// a map the stamp alone was in, like a template's metadata, goes too, as it was before the translation
			if len(out) == 0 {
				return nil
			}
		} else {
			out[path[0]] = nc
		}
		return out
	}
	// stripping each place a translation stamps its annotations
	for _, p := range [][]string{
		{"metadata", "annotations"},
		{"spec", "template", "metadata", "annotations"},
		{"spec", "jobTemplate", "metadata", "annotations"},
		{"spec", "jobTemplate", "spec", "template", "metadata", "annotations"},
	} {
		m = strip(m, p)
	}
	return m
}

// compareKeys takes a and b under path, with steps as path's managedFields keys (Field.Keys), and appends to out the fields that differ, in path order
// it goes down maps and lists, a value of different types on the two sides is one differing field
func compareKeys(path string, steps []string, a, b any, out []Field) []Field {
	// checking if the two are equal, if so no field below differs
	if reflect.DeepEqual(a, b) {
		return out
	}
	// checking what kind of value a is, maps and lists are compared entry by entry when b is the same kind
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		// checking if b isnt a map, if so the value differs as one field
		if !ok {
			break
		}
		keys := map[string]bool{}
		// collecting the keys of both maps
		for k := range av {
			keys[k] = true
		}
		// adding the keys only side B has
		for k := range bv {
			keys[k] = true
		}
		sorted := slices.Sorted(maps.Keys(keys))
		// invoking redact.PairLabels to show a key that looks like a secret as its stand-in, numbered as a report against side B numbers it, its defined in pkg/redact/label.go
		labels := redact.PairLabels(slices.Collect(maps.Keys(av)), slices.Collect(maps.Keys(bv)))
		// comparing each key in sorted order, join, shown and step are defined below
		for _, k := range sorted {
			// checking if its a Role's or ClusterRole's rules, if so they compare as a set, rbacRoot and compareRules are defined below
			if k == "rules" && path == "" && rbacRoot(av) && rbacRoot(bv) {
				out = compareRules(join(path, k), step(steps, "f:"+k), av[k], bv[k], out)
				continue
			}
			out = compareKeys(join(path, shown(labels, k)), step(steps, "f:"+k), av[k], bv[k], out)
		}
		return out
	case []any:
		bv, ok := b.([]any)
		// checking if b isnt a list, if so the value differs as one field
		if !ok {
			break
		}
		// invoking byName and checking if both lists are of named items (containers, env, ports, volumes), if so they pair by name, its defined below
		if na, nb := byName(av), byName(bv); na != nil && nb != nil {
			names := map[string]bool{}
			// collecting the names of both lists
			for k := range na {
				names[k] = true
			}
			// adding the names only side B has
			for k := range nb {
				names[k] = true
			}
			sorted := slices.Sorted(maps.Keys(names))
			// invoking redact.PairLabels so a name that looks like a secret isnt shown in the path, numbered as a report against side B numbers it, the steps keep it to find the field, its defined in pkg/redact/label.go
			labels := redact.PairLabels(slices.Collect(maps.Keys(na)), slices.Collect(maps.Keys(nb)))
			// comparing each named item in sorted order
			for _, n := range sorted {
				out = compareKeys(path+"["+shown(labels, n)+"]", step(steps, "n:"+n), na[n], nb[n], out)
			}
			return out
		}
		// comparing the items by index, up to the longer list, a missing item is nil
		for i := 0; i < max(len(av), len(bv)); i++ {
			var x, y any
			// checking if a has an item at this index
			if i < len(av) {
				x = av[i]
			}
			// checking if b has an item at this index
			if i < len(bv) {
				y = bv[i]
			}
			out = compareKeys(path+"["+strconv.Itoa(i)+"]", step(steps, "i:"+strconv.Itoa(i)), x, y, out)
		}
		return out
	}
	return append(out, Field{Path: path, A: a, B: b, Keys: steps})
}

// ruleSets are a policy rule's lists whose order means nothing, each compares as a set of strings
var ruleSets = map[string]bool{"apiGroups": true, "resources": true, "verbs": true, "resourceNames": true, "nonResourceURLs": true}

// rbacRoot takes a manifest and tells if its a Role or ClusterRole, whose rules grant the same access in any order
func rbacRoot(m map[string]any) bool {
	kind, _ := m["kind"].(string)
	api, _ := m["apiVersion"].(string)
	return (kind == "Role" || kind == "ClusterRole") && strings.HasPrefix(api, "rbac.authorization.k8s.io/")
}

// compareRules takes two rules lists under path and appends to out how they differ as sets, so one rule added among others is one added field rather than every later rule shifted by one
// a rule on both sides, its lists in any order, is no difference, the rest pair by shared API groups or resources and compare list by list, an unpaired rule is added or removed whole
// paths and steps use the second side's index for a paired or added rule and the first side's for a removed one
// equal rules are found by their canonical form and pairs by the strings they share, so the time grows with the rules and what they share, not with every two rules
func compareRules(path string, steps []string, a, b any, out []Field) []Field {
	av, aok := a.([]any)
	bv, bok := b.([]any)
	// checking if either side isnt a list, if so they compare as any other value, compareKeys is defined above
	if !aok || !bok {
		return compareKeys(path, steps, a, b, out)
	}
	// invoking matchRules for the rules left over on each side once equal ones are matched, its defined below
	leftA, leftB := matchRules(av, bv)
	// one is a field to append, at the index it sorts by
	type one struct {
		at     int
		fields []Field
	}
	var found []one
	// invoking pairRules to pair the left over rules, its defined below
	pairs := pairRules(av, bv, leftA, leftB)
	pairedB := map[int]bool{}
	// going through the left over first side rules, each paired or removed whole
	for n, i := range leftA {
		best := pairs[n]
		// checking if no rule shares anything with it, if so its removed whole
		if best < 0 {
			found = append(found, one{i, []Field{{Path: path + "[" + strconv.Itoa(i) + "]", A: av[i], Keys: step(steps, "i:"+strconv.Itoa(i))}}})
			continue
		}
		pairedB[best] = true
		// invoking compareRule to compare the pair list by list, its defined below
		found = append(found, one{best, compareRule(path+"["+strconv.Itoa(best)+"]", step(steps, "i:"+strconv.Itoa(best)), av[i], bv[best], nil)})
	}
	// adding the second side rules no rule paired with, each added whole
	for _, j := range leftB {
		if !pairedB[j] {
			found = append(found, one{j, []Field{{Path: path + "[" + strconv.Itoa(j) + "]", B: bv[j], Keys: step(steps, "i:"+strconv.Itoa(j))}}})
		}
	}
	sort.SliceStable(found, func(x, y int) bool { return found[x].at < found[y].at })
	for _, f := range found {
		out = append(out, f.fields...)
	}
	return out
}

// matchRules takes two rules lists and matches each first side rule, in order, with the first second side rule not matched yet that grants the same access, as sameRule tells
// it gives back the indexes of the rules left over on each side, in order
// rules that grant the same access have the same canonical form (ruleKey), so each rule is looked up by it rather than compared with every other
func matchRules(av, bv []any) (leftA, leftB []int) {
	// byKey holds, for each canonical form, the second side rules with it not matched yet, in order
	byKey := map[string][]int{}
	for j, x := range bv {
		k := ruleKey(x)
		byKey[k] = append(byKey[k], j)
	}
	usedB := make([]bool, len(bv))
	// going through the first side rules, taking the first second side rule of the same form that sameRule confirms
	for i, r := range av {
		k := ruleKey(r)
		q := byKey[k]
		j := slices.IndexFunc(q, func(x int) bool { return sameRule(r, bv[x]) })
		// checking if theres no equal rule left, if so this one is left over
		if j < 0 {
			leftA = append(leftA, i)
			continue
		}
		usedB[q[j]] = true
		byKey[k] = slices.Delete(q, j, j+1)
	}
	// collecting the second side rules no first side rule matched
	for j := range bv {
		if !usedB[j] {
			leftB = append(leftB, j)
		}
	}
	return leftA, leftB
}

// ruleKey takes a rule and gives back its canonical form, the same for two rules sameRule takes as equal
// the lists in ruleSets that hold only strings are sorted sets, a missing one empty, and anything else is written as canonical writes it
func ruleKey(r any) string {
	var b strings.Builder
	m, ok := r.(map[string]any)
	// checking if its not a map, if so it compares as any other value
	if !ok {
		b.WriteString("v")
		canonical(&b, r)
		return b.String()
	}
	b.WriteString("r{")
	// going through the keys in order, the set lists always, missing ones empty
	keys := slices.Collect(maps.Keys(m))
	for k := range ruleSets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		// checking if its a list whose order means nothing and holds only strings, if so its written as a sorted set, invoking stringSet, its defined below
		if set, ok := stringSet(m[k]); ruleSets[k] && ok {
			b.WriteString(strconv.Quote(k) + ":s[")
			for _, v := range slices.Sorted(maps.Keys(set)) {
				b.WriteString(strconv.Quote(v) + ",")
			}
			b.WriteString("],")
			continue
		}
		// checking if its missing or null, compareKeys takes those as equal
		if m[k] == nil {
			continue
		}
		b.WriteString(strconv.Quote(k) + ":")
		canonical(&b, m[k])
		b.WriteString(",")
	}
	b.WriteString("}")
	return b.String()
}

// canonical writes v to b so that two values compareKeys finds no field in are written the same
// a map's keys go in order, a missing or null one left out, a list of named items goes by name as byName pairs it, any other list by index, and anything else with its type
func canonical(b *strings.Builder, v any) {
	switch x := v.(type) {
	case map[string]any:
		b.WriteString("{")
		for _, k := range slices.Sorted(maps.Keys(x)) {
			// checking if its null, compareKeys takes it as missing
			if x[k] == nil {
				continue
			}
			b.WriteString(strconv.Quote(k) + ":")
			canonical(b, x[k])
			b.WriteString(",")
		}
		b.WriteString("}")
	case []any:
		// invoking byName to check if its a list of named items, if so its written by name, its defined below
		if named := byName(x); named != nil {
			b.WriteString("n{")
			for _, n := range slices.Sorted(maps.Keys(named)) {
				b.WriteString(strconv.Quote(n) + ":")
				canonical(b, named[n])
				b.WriteString(",")
			}
			b.WriteString("}")
			return
		}
		b.WriteString("[")
		for _, it := range x {
			canonical(b, it)
			b.WriteString(",")
		}
		b.WriteString("]")
	case string:
		b.WriteString(strconv.Quote(x))
	default:
		fmt.Fprintf(b, "%T:%#v", v, v)
	}
}

// pairLists are a rule's lists that say what its about, the strings two rules share in them are how alike they are (overlap)
var pairLists = []string{"apiGroups", "resources", "nonResourceURLs"}

// maxPairWork is the most times pairRules counts a shared string, about 30 ms of work, every rule of 4,000 on each side sharing one API group stays under it
// a list past it, only a hostile one, has its rules left over after that added and removed whole, still the right set of differences, so a diff never stalls
const maxPairWork = 1 << 24

// pairRules takes the rules left over on each side and gives back, for each first side one in order, the second side rule it pairs with, or -1 for none
// each pairs with the second side rule not paired yet sharing the most API groups, resources and URLs with it, the first of them on a tie, and none when none shares any
// thats what comparing it with each such rule would give, but each rule only meets the rules sharing a string with it, through an index of the strings, up to maxPairWork
func pairRules(av, bv []any, leftA, leftB []int) []int {
	// holders lists, for each list and string, the places in leftB of the rules holding it, in order
	holders := map[[2]string][]int{}
	for p, j := range leftB {
		// invoking aboutStrings, its defined below
		for _, s := range aboutStrings(bv[j]) {
			holders[s] = append(holders[s], p)
		}
	}
	paired := make([]bool, len(leftB))
	counts := make([]int, len(leftB))
	var touched []int
	out := make([]int, len(leftA))
	work := 0
	// going through the first side rules in order, counting the strings each shares with every unpaired rule that holds one
	for n, i := range leftA {
		out[n] = -1
		// checking if the work is past its bound, if so this rule and the rest pair with none
		if work > maxPairWork {
			continue
		}
		touched = touched[:0]
		for _, s := range aboutStrings(av[i]) {
			work += len(holders[s])
			for _, p := range holders[s] {
				// checking if its paired already
				if paired[p] {
					continue
				}
				// checking if its the first string this rule shares with it
				if counts[p] == 0 {
					touched = append(touched, p)
				}
				counts[p]++
			}
		}
		best, score := -1, 0
		// going through the rules it shares a string with, taking the one sharing the most, the first on a tie, and clearing the counts
		for _, p := range touched {
			if c := counts[p]; c > score || c == score && p < best {
				best, score = p, c
			}
			counts[p] = 0
		}
		if best >= 0 {
			paired[best] = true
			out[n] = leftB[best]
		}
	}
	return out
}

// aboutStrings takes a rule and gives back the strings of its pairLists, each with its list, once each, as overlap counts them
func aboutStrings(r any) [][2]string {
	m, _ := r.(map[string]any)
	var out [][2]string
	for _, k := range pairLists {
		set, _ := stringSet(m[k])
		for v := range set {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// compareRule takes two rules that pair and appends to out how they differ, the lists in ruleSets as sets and anything else as compareKeys does
func compareRule(path string, steps []string, a, b any, out []Field) []Field {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	// checking if either isnt a map, if so they compare as any other value
	if !aok || !bok {
		return compareKeys(path, steps, a, b, out)
	}
	keys := map[string]bool{}
	// collecting the keys of both rules
	for k := range am {
		keys[k] = true
	}
	// adding the keys only side B has
	for k := range bm {
		keys[k] = true
	}
	sorted := slices.Sorted(maps.Keys(keys))
	// invoking redact.PairLabels to show a key that looks like a secret as its stand-in, numbered as a report against side B numbers it, its defined in pkg/redact/label.go
	labels := redact.PairLabels(slices.Collect(maps.Keys(am)), slices.Collect(maps.Keys(bm)))
	for _, k := range sorted {
		// checking if its one of the lists whose order means nothing, if so it compares as a set, invoking compareSet, its defined below
		if ruleSets[k] {
			out = compareSet(join(path, k), step(steps, "f:"+k), am[k], bm[k], out)
			continue
		}
		out = compareKeys(join(path, shown(labels, k)), step(steps, "f:"+k), am[k], bm[k], out)
	}
	return out
}

// compareSet takes two lists of strings whose order means nothing and appends a field for each string only one side has, path[value] with the step v:"value" as managedFields names a set item
// a value thats not a list of strings on either side compares as compareKeys does
func compareSet(path string, steps []string, a, b any, out []Field) []Field {
	as, aok := stringSet(a)
	bs, bok := stringSet(b)
	// checking if either isnt a list of strings, if so they compare as any other value, stringSet is defined below
	if !aok || !bok {
		return compareKeys(path, steps, a, b, out)
	}
	all := map[string]bool{}
	// collecting the strings of both sides
	for v := range as {
		all[v] = true
	}
	// adding the strings only side B has
	for v := range bs {
		all[v] = true
	}
	sorted := slices.Sorted(maps.Keys(all))
	// invoking redact.SiblingLabels so a string that looks like a secret isnt shown in the path, its defined in pkg/redact/label.go
	labels := redact.SiblingLabels(sorted)
	for _, v := range sorted {
		// checking if both sides have it, if so its no difference
		if as[v] && bs[v] {
			continue
		}
		f := Field{Path: path + "[" + shown(labels, v) + "]", Keys: step(steps, "v:"+strconv.Quote(v))}
		// checking which side has it
		if as[v] {
			f.A = v
		} else {
			f.B = v
		}
		out = append(out, f)
	}
	return out
}

// stringSet takes a list of strings and gives back its strings as a set, ok is false for anything else, a missing list is an empty set
func stringSet(v any) (map[string]bool, bool) {
	out := map[string]bool{}
	// checking if the list is missing, if so its an empty set
	if v == nil {
		return out, true
	}
	l, ok := v.([]any)
	// checking if its not a list
	if !ok {
		return nil, false
	}
	// collecting each string, anything else means its not a list of strings
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out[s] = true
	}
	return out, true
}

// sameRule takes two rules and tells if they grant the same access, the lists in ruleSets compared as sets
func sameRule(a, b any) bool {
	return len(compareRule("", nil, a, b, nil)) == 0
}

// step gives back keys with k appended, without sharing keys' backing array, so sibling paths dont overwrite each other's steps
func step(keys []string, k string) []string {
	return append(keys[:len(keys):len(keys)], k)
}

// byName takes a list and indexes it by name when its items all have a distinct non-empty string name, or gives back nil
func byName(l []any) map[string]any {
	// checking if the list is empty, an empty list isnt a named one
	if len(l) == 0 {
		return nil
	}
	out := make(map[string]any, len(l))
	// going through the items, any one without a distinct name means the list isnt named
	for _, it := range l {
		m, ok := it.(map[string]any)
		// checking if the item isnt a map
		if !ok {
			return nil
		}
		n, ok := m["name"].(string)
		// checking if it has no string name or an empty one
		if !ok || n == "" {
			return nil
		}
		// checking if the name was already seen
		if _, dup := out[n]; dup {
			return nil
		}
		out[n] = it
	}
	return out
}

// shown gives back how a key or name is shown, its stand-in from labels when it has one, itself otherwise
func shown(labels map[string]string, k string) string {
	// checking if its a secret-looking one, if so its stand-in is shown
	if l, ok := labels[k]; ok {
		return l
	}
	return k
}

// plainKey matches the map keys a path can show after a dot, any other key is written in brackets and quoted
var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// join takes a path and a map key and gives back the path to that key, path.k for an identifier-like key, path["k"] otherwise
// k is the key as its shown, callers pass a secret-looking key's stand-in from redact.SiblingLabels in pkg/redact/label.go, the steps keep the key itself
func join(path, k string) string {
	// checking if the key isnt identifier-like, like one with a dot or a slash, if so its quoted in brackets
	if !plainKey.MatchString(k) {
		k = "[" + strconv.Quote(k) + "]"
		return path + k
	}
	// checking if its the first step, if so theres no dot before it
	if path == "" {
		return k
	}
	return path + "." + k
}

// substitution replaces a cluster's own values in strings with placeholders, so values differing only in them compare equal
type substitution []replacement

// replacement is one value of a cluster's and its placeholder
type replacement struct {
	// matches the value with a non-alphanumeric boundary or the string's edge on each side
	re *regexp.Regexp
	// the replacement, keeping the boundaries the expression captured
	with string
}

// substitutions builds the substitution for one side, its cluster name, region and account, the mapped namespaces and the mapped values (first is true for the first snapshot's side)
// placeholders hold no letters or digits, so no value matches inside one, and each kind of value gets its own slot, the same on both sides
func substitutions(s Side, nsMap, valueMap map[string]string, first bool) substitution {
	var sub substitution
	// add records one value with the placeholder for its slot
	add := func(value string, slot int) {
		// checking if the value is too short, short values (a cluster named "a") would match inside other words
		if len(value) < 3 {
			return
		}
		with := "\x00" + strings.Repeat("\x01", slot+1) + "\x00"
		sub = append(sub, replacement{regexp.MustCompile(`(^|[^A-Za-z0-9])` + regexp.QuoteMeta(value) + `($|[^A-Za-z0-9])`), "${1}" + with + "${2}"})
	}
	add(s.Account, 0)
	add(s.Region, 1)
	add(s.Cluster, 2)
	// each mapped pair gets one slot, the same on both sides
	froms := make([]string, 0, len(nsMap))
	// collecting the mapped namespaces so they get their slots in sorted order
	for from := range nsMap {
		froms = append(froms, from)
	}
	sort.Strings(froms)
	// adding each mapped namespace, the first side's name or the second side's
	for i, from := range froms {
		// checking which side this is, it decides which name of the pair to set aside
		if first {
			add(from, 3+i)
		} else {
			add(nsMap[from], 3+i)
		}
	}
	// each mapped value gets the next slot, the same on both sides, after the namespaces
	values := make([]string, 0, len(valueMap))
	// collecting the mapped values so they get their slots in sorted order
	for from := range valueMap {
		values = append(values, from)
	}
	sort.Strings(values)
	// adding each mapped value, the first side's or the second side's
	for i, from := range values {
		// checking which side this is, it decides which value of the pair to set aside
		if first {
			add(from, 3+len(froms)+i)
		} else {
			add(valueMap[from], 3+len(froms)+i)
		}
	}
	// longest first, so a cluster named after its region doesnt split it
	sort.SliceStable(sub, func(i, j int) bool { return len(sub[i].re.String()) > len(sub[j].re.String()) })
	return sub
}

// apply takes a decoded value and gives back a copy with the cluster's own values replaced by their placeholders, in every string at any depth
func (s substitution) apply(v any) any {
	// checking what kind of value it is, strings are replaced, maps and lists are copied with each entry applied
	switch x := v.(type) {
	case string:
		// replacing each value in turn
		for _, r := range s {
			// twice, the boundaries of adjacent matches overlap
			x = r.re.ReplaceAllString(r.re.ReplaceAllString(x, r.with), r.with)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		// applying to each entry of the map
		for k, e := range x {
			out[k] = s.apply(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		// applying to each item of the list
		for i, e := range x {
			out[i] = s.apply(e)
		}
		return out
	}
	return v
}

// sortedKeys gives back a side's keys sorted by namespace, kind, group and name, so the result comes out in the same order every run
func sortedKeys(m map[Key]entry) []Key {
	keys := make([]Key, 0, len(m))
	// collecting the keys so they can be sorted
	for k := range m {
		keys = append(keys, k)
	}
	// sorting by namespace first, then kind, group and name
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		// checking each part in turn, the first that differs decides
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		// checking if the kinds differ, if so they decide the order
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		// checking if the groups differ, if so they decide the order
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		return a.Name < b.Name
	})
	return keys
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
