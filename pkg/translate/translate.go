// Package translate writes an export's set for another platform, the generic set with its platform-specific settings rewritten for the target, like a storage class's provisioner, a load balancer's exposure or a Pod's node pool label
// the result is a kustomize overlay at the target's platform directory, like platform/gcp/gke, so the generic set itself is never changed
// what has no 1:1 equivalent is a decision for the user, kept in translate-decisions.yaml beside the overlay, with a safe default where there is one and none where there isnt
// were migrating, not modernizing, so an object keeps its kind, its names and its intent, only what the target reads differently is rewritten
package translate

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/netpolicy"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// the choices a decision takes
const (
	// KeepSource keeps using the source platform's service, like an AWS role through federation, and for an object that manages a cloud resource leaves it to the source cluster
	KeepSource = "keep-source"
	// Equivalent asks for the target's nearest equivalent, where SetDrift knows one
	Equivalent = "equivalent"
	// LeaveOut leaves the object or setting out of the translation, and RESTORE.md lists it
	LeaveOut = "leave-out"
	// Encrypted writes a class asking for encryption at rest, the secure default, AccountDefault leaves it to the target account's default encryption
	Encrypted      = "encrypted"
	AccountDefault = "account-default"
	// Require has setdrift verify fail on a target that doesnt enforce the export's NetworkPolicies
	Require = "require"
	// AcceptUnenforced lets verify pass on a target that doesnt enforce them, for an emergency, said loudly every run
	AcceptUnenforced = "accept-unenforced"
	// SharedFile moves a shared claim to the target profile's shared-file class
	SharedFile = "shared-file"
	// AsIs keeps a claim as the source has it, for a target that serves it some other way
	AsIs = "as-is"
	// AddDefault writes the target's general-ssd StorageClass marked default, for a target with no default class
	AddDefault = "add-default"
	// MultiAZ keeps data in several zones on a target that can only do it by hand, so its listed as work to do
	MultiAZ = "multi-az"
	// SingleZone accepts a class's disks being kept in one zone on the target
	SingleZone = "single-zone"
	// WithNodes writes a tier whose disks need nodes most clusters don't have, like Hyperdisk Extreme's, for a cluster that has them
	WithNodes = "with-nodes"
	// NoIdentity says a ServiceAccount uses no cloud identity
	NoIdentity = "none"
	// NoLoadBalancerClass leaves load balancer Services with no class, for a target whose controller takes them by their annotations, the target profile's word for it too
	// the decision's other options are the target's kinds of cluster, by their names in the capability map
	NoLoadBalancerClass = targetprofile.NoLoadBalancerClass
	// Internal and External are a load balancer's or Ingress's exposure, chosen when the source's can't be read or target-defaults would make it public
	Internal = "internal"
	External = "external"
)

// NetworkPolicyFeature is the decision for the export's NetworkPolicies, when the source enforced them
// the decisions for other policy kinds, like CiliumNetworkPolicy, are this followed by /kind.group
const NetworkPolicyFeature = "network-policy-enforcement"

// LoadBalancerClassFeature is the decision on the load balancer class Services get, on a target whose kinds of cluster serve different ones and no target profile says which
const LoadBalancerClassFeature = "load-balancer-class"

// DefaultClassFeature is the decision on adding a default StorageClass for the claims that name no class, on a target whose clusters come with none
const DefaultClassFeature = "default-class"

// PolicyKindFeature is the decision name for one policy kind, NetworkPolicyFeature followed by /kind.group
func PolicyKindFeature(key string) string { return NetworkPolicyFeature + "/" + key }

// choices are every choice a decision can take, a decision's own options are some of them
var choices = []string{KeepSource, Equivalent, LeaveOut, Require, AcceptUnenforced, SharedFile, AsIs, AddDefault, MultiAZ, SingleZone, NoIdentity, BelowSource, WithNodes, Internal, External, AcceptPublic, targetprofile.KeepRanges, targetprofile.AssignRanges, RangesOnly, WithNetwork, AllowPlain, Encrypted, AccountDefault, AsWritten, DropKeys, WriteRanges}

// Source is what a translation needs to know about the export besides its generic set
type Source struct {
	// Region is the source cluster's, for the AWS SDK's region in a kept AWS identity, empty when unknown
	Region string
	// NetworkPolicy is the engine that enforced NetworkPolicies on the source, netpolicy.None, or empty when the export doesnt say
	NetworkPolicy string
	// NetworkPolicyVersions is each source engine's version, keyed by engine, nil when the export doesnt say
	NetworkPolicyVersions map[string]string
	// NetworkPolicySettings is each source engine's settings the policy table reads, keyed by engine and then key, nil when the export doesnt say
	NetworkPolicySettings map[string]map[string]string
	// Held are the export's cloud-resource operator objects, from cloud-resources/, which arent in the generic set
	Held []*unstructured.Unstructured
	// Identities are what each identity may do, from the export's platform/<cloud>/identities/, empty when --cloud read none
	Identities []identity.Report
	// Profile is the target profile, its values take the place of the capability map's, nil when there's none
	Profile *targetprofile.Profile
	// Mode decides what the profile leaves unsaid, ModeMatch when empty
	Mode string
	// CloudRead says the export read the source's cloud (export --cloud), so an identity it didnt report has none
	CloudRead bool
	// Ranges are the source cluster's address ranges, from the export's snapshot, empty when it has none
	Ranges Ranges
	// Components are the names of the components the source cluster's profile lists, from the export's snapshot, like aks-istio-addon, empty when it has none
	Components []string
	// ComponentsKnown tells if Components are all of what the source ran, true only for a snapshot of the whole cluster that read every type in kube-system, false with no snapshot, for export --from-dir, -n or the namespaces the credentials could read
	ComponentsKnown bool
	// WorkloadIdentity are the workload identities the source cluster's profile lists, from the export's snapshot, like IRSA, empty when it has none
	WorkloadIdentity []string
	// ComponentVersions are the versions the source's components run at, by name, like v0.21.0 for external-dns, read from the snapshot's workloads, a component without exactly one isnt in it
	ComponentVersions map[string]string
	// Zones is how many availability zones the source's nodes ran in, from the export's snapshot, ZonesRead whether its nodes were read, so 0 zones is known
	// KubernetesVersion is the source cluster's, like v1.33.2, from the export, empty when its unknown
	// together they say which of a built-in class's forms the source had, like AKS's ZRS disks on a zoned cluster from 1.29
	Zones             int
	ZonesRead         bool
	KubernetesVersion string
	// StorageClasses are the source's StorageClasses its snapshot's profile records, their driver and parameters by name, empty with no snapshot
	// a built-in class the export leaves out is read from them first, its nodes and version only say its form when theyre not recorded
	StorageClasses map[string]capability.StorageClass
	// Addons are the cloud add-ons the source's cloud inventory lists as on, AddonsRead tells if the export read them, false without export --cloud
	Addons     []string
	AddonsRead bool
	// LBCScheme is the AWS Load Balancer Controller's default scheme, read from the snapshot's workloads, empty when it holds none
	LBCScheme string
	// PodIdentity are the EKS Pod Identity associations the export's snapshot holds, the role ARN by namespace/ServiceAccount, empty when its role couldn't be read
	// an association is an EKS API object, not a manifest, so its read here as well as from the identity reports, which hold only roles whose policies were read
	PodIdentity map[string]string
	// Nodes are the source's node counts by OS and by mark, nil when the export's snapshot didn't read them
	Nodes *Nodes
	// IngressesKnown tells if the export holds every Ingress the source ran, so an IngressGroup member it doesn't hold didn't exist, false when it can't be told
	IngressesKnown bool
	// backstopOff skips the last check of each Service's, Ingress's and cloud class Gateway's exposure as written, only for the tests that prove each layer before it alone
	backstopOff bool
}

// Nodes are a source's node counts, Platforms by OS and architecture, like windows/amd64, Marked by a mark label and the node's OS, as "label os", for the labels inventory.MarkLabels lists
type Nodes struct {
	Platforms, Marked map[string]int
}

// the modes, what a translation does with what the target profile leaves unsaid
const (
	// ModeMatch carries each setting over as the closest the target has, the same tier and exposure, as every translation before v0.5.0 did
	ModeMatch = "match"
	// ModeTargetDefaults takes the target's own defaults
	ModeTargetDefaults = "target-defaults"
	// ModeSourceFloor never goes below what the source had, else asks
	ModeSourceFloor = "source-floor"
)

// checkMode takes a mode and gives back the one to use, match for none, or an error for one that doesnt exist
func checkMode(mode string) (string, error) {
	switch mode {
	case "", ModeMatch:
		return ModeMatch, nil
	case ModeTargetDefaults, ModeSourceFloor:
		return mode, nil
	}
	return "", fmt.Errorf("mode %q isn't one: use %s (the default), %s or %s", mode, ModeMatch, ModeTargetDefaults, ModeSourceFloor)
}

// CloudResource is one cloud-resource operator object and what the translation does with it, for RESTORE.md
type CloudResource struct {
	// Ref is its kind and namespace/name, Operator its operator, Cloud the cloud its resource is on
	Ref, Operator, Cloud string
	// Retain is the operator's setting that makes deleting the object leave the resource in place
	Retain string
	// Choice is the decision taken, empty when the operator is the target's own and the export's RESTORE.md step moves it
	Choice string
	// Equivalent names the objects written for it with equivalent
	Equivalent []string
}

// Decision is one feature with no 1:1 equivalent on the target, and the user's choice for it
type Decision struct {
	// Feature names it uniquely, like identity/ServiceAccount/shop/orders
	Feature string `json:"feature"`
	// What says what it is and what it does on the source, for the person choosing
	What string `json:"what"`
	// Options are the choices that make sense for it
	Options []string `json:"options"`
	// Choose is the choice, empty until decided
	Choose string `json:"choose"`
	// Default is the safe choice a translation takes when Choose is empty, empty when there is none and the user must choose
	Default string `json:"default,omitempty"`
	// Basis fingerprints what the decision was made on, the source object as exported, so a later translation knows when it changed under the choice
	Basis string `json:"basis,omitempty"`
	// Previous is the user's choice before the source changed under it, set while the translation waits for them to choose again
	Previous string `json:"previous,omitempty"`
}

// Subject names what a decision is about for people, like ServiceAccount shop/orders, from its feature
func (d Decision) Subject() string {
	kind, rest, _ := strings.Cut(d.Feature, "/")
	switch kind {
	case "identity", "identity-trace", "identity-store":
		return "ServiceAccount " + rest
	case "claim-class":
		return "the claims of StorageClass " + rest
	case "shared-claim":
		return "the shared claim " + rest
	case "zone-redundancy":
		return "StorageClass " + rest + "'s zones"
	case "storage-zones":
		return "StorageClass " + rest + "'s allowed zones"
	case "secret-store":
		return "the secret store " + rest
	case "secret-files":
		return "SecretProviderClass " + rest + "'s split files"
	case "storage":
		return "StorageClass " + rest
	case "builtin-class":
		return "StorageClass " + rest + ", named like the target's own"
	case "storage-floor":
		return "StorageClass " + rest + "'s IOPS and throughput"
	case "storage-tier":
		return "StorageClass " + rest + "'s disk type"
	case "storage-per-gib":
		return "StorageClass " + rest + "'s IOPS per GiB"
	case "storage-min-size":
		return "StorageClass " + rest + "'s smallest claims"
	case "storage-built":
		return "the cloud storage StorageClass " + rest + "'s driver built"
	case "ingress":
		return "Ingress " + rest
	case "exposure-override":
		k, name, _ := strings.Cut(rest, "/")
		return k + " " + name + "'s exposure"
	case "ingress-exposure":
		return "Ingress " + rest + "'s exposure"
	case "ingress-class":
		return "the Ingresses of class " + rest
	case "ingress-group":
		// an IngressGroup's name has no slash, an implicit group is its Ingress's namespace/name, and Auto Mode's is keyed after its controller, which has one
		switch strings.Count(rest, "/") {
		case 0:
			return "IngressGroup " + rest
		case 1:
			return "Ingress " + rest
		}
		i := strings.LastIndex(rest, "/")
		return "IngressGroup " + rest[i+1:] + " of " + rest[:i]
	case "object", "cloud-resource":
		k, name, _ := strings.Cut(rest, "/")
		return k + " " + name
	case NodeProvisionerFeature:
		return "Karpenter's AWS install"
	case DefaultClassFeature:
		return "the claims that name no StorageClass"
	case LoadBalancerClassFeature:
		return "the load balancer Services' class"
	case NetworkPolicyFeature:
		// checking if its another policy kind, if so its named
		if rest != "" {
			return "the " + rest + " objects"
		}
		return "the NetworkPolicies"
	}
	return d.Feature
}

// Describe says what a choice does in words, with the value the file holds, like to leave out ServiceAccount shop/orders (leave-out)
func (d Decision) Describe(choice string) string {
	s := d.Subject()
	var words string
	switch choice {
	case LeaveOut:
		words = "to leave out " + s
	case KeepSource:
		words = "to keep " + s + " using the source cloud"
		// checking if its a missing class, if so the claims keep naming it for a class made on the target
		if strings.HasPrefix(d.Feature, "claim-class/") {
			words = "to keep " + s + " as they are, for a class you create on the target"
		}
		// checking if its an exposure override, if so the target's internal setting is written
		if strings.HasPrefix(d.Feature, ExposureOverrideFeature) {
			words = "to keep " + s + " no more public than the source"
		}
	case Equivalent:
		words = "to use the target's equivalent of " + s
	case Require:
		words = "to require the target to enforce " + s
	case AcceptUnenforced:
		words = "to accept " + s + " not being enforced"
	case AddDefault:
		words = "to add a default StorageClass for " + s
	case WithNodes:
		words = "to write " + s + " for nodes that attach it"
	default:
		words = choice + " for " + s
	}
	return words + " (" + choice + ")"
}

// Unmatched gives back the option --unmatched v chooses for the decision, empty when it offers none that v answers
// leave-out answers identity-trace's none: either way the ServiceAccount goes without a cloud identity on the target
func (d Decision) Unmatched(v string) string {
	if slices.Contains(d.Options, v) {
		return v
	}
	if v == LeaveOut && strings.HasPrefix(d.Feature, "identity-trace/") && slices.Contains(d.Options, NoIdentity) {
		return NoIdentity
	}
	return ""
}

// Waiting tells if the user must choose again, the source changed under their earlier choice
func (d Decision) Waiting() bool { return d.Previous != "" && d.Choose == "" }

// Fingerprint gives back a short fingerprint of what a decision is made on, an object, or for NetworkPolicies the engine and the policies, the same for the same content
func Fingerprint(v any) string {
	// the error is dropped: marshalling plain maps, strings and slices can't fail
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// choice gives back what the translation acts on, the user's choice or else the default
func (d Decision) choice() string {
	if d.Choose != "" {
		return d.Choose
	}
	return d.Default
}

// Patch is one change to one object of the generic set, as kustomize applies it
type Patch struct {
	// Group, Version, Kind, Namespace and Name pick the object
	Group, Version, Kind, Namespace, Name string
	// Ops are JSON patch operations, Delete removes the object from the translation instead
	Ops    []Op
	Delete bool
	// Why says what changed and why, for the overlay's README
	Why []string
}

// Op is one JSON patch operation
type Op struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// Result is a translation, its patches, its decisions and what the README should say
type Result struct {
	// m is the capability map the translation was made with
	m *capability.Map
	// Hide hides every key that looks like a secret in each text written about the translation, its files for people, its output and its errors, nil hides none
	// the overlay's patches and objects keep the keys, the target needs them, FromExport sets it with the export's salt
	Hide     *redact.KeyHider `json:"-"`
	From, To platform.Distribution
	// Mode is the mode the translation was made in, recorded in translation.yaml
	Mode string
	// Dir is where the translation goes under the cluster's directory, translations/<code>, and Code its name, like te2g for EKS to GKE
	Dir  string
	Code string
	// ID is the translation's id, a hash of what its overlay applies, set when its written
	ID        string
	Patches   []Patch
	Decisions []Decision
	// Notes are what the user should know, like a placement that was relaxed
	Notes []string
	// Stale are the features of earlier decisions with nothing left to decide in the export, like an object deleted since, theyre dropped
	Stale []string
	// Identities are the cloud identities kept, keep-source, for the RESTORE.md steps that federate the target to them
	Identities []Identity
	// Lost are what the translation can't bring over and RESTORE.md lists loudly, like a disk's zone redundancy
	Lost []Lost
	// Warnings are what comes over as it is but needs a change, which RESTORE.md lists in a section of its own, like a ConfigMap the target keeps one of
	Warnings []Lost
	// Added are objects the translation writes into the overlay, the target's equivalents chosen for cloud resources
	Added []*unstructured.Unstructured
	// CloudResources are the export's cloud-resource operator objects and what happens to each
	CloudResources []CloudResource
	// NetworkPolicies counts the export's NetworkPolicies, NetworkPolicyEngine is what enforced them on the source, empty when unknown
	NetworkPolicies     int
	NetworkPolicyEngine string
	// NodeProvisioner is what was decided for Karpenter's AWS install, empty when the export has none or the decision waits
	NodeProvisioner string
	// PolicyKinds are the export's other network policy kinds the source enforced, like CiliumNetworkPolicy, and what was decided for each
	PolicyKinds []PolicyKindUse
	// Images are the images in another cloud's private registry, for RESTORE.md's step that copies them to the target's
	Images []Image
	// Equivalents are the target's equivalents of what each identity may do, written as reference templates in identities/
	Equivalents []identity.Equivalent
	// Profile is the target profile the translation was made with, nil when there was none
	Profile *targetprofile.Profile
	// Ranges is the plan for the target's pod and Service ranges, nil when the export knows the source's none
	Ranges *RangePlan
	// Variant is the target's variant, the profile's or the platform's default
	Variant *capability.Variant
	// KeysRemoved counts the other platform's annotations and labels the cloud key pass removed, for RESTORE.md
	KeysRemoved int
}

// PolicyKindUse is one network policy kind in the export that the source enforced, for RESTORE.md and the create command
type PolicyKindUse struct {
	// Key is the kind as kind.group, Engines who enforces it, for people, EnforcedBy the same as names
	Key, Engines string
	EnforcedBy   []string
	// Count is how many objects of the kind, Engine what enforced them on the source
	Count  int
	Engine string
	// Choice is what was decided, require, accept-unenforced or leave-out
	Choice string
}

// Lost is something a translation can't bring over, with why and what to do instead, for RESTORE.md's list
type Lost struct {
	What, Why, ToDo string
}

// NetworkPolicyChoice gives back what the decisions say about unenforced NetworkPolicies, Require when nothing does
func NetworkPolicyChoice(ds []Decision) string {
	for _, d := range ds {
		if d.Feature == NetworkPolicyFeature && d.choice() != "" && !d.Waiting() {
			return d.choice()
		}
	}
	return Require
}

// PolicyKindChoice gives back what the decisions say about one policy kind, by its kind.group, Require when nothing does
func PolicyKindChoice(ds []Decision, key string) string {
	for _, d := range ds {
		if d.Feature == PolicyKindFeature(key) && d.choice() != "" && !d.Waiting() {
			return d.choice()
		}
	}
	return Require
}

// Undecided gives back the decisions with neither a choice nor a default, which stop a translation
func (r *Result) Undecided() []Decision {
	var out []Decision
	for _, d := range r.Decisions {
		if d.choice() == "" || d.Waiting() {
			out = append(out, d)
		}
	}
	return out
}

// Translate works out the translation of the generic set's objects from one platform to another
// from may be Unknown, for an export of a cluster on no known cloud, then only markers owned by a platform other than the target are rewritten
// earlier holds the decisions from a previous run, their choices carry over by feature
// src says what else the export knows, the source's region, its network policy engine and its held-back cloud-resource objects
func Translate(objs []*unstructured.Unstructured, from, to platform.Distribution, m *capability.Map, earlier []Decision, src Source) (*Result, error) {
	tgt := m.For(to)
	if tgt == nil {
		return nil, fmt.Errorf("no capability map for %s: translate knows %s", to, m.Names("and"))
	}
	// checking if its the export's own platform, if so only a target profile saying what differs gives a translation anything to do
	if from == to && src.Profile == nil {
		return nil, fmt.Errorf("this export is already for %s: translating within one cloud needs a target profile saying what differs, like its variant or region", tgt.Name)
	}
	// invoking checkMode for the mode, match when none is given, its defined above
	mode, err := checkMode(src.Mode)
	if err != nil {
		return nil, err
	}
	r := &Result{m: m, From: from, To: to, Dir: m.TranslationDir(from, to), Code: m.TranslationCode(from, to), Profile: src.Profile, Mode: mode}
	// invoking variantOf, withProfile and withVariant for the target's entry with the profile's ingress classes and its variant's drivers and classes, theyre defined in variant.go and profile.go
	variant := variantOf(tgt, src.Profile)
	r.Variant = variant
	tgt = withVariant(withProfile(tgt, src.Profile), variant)
	// invoking withZones for the classes written on a target whose zones the profile doesnt name, its defined in variant.go
	tgt, nonZonal := withZones(tgt, src.Profile)
	chosen := map[string]Decision{}
	for _, d := range earlier {
		chosen[d.Feature] = d
	}
	t := &translator{m: m, from: from, to: to, tgt: tgt, chosen: chosen, r: r, region: src.Region, kept: map[string]Identity{}, lbServices: loadBalancerServices(objs), zones: src.Zones, zonesRead: src.ZonesRead, kubeVersion: src.KubernetesVersion, srcClasses: src.StorageClasses, claimGi: claimGiOf(objs), vacs: vacsOf(objs), profile: src.Profile, comps: capability.Components{Known: src.ComponentsKnown, Names: src.Components}, classTo: map[string]string{}, variant: variant, mode: mode, keepClass: map[string]bool{}, idTo: map[string]string{}, used: map[string]bool{}, required: map[string]string{}, requiredBy: map[string]string{}, cloudRead: src.CloudRead, saidEnv: map[string]bool{}, nodes: src.Nodes, ingressesKnown: src.IngressesKnown, nonZonal: nonZonal, backstopOff: src.backstopOff, meant: map[string]string{}, chose: map[string]string{}, pending: map[string]bool{}}
	t.claimMin, t.claimMax = claimSizes(objs)
	// invoking cloudIdentities for the identities --cloud read that no manifest shows, its defined in identity.go
	t.podIdentity, t.awsRoles, t.direct = cloudIdentities(src.Identities)
	t.jwtStores, t.storeUsers = jwtStoresOf(objs), storeUsersOf(objs)
	// adding the associations the snapshot holds whose roles the reports don't name, a role whose policies weren't read, or one --cloud couldn't describe
	for sa, role := range src.PodIdentity {
		if _, ok := t.podIdentity[sa]; !ok {
			t.podIdentity[sa] = role
		}
		t.cloudRead = true
	}
	// invoking nodeProvisioner for the decision on Karpenter's AWS install, its defined in provisioner.go
	// the objects it leaves out have nothing else to translate, so the passes below dont see them
	if out := t.nodeProvisioner(objs); len(out) > 0 {
		objs = slices.DeleteFunc(slices.Clone(objs), func(o *unstructured.Unstructured) bool { return slices.Contains(out, o) })
	}
	raw := make([]map[string]any, 0, len(objs))
	for _, o := range objs {
		raw = append(raw, o.Object)
	}
	// invoking NewIngressFacts for what the export's Ingress controllers read, its defined in pkg/capability/ingress.go
	t.ingressFacts, t.classAsked = capability.NewIngressFacts(raw), map[string]string{}
	// the Load Balancer Controller's default scheme, from the snapshot, else its Deployment among the objects
	// moving off EKS with none to read, where the controller may run, what rests on it is asked about
	scheme := src.LBCScheme
	if scheme == "" {
		scheme = t.ingressFacts.LBCScheme
	}
	if scheme == "" && from == platform.EKS && to != from && (!src.ComponentsKnown || slices.Contains(src.Components, "aws-load-balancer-controller")) {
		scheme = capability.SchemeUnread
	}
	t.ingressFacts.LBCScheme, t.comps.LBCScheme = scheme, scheme
	// the cloud add-ons the export read, an add-on's controller serves nothing while its add-on is off
	t.ingressFacts.Addons, t.ingressFacts.AddonsRead = src.Addons, src.AddonsRead
	t.services, t.backendConfigs, t.frontendConfigs, t.runtimeClasses = map[string]*unstructured.Unstructured{}, map[string]map[string]any{}, map[string]map[string]any{}, map[string]map[string]any{}
	t.gatewayClasses = map[string]string{}
	for _, o := range objs {
		switch gvk := o.GroupVersionKind(); {
		case gvk.Group == "" && gvk.Kind == "Service":
			t.services[qualified(o)] = o
		case gvk.Group == "cloud.google.com" && gvk.Kind == "BackendConfig":
			t.backendConfigs[qualified(o)] = o.Object
		case gvk.Group == "node.k8s.io" && gvk.Kind == "RuntimeClass":
			t.runtimeClasses[o.GetName()] = o.Object
		case gvk.Group == "gateway.networking.k8s.io" && gvk.Kind == "GatewayClass":
			ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controllerName")
			t.gatewayClasses[o.GetName()] = ctl
		// a FrontendConfig an Ingress controller reads, by any platform's, like GKE's
		case t.frontendConfigKind(gvk.Group, gvk.Kind):
			t.frontendConfigs[qualified(o)] = o.Object
		}
	}
	// the VolumeAttributesClasses come first, so whether one is left out is known when a StorageClass whose claims name it is compared, whatever order the export lists them in
	for _, first := range []bool{true, false} {
		for _, o := range objs {
			if isVAC(o) == first {
				// invoking object to work out one object's patch and decisions, its defined below
				t.object(o)
			}
		}
	}
	// invoking providerClass and storeIdentities, now that every ServiceAccount's identity is decided, for a secret store whose ServiceAccount has another cloud's identity than it reads, theyre defined in secretidentity.go
	for _, o := range t.spcs {
		t.providerClass(o, objs)
	}
	t.storeIdentities(objs)
	// invoking vacClaims to take a left-out VolumeAttributesClass's name off its claims, its defined in vac.go
	t.vacClaims(objs)
	// invoking idleDefaults to say once that the load balancer idle timeout default changes, its defined below
	t.idleDefaults()
	// invoking httpsBackends, ingressClassObjects and defaultDeny for what the Ingresses' backends, the target variant's IngressClass and default-deny Pods need, theyre defined in access.go and defaultdeny.go
	t.httpsBackends()
	t.ingressClassObjects(objs)
	t.defaultDeny(objs)
	claims := claimsOf(objs)
	// invoking missingClasses for the classes claims name that the export doesnt hold, before moveClaims so a map entry for one moves its claims, its defined in misshapen.go
	t.missingClasses(objs, claims)
	// invoking moveClaims to point the claims of each source class the profile replaced at the profile's class, its defined in profile.go
	t.moveClaims(claims)
	// invoking sharedClaims and untracedIdentities for the shared claims the target would give a disk and the identities the export can't see, theyre defined in misshapen.go
	t.sharedClaims(objs, claims)
	// invoking defaultZones for the zone redundancy of the source's default class, which claims that name no class had, before defaultClass so a class it names on them is theirs, its defined in misshapen.go
	t.defaultZones(objs, claims)
	// invoking defaultClass to give claims that name no class one on a target with no default class, its defined in misshapen.go
	t.defaultClass(objs, claims)
	t.untracedIdentities(objs, src.CloudRead)
	// invoking passThrough to say what comes over as it is but needs something on the target, its defined in passthrough.go
	t.passThrough(objs)
	// invoking ownConfigMaps to warn about a kube-system ConfigMap with the name of one the target keeps, like coredns, its defined in configmaps.go
	t.ownConfigMaps(objs)
	// invoking cloudSubjects to say which bindings name an identity only the source cloud resolves, its defined in subjects.go
	t.cloudSubjects(objs)
	// invoking networkRanges for the target's ranges and the addresses written out in the source's, its defined in ranges.go
	t.networkRanges(objs, src.Ranges)
	// invoking regionNotes to say what's bound to the source's region or account when the profile moves the cluster, its defined in variant.go
	t.regionNotes(objs)
	// the held-back cloud-resource objects get their decisions too, theyre not in the generic set so nothing is patched
	for _, o := range src.Held {
		// invoking cloudResource to decide what happens to one, its defined below
		t.cloudResource(o, false)
	}
	// invoking networkPolicies for the decision on the export's NetworkPolicies, its defined below
	t.networkPolicies(objs, src.NetworkPolicy)
	// invoking policyKinds for the decisions on the export's other policy kinds, its defined below
	t.policyKinds(objs, src.NetworkPolicy, capability.EngineFacts{Versions: src.NetworkPolicyVersions, Settings: src.NetworkPolicySettings})
	// invoking acnsRules to say which Cilium policies kept need AKS's Advanced Container Networking Services, its defined in acns.go
	t.acnsRules(objs)
	// invoking features to say what the export's mesh, monitoring, ingress, load balancing, DNS and registry features are on the target, its defined in features.go
	// the held-back objects count too, a DNS zone or registry is a cloud resource held in cloud-resources/
	t.features(append(slices.Clone(objs), src.Held...), src.Components, src.WorkloadIdentity, src.ComponentVersions)
	// invoking imagesToCopy for the images the target can't pull as they are, its defined in images.go
	r.Images = imagesToCopy(m, objs, to, profileRegistry(r), profileRegistries(r))
	// invoking unusedNotes to say which of the profile's map entries matched nothing, its defined in mapping.go
	t.unusedNotes(objs)
	// a second pass, now that every kept identity is known, gives the Pods using one what its cloud's webhook would have
	// and takes out what an earlier translation injected where its no longer needed, like back on the identity's own cloud
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		sa, _, _ := unstructured.NestedString(o.Object, append(append([]string{}, base...), "serviceAccountName")...)
		if sa == "" {
			sa = "default"
		}
		id, kept := t.kept[o.GetNamespace()+"/"+sa]
		// invoking injected to read what an earlier translation added, its defined in identity.go
		names, already := injected(o)
		switch {
		case already && kept:
			// it carries the token already, from translating to an earlier cloud, and still needs it
		case already:
			// invoking removeFederation to take it out, its defined in identity.go
			t.removeFederation(&r.Patches[t.patchOf(o)], o, names)
		case kept:
			// invoking injectFederation to add the token and environment, its defined in identity.go
			t.injectFederation(&r.Patches[t.patchOf(o)], o, id)
		}
		// invoking labelPod for the label the target cloud's webhook needs when the profile gave the ServiceAccount an identity, its defined in mapping.go
		t.labelPod(o, base, sa)
		// invoking secretDrivers to move inline volumes off another platform's managed Secrets Store driver, its defined in secretdrivers.go
		t.secretDrivers(&r.Patches[t.patchOf(o)], o, base)
	}
	// invoking applyObjects for the profile's exceptions for single objects, last so they win over the layers below, its defined in mapping.go
	t.applyObjects(objs)
	// invoking proxyNotes to say which Pods get Azure Workload Identity's proxy though they ask for none, or get rejected for it on the node's network, after labelPod and applyObjects so it judges the label the output has, its defined in identity.go
	t.proxyNotes(objs)
	// invoking selectedLabels for the labels a selector anywhere in the export selects on, held-back objects too, so cloudKeys never removes one, its defined in cloudkeys.go
	// the objects the translation adds count too, a NetworkPolicy written for default-deny Pods may select on their cloud label
	t.selected = selectedLabels(append(append(slices.Clone(objs), src.Held...), r.Added...))
	// invoking definedNames for the export's object names, a claim naming a class in the export is judged on the class, its defined in cloudkeys.go
	t.defined = definedNames(objs)
	// invoking cloudKeys last, once every rewrite above has had its turn, for the cloud keys left on each object, its defined in cloudkeys.go
	var keyNotes []string
	for _, o := range objs {
		keyNotes = append(keyNotes, t.cloudKeys(&r.Patches[t.patchOf(o)], strings.TrimPrefix(o.GetKind()+" "+qualified(o), " "), o)...)
	}
	r.Notes = append(r.Notes, keyNotes...)
	// invoking exposureOverrides last, once every patch is written, to read each Service, Ingress and Gateway as the target gets it, its defined in exposureoverride.go
	t.exposureOverrides(objs)
	if len(t.stops) > 0 {
		// the profile is named only where there's one, a stop can come from the export or a value SetDrift wrote too
		what := "the target profile"
		if src.Profile == nil {
			what = "the translation"
		}
		return nil, fmt.Errorf("%s can't be applied as written:\n  - %s", what, strings.Join(t.stops, "\n  - "))
	}
	r.Patches = slices.DeleteFunc(r.Patches, func(p Patch) bool { return len(p.Ops) == 0 && !p.Delete })
	for _, id := range t.kept {
		r.Identities = append(r.Identities, id)
	}
	sort.Slice(r.Identities, func(i, j int) bool {
		a, b := r.Identities[i], r.Identities[j]
		return a.Namespace+"/"+a.ServiceAccount+" "+a.ID < b.Namespace+"/"+b.ServiceAccount+" "+b.ID
	})
	// checking each choice is one its feature offers, a choice that doesnt fit must not pass as decided
	var bad []string
	seen := map[string]bool{}
	for _, d := range r.Decisions {
		seen[d.Feature] = true
		if d.Choose != "" && !slices.Contains(d.Options, d.Choose) {
			// invoking shellmd.Comment so no control or bidi character from the file reaches the terminal, it's defined in internal/shellmd
			bad = append(bad, fmt.Sprintf("%s: %s isn't an option here, choose %s", shellmd.Comment(d.Feature), shellmd.Comment(d.Choose), strings.Join(d.Options, " or ")))
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("%s: %s", DecisionsFile, strings.Join(bad, "; "))
	}
	// the earlier decisions with nothing left to decide are dropped and reported
	for _, d := range earlier {
		if !seen[d.Feature] {
			r.Stale = append(r.Stale, d.Feature)
		}
	}
	sort.Slice(r.Patches, func(i, j int) bool { return patchKey(r.Patches[i]) < patchKey(r.Patches[j]) })
	sort.Slice(r.Decisions, func(i, j int) bool { return r.Decisions[i].Feature < r.Decisions[j].Feature })
	r.Notes = slices.Compact(r.Notes)
	// going through what each identity may do, the target's equivalent of each on another cloud, invoking identity.Map, its defined in pkg/identity/equivalent.go
	for _, rep := range src.Identities {
		if rep.Cloud != tgt.Cloud {
			r.Equivalents = append(r.Equivalents, identity.Map(rep, tgt.Cloud, m))
		}
	}
	return r, nil
}

// claimSizes gives back the smallest and the largest size each StorageClass's claims ask for, in GiB rounded up, from claims, StatefulSets' claim templates and ephemeral volumes
// a claim with no storageClassName counts for each class the source marks default, as claimClasses gives them, and under "" too, for the class written for the source's default
func claimSizes(objs []*unstructured.Unstructured) (least, most map[string]int) {
	least, most = map[string]int{}, map[string]int{}
	classes := claimClasses(objs)
	note := func(spec map[string]any) {
		size, _, _ := unstructured.NestedString(spec, "resources", "requests", "storage")
		q, err := resource.ParseQuantity(size)
		if err != nil {
			return
		}
		gi := int((q.Value() + (1 << 30) - 1) >> 30)
		keys := classes(spec)
		if cls, _ := spec["storageClassName"].(string); cls == "" {
			keys = append(keys, "")
		}
		for _, cls := range keys {
			if cur, ok := least[cls]; !ok || gi < cur {
				least[cls] = gi
			}
			if cur, ok := most[cls]; !ok || gi > cur {
				most[cls] = gi
			}
		}
	}
	// invoking claimsOf for every claim of the export, its defined in misshapen.go
	for _, c := range claimsOf(objs) {
		note(c.spec)
	}
	return least, most
}

// vacsOf gives back the export's VolumeAttributesClasses, by name, only Kubernetes' own in storage.k8s.io, a kind of that name in another group isn't one
func vacsOf(objs []*unstructured.Unstructured) map[string]*unstructured.Unstructured {
	out := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		if isVAC(o) {
			out[o.GetName()] = o
		}
	}
	return out
}

// isVAC tells if an object is a VolumeAttributesClass, Kubernetes' own in storage.k8s.io
func isVAC(o *unstructured.Unstructured) bool {
	return o.GetKind() == "VolumeAttributesClass" && o.GroupVersionKind().Group == "storage.k8s.io"
}

// ownPrefix begins the reason carry gives for the source class's own baseline, which raise takes out when it replaces the value
const ownPrefix = "the source class's own"

// vacSet is what a VolumeAttributesClass written for the target sets, iops and thr true for each it sets
type vacSet struct{ iops, thr bool }

// claimAt is one size a claim of a class asks for, in GiB rounded up, 0 when SetDrift can't read it, with the VolumeAttributesClass it names, empty for none
type claimAt struct {
	gi  int
	vac string
}

// claimGiOf takes the objects and gives back the sizes, in GiB rounded up, and VolumeAttributesClasses, the claims of each StorageClass ask for, by class name, each once and sorted
// the claims are the PersistentVolumeClaims and the claim templates claimsOf reads, a StatefulSet's among them, a size SetDrift can't read is 0, which asks when the class goes by size
func claimGiOf(objs []*unstructured.Unstructured) map[string][]claimAt {
	out := map[string][]claimAt{}
	classes := claimClasses(objs)
	for _, c := range claimsOf(objs) {
		vac, _ := c.spec["volumeAttributesClassName"].(string)
		size, _, _ := unstructured.NestedString(c.spec, "resources", "requests", "storage")
		gi := 0
		if q, err := resource.ParseQuantity(size); err == nil {
			// rounding up, the disk holding the claim is never smaller than it
			gi = int((q.Value() + (1 << 30) - 1) >> 30)
		}
		at := claimAt{gi: gi, vac: vac}
		for _, cls := range classes(c.spec) {
			if !slices.Contains(out[cls], at) {
				out[cls] = append(out[cls], at)
				slices.SortFunc(out[cls], func(a, b claimAt) int { return cmp.Or(cmp.Compare(a.gi, b.gi), strings.Compare(a.vac, b.vac)) })
			}
		}
	}
	return out
}

// claimClasses takes the objects and gives back what tells the StorageClasses a claim's spec provisions with, the one it names,
// or with no storageClassName the source's default classes, those the export marks default, all of them when it marks several, as either may take it,
// marked by storageclass.kubernetes.io/is-default-class or the beta storageclass.beta.kubernetes.io/is-default-class, which Kubernetes still honors
// a storageClassName of "" asks for no class, a volume bound by hand, so it's none
func claimClasses(objs []*unstructured.Unstructured) func(spec map[string]any) []string {
	var defaults []string
	for _, o := range objs {
		if o.GetKind() == "StorageClass" && o.GroupVersionKind().Group == "storage.k8s.io" && (o.GetAnnotations()[defaultClassAnnotation] == "true" || o.GetAnnotations()[betaDefaultClassAnnotation] == "true") {
			defaults = append(defaults, o.GetName())
		}
	}
	return func(spec map[string]any) []string {
		v, named := spec["storageClassName"]
		if !named || v == nil {
			return defaults
		}
		if cls, _ := v.(string); cls != "" {
			return []string{cls}
		}
		return nil
	}
}

// patchKey orders patches by kind, namespace and name
func patchKey(p Patch) string { return p.Kind + "/" + p.Namespace + "/" + p.Name }

// translator holds one translation's state
type translator struct {
	m        *capability.Map
	from, to platform.Distribution
	tgt      *capability.Platform
	chosen   map[string]Decision
	r        *Result
	region   string
	// kept are the cloud identities kept, by namespace/serviceaccount, a second one for the same ServiceAccount under a key of its own
	kept map[string]Identity
	// jwtStores are the External Secrets stores and generators that may authenticate as a ServiceAccount, by its namespace/name, jwtStoresOf gives them
	jwtStores map[string][]*unstructured.Unstructured
	// storeUsers are the External Secrets objects the export shows using each store or generator, by its kind/name, storeUsersOf gives them
	storeUsers map[string][]storeUser
	// claimMin and claimMax are the smallest and largest size, in GiB rounded up, a claim of each StorageClass asks for, by class name, "" for the claims that name none
	claimMin, claimMax map[string]int
	// claimGi are the sizes, in GiB rounded up, and VolumeAttributesClasses the claims of each StorageClass ask for, by class name, sorted, claimGiOf gives them
	claimGi map[string][]claimAt
	// vacs are the export's VolumeAttributesClasses, by name
	vacs map[string]*unstructured.Unstructured
	// vacSets are what each VolumeAttributesClass written for the target sets, its IOPS and its throughput, by name, volumeAttributesClass records them
	vacSets map[string]vacSet
	// profile is the target profile, nil when there's none
	profile *targetprofile.Profile
	// comps are what the translation knows of the source's components, for a Service a class mutator's webhook may change
	comps capability.Components
	// classTo is the profile's class each left-out source StorageClass's claims move to, by the source class's name
	classTo map[string]string
	// variant is the target's variant, the profile's or the platform's default
	variant *capability.Variant
	// mode is the translation's mode, which each decision's basis carries when it isnt match
	mode string
	// keepClass are the source StorageClasses the profile's map keeps, by name
	keepClass map[string]bool
	// idTo is the target cloud's identity the profile's map gives each ServiceAccount, by namespace/name
	idTo map[string]string
	// used are the profile's map entries that matched something in the export, like storageClasses/default
	used map[string]bool
	// stops are what in the profile can't be applied, the translation stops with them
	stops []string
	// required says what a required target value wrote, by the patch's kind/namespace/name and the op's path, an object exception can't change it
	required map[string]string
	// requiredBy says which required tier moved a source StorageClass's claims, by the source class's name
	requiredBy map[string]string
	// selected are the label keys a selector in the export selects on, with the objects whose selectors do, the cloud key pass keeps them
	selected map[string][]string
	// defined are the names of the export's objects, by group/Kind, for the cloud key pass
	defined capability.Defined
	// ingressFacts are the export's IngressClasses, IngressClassParams and NginxIngressControllers, what an Ingress's controller reads besides the Ingress
	ingressFacts *capability.IngressFacts
	// meant is the exposure each Service and Ingress has on the source, read or chosen, by Kind/namespace/name, which the written object must not exceed
	meant map[string]string
	// chose is the exposure a decision or the mode gave each Service and Ingress on the source, by Kind/namespace/name, which counts as its proof where the source's own controllers prove nothing
	chose map[string]string
	// pending are the Services and Ingresses whose exposure is undecided on the source because a decision or stop they raised holds the translation, by Kind/namespace/name, the only ones the written object isn't checked against yet
	pending map[string]bool
	// classAsked is the exposure chosen for each Ingress decision, an IngressGroup or a class whose exposure the export cant show, by its feature, empty while undecided
	classAsked map[string]string
	// idleDefault are the load balancer Services moving between clouds that set no idle timeout, by namespace/name
	idleDefault []string
	// lbAnswered is set once the class load balancer Services get is settled, lbWant is it, and lbOK says it was, not left undecided
	lbAnswered, lbOK bool
	// lbServices are the export's load balancer Services, namespace/name, which the load balancer class decision names
	lbServices []string
	// zones, zonesRead and kubeVersion are the source's availability zones, whether its nodes were read, and its Kubernetes version, empty when the export doesn't say
	zones       int
	zonesRead   bool
	kubeVersion string
	// srcClasses are the source's StorageClasses its snapshot's profile records, by name
	srcClasses map[string]capability.StorageClass
	lbWant     string
	// services and backendConfigs are the export's Services and BackendConfigs' content, by namespace/name, for what an Ingress's controller reads off its backends
	services       map[string]*unstructured.Unstructured
	backendConfigs map[string]map[string]any
	// frontendConfigs are the export's FrontendConfigs' content, by namespace/name, for whether an Ingress redirects plain HTTP
	frontendConfigs map[string]map[string]any
	// nodes are the source's node counts, nil when the export didn't read them
	nodes *Nodes
	// ingressesKnown tells if the export holds every Ingress the source ran
	ingressesKnown bool
	// backstopOff is the Source's, for the tests that prove each layer before the written exposure's check alone
	backstopOff bool
	// runtimeClasses are the export's RuntimeClasses, by name, for the nodes a Pod naming one runs on
	runtimeClasses map[string]map[string]any
	// gatewayClasses are the export's GatewayClasses' controllerNames, by name, for how a Gateway's controller picks the annotations it copies
	gatewayClasses map[string]string
	// ingressMoved says an Ingress was moved to the target's class, so a variant needing its IngressClass written gets it
	ingressMoved bool
	// httpsSvc are the backend Services that speak HTTPS where only some of an Ingress's backends do, given the target's backend protocol after the objects
	httpsSvc []*unstructured.Unstructured
	// unknown is what the target-access decision did to the object being translated, from an export that doesn't say its cloud, read by its handler
	unknown unknownKeys
	// cloudRead tells if the export read the source's cloud, --cloud
	cloudRead bool
	// podIdentity is the role an EKS Pod Identity association gives each ServiceAccount, by namespace/name, from what --cloud read
	podIdentity map[string]string
	// awsRoles are the AWS roles of identity reports that dont say whether an annotation or an association gave them, an older export's, by namespace/name
	awsRoles map[string][]string
	// direct are the roles Google Cloud grants each ServiceAccount's principal directly, by namespace/name or namespace/* for all of a namespace, from what --cloud read
	direct map[string][]string
	// saidEnv are the injected env vars whose caveat a note said already
	saidEnv map[string]bool
	// nonZonal are the target's tiers written with the class any VM takes, the profile naming no zones, with the zonal-only type each has otherwise, like PremiumV2_LRS
	nonZonal map[string]string
	// vacOut are the VolumeAttributesClasses left out, by name, whose claims vacClaims takes the name off
	vacOut []string
	// spcs are the SecretProviderClasses, decided once every ServiceAccount's identity is, by providerClass in secretidentity.go
	spcs []*unstructured.Unstructured
	// stores are the External Secrets stores and the cloud each reads on the target, for storeIdentities in secretidentity.go
	stores []storeUse
}

// capMap gives back the capability map the translation was made with, the embedded one for a Result made another way, like a test's
// the embedded map is checked by its tests before a release, so loading it doesnt fail in a built binary
func (r *Result) capMap() *capability.Map {
	if r.m == nil {
		m, err := capability.Load()
		if err != nil {
			panic(redact.Scrub(err))
		}
		r.m = m
	}
	return r.m
}

// patchOf gives back the index of the object's patch, starting one when it has none yet
func (t *translator) patchOf(o *unstructured.Unstructured) int {
	gvk := o.GroupVersionKind()
	// invoking findPatch for the object's patch when it has one, its defined below
	if i := t.findPatch(o); i >= 0 {
		return i
	}
	t.r.Patches = append(t.r.Patches, Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName()})
	return len(t.r.Patches) - 1
}

// findPatch gives back the index of the object's patch, -1 when it has none yet, without adding one
func (t *translator) findPatch(o *unstructured.Unstructured) int {
	gvk := o.GroupVersionKind()
	return slices.IndexFunc(t.r.Patches, func(p Patch) bool {
		return p.Group == gvk.Group && p.Kind == gvk.Kind && p.Namespace == o.GetNamespace() && p.Name == o.GetName()
	})
}

// decide records a decision and gives back what to act on, the earlier choice when there was one, else the default
// a decision made on a source object that has changed since doesnt carry over: the user's own choice waits for them to choose again, a default is taken again and said
func (t *translator) decide(d Decision) string {
	// checking if the mode isnt match, if so the basis carries it, so a choice made in another mode is asked again
	// match leaves the basis as it was before modes, so the decisions of earlier versions carry over
	if t.mode != ModeMatch && d.Basis != "" {
		d.Basis = Fingerprint([]string{d.Basis, t.mode})
	}
	if prev, ok := t.chosen[d.Feature]; ok {
		changed := prev.Basis != "" && d.Basis != "" && prev.Basis != d.Basis
		switch {
		case changed && prev.Choose != "":
			d.Previous = prev.Choose
		case changed:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s has changed on the source since it was last translated. The default still applies, %s, so check that still fits", d.Subject(), d.Describe(d.Default)))
		default:
			d.Choose = prev.Choose
			// still waiting from an earlier run, the user hasnt chosen again yet
			if prev.Choose == "" {
				d.Previous = prev.Previous
			}
		}
	}
	t.r.Decisions = append(t.r.Decisions, d)
	if d.Waiting() {
		return ""
	}
	return d.choice()
}

// decidedHow says how a decision's answer came, for a Why, ", as decided" when a person chose it in translate-decisions.yaml, else that its default applied and where to change it
func (t *translator) decidedHow(feature string) string {
	for i := len(t.r.Decisions) - 1; i >= 0; i-- {
		if d := t.r.Decisions[i]; d.Feature == feature {
			if d.Choose != "" {
				return ", as decided"
			}
			break
		}
	}
	return " by default (change it in " + DecisionsFile + ")"
}

// waits counts what holds the translation so far, its undecided decisions and its stops
func (t *translator) waits() int {
	return len(t.r.Undecided()) + len(t.stops)
}

// foreign tells if a value is owned only by platforms other than the target
func (t *translator) foreign(owners []platform.Distribution) bool {
	return len(owners) > 0 && !slices.Contains(owners, t.to)
}

// object works out one object's translation
func (t *translator) object(o *unstructured.Unstructured) {
	gvk := o.GroupVersionKind()
	p := Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName()}
	ref := strings.TrimPrefix(gvk.Kind+" "+qualified(o), " ")

	// an object of an operator that creates cloud resources, in the generic set of an export from before they were held back
	if op, _ := t.m.CloudResourceOperator(gvk.Group, gvk.Kind); op != nil {
		// invoking cloudResource to decide what happens to it, its defined below
		t.cloudResource(o, true)
		return
	}
	// invoking ingressParams for another platform's IngressClassParams, read for its Ingresses and then left out, its defined in classes.go
	if t.ingressParams(&p, o) {
		t.r.Patches = append(t.r.Patches, p)
		return
	}
	// an object whose kind belongs to another platform, like an EC2NodeClass, has nothing to run it here
	if owners := t.m.GroupOwners(gvk.Group); t.foreign(owners) {
		what := fmt.Sprintf("%s (%s) is %s object: no %s controller serves or acts on it. keep-source keeps it in the translation as written, for its CRD and controller installed on %s; leave-out leaves it out", ref, gvk.Group, text.A(names(t.m, owners)), t.tgt.Name, t.tgt.Name)
		switch t.decide(Decision{Feature: "object/" + gvk.Kind + "/" + qualified(o), What: what, Options: []string{KeepSource, LeaveOut}, Basis: Fingerprint(o.Object)}) {
		// keep-source keeps the object, what reads it, like a Deployment's envFrom of the ConfigMap its controller makes, still works where that controller runs
		case KeepSource:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s (%s) is kept as written, as decided (keep-source). It applies only once its CRD is installed on %s, and does nothing until its controller runs there", ref, gvk.Group, t.tgt.Name))
		case LeaveOut:
			p.Delete = true
			p.Why = append(p.Why, "left out of the translation, as decided: "+what)
			t.r.Patches = append(t.r.Patches, p)
		}
		return
	}

	// a platform's own objects, like EKS's VPC CNI settings, nothing reads them on another platform
	if own := t.ownObject(o); own != nil {
		p.Delete = true
		why := fmt.Sprintf("left out: %s, which no %s component reads", own.What, t.tgt.Name)
		if own.Then != "" {
			why += ". " + own.Then
		}
		p.Why = append(p.Why, why)
		t.r.Patches = append(t.r.Patches, p)
		return
	}
	// another platform's controller finalizers go, each said in the README: on the target no controller removes them, so the object could never be deleted
	// a finalizer the target's own controllers also write, like Karpenter's on EKS and AKS, stays
	if fins := o.GetFinalizers(); len(fins) > 0 {
		var keep []any
		var gone []string
		for _, f := range fins {
			// invoking FinalizerOwners for whose controllers write it, its defined in pkg/capability/capability.go
			if owners := t.m.FinalizerOwners(f); t.foreign(owners) {
				gone = append(gone, f)
				p.Why = append(p.Why, fmt.Sprintf("finalizer %s removed: only %s controllers write it, and no %s controller would remove it, so the object couldn't be deleted", f, names(t.m, owners), t.tgt.Name))
				continue
			}
			keep = append(keep, f)
		}
		if len(gone) > 0 {
			if len(keep) == 0 {
				p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/finalizers"})
			} else {
				p.Ops = append(p.Ops, Op{Op: "replace", Path: "/metadata/finalizers", Value: keep})
			}
		}
	}

	// invoking unknownSourceKeys for the target's own keys on a Service, Ingress or Gateway from an export that doesn't say its cloud, before any handler, so no path of one skips it, its defined in access.go
	// the handler reads the object as the decision leaves it
	o, t.unknown = t.unknownSourceKeys(&p, ref, o)
	// invoking the kind's handler, if translate has one for it, theyre registered in handlers below
	if h := handlers[gvk.Group+"/"+gvk.Kind]; h != nil {
		waits := t.waits()
		h(t, &p, ref, o)
		// checking if the handler left the exposure undecided and raised a decision or stop of its own, if so that holds the translation, and only then is the written object's check left until its answered
		if x, ok := t.meant[gvk.Kind+"/"+qualified(o)]; ok && x == "" && t.waits() > waits {
			t.pending[gvk.Kind+"/"+qualified(o)] = true
		}
	}
	// invoking placement to rewrite the node pool and spot labels a Pod template asks for, its defined in placement.go
	t.placement(&p, ref, o)
	if len(p.Ops) > 0 || p.Delete {
		t.r.Patches = append(t.r.Patches, p)
	}
}

// handler translates one kind of object, writing its patch, notes and decisions
type handler func(t *translator, p *Patch, ref string, o *unstructured.Unstructured)

// handlers are the kinds translate rewrites, by group/kind, a new kind is a handler added here, with what it reads in the platform's YAML
// placement, which rewrites any Pod template, and the rules for every object, like finalizers, run for each object besides
var handlers = map[string]handler{
	"storage.k8s.io/StorageClass": func(t *translator, p *Patch, ref string, o *unstructured.Unstructured) {
		t.storageClass(p, ref, o.Object)
	},
	"/Service":                                       (*translator).service,
	"/ServiceAccount":                                (*translator).identity,
	"external-secrets.io/SecretStore":                func(t *translator, _ *Patch, ref string, o *unstructured.Unstructured) { t.secretStore(ref, o) },
	"external-secrets.io/ClusterSecretStore":         func(t *translator, _ *Patch, ref string, o *unstructured.Unstructured) { t.secretStore(ref, o) },
	"networking.k8s.io/Ingress":                      (*translator).ingress,
	"networking.k8s.io/IngressClass":                 (*translator).ingressClass,
	"snapshot.storage.k8s.io/VolumeSnapshotClass":    (*translator).snapshotClass,
	"storage.k8s.io/VolumeAttributesClass":           (*translator).volumeAttributesClass,
	"secrets-store.csi.x-k8s.io/SecretProviderClass": func(t *translator, _ *Patch, _ string, o *unstructured.Unstructured) { t.spcs = append(t.spcs, o) },
	karpenterGroup + "/NodePool":                     (*translator).nodePool,
}

// ownObject gives back the platform's own object o is, when its another platform's than the target's, nil when it isnt one
func (t *translator) ownObject(o *unstructured.Unstructured) *capability.OwnObject {
	for i := range t.m.Platforms {
		pl := &t.m.Platforms[i]
		if pl.Distribution == t.to {
			continue
		}
		for j := range pl.Translate.LeaveOut {
			own := &pl.Translate.LeaveOut[j]
			if o.GroupVersionKind().Group == own.Group && o.GetKind() == own.Kind && o.GetNamespace() == own.Namespace && o.GetName() == own.Name {
				return own
			}
		}
	}
	return nil
}

// cloudResource decides what happens to an object of an operator that creates cloud resources, like an ACK Bucket
// on the target's own cloud its operator runs there, and the export's RESTORE.md moves it one controller at a time, so theres nothing to decide
// on another cloud theres no safe default: keep-source leaves it with the source cluster, leave-out drops it, and where SetDrift knows the target's equivalent, equivalent writes it
// inSet is true for an object in the generic set, of an export from before they were held back, its taken out of the translation unless its the target's own
// a kind thats never applied to another cluster, like ACK's AdoptedResource, is left out with no decision, the object its operator made has its own
func (t *translator) cloudResource(o *unstructured.Unstructured, inSet bool) {
	gvk := o.GroupVersionKind()
	op, owner := t.m.CloudResourceOperator(gvk.Group, gvk.Kind)
	ref := gvk.Kind + " " + qualified(o)
	// checking if its a kind thats never applied to another cluster, like ACK's AdoptedResource, if so its left out with nothing to decide and no step in RESTORE.md
	if op.Stays(gvk.Group, gvk.Kind) {
		// checking if its in the generic set, if so its taken out of the translation, a held-back one isnt in it
		if inSet {
			p := Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName(), Delete: true}
			p.Why = append(p.Why, fmt.Sprintf("left out: %s isn't applied to another cluster. %s.", ref, op.StayNote))
			t.r.Patches = append(t.r.Patches, p)
		}
		return
	}
	cr := CloudResource{Ref: ref, Operator: op.Name, Cloud: t.m.CloudName(owner.Distribution), Retain: op.Retain.String()}
	if owner.Distribution == t.to {
		t.r.CloudResources = append(t.r.CloudResources, cr)
		return
	}
	// invoking bucketEquivalent for the target's equivalent where SetDrift knows one, its defined in buckets.go
	eq, eqNotes := bucketEquivalent(t.m, o, t.to)
	options := []string{KeepSource, LeaveOut}
	offer := ""
	if eq != nil {
		options = []string{KeepSource, Equivalent, LeaveOut}
		offer = fmt.Sprintf("; equivalent writes %s's own, a new, empty %s with the same name, versioning and public access", t.tgt.Name, strings.ToLower(eq[len(eq)-1].GetKind()))
	}
	what := fmt.Sprintf("%s (%s) manages a real %s resource through %s, which doesn't run on %s. keep-source leaves it with the source cluster, whose operator keeps managing it; leave-out drops it%s",
		ref, gvk.Group, cr.Cloud, op.Name, t.tgt.Name, offer)
	c := t.decide(Decision{Feature: "cloud-resource/" + gvk.Kind + "/" + qualified(o), What: what, Options: options, Basis: Fingerprint(o.Object)})
	cr.Choice = c
	if inSet && c != "" {
		p := Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName(), Delete: true}
		p.Why = append(p.Why, fmt.Sprintf("left out of the translation, as decided (%s): it manages a real %s resource through %s", c, owner.Cloud, op.Name))
		t.r.Patches = append(t.r.Patches, p)
	}
	if c == Equivalent {
		t.r.Added = append(t.r.Added, eq...)
		for _, a := range eq {
			cr.Equivalent = append(cr.Equivalent, a.GetKind()+" "+qualified(a))
		}
		for _, n := range eqNotes {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's equivalent (%s): %s", ref, strings.Join(cr.Equivalent, ", "), n))
		}
	}
	t.r.CloudResources = append(t.r.CloudResources, cr)
}

// networkPolicies records the decision on the export's NetworkPolicies when the source enforced them
// translate can't see the target, so setdrift verify checks it there, and fails when the target doesnt enforce them unless the decision is accept-unenforced
func (t *translator) networkPolicies(objs []*unstructured.Unstructured, engine string) {
	n := 0
	for _, o := range objs {
		if o.GroupVersionKind().Group == "networking.k8s.io" && o.GetKind() == "NetworkPolicy" {
			n++
		}
	}
	if n == 0 {
		return
	}
	t.r.NetworkPolicies = n
	// checking if the export doesnt say whether the source enforced them, if so theres no decision, only a note
	if engine == netpolicy.Unknown {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("the export doesn't record whether the source enforced its %s (export again with this version to record it). Make sure %s enforces them: %s",
			text.Plural(n, "NetworkPolicy", "NetworkPolicies"), t.tgt.Name, t.tgt.Translate.NetworkPolicy.HowToEnforce))
		return
	}
	if !netpolicy.Enforced(engine) {
		return
	}
	t.r.NetworkPolicyEngine = engine
	what := fmt.Sprintf("%s, enforced on the source by %s. On %s cluster that doesn't enforce them, they apply but aren't enforced. require has setdrift verify fail on such a cluster; accept-unenforced lets it pass, for an emergency, and verify says so every run",
		text.Plural(n, "NetworkPolicy", "NetworkPolicies"), engine, text.A(t.tgt.Name))
	// the decision is made on the engine and the policies themselves, a policy added or changed since is a new question
	var policies []any
	for _, o := range objs {
		if o.GroupVersionKind().Group == "networking.k8s.io" && o.GetKind() == "NetworkPolicy" {
			policies = append(policies, o.Object)
		}
	}
	t.decide(Decision{Feature: NetworkPolicyFeature, What: what, Options: []string{Require, AcceptUnenforced}, Default: t.policyDefault(Require), Basis: Fingerprint([]any{engine, policies})})
}

// policyKinds records a decision for each other network policy kind in the export the source enforced, like CiliumNetworkPolicy
// a kind only does anything where one of its engines runs, translate can't see the target, so setdrift verify checks it there
// leave-out takes the kind's objects out of the translation, for a target that will run no engine for them
// facts are the source engines' versions and settings, a kind its engine enforces only in some versions, or with a setting on, is weighed at the source's
//
//revive:disable-next-line:cognitive-complexity one case per what the export says about the source's engine
func (t *translator) policyKinds(objs []*unstructured.Unstructured, engine string, facts capability.EngineFacts) {
	byKind := map[string][]*unstructured.Unstructured{}
	rows := map[string]*capability.PolicyKind{}
	unknown := map[string]int{}
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		row := t.m.PolicyKind(gvk.Group, gvk.Kind)
		switch {
		// checking if its a kind ending in NetworkPolicy the table doesnt know, if so its counted for a note
		case row == nil && t.m.UnknownPolicy(gvk.Group, gvk.Kind):
			unknown[gvk.Kind+"."+gvk.Group]++
		// checking if its a kind any engine enforces, NetworkPolicy, which networkPolicies decides
		case row == nil || row.AnyEngine:
		default:
			byKind[row.Key()] = append(byKind[row.Key()], o)
			rows[row.Key()] = row
		}
	}
	for _, key := range slices.Sorted(maps.Keys(unknown)) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%d %s: SetDrift doesn't know which engine enforces this kind, so verify doesn't check it. Make sure %s runs one before relying on them",
			unknown[key], key, t.tgt.Name))
	}
	for _, key := range slices.Sorted(maps.Keys(byKind)) {
		row, kobjs := rows[key], byKind[key]
		n := len(kobjs)
		// invoking row.EnforcedAt to weigh the source's engines at their versions, its defined in pkg/capability/policies.go
		at := row.EnforcedAt(engine, facts)
		switch {
		// checking if the export doesnt say what the source ran, if so theres no decision, only a note
		case engine == netpolicy.Unknown:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the export doesn't record the source's network policy engine (export again with this version to record it). The %d %s objects only do anything where %s runs, so make sure %s does",
				n, key, row.Engines(), t.tgt.Name))
			continue
		// checking if the source ran one of its engines at a version that didnt enforce them, if so they did nothing there either, said in a note
		case at.State == capability.NotEnforced && at.Reason != "":
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the source ran %s, so its %d %s objects weren't enforced on the source. They're copied as they are", at.Reason, n, key))
			continue
		// checking if no engine on the source enforced them, if so they did nothing there and do nothing here, said in a note
		case at.State == capability.NotEnforced:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the %d %s objects weren't enforced on the source, which didn't run %s. They're copied as they are", n, key, row.Engines()))
			continue
		}
		what := fmt.Sprintf("%d %s objects, enforced on the source by %s. They only do anything where %s runs, on %s cluster without it they apply but aren't enforced. require has setdrift verify fail on such a cluster; accept-unenforced lets it pass, for an emergency, and verify says so every run; leave-out leaves them out of the translation",
			n, key, engine, row.Engines(), text.A(t.tgt.Name))
		// the decision is made on the engine and the objects themselves, one added or changed since is a new question
		var basis []any
		for _, o := range kobjs {
			basis = append(basis, o.Object)
		}
		c := t.decide(Decision{Feature: PolicyKindFeature(key), What: what, Options: []string{Require, AcceptUnenforced, LeaveOut}, Default: t.policyDefault(Require), Basis: Fingerprint([]any{engine, key, basis})})
		// checking if they're left out, if so each is taken out of the translation, saying why
		if c == LeaveOut {
			for _, o := range kobjs {
				gvk := o.GroupVersionKind()
				t.r.Patches = append(t.r.Patches, Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName(), Delete: true,
					Why: []string{fmt.Sprintf("left out of the translation, as decided (%s): only %s enforces it", c, row.Engines())}})
			}
		}
		t.r.PolicyKinds = append(t.r.PolicyKinds, PolicyKindUse{Key: key, Engines: row.Engines(), EnforcedBy: row.EngineNames(), Count: n, Engine: engine, Choice: c})
	}
}

// storageClass rewrites a class of another platform's provisioner to the target's class of the same tier, keeping its name so claims need no change
// the source's IOPS and throughput carry over where both classes set them, within the target's limits, and what can't come over is said, a class can't always map 1:1 or both ways
func (t *translator) storageClass(p *Patch, ref string, c map[string]any) {
	prov, _ := c["provisioner"].(string)
	// invoking mappedClass for the target profile's map entry for this class, which comes before its target part, its defined in mapping.go
	if t.mappedClass(p, ref, c) {
		return
	}
	// checking if its a translation within one cloud and the class is the platform's own, if so only what the profile says differs is rewritten, sameStorageClass is in variant.go
	// a class the profile's map keeps stays as it is
	if t.from == t.to && slices.Contains(t.m.ProvisionerOwners(prov), t.to) {
		if !t.keepClass[p.Name] {
			t.sameStorageClass(p, ref, c)
		}
		return
	}
	// invoking targetBuiltin for a class named like one the target's clusters come with, whatever its driver, which the overlay must not write over, its defined below
	if t.from != t.to && t.targetBuiltin(p, ref, c) {
		return
	}
	if !t.foreign(t.m.ProvisionerOwners(prov)) {
		return
	}
	params := map[string]string{}
	if pm, ok := c["parameters"].(map[string]any); ok {
		for k, v := range pm {
			params[k] = fmt.Sprint(v)
		}
	}
	ann, _ := c["metadata"].(map[string]any)["annotations"].(map[string]any)
	// invoking dropRecord to remove the record an earlier version kept on the class, its defined in source.go
	t.dropRecord(p, ann)
	// invoking tierOf to recognize the source class's kind of storage, its defined below
	tier, src := t.tierOf(prov, params)
	tt := t.targetTier(tier)
	if tt == nil {
		what := fmt.Sprintf("%s uses provisioner %s with parameters %v, and SetDrift knows no %s class of the same kind", ref, prov, params, t.tgt.Name)
		if t.decide(Decision{Feature: "storage/" + qualifiedName(p), What: what, Options: []string{LeaveOut}, Basis: Fingerprint(c)}) == LeaveOut {
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
		}
		return
	}
	// the source's IOPS and throughput, where its class sets them
	iops, thr, perGi := perfOf(src, params)
	var why []string
	// checking if the mode takes the target's defaults, if so its default class is written and nothing of the source's performance carries, its defined in modes.go
	if t.mode == ModeTargetDefaults {
		if d, w := t.defaultTier(tt); d != nil {
			why = append(why, w)
			if iops > 0 || thr > 0 {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s sets %s, which --mode target-defaults doesn't carry: %s's default class gives its own, which may be less. Use --mode match or source-floor to carry them", ref, perfText(src, iops, thr), t.tgt.Name))
			}
			tt, iops, thr, perGi = d, 0, 0, 0
		}
	}
	// invoking promoteTier and fallbackTier to move to the tier the IOPS or the claims' sizes need, theyre defined below
	tt, why = t.promoteTier(tt, why, iops)
	tt, why = t.fallbackTier(p, tt, why)
	var stop bool
	// invoking minSize for the choice a claim under the target class's smallest size needs, when it has no fallback, its defined below
	if why, stop = t.minSize(p, ref, c, tt, why); stop {
		return
	}
	// checking if the mode keeps the source's floor, if so the class is raised to the lowest tier that holds its IOPS and throughput, else the user decides, its defined below
	if t.mode == ModeSourceFloor {
		if tt, why, stop = t.storageFloor(p, ref, c, src, tt, params, why, iops, thr); stop {
			return
		}
	}
	// invoking useProfileClass for the profile's class of the tier, which leaves the source class out and moves its claims, its defined in profile.go
	if t.useProfileClass(p, ref, tt, src, params, iops, thr) {
		return
	}
	// checking if the source keeps its disks in several zones and the mode keeps the source's floor, if so the target tier's redundant class is written where it has one that gives the floor too
	// invoking redundantTier for it, its defined in modes.go
	zone, zoned := zoneValue(src, params)
	var keepZones bool
	if r := t.redundantTier(src, tt, iops, thr); zoned && r != nil {
		keepZones, tt = true, r
		why = append(why, fmt.Sprintf("its disks stay in several zones (%s on the source), as --mode source-floor asks", zone))
	}
	// checking if the tier's own class attaches only to VMs in a zone and the profile names none, if so the class any VM takes is written, withZones in variant.go chose it
	if zonal, ok := t.nonZonal[tt.Tier]; ok {
		why = append(why, fmt.Sprintf("it's %s, not %s: %s attaches only to VMs in a zone in most regions, and the target profile names no zones. Name the target's zones in target.zones to write %s, with the IOPS and throughput it can set", tt.Class.Parameters[tt.Parameter], zonal, zonal, zonal))
	}
	// invoking specialTier for the choice a tier whose disks need nodes most clusters don't have needs, like Hyperdisk Extreme's, its defined below, before perGiB and builtStorage so they read the tier written
	if tt, why, stop = t.specialTier(p, ref, c, tt, why); stop {
		return
	}
	// invoking perGiB for the choice a class setting its IOPS by claim size needs, its defined below
	if why, stop = t.perGiB(p, ref, c, src, tt, params, why, perGi); stop {
		return
	}
	// invoking builtStorage for the choice a class whose driver built cloud resources needs, its defined below
	if why, stop = t.builtStorage(p, ref, c, src, tt, params, why); stop {
		return
	}
	newParams := map[string]any{}
	for k, v := range tt.Class.Parameters {
		newParams[k] = v
	}
	// invoking unreadPerf to say the performance settings that aren't numbers, and carry to set the IOPS and throughput on the target's class, or say why they couldn't, theyre defined below
	t.unreadPerf(ref, src, tt, params)
	// the source class's own baseline carries where it sets none, unless the mode takes the target's defaults or its disk's performance goes by its size, whose table sizeFloor reads
	srcTr := &t.tgt.Translate
	if sp := t.m.For(t.from); sp != nil {
		srcTr = &sp.Translate
	}
	own := t.mode != ModeTargetDefaults && ownBaseline(src, gives(srcTr, src, params, 0, false))
	carried, cut := t.carry(ref, src, tt, params, newParams, iops, thr, t.classClaims(t.claimGi[qualifiedName(p)]), false, own)
	why = append(why, carried...)
	// invoking sizeFloor for the choice a class that gives less than the source at its claims' sizes needs, like gp3's 3,000 IOPS on a small Premium SSD, or whose carried values its smallest claim can't take, its defined below
	if why, stop = t.sizeFloor(p, ref, c, false, srcTr, src, tt, params, newParams, why, cut); stop {
		return
	}
	// invoking costNote, for what's written above the target's free baseline, perNodeNote, for a baseline the node's disks share, derivedNote, for a throughput that followed the source's IOPS, and attachNote, for what a node needs, theyre defined below
	t.costNote(ref, tt, newParams)
	t.perNodeNote(ref, tt)
	t.derivedNote(ref, src, tt, newParams, iops, thr)
	t.attachNote(ref, tt)
	// invoking sizeNote, under source-floor, for a source disk that went by its size, whose larger claims may need more, its defined below
	t.sizeNote(ref, src, params)
	// checking if a claim is under the smallest disk of a tier written above its fallback, as source-floor raises a class to hold its floor, if so its said, the cloud refuses it
	if least, ok := t.claimMin[qualifiedName(p)]; ok && tt.MinSizeGi > 0 && least < tt.MinSizeGi && tt.Fallback != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: a claim of it asks for %d GiB, and %s's %s disks are %d GiB at least, so %s refuses it and the claim stays Pending. Raise its claims to %d GiB or more", ref, least, t.tgt.Name, tt.Tier, tt.MinSizeGi, t.tgt.Name, tt.MinSizeGi))
	}
	// invoking hostCache and zoneSetting to say what the source's node cache and zone settings come to on the target, theyre defined below
	why = append(why, t.hostCache(ref, src, params)...)
	if !zoned {
		why = append(why, t.zoneSetting(ref, src, params)...)
	}
	// invoking carryCSIParams to carry the parameters every driver reads and say what else doesnt come over, its defined below
	t.carryCSIParams(ref, src, params, newParams)
	// invoking encryption for the decision on the class's encryption at rest, its defined below
	why = append(why, t.encryption(p, ref, c, tt, newParams)...)
	// invoking allowedZones for the decision on a pin to the source's zones, its defined in zones.go
	t.allowedZones(p, ref, c)
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/provisioner", Value: tt.Class.Provisioner})
	p.Ops = append(p.Ops, Op{Op: "add", Path: "/parameters", Value: newParams})
	// invoking defaultClassMark to keep or remove the default class mark, its defined below
	t.defaultClassMark(p, ann)
	shown := map[string]string{}
	for k, v := range newParams {
		shown[k] = fmt.Sprint(v)
	}
	p.Why = append(p.Why, fmt.Sprintf("provisioner %s (%s) becomes %s with %s, the same kind of storage on %s; the class keeps its name, so claims need no change", prov, tier, tt.Class.Provisioner, formatParams(shown), t.tgt.Name))
	p.Why = append(p.Why, why...)
	// checking if the source keeps its disks in several zones, if so the target can only do it by hand, and the user chooses, its defined below
	if zoned && !keepZones {
		t.zoneRedundancy(p, ref, c, zone, tt)
	}
	if strings.Contains(fmt.Sprint(tt.Class.Parameters), "<") {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: fill in the values in angle brackets in the overlay's kustomization.yaml before applying", ref))
	}
}

// encryption takes a class written with the target tier's encryption at rest asked for, and records the decision on it, encrypted by default, the secure choice
// account-default takes the parameter off, for the target account's own EBS default encryption to decide, and gives back the reason
func (t *translator) encryption(p *Patch, ref string, c map[string]any, tt *capability.StorageTier, newParams map[string]any) []string {
	k := tt.Encryption
	if k == "" || newParams[k] == nil {
		return nil
	}
	what := fmt.Sprintf("%s is written for %s with %s: \"true\", so its volumes are encrypted at rest with the account's default key. encrypted keeps it, the secure default; account-default takes it off, and the volumes are encrypted only when the %s account turns on encryption by default", ref, t.tgt.Name, k, t.m.CloudName(t.to))
	if t.decide(Decision{Feature: "storage-encryption/" + qualifiedName(p), What: what, Options: []string{Encrypted, AccountDefault}, Default: Encrypted, Basis: Fingerprint(c)}) == AccountDefault {
		delete(newParams, k)
		return []string{fmt.Sprintf("%s isn't set, as decided (account-default): the volumes are encrypted only when the account encrypts by default", k)}
	}
	return []string{fmt.Sprintf("%s: \"true\" encrypts its volumes at rest, the default in translate-decisions.yaml", k)}
}

// targetBuiltin takes a class and tells if its named like a class the target's clusters come with, answering for it when it is
// writing it would replace the target's own class, which its platform recreates, and a StorageClass's provisioner and parameters can't change once made
// its left out, so the claims bind to the target's class, only when it is that class: the built-in's own driver and parameters, or another platform's stock class of the built-in's kind of storage,
// and every other field absent, at the API server's default or the built-in's own value. What an earlier translation wrote on it counts for nothing, each translation is source to destination
// any other is asked with no default, naming what differs, since its claims would get the built-in's storage, not the class's
func (t *translator) targetBuiltin(p *Patch, ref string, c map[string]any) bool {
	// invoking BuiltinClass with the target as the source, so a name only the target reads as its own counts too, its defined in pkg/capability/capability.go
	owner, b := t.m.BuiltinClass(p.Name, t.to)
	if b == nil || owner != t.to || !b.OnCluster {
		return false
	}
	prov, _ := c["provisioner"].(string)
	params := map[string]string{}
	if pm, ok := c["parameters"].(map[string]any); ok {
		for k, v := range pm {
			params[k] = fmt.Sprint(v)
		}
	}
	bTier, _ := t.tierOf(b.Class.Provisioner, b.Class.Parameters)
	tier, src := t.tierOf(prov, params)
	// the built-in's driver and parameters as its documentation says, with its form on a cluster in availability zones, like AKS's ZRS disks from 1.29, which the target profile doesn't say
	form := formatParams(b.Class.Parameters)
	if zp := b.ZonedParameters(); zp != nil {
		form = fmt.Sprintf("%s, or %s on a cluster in availability zones from Kubernetes %s", form, formatParams(zp), b.Zoned.From)
	}
	builtin := fmt.Sprintf("%s's own StorageClass %s (%s, %s), which every %s cluster comes with", t.tgt.Name, p.Name, cmp.Or(b.Class.Provisioner, "its driver isn't documented"), form, t.tgt.Name)
	if b.Since != "" {
		builtin = fmt.Sprintf("%s's own StorageClass %s (%s, %s), which %s clusters come with from Kubernetes %s", t.tgt.Name, p.Name, b.Class.Provisioner, form, t.tgt.Name, b.Since)
	}
	var differs []string
	switch {
	// checking if the built-in's driver and parameters aren't documented, if so its never known to be that class, so its asked
	case !b.Known():
		differs = append(differs, fmt.Sprintf("driver %s with parameters (%s), and the target's class's driver and parameters aren't documented", cmp.Or(prov, "none"), formatParams(params)))
	// checking if its the built-in's own driver and parameters, in either of its forms
	case prov == b.Class.Provisioner:
		if !capability.SameParams(params, b.Class.Parameters) && (b.ZonedParameters() == nil || !capability.SameParams(params, b.ZonedParameters())) {
			differs = append(differs, fmt.Sprintf("parameters (%s)", formatParams(params)))
		}
	// checking if its another platform's stock class of the built-in's kind of storage, which the translation would write as the target's class of that kind
	case t.foreign(t.m.ProvisionerOwners(prov)) && src != nil && stockParams(params, src) && tier != "" && tier == bTier:
	case t.foreign(t.m.ProvisionerOwners(prov)) && tier != "" && tier == bTier:
		differs = append(differs, fmt.Sprintf("parameters (%s)", formatParams(params)))
	default:
		differs = append(differs, fmt.Sprintf("driver %s with parameters (%s)", cmp.Or(prov, "none"), formatParams(params)))
	}
	// invoking classFieldsDiffer for the fields other than its driver and parameters that the built-in doesn't have, its defined below
	differs = append(differs, t.classFieldsDiffer(c, b)...)
	if len(differs) == 0 {
		p.Delete = true
		p.Why = append(p.Why, fmt.Sprintf("left out: it has the name of %s and stands in for it, so its claims bind to that class as they are, and the overlay doesn't write over it", builtin))
		// checking if the class kept its disks in several zones, like an AKS class of ZRS disks, if so its decided what the target's class keeps, builtinZones is above
		if v, zoned := zoneValue(src, params); zoned {
			t.builtinZones(p, ref, c, v, b)
		}
		return true
	}
	what := fmt.Sprintf("%s has the name of %s, but it sets %s, which the target's class doesn't, or isn't known to. The overlay can't write it, that would replace the target's own class, which can't change once made. leave-out leaves it out, and its claims get the target's %s; to keep this class's storage, rename it and its claims in the source and export again",
		ref, builtin, strings.Join(differs, ", "), p.Name)
	if t.decide(Decision{Feature: "builtin-class/" + p.Name, What: what, Options: []string{LeaveOut}, Basis: Fingerprint(c)}) == LeaveOut {
		p.Delete = true
		p.Why = append(p.Why, fmt.Sprintf("left out, as decided: it has the name of %s, and its claims bind to that class", builtin))
	}
	return true
}

// stockParams tells if a class's parameters are the stock class SetDrift writes for its tier, with or without the tier's encryption at rest, like EKS's io2 with or without encrypted: "true", which a decision can take off
func stockParams(params map[string]string, st *capability.StorageTier) bool {
	if capability.SameParams(params, st.Class.Parameters) {
		return true
	}
	if st.Encryption == "" {
		return false
	}
	bare := maps.Clone(st.Class.Parameters)
	delete(bare, st.Encryption)
	return capability.SameParams(params, bare)
}

// classFieldsDiffer takes a StorageClass and the built-in class it's named like, and gives back each of its fields, besides its kind, name, driver and parameters, that differs from the built-in's, like reclaimPolicy=Retain
// a field matches when its absent, empty, at the API server's default or the built-in's own value, and the translation's own annotations and what the API server sets in metadata are left out
// any field it doesn't know differs, so a new field is asked about, not dropped
func (t *translator) classFieldsDiffer(c map[string]any, b *capability.BuiltinClass) []string {
	marks := cmp.Or(t.tgt.Translate.DefaultClass, &capability.DefaultClass{})
	isDefault := b.Name == cmp.Or(marks.Marked, marks.Name)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(c)) {
		v := c[k]
		switch k {
		case "apiVersion", "kind", "provisioner", "parameters":
			continue
		case "metadata":
			md, _ := v.(map[string]any)
			for _, mk := range slices.Sorted(maps.Keys(md)) {
				switch mk {
				case "name", "uid", "resourceVersion", "creationTimestamp", "generation", "managedFields", "selfLink":
					continue
				case "labels":
					l, _ := md[mk].(map[string]any)
					for _, lk := range slices.Sorted(maps.Keys(l)) {
						// checking if its the addon manager's, which a platform puts on the classes it creates, like AKS's, if so its not the class's own
						if lk != "addonmanager.kubernetes.io/mode" && lk != "kubernetes.io/cluster-service" {
							out = append(out, fmt.Sprintf("label %s=%v", lk, l[lk]))
						}
					}
				case "annotations":
					a, _ := md[mk].(map[string]any)
					for _, ak := range slices.Sorted(maps.Keys(a)) {
						av := fmt.Sprint(a[ak])
						switch {
						case ak == capability.TranslationAnnotation || ak == capability.SourceClassAnnotation || ak == "kubectl.kubernetes.io/last-applied-configuration":
						case (ak == defaultClassAnnotation || ak == betaDefaultClassAnnotation) && (av != "true" || isDefault):
						default:
							out = append(out, fmt.Sprintf("annotation %s=%s", ak, av))
						}
					}
				default:
					if !emptyValue(md[mk]) {
						out = append(out, fmt.Sprintf("metadata.%s %v", mk, md[mk]))
					}
				}
			}
		case "reclaimPolicy":
			if fmt.Sprint(v) != "Delete" {
				out = append(out, fmt.Sprintf("reclaimPolicy=%v", v))
			}
		case "volumeBindingMode":
			if s := fmt.Sprint(v); s != "Immediate" && s != b.VolumeBindingMode {
				out = append(out, fmt.Sprintf("volumeBindingMode=%v", v))
			}
		case "allowVolumeExpansion":
			if on, _ := v.(bool); on && !b.AllowVolumeExpansion {
				out = append(out, "allowVolumeExpansion=true")
			}
		default:
			if !emptyValue(v) {
				out = append(out, fmt.Sprintf("%s %v", k, v))
			}
		}
	}
	return out
}

// emptyValue tells if a field's value is absent in effect, nil, an empty string, list or map
func emptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// promoteTier takes the target tier and the source's IOPS, and gives back the tier it promotes to when the IOPS are above the target tier's, like Ultra Disk above Premium SSD v2's 80,000
// why gets the reason when it does, else both come back as they were
func (t *translator) promoteTier(tt *capability.StorageTier, why []string, iops int) (*capability.StorageTier, []string) {
	// checking if the IOPS are above the target tier's
	if iops > 0 && tt.PromoteAbove > 0 && iops > tt.PromoteAbove {
		// checking if the profile has the tier it promotes to
		if up := t.targetTier(tt.Promote); up != nil {
			why = append(why, fmt.Sprintf("%d IOPS is above %d, the most the %s class takes, so it becomes the %s class", iops, tt.PromoteAbove, tt.Tier, up.Tier))
			tt = up
		}
	}
	return tt, why
}

// fallbackTier takes the class's patch and the target tier, and gives back its fallback when a claim of the class asks for less than the target class gives, like gp3 for claims under st1's 125 GiB
// why gets the reason when it does, else both come back as they were
// a fallback that starts above the claim too falls back in turn, like Hyperdisk Extreme's to Hyperdisk Balanced, each tier at most once
func (t *translator) fallbackTier(p *Patch, tt *capability.StorageTier, why []string) (*capability.StorageTier, []string) {
	smallest, ok := t.claimMin[qualifiedName(p)]
	if !ok {
		return tt, why
	}
	// invoking fallbackFor, its defined below
	fb, said := t.fallbackFor(tt, smallest)
	return fb, append(why, said...)
}

// fallbackFor takes a target tier and the smallest claim of a class, and gives back the tier its claims fit, following each fallback while the claim is under the tier's smallest size, with the reasons
func (t *translator) fallbackFor(tt *capability.StorageTier, smallest int) (*capability.StorageTier, []string) {
	var why []string
	seen := map[string]bool{}
	// checking if the target tier has a smallest size above the claim and a fallback the profile has, not taken already
	for tt.MinSizeGi > 0 && smallest < tt.MinSizeGi && tt.Fallback != "" && !seen[tt.Fallback] {
		fb := t.targetTier(tt.Fallback)
		if fb == nil {
			break
		}
		seen[tt.Tier] = true
		why = append(why, fmt.Sprintf("a claim of this class asks for %d GiB, under the %d GiB the %s class starts at, so it becomes the %s class", smallest, tt.MinSizeGi, tt.Tier, fb.Tier))
		tt = fb
	}
	return tt, why
}

// minSize takes a class whose target tier starts above its smallest claim and has no fallback, like Hyperdisk Balanced's 4 GiB, and has the user choose, with no default,
// as the cloud refuses the smaller claims, so they'd stay Pending: as-is writes the class, and you make those claims larger, leave-out takes the class out, stop is true when its left out
func (t *translator) minSize(p *Patch, ref string, c map[string]any, tt *capability.StorageTier, why []string) ([]string, bool) {
	smallest, ok := t.claimMin[qualifiedName(p)]
	if !ok || tt.MinSizeGi == 0 || smallest >= tt.MinSizeGi {
		return why, false
	}
	class := fmt.Sprint(tt.Class.Parameters[tt.Parameter])
	what := fmt.Sprintf("%s has a claim of %d GiB, and %s's %s class, %s, starts at %d GiB, so %s refuses the claims under it and they stay Pending. as-is writes the class, and you make those claims %d GiB or larger; leave-out takes the class out", ref, smallest, t.tgt.Name, tt.Tier, class, tt.MinSizeGi, t.tgt.Name, tt.MinSizeGi)
	switch t.decide(Decision{Feature: "storage-min-size/" + qualifiedName(p), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint([]any{c, smallest})}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return why, true
	case AsIs:
		why = append(why, fmt.Sprintf("written as %s, as decided, its claims under %d GiB to be made larger by hand", class, tt.MinSizeGi))
	}
	return why, false
}

// carryCSIParams takes the source class's parameters and the target class's, and copies over the CSI parameters every driver reads, like the filesystem type
// anything else of the source's that its tier doesnt know is said in a note, not dropped silently
func (t *translator) carryCSIParams(ref string, src *capability.StorageTier, params map[string]string, newParams map[string]any) {
	var dropped, defaults []string
	for _, k := range slices.Sorted(maps.Keys(params)) {
		switch {
		case strings.HasPrefix(k, "csi.storage.k8s.io/"):
			newParams[k] = params[k]
		case !sourceKnows(src, k):
			dropped = append(dropped, k+"="+params[k])
			// invoking keyDefault for what the source's driver did with it, where its docs say otherwise, its defined in cloudkeys.go
			if d := t.keyDefault([]platform.Distribution{t.from}, k); d != "" {
				defaults = append(defaults, d)
			}
		}
	}
	// checking if any setting didnt carry, if so the note names them, with what the source's code did with any its docs get wrong
	if len(dropped) > 0 {
		note := fmt.Sprintf("%s's settings %s don't carry over to %s's class: set what the workload needs by hand, like encryption with a key of the target cloud's", ref, strings.Join(dropped, ", "), t.tgt.Name)
		if len(defaults) > 0 {
			note += ". " + strings.Join(defaults, ". ")
		}
		t.r.Notes = append(t.r.Notes, note)
	}
}

// defaultClassMark takes the class's patch and its annotations, and keeps or removes the mark that makes it the default class
// only "true" marks it as Kubernetes reads it, the mark goes unless the target comes with no default of its own
func (t *translator) defaultClassMark(p *Patch, ann map[string]any) {
	isDefault := ann != nil && ann[defaultClassAnnotation] == "true"
	// checking if its the default and the target has none of its own, if so it stays the default, else the mark goes
	if isDefault && t.variant.NoDefaultClass {
		p.Why = append(p.Why, fmt.Sprintf("stays the default class: %s clusters come with none, so claims that name no class land on it", t.tgt.Name))
	} else if isDefault {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(defaultClassAnnotation)})
		p.Why = append(p.Why, fmt.Sprintf("no longer marked the default class: %s keeps its own default, and two defaults would make claims that name no class land on either", t.tgt.Name))
	}
}

// ownBaseline takes a source class's tier and what its disks give, and tells if its own baseline is what they had where it sets none, so carry writes it
// a disk whose performance goes by its size is read at each claim by sizeFloor, and one whose type is picked when it's made, like GKE's dynamic, has no baseline of its own
func ownBaseline(src *capability.StorageTier, s diskPerf) bool {
	return !s.sized && !src.TypeUnknown
}

// zoneRedundancy takes a class whose source keeps its disks in several zones on a target that keeps each in one, and records what happens to its redundancy
// target-defaults takes the target's one zone without asking, the others have the user choose
// tt is the target's tier for it, whose way to keep disks in several zones by hand, like AKS's ZRS disks, is named, nil when its not known
func (t *translator) zoneRedundancy(p *Patch, ref string, c map[string]any, v string, tt *capability.StorageTier) {
	// byHand is the target's way to keep the disks in several zones by hand, with its caveats, or empty
	var byHand string
	if tt != nil && tt.ZoneByHand != "" {
		byHand = ". Or " + tt.ZoneByHand
	}
	// the values from the export are escaped for RESTORE.md's table, shellmd is defined in internal/shellmd
	lost := Lost{What: shellmd.TextCell(ref) + "'s zone redundancy", Why: fmt.Sprintf("%s disks are kept in several zones, %s's in one", shellmd.TextCell(v), t.tgt.Name), ToDo: "Replicate the data across zones, like a database's replicas, or use shared files" + byHand}
	if t.mode == ModeTargetDefaults {
		p.Why = append(p.Why, fmt.Sprintf("its disks are kept in one zone on %s, its default, as --mode target-defaults asks: the source kept them in several (%s)", t.tgt.Name, v))
		t.r.Lost = append(t.r.Lost, lost)
		return
	}
	what := fmt.Sprintf("%s keeps its disks in several zones (%s), and %s's class keeps each disk in one zone, so a zone outage takes its volumes down: %s keeps data in several zones only by hand, like a database's replicas or the shared-file class%s", ref, v, t.tgt.Name, t.tgt.Name, byHand)
	switch t.decide(Decision{Feature: "zone-redundancy/" + qualifiedName(p), What: what, Options: []string{MultiAZ, SingleZone}, Basis: Fingerprint(c)}) {
	case MultiAZ:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("ZONE REDUNDANCY BY HAND: %s keeps its disks in several zones (%s), and %s's class keeps each disk in one zone. Replicate the data across zones yourself, like a database's replicas, or use the shared-file class for shared data%s", ref, v, t.tgt.Name, byHand))
		t.r.Lost = append(t.r.Lost, lost)
	case SingleZone:
		p.Why = append(p.Why, fmt.Sprintf("its disks are kept in one zone on %s, as decided: the source kept them in several (%s)", t.tgt.Name, v))
	}
}

// builtinZones takes a class whose source kept its disks in several zones, or may have, and the target's own class by its name, which its claims bind to, and records what happens to its redundancy
// a built-in with a zoned form, like AKS's managed-csi, keeps disks in several zones only on a cluster in availability zones from a Kubernetes version, and the target profile doesn't say the target's zones or version
// target-defaults binds the claims to it without asking and says what may be lost, the others have the user choose: source-floor too, the claims bind to the target's class by its name, which the overlay can't write over
func (t *translator) builtinZones(p *Patch, ref string, c map[string]any, v string, b *capability.BuiltinClass) {
	zp := b.ZonedParameters()
	if zp == nil {
		// invoking tierOf for the target tier of the built-in, whose way by hand is named
		tier, _ := t.tierOf(b.Class.Provisioner, b.Class.Parameters)
		t.zoneRedundancy(p, ref, c, v, t.targetTier(tier))
		return
	}
	zv, cond := formatParams(zp), fmt.Sprintf("only on a cluster in availability zones from Kubernetes %s, and the target profile doesn't say the target's zones or version", b.Zoned.From)
	lost := Lost{What: shellmd.TextCell(ref) + "'s zone redundancy", Why: fmt.Sprintf("%s disks are kept in several zones, %s's %s keeps them in several (%s) %s", shellmd.TextCell(v), t.tgt.Name, b.Name, zv, cond),
		ToDo: fmt.Sprintf("Run the %s cluster in availability zones on Kubernetes %s or later, or replicate the data across zones, like a database's replicas", t.tgt.Name, b.Zoned.From)}
	if t.mode == ModeTargetDefaults {
		p.Why = append(p.Why, fmt.Sprintf("its claims bind to %s's own %s, as --mode target-defaults asks, which keeps disks in several zones (%s) %s: the source kept them in several (%s)", t.tgt.Name, b.Name, zv, cond, v))
		t.r.Lost = append(t.r.Lost, lost)
		return
	}
	what := fmt.Sprintf("%s keeps its disks in several zones (%s), and its claims bind to %s's own %s, which keeps them in several zones (%s) %s, so on a cluster outside availability zones a zone outage takes its volumes down. multi-az lists running the cluster in availability zones as work to do, single-zone accepts that it may keep each disk in one zone",
		ref, v, t.tgt.Name, b.Name, zv, cond)
	switch t.decide(Decision{Feature: "zone-redundancy/" + qualifiedName(p), What: what, Options: []string{MultiAZ, SingleZone}, Basis: Fingerprint(c)}) {
	case MultiAZ:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("ZONE REDUNDANCY ON THE CLUSTER: %s keeps its disks in several zones (%s), and %s's %s keeps them in several only on a cluster in availability zones from Kubernetes %s. Run the %s cluster in availability zones on Kubernetes %s or later, or replicate the data across zones yourself",
			ref, v, t.tgt.Name, b.Name, b.Zoned.From, t.tgt.Name, b.Zoned.From))
		t.r.Lost = append(t.r.Lost, lost)
	case SingleZone:
		p.Why = append(p.Why, fmt.Sprintf("its claims bind to %s's own %s, as decided, which may keep each disk in one zone: the source kept them in several (%s)", t.tgt.Name, b.Name, v))
	}
}

// storageFloor takes a class's target tier and the source's IOPS and throughput, and raises the tier to the lowest that holds them, for source-floor
// when no tier holds them the user decides, below-source writes the tier as it is, leave-out takes the class out, stop is true when its left out
// a performance setting it can't read as a number, like 600.0 or an empty value, leaves the floor unknown, so its asked too, never taken as no floor
func (t *translator) storageFloor(p *Patch, ref string, c map[string]any, src, tt *capability.StorageTier, params map[string]string, why []string, iops, thr int) (*capability.StorageTier, []string, bool) {
	up, ok := t.floorTier(src, tt, iops, thr)
	// invoking unreadable for the settings that aren't numbers, its defined below
	if bad := unreadable(src, params); len(bad) > 0 {
		what := fmt.Sprintf("%s sets %s, which SetDrift can't read as a number, so the source's floor isn't known. --mode source-floor never writes less than the source had without asking: below-source writes the %s class and leaves the rest to set by hand, leave-out takes the class out", ref, strings.Join(bad, " and "), up.Tier)
		switch t.decide(Decision{Feature: "storage-floor/" + qualifiedName(p), What: what, Options: []string{BelowSource, LeaveOut}, Basis: Fingerprint(c)}) {
		case LeaveOut:
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
			return up, why, true
		case BelowSource:
			why = append(why, fmt.Sprintf("written without the source's %s, which can't be read, as decided", strings.Join(bad, " and ")))
		}
		return up, why, false
	}
	// invoking floorText for the floor in words, the source's settings and its baseline where it sets none, its defined below
	floor, sets := floorText(src, iops, thr), "sets"
	if fi, ft, bi, bt := floorOf(src, iops, thr); (bi && fi > 0) || (bt && ft > 0) {
		sets = "has a floor of"
	}
	if ok {
		if up != tt {
			// checking if what the source sets is more than the class takes, if so its named alone, else its the baseline that is
			above := floor
			if !holds(src, tt, iops, thr) {
				above = perfText(src, iops, thr)
			}
			takes := "takes"
			if tt.Performance != nil && tt.Performance.Dropped != "" {
				takes = "is sure to give"
			}
			why = append(why, fmt.Sprintf("%s is more than the %s class %s, so it becomes the %s class, as --mode source-floor asks", above, tt.Tier, takes, up.Tier))
		}
		return up, why, false
	}
	// checking if the class takes the values but isn't sure to keep them, if so why is said
	if pf := tt.Performance; pf != nil && pf.Dropped != "" {
		floor += " (" + pf.Dropped + ")"
	}
	what := fmt.Sprintf("%s %s %s, more than any %s class SetDrift writes takes from a StorageClass. --mode source-floor never writes less than the source had without asking: below-source writes the %s class and leaves the rest to set by hand, leave-out takes the class out", ref, sets, floor, t.tgt.Name, tt.Tier)
	switch t.decide(Decision{Feature: "storage-floor/" + qualifiedName(p), What: what, Options: []string{BelowSource, LeaveOut}, Basis: Fingerprint(c)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return tt, why, true
	case BelowSource:
		why = append(why, fmt.Sprintf("written below the source's %s, as decided", floor))
	}
	return tt, why, false
}

// diskPerf is what a class gives a disk of one size, its IOPS and its throughput in bytes a second, each ok false when the map doesn't say
// sized is true when its type's performance goes by its size, and described when the map says anything of its performance, a share's tier says nothing
// limited is true when, at its size, a disk of a class that sets its performance gets less than the class sets or its baseline, like Hyperdisk Balanced's 2,000 IOPS at 4 GiB, so it's compared
// bursts is its type when its table counts only its baseline, not what it bursts to, like gp2, empty when it doesn't burst
type diskPerf struct {
	iops          int
	thr           int64
	iopsOK, thrOK bool
	sized         bool
	described     bool
	limited       bool
	bursts        string
}

// gives is what a class gives a disk of gi GiB, from the platform's size table for its type when its performance goes by its size, else what it sets, else its tier's baseline
// a class that doesn't set its tier's parameter is read as the driver's default type, and when the map doesn't name one its type isn't known, so neither is what it gives
// target is true for the target's class, whose size table's "up to" figures aren't what a disk is sure of, so they aren't known, and whose writes don't count above its reads
func gives(tr *capability.Translate, tier *capability.StorageTier, params map[string]string, gi int, target bool) diskPerf {
	if tier == nil {
		return diskPerf{}
	}
	v, set := param(params, tier.Parameter)
	if !set && tier.DriverDefault != "" {
		v, set = tier.DriverDefault, true
	}
	// checking if the source's disk type is picked when it's made, like GKE's dynamic, if so the snapshot doesn't say what it had
	if tier.TypeUnknown && !target {
		return diskPerf{described: true}
	}
	if set {
		if bs, found := tr.BySize(v); found {
			out := diskPerf{sized: true, described: true}
			if bs.Bursts {
				out.bursts = v
			}
			// checking if the table says only what a disk gives at most, if so the target's disk isn't sure of any of it
			if d, in := bs.At(gi); in && gi > 0 && !(target && bs.UpTo) {
				iops, thr, iok, tok := d.Gives(gi, !target)
				out.iops, out.thr, out.iopsOK, out.thrOK = iops, throughputBytes(thr, bs.ThroughputDecimal), iok, tok
			}
			return out
		}
	}
	// checking if the tier goes by a parameter the class doesn't set, and the map names no driver default, if so its type isn't known, nor what it gives
	if tier.Parameter != "" && !set {
		return diskPerf{described: true}
	}
	pf := tier.Performance
	// checking if the map says nothing of its performance, if so a disk's, its tier going by a parameter, isn't known, and a share's isn't compared
	if pf == nil {
		return diskPerf{described: tier.Parameter != ""}
	}
	// what a disk gets of each the class doesn't set, its baseline, or above DefaultAboveGi its default by size, like Hyperdisk Balanced's 6 IOPS and 1.5 MiB/s a GiB, which goes by its size like a table's
	di, thrN, byGi := pf.DefaultAt(gi)
	out := diskPerf{described: true, iops: di}
	out.limited = out.iops < pf.BaseIOPS
	iSet, tSet := false, false
	if n, _ := perfNum(pf, params, pf.IOPS, ""); n > 0 {
		out.iops, iSet = n, true
	}
	if n, _ := perfNum(pf, params, pf.Throughput, pf.ThroughputUnit); n > 0 {
		thrN, tSet = n, true
	}
	// checking if the disk takes no IOPS and gets them from its throughput, like Hyperdisk Throughput's 4 an MiB/s, if so those are what it gives
	if !iSet && pf.IOPS == "" && len(pf.PerThroughput) > 0 && thrN > 0 {
		out.iops = pf.IOPSAt(thrN)
	}
	out.sized = byGi && (!iSet || pf.Throughput != "" && !tSet)
	// invoking sizeLimits to hold them to what a disk of the size takes, like io2's 1,000 IOPS a GiB, which its driver caps without a word, its defined below
	var cut bool
	out.iops, thrN, cut = sizeLimits(pf, gi, out.iops, thrN, !target)
	out.limited = out.limited || cut
	out.thr, out.iopsOK, out.thrOK = throughputBytes(thrN, pf.ThroughputDecimal), out.iops > 0, thrN > 0
	return out
}

// sizeLimits takes a class's performance, a disk's size in GiB, 0 when it isn't known, and the IOPS and throughput it sets, and gives back what the disk gets,
// the IOPS held to MaxIOPSAt the size, the throughput to the baseline at or below RateAboveGi and to MaxThroughputPerIOPS, or, for a class that takes no throughput, what its IOPS give, like io2's 0.256 MiB/s an IOPS
// cut is true when the size or the IOPS hold either below what's set, source is true for the source's disk, whose throughput from its IOPS is rounded up
func sizeLimits(pf *capability.Performance, gi, iops, thr int, source bool) (int, int, bool) {
	cut := false
	if m := pf.MaxIOPSAt(gi); m > 0 && iops > m {
		iops, cut = m, true
	}
	if gi > 0 && gi <= pf.RateAboveGi && thr > pf.BaseThroughput {
		thr, cut = pf.BaseThroughput, true
	}
	if r := pf.MaxThroughputPerIOPS; r > 0 && iops > 0 && thr > max(pf.BaseThroughput, int(r*float64(iops))) {
		thr, cut = max(pf.BaseThroughput, int(r*float64(iops))), true
	}
	// checking if the class takes no throughput and its disks get it from their IOPS, if so that's their throughput
	if pf.Throughput == "" {
		if v, ok := pf.ThroughputFor(iops, source); ok {
			thr = v
		}
	}
	return iops, thr, cut
}

// throughputBytes takes a throughput in MB/s, or MiB/s when not decimal, and gives it in bytes a second
func throughputBytes(v int, decimal bool) int64 {
	if decimal {
		return int64(v) * 1_000_000
	}
	return int64(v) << 20
}

// perfShown says a disk's IOPS and throughput, the ones the map knows
func perfShown(d diskPerf) string {
	var parts []string
	if d.iopsOK {
		parts = append(parts, fmt.Sprintf("%d IOPS", d.iops))
	}
	if d.thrOK {
		parts = append(parts, fmt.Sprintf("%d MB/s", d.thr/1_000_000))
	}
	if len(parts) == 0 {
		return "performance SetDrift doesn't know"
	}
	return strings.Join(parts, " and ")
}

// withAttributes takes what a claim's StorageClass gives and the VolumeAttributesClass it names, and gives back what the claim gets, the class's IOPS and throughput winning where it sets them
// on the target the class's values count only where its tier takes them, capped at its limits, else the claim gets its StorageClass's
// gi is the claim's size, in GiB, 0 when it isn't known, which holds the class's values to what a disk of the size takes, and gives the throughput a class that takes none gets from its IOPS
func (t *translator) withAttributes(d diskPerf, vac string, gi int, target bool) diskPerf {
	o := t.vacs[vac]
	if o == nil {
		return d
	}
	drv, _, _ := unstructured.NestedString(o.Object, "driverName")
	params, _, _ := unstructured.NestedStringMap(o.Object, "parameters")
	_, src := t.tierOf(drv, params)
	if src == nil || src.Performance == nil {
		// checking if it sets anything, if so the source's claim gets what SetDrift doesn't know
		if !target && len(params) > 0 {
			return diskPerf{sized: d.sized, described: true}
		}
		return d
	}
	pf := src.Performance.ForAttributes()
	iops, _ := perfNum(pf, params, pf.IOPS, "")
	thr, _ := perfNum(pf, params, pf.Throughput, pf.ThroughputUnit)
	// checking if the source's class takes no throughput, if so its disk gets what its IOPS give, like io2's
	if v, ok := src.Performance.ThroughputFor(iops, true); ok && pf.Throughput == "" && !target {
		thr = v
	}
	thrB := throughputBytes(thr, src.Performance.ThroughputDecimal)
	if target {
		tt := t.targetTier(src.Tier)
		if tt == nil || tt.Performance == nil || slices.Contains(t.vacOut, vac) {
			return d
		}
		tp := tt.Performance
		if m := tp.MaxIOPSAt(gi); m > 0 && iops > m {
			iops = m
		}
		if m := throughputBytes(tp.MaxThroughput, tp.ThroughputDecimal); m > 0 && thrB > m {
			thrB = m
		}
		if tp.Throughput == "" {
			thr = 0
			// checking if the target's disk gets its throughput from its IOPS, if so the attributes' IOPS give it
			if v, ok := tp.ThroughputFor(iops, false); ok {
				thr, thrB = v, throughputBytes(v, tp.ThroughputDecimal)
			}
		}
	}
	if iops > 0 {
		d.iops, d.iopsOK = iops, true
	}
	if thr > 0 {
		d.thr, d.thrOK = thrB, true
	}
	d.described = true
	return d
}

// sizeFloor takes a class's target tier and the parameters written for it, and asks when, at the size of a claim of the class, it gives less IOPS or throughput than the source's class gives at that size,
// like gp3's 3,000 IOPS becoming a 100 GiB Premium SSD's 500, the sizes from the claims and StatefulSet claim templates naming the class, the per-size performance from the platforms' storageBySize,
// and a claim's VolumeAttributesClass winning over its class where it sets them
// whatever SetDrift doesn't know asks too, with no default: a class whose type goes by its size with no claim of a known size, a type with no table, a size above the table, a side that gives no numbers
// only two classes that both set their performance, neither going by size, aren't compared, unless the target's gives less at the claim's size than it sets, carry fits them and asks where it can't, and source-floor raises them
// cut is what carry couldn't write of the source's values, at the class's smallest claim, each asked about as less
// it's the below-source decision source-floor asks: below-source writes the class as it is and leaves the rest to set by hand, leave-out takes the class out, stop is true when it's left out
func (t *translator) sizeFloor(p *Patch, ref string, c any, added bool, srcTr *capability.Translate, src, tt *capability.StorageTier, params map[string]string, newParams map[string]any, why, cut []string) ([]string, bool) {
	feature := "storage-floor/" + qualifiedName(p)
	// checking if source-floor asked it already, storageFloor found no tier holding them
	if slices.ContainsFunc(t.r.Decisions, func(d Decision) bool { return d.Feature == feature }) {
		return why, false
	}
	// checking if the target profile writes the class itself, in its objects, if so what it sets is what the target gets
	if t.profile != nil {
		if _, ok := t.profile.Objects["StorageClass/"+p.Name]; ok {
			return why, false
		}
	}
	written := map[string]string{}
	for k, v := range newParams {
		written[k] = fmt.Sprint(v)
	}
	written[tt.Parameter] = fmt.Sprint(tt.Class.Parameters[tt.Parameter])
	claims := t.claimGi[qualifiedName(p)]
	if len(claims) == 0 {
		claims = []claimAt{{}}
	}
	// invoking raise to set the target class's IOPS and throughput to what the source's disks give at its claims' sizes, where the target takes them, its defined below
	// target-defaults writes the target's default class as it is, so nothing's raised
	if t.mode != ModeTargetDefaults {
		why = t.raise(srcTr, src, tt, params, written, newParams, claims, why)
	}
	less, unknown := slices.Clone(cut), []string(nil)
	var bursts []string
	// bySize is true when a value isn't known for a disk whose performance goes by its size, or a claim whose size SetDrift can't read, which a claim's size answers
	bySize := false
	// checking if either side says nothing of its performance, a file share's, like Azure Files', EFS's or Filestore's, if so SetDrift can't say the target's share holds the source's, and it's asked
	share := !gives(srcTr, src, params, 0, false).described || !gives(&t.tgt.Translate, tt, written, 0, true).described
	if share {
		unknown = append(unknown, fmt.Sprintf("its file shares', which the capability map doesn't describe for %s's %s class or the source's", t.tgt.Name, tt.Tier))
		claims = nil
	}
	for _, ca := range claims {
		s := t.withAttributes(gives(srcTr, src, params, ca.gi, false), ca.vac, ca.gi, false)
		d := t.withAttributes(gives(&t.tgt.Translate, tt, written, ca.gi, true), ca.vac, ca.gi, true)
		for _, b := range []string{s.bursts, d.bursts} {
			if b != "" && !slices.Contains(bursts, b) {
				bursts = append(bursts, b)
			}
		}
		at := "with no size SetDrift can read"
		if ca.gi > 0 {
			at = fmt.Sprintf("at %d GiB", ca.gi)
		}
		if ca.vac != "" {
			at += " with VolumeAttributesClass " + ca.vac
		}
		some := func(d diskPerf) bool { return d.iopsOK || d.thrOK }
		// checking if neither goes by size, if so two classes that both set theirs are carry's, fitted and asked there, unless the target's gives less at this size than it sets,
		// or the source's IOPS or throughput isn't known, which asks and never passes
		if !s.sized && !d.sized && !d.limited && ca.vac == "" && s.iopsOK && s.thrOK && some(d) {
			continue
		}
		short, gap := false, !some(s) || !some(d)
		for _, m := range []struct {
			sOK, dOK bool
			sv, dv   int64
		}{{s.iopsOK, d.iopsOK, int64(s.iops), int64(d.iops)}, {s.thrOK, d.thrOK, s.thr, d.thr}} {
			switch {
			// a source whose value the map doesn't know, its class not setting it and its baseline not given, or its table not saying, isn't known, so it asks
			case !m.sOK:
				gap = true
			case !m.dOK:
				gap = true
			case m.dv < m.sv:
				short = true
			}
		}
		if short {
			less = append(less, fmt.Sprintf("%s it gives %s where the source gives %s", at, perfShown(d), perfShown(s)))
		}
		if gap && !short {
			bySize = bySize || s.sized || d.sized || ca.gi == 0
			unknown = append(unknown, fmt.Sprintf("%s it gives %s where the source gives %s", at, perfShown(d), perfShown(s)))
		}
	}
	if len(less) == 0 && len(unknown) == 0 {
		return why, false
	}
	// checking if the mode takes the target's defaults, if so nothing is asked, and what the source's disks had that the target's default class may not give is a Lost row, RESTORE.md's in bold
	if t.mode == ModeTargetDefaults {
		t.r.Lost = append(t.r.Lost, Lost{
			What: shellmd.TextCell(ref) + "'s disk performance",
			Why:  shellmd.TextCell(fmt.Sprintf("%s's default class, %s, may give less than the source's: %s", t.tgt.Name, tt.Class.Parameters[tt.Parameter], strings.Join(append(less, unknown...), "; "))),
			ToDo: "Set the target class's IOPS and throughput to what the source's disks had, or translate with --mode match or source-floor, which carry them",
		})
		return why, false
	}
	class := fmt.Sprint(tt.Class.Parameters[tt.Parameter])
	what := fmt.Sprintf("%s is written as %s on %s", ref, class, t.tgt.Name)
	if len(less) > 0 {
		what += ", which gives less than the source's class, " + strings.Join(less, "; ")
	}
	if len(unknown) > 0 {
		also := ""
		if len(less) > 0 {
			also = " also"
		}
		what += fmt.Sprintf(". SetDrift%s can't say it holds the source's performance, %s", also, strings.Join(unknown, "; "))
		switch {
		case bySize:
			what += ". A disk whose performance goes by its size needs a claim of a size SetDrift can read, within its type's table"
		// a source whose type is picked when a disk is made, or whose baseline the map doesn't give, is checked in its cloud
		case !share:
			what += ". Check what the source's disks give in its cloud"
		}
	}
	// checking if either side's type bursts above its baseline, if so the decision says only the baselines are compared
	if len(bursts) > 0 {
		what += fmt.Sprintf(". Bursting isn't counted: %s's baseline is compared, not what it bursts to", strings.Join(bursts, "'s and "))
	}
	// checking if the class is one the translation adds for claims that name it, a built-in class the export doesn't hold, if so leave-out leaves out the claims, an exported one's leave-out deletes it
	out := "takes the class out"
	if added {
		out = "leaves the claims that name it out, with no class written"
	}
	what += fmt.Sprintf(". below-source writes %s and leaves the rest to set by hand, or a larger claim; leave-out %s", class, out)
	if zonal, ok := t.nonZonal[tt.Tier]; ok {
		what += fmt.Sprintf(". Name the target's zones in target.zones to write %s, which sets them", zonal)
	}
	switch t.decide(Decision{Feature: feature, What: what, Options: []string{BelowSource, LeaveOut}, Basis: Fingerprint([]any{c, class, fmt.Sprint(claims)})}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return why, true
	case BelowSource:
		why = append(why, "written below the source's performance, as decided")
	}
	return why, false
}

// raise takes a class moved from a disk type whose performance goes by its size to one whose IOPS and throughput are set, like pd-ssd to gp3, and sets them to the most the source gives at its claims' sizes,
// so the class holds them and isn't asked about, only when the values fit every claim of it, within the target's MaxIOPSPerGi at the smallest and its MaxThroughputPerIOPS, else sizeFloor asks
// a claim naming a VolumeAttributesClass is left to the class, which wins where it sets them, though it's counted for the smallest unless classClaims leaves it out,
// and a claim of a size SetDrift can't read, or a size the source's table doesn't say, raises nothing
// written and newParams get the values, and why the reason
func (t *translator) raise(srcTr *capability.Translate, src, tt *capability.StorageTier, params, written map[string]string, newParams map[string]any, claims []claimAt, why []string) []string {
	pf := tt.Performance
	// a target whose throughput comes from its IOPS, like io2's 0.256 MiB/s an IOPS, has only its IOPS set, the IOPS its throughput needs
	byIOPS := pf != nil && pf.Throughput == "" && len(pf.ThroughputByIOPS) > 0
	if pf == nil || pf.IOPS == "" || pf.MaxIOPSPerGi == 0 || !byIOPS && (pf.Throughput == "" || pf.MaxThroughputPerIOPS == 0) {
		return why
	}
	var iops int
	var thr int64
	smallest, at := 0, 0
	// the claims whose disks take the class's values, for its smallest, classClaims is defined below
	for _, ca := range t.classClaims(claims) {
		// checking if its size isn't known, if so SetDrift can't say the raised class provisions it, and nothing is raised
		if ca.gi == 0 {
			return why
		}
		if smallest == 0 || ca.gi < smallest {
			smallest = ca.gi
		}
	}
	for _, ca := range claims {
		if ca.vac != "" {
			continue
		}
		s := gives(srcTr, src, params, ca.gi, false)
		// checking if the source's disk doesn't go by its size, or what it gives at this size isn't known, if so nothing is raised
		if !s.sized || !s.iopsOK || !s.thrOK || ca.gi == 0 {
			return why
		}
		if s.iops > iops || s.thr > thr {
			at = ca.gi
		}
		iops, thr = max(iops, s.iops), max(thr, s.thr)
	}
	if smallest == 0 {
		return why
	}
	d := gives(&t.tgt.Translate, tt, written, smallest, true)
	if !d.iopsOK || !d.thrOK || iops <= d.iops && thr <= d.thr {
		return why
	}
	unit := int64(1 << 20)
	if pf.ThroughputDecimal {
		unit = 1_000_000
	}
	newI, newT := max(iops, d.iops), int(max(thr, d.thr)+unit-1)/int(unit)
	switch {
	// checking if the target's throughput comes from its IOPS, if so the IOPS are the fewest that give the source's throughput, and when none do, sizeFloor asks
	case byIOPS:
		need, found := newT, false
		for _, st := range pf.ThroughputByIOPS {
			i := max(newI, int(math.Ceil(float64(need)/st.PerIOPS)))
			if g, ok := pf.ThroughputFor(i, false); ok && i <= st.UpToIOPS && g >= need {
				newI, found = i, true
				break
			}
		}
		if !found {
			return why
		}
		newT = 0
	// the target takes a throughput only up to its ratio to the IOPS set, so the IOPS go up with it
	case int(math.Ceil(float64(newT)/pf.MaxThroughputPerIOPS)) > newI:
		newI = int(math.Ceil(float64(newT) / pf.MaxThroughputPerIOPS))
	}
	// the target takes a throughput only down to its ratio to the IOPS set, like Hyperdisk Balanced's IOPS/256, so the throughput goes up with them
	if r := pf.MinThroughputPerIOPS; r > 0 {
		newT = max(newT, int(math.Ceil(r*float64(newI))))
	}
	// checking if the values are above what the target's class takes, or a claim's disk of the smallest size takes, if so sizeFloor asks
	if lim := pf.MaxIOPSAt(smallest); lim > 0 && newI > lim || pf.MaxThroughput > 0 && newT > pf.MaxThroughput {
		return why
	}
	// checking if the smallest claim is at or below the size the target's rates start above, like Premium SSD v2's 6 GiB, if so it takes only the baseline, and sizeFloor asks
	if smallest <= pf.RateAboveGi && (newI > pf.BaseIOPS || newT > pf.BaseThroughput) {
		return why
	}
	var set []string
	if newI > d.iops {
		newParams[pf.IOPS], written[pf.IOPS] = strconv.Itoa(newI), strconv.Itoa(newI)
		set = append(set, fmt.Sprintf("%s %s", pf.IOPS, written[pf.IOPS]))
	}
	if !byIOPS && int64(newT)*unit > d.thr {
		newParams[pf.Throughput], written[pf.Throughput] = strconv.Itoa(newT)+pf.ThroughputUnit, strconv.Itoa(newT)+pf.ThroughputUnit
		set = append(set, fmt.Sprintf("%s %s", pf.Throughput, written[pf.Throughput]))
	}
	// the source's own baseline carry wrote is said no more, the raised values replace it
	why = slices.DeleteFunc(why, func(w string) bool { return strings.HasPrefix(w, ownPrefix) })
	typ, ok := param(params, src.Parameter)
	if !ok {
		typ = src.DriverDefault
	}
	said := fmt.Sprintf("%s, so it holds the %d IOPS and %d MB/s the source's %s disk gives at %d GiB, its claims' most, and fits its smallest, %d GiB", strings.Join(set, " and "), iops, thr/1_000_000, typ, at, smallest)
	// invoking leastGi for the smallest disk that takes them, a claim made later below it is refused, its defined below
	if least := leastGi(pf, newI, newT); least > 1 {
		said += fmt.Sprintf(". A smaller claim made later on %s may be refused: a disk below %d GiB doesn't take them", t.tgt.Name, least)
	}
	return append(why, said)
}

// leastGi gives back the smallest disk, in GiB, that takes the IOPS and throughput on a class of the performance, by its MaxIOPSPerGi and RateAboveGi, 1 when any size takes them
func leastGi(pf *capability.Performance, iops, thr int) int {
	least := 1
	// a disk whose baseline too is held to its rate a GiB, like Hyperdisk Balanced's, needs the size for any IOPS
	if (iops > pf.BaseIOPS || pf.BaseIOPSByGi) && pf.MaxIOPSPerGi > 0 {
		least = (iops + pf.MaxIOPSPerGi - 1) / pf.MaxIOPSPerGi
	}
	if pf.RateAboveGi > 0 && (iops > pf.BaseIOPS || thr > pf.BaseThroughput) {
		least = max(least, pf.RateAboveGi+1)
	}
	return least
}

// classClaims gives back the claims of a class whose disks take its IOPS and throughput, those naming no VolumeAttributesClass and those whose attributes class doesn't set both on the target,
// a kept one setting both winning over the class for its claims, so only they're left out
func (t *translator) classClaims(claims []claimAt) []claimAt {
	var out []claimAt
	for _, ca := range claims {
		// invoking vacSetsBoth, its defined below
		if ca.vac == "" || !t.vacSetsBoth(ca.vac) {
			out = append(out, ca)
		}
	}
	return out
}

// vacSetsBoth tells if a VolumeAttributesClass is kept on the target and sets both IOPS and throughput there, so a claim naming it gets its values and not its StorageClass's,
// read from what volumeAttributesClass wrote for it, one left out writes nothing, and a value within the target's baseline isn't written, so the claim's StorageClass sets it
func (t *translator) vacSetsBoth(vac string) bool {
	w, ok := t.vacSets[vac]
	return ok && w.iops && w.thr
}

// zoneValue gives back the source class's parameter value when it keeps disks in several zones, read from its tier parameter or its zone parameter
func zoneValue(src *capability.StorageTier, params map[string]string) (string, bool) {
	if src == nil {
		return "", false
	}
	for _, name := range []string{src.Parameter, src.ZoneParameter} {
		v, ok := param(params, name)
		// checking if the parameter is set to a value that keeps disks in several zones
		if name != "" && ok && slices.ContainsFunc(src.ZoneRedundant, func(z string) bool { return strings.EqualFold(z, v) }) {
			return v, true
		}
	}
	return "", false
}

// sourceKnows tells if a parameter is one the source's tier reads, its tier parameter, its zone parameter, its shape or its performance settings, which the translation accounts for
func sourceKnows(src *capability.StorageTier, k string) bool {
	if src == nil {
		return false
	}
	known := append([]string{src.Parameter, src.ZoneParameter, src.HostCache}, src.Shape...)
	known = append(known, slices.Collect(maps.Keys(src.Builds))...)
	if pf := src.Performance; pf != nil {
		known = append(known, pf.IOPS, pf.Throughput, pf.IOPSPerGi)
	}
	// Azure's skuName is also written skuname and storageaccounttype
	if strings.EqualFold(src.Parameter, "skuName") {
		known = append(known, "storageaccounttype")
	}
	return slices.ContainsFunc(known, func(x string) bool { return x != "" && strings.EqualFold(x, k) })
}

// targetTier gives back the target's tier by name, nil when it has none
func (t *translator) targetTier(name string) *capability.StorageTier {
	for i := range t.tgt.Translate.Storage {
		if t.tgt.Translate.Storage[i].Tier == name {
			return &t.tgt.Translate.Storage[i]
		}
	}
	return nil
}

// perfOf reads a source class's IOPS, throughput and IOPS per GiB, zero for each it doesnt set
func perfOf(src *capability.StorageTier, params map[string]string) (iops, thr, perGi int) {
	if src == nil || src.Performance == nil {
		return 0, 0, 0
	}
	pf := src.Performance
	// num reads one, zero for a value no driver reads as a number, like -3000, so its never carried
	num := func(name, unit string) int {
		if n, ok := perfNum(pf, params, name, unit); ok {
			return n
		}
		return 0
	}
	return num(pf.IOPS, ""), num(pf.Throughput, pf.ThroughputUnit), num(pf.IOPSPerGi, "")
}

// perfNum reads a class's named parameter as a number, in the unit its written with, ok is false when its set but isn't one, empty, negative or a fraction, which no driver reads as a number either
// a driver that reads quantities, like GKE's, takes any unit and rounds up as it does, a throughput to MiB, so 250Mi, 0.25Gi and 262144000 are all 250, and a bare 250 is bytes, 1
// any other driver, like EBS's and Azure Disk's, takes a whole number only, and refuses a unit
func perfNum(pf *capability.Performance, params map[string]string, name, unit string) (n int, ok bool) {
	if name == "" {
		return 0, true
	}
	v, set := param(params, name)
	if !set {
		return 0, true
	}
	v = strings.TrimSpace(v)
	if pf == nil || !pf.Quantity {
		n, err := strconv.Atoi(strings.TrimSuffix(v, unit))
		return n, err == nil && n >= 0
	}
	q, err := resource.ParseQuantity(v)
	if err != nil || q.Sign() < 0 {
		return 0, false
	}
	b := q.Value()
	if unit == "Mi" {
		b = (b + 1<<20 - 1) >> 20
	}
	return int(b), true
}

// writtenKey gives back a class parameter's key as the class writes it, whatever its case, the name itself when its not there
func writtenKey(params map[string]string, name string) string {
	for k := range params {
		if strings.EqualFold(k, name) {
			return k
		}
	}
	return name
}

// targetPerf gives back the target class's parameter for IOPS or throughput, or what it sets them by when it has none
func targetPerf(tt *capability.StorageTier, iops bool) string {
	if pf := tt.Performance; pf != nil {
		if iops && pf.IOPS != "" {
			return pf.IOPS
		}
		if !iops && pf.Throughput != "" {
			return pf.Throughput
		}
	}
	if iops {
		return "its IOPS"
	}
	return "its throughput"
}

// unreadable gives back each of the source class's performance settings that's set and isn't a number SetDrift reads, as key=value, empty when none
func unreadable(src *capability.StorageTier, params map[string]string) []string {
	if src == nil || src.Performance == nil {
		return nil
	}
	pf := src.Performance
	var bad []string
	for _, s := range []struct{ name, unit string }{{pf.IOPS, ""}, {pf.Throughput, pf.ThroughputUnit}, {pf.IOPSPerGi, ""}} {
		if _, ok := perfNum(pf, params, s.name, s.unit); !ok {
			v, _ := param(params, s.name)
			bad = append(bad, fmt.Sprintf("%s=%q", writtenKey(params, s.name), v))
		}
	}
	return bad
}

// unreadPerf says each of the source class's IOPS and throughput settings that isn't a whole number, so none is dropped without a word
// the value isn't printed, whatever it holds
func (t *translator) unreadPerf(ref string, src, tt *capability.StorageTier, params map[string]string) {
	// checking if the mode takes the target's defaults, if so none of the source's performance carries and its own note says so
	if src == nil || src.Performance == nil || t.mode == ModeTargetDefaults {
		return
	}
	pf := src.Performance
	for _, s := range []struct {
		name, unit string
		iops       bool
	}{{pf.IOPS, "", true}, {pf.Throughput, pf.ThroughputUnit, false}, {pf.IOPSPerGi, "", true}} {
		// checking if its set and isn't a number, if so its said with the target's parameter to set by hand
		n, ok := perfNum(pf, params, s.name, s.unit)
		if !ok {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's %s isn't a whole number SetDrift can read, so it doesn't carry over: set %s on %s's %s class by hand", ref, writtenKey(params, s.name), targetPerf(tt, s.iops), t.tgt.Name, tt.Tier))
			continue
		}
		// checking if a driver that reads quantities got a bare throughput, if so it read bytes, which is said, as the source likely meant MiB/s
		if v, _ := param(params, s.name); pf.Quantity && s.unit != "" && v != "" && strings.Trim(strings.TrimSpace(v), "0123456789") == "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's %s is a bare number, which its driver reads as bytes, so it carries as %d%s: if you meant %s%s, set %s on %s's %s class by hand", ref, writtenKey(params, s.name), n, s.unit, strings.TrimSpace(v), s.unit, targetPerf(tt, s.iops), t.tgt.Name, tt.Tier))
		}
	}
}

// perGiB takes a class whose source sets its IOPS by claim size, which no target class reads, and has the user choose, below-source writes the target's class at its own IOPS, leave-out takes the class out
// stop is true when its left out
func (t *translator) perGiB(p *Patch, ref string, c map[string]any, src, tt *capability.StorageTier, params map[string]string, why []string, perGi int) ([]string, bool) {
	if perGi == 0 {
		return why, false
	}
	key := writtenKey(params, src.Performance.IOPSPerGi)
	set := targetPerf(tt, true)
	target := fmt.Sprintf("sets one %s for every disk. below-source writes the class at its own %s, and you set %s for the size its claims ask for by hand", set, set, set)
	// checking if the target's class takes no IOPS, like pd-ssd, which sets them by the disk's size
	if tt.Performance == nil || tt.Performance.IOPS == "" {
		target = "takes no IOPS from a StorageClass. below-source writes the class as it is, and you check the IOPS its disks get for the size its claims ask for"
	}
	what := fmt.Sprintf("%s sets %s %d, IOPS that grow with each claim's size, and %s's %s class %s; leave-out takes the class out", ref, key, perGi, t.tgt.Name, tt.Tier, target)
	switch t.decide(Decision{Feature: "storage-per-gib/" + qualifiedName(p), What: what, Options: []string{BelowSource, LeaveOut}, Basis: Fingerprint(c)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return why, true
	case BelowSource:
		why = append(why, fmt.Sprintf("written as the %s class as it is, not the source's %s %d, as decided", tt.Tier, key, perGi))
	}
	return why, false
}

// builtStorage takes a class whose source driver builds or names cloud resources outside the cluster, like Azure Files' storage account, and has the user choose
// none of them exist for the target, so equivalent writes the target's class and leaves its own storage to set up, leave-out takes the class out, stop is true when its left out
func (t *translator) builtStorage(p *Patch, ref string, c map[string]any, src, tt *capability.StorageTier, params map[string]string, why []string) ([]string, bool) {
	if src == nil || len(src.Builds) == 0 {
		return why, false
	}
	var built []string
	// going through the parameters that build, sorted, each named with what it built, never its value
	for _, name := range slices.Sorted(maps.Keys(src.Builds)) {
		if _, ok := param(params, name); ok {
			built = append(built, fmt.Sprintf("%s (%s)", writtenKey(params, name), src.Builds[name]))
		}
	}
	if len(built) == 0 {
		return why, false
	}
	setup := "set up its storage yourself"
	if tt.Setup != "" {
		setup = tt.Setup
	}
	prov, _ := c["provisioner"].(string)
	what := fmt.Sprintf("%s has %s build or use cloud resources outside the cluster, which don't exist for %s: %s. Before its claims can bind on %s, %s. equivalent writes %s's %s class and leaves that to you; leave-out takes the class out", ref, prov, t.tgt.Name, strings.Join(built, ", "), t.tgt.Name, setup, t.tgt.Name, tt.Tier)
	switch t.decide(Decision{Feature: "storage-built/" + qualifiedName(p), What: what, Options: []string{Equivalent, LeaveOut}, Basis: Fingerprint(c)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return why, true
	case Equivalent:
		why = append(why, fmt.Sprintf("written as %s's %s class, as decided, the source's own storage stays behind: %s", t.tgt.Name, tt.Tier, setup))
	}
	return why, false
}

// carry sets the source's IOPS and throughput on the target's class parameters, capped at its limits, and gives back what it says about them, each named by the source's key and the target's
// a target class without performance settings cant take them, and thats a note to set them by hand
// claims are the class's, whose smallest the values must fit, fit makes them ones it takes, and cut is what it couldn't keep of the source's, for sizeFloor to ask
// vac is true for a VolumeAttributesClass, whose IOPS, when it sets none, are its claims' StorageClass's, so it's fitted only when it sets them
// own is true when the source class's own baseline carries where it sets neither value, like gp3's 125 MiB/s, 131 MB/s, above Premium SSD v2's 125, so the target never gives less than the source did by default
func (t *translator) carry(ref string, src, tt *capability.StorageTier, srcParams map[string]string, params map[string]any, iops, thr int, claims []claimAt, vac, own bool) (why, cut []string) {
	spf := src.Performance
	if spf == nil || iops == 0 && thr == 0 && (!own || spf.BaseIOPS == 0 && spf.BaseThroughput == 0) {
		return nil, nil
	}
	iopsKey := writtenKey(srcParams, spf.IOPS)
	thrKey := writtenKey(srcParams, spf.Throughput)
	var keys []string
	if iops > 0 {
		keys = append(keys, fmt.Sprintf("%s %d", iopsKey, iops))
	}
	if thr > 0 {
		keys = append(keys, fmt.Sprintf("%s %d", thrKey, thr))
	}
	pf := tt.Performance
	if pf == nil {
		// checking if the source's class sets any, if so they're said, its own baseline is compared by sizeFloor
		if len(keys) > 0 {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s sets %s, which %s's %s class doesn't take from a StorageClass: set them by hand if the workload needs them", ref, strings.Join(keys, " and "), t.tgt.Name, tt.Tier))
		}
		return nil, nil
	}
	// checking if the source's class sets neither value, if so its disks get its own baseline, which carries like a value it set, said as its own, like gp3's 3,000 IOPS and 125 MiB/s
	ownI, ownT := false, false
	if own && iops == 0 && spf.IOPS != "" && spf.BaseIOPS > 0 {
		iops, ownI, iopsKey = spf.BaseIOPS, true, ownPrefix+" IOPS"
	}
	if own && thr == 0 && spf.Throughput != "" && spf.BaseThroughput > 0 {
		thr, ownT, thrKey = spf.BaseThroughput, true, ownPrefix+" throughput"
	}
	// checking if the source's class takes no throughput and its disks get it from their IOPS, like io2's 0.256 MiB/s an IOPS, if so that throughput carries too
	if v, ok := spf.ThroughputFor(iops, true); ok && thr == 0 && spf.Throughput == "" {
		thr, thrKey = v, fmt.Sprintf("the throughput %s %d gives,", iopsKey, iops)
	}
	// checking if the source's class takes no IOPS and its disks get them from their throughput, like Hyperdisk Throughput's 4 an MiB/s, if so those IOPS carry too
	if n := spf.IOPSAt(thr); n > 0 && iops == 0 && spf.IOPS == "" {
		iops, iopsKey = n, fmt.Sprintf("the IOPS %s %d gives,", thrKey, thr)
	}
	// capped is what set couldn't write of the source's values, above the class's most, asked like fit's cuts
	var capped []string
	// set writes one value, v in the source's unit and tv in the target's, saying both units when they differ
	// quiet is true for the source's own baseline, said only when it's written
	set := func(name, unit string, v, tv, maxV, base int, key, from, to string, quiet bool) {
		if v == 0 {
			return
		}
		shown := fmt.Sprintf("%s %d", key, v)
		if from != to {
			shown = fmt.Sprintf("%s %d %s (%d %s)", key, v, from, tv, to)
		}
		// checking if the value is at most what the target's class gives anyway, its baseline and least, if so the target's class stays as it is, a class that takes none, like a regional persistent disk, gives it too
		if base > 0 && tv <= base {
			if quiet {
				return
			}
			why = append(why, fmt.Sprintf("%s is within %s's baseline of %d, so %s stays at it", shown, t.tgt.Name, base, cmp.Or(name, "the disk")))
			return
		}
		if name == "" {
			// checking if the target's disks get their throughput from their IOPS, like io2's, if so what they get is compared after fit
			if len(pf.ThroughputByIOPS) == 0 && !quiet {
				how := "sets by its IOPS instead"
				if pf.IOPS == "" {
					how = "doesn't take from a StorageClass: set it by hand if the workload needs it"
				}
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s sets %s, which %s's %s class %s", ref, shown, t.tgt.Name, tt.Tier, how))
			}
			return
		}
		// checking if it's above the most the target's class takes, if so it's capped, and asked as less than the source's, like fit's cuts
		if maxV > 0 && tv > maxV {
			capped = append(capped, fmt.Sprintf("%s is above %d, the most %s's %s class takes, so %s %d is written", shown, maxV, t.tgt.Name, tt.Tier, name, maxV))
			params[name] = strconv.Itoa(maxV) + unit
			limit := strconv.Itoa(maxV)
			if to != "" {
				limit += " " + to
			}
			why = append(why, fmt.Sprintf("%s becomes %s %s, capped at the class's %s maximum", shown, name, params[name], limit))
			return
		}
		params[name] = strconv.Itoa(tv) + unit
		if from != to {
			why = append(why, fmt.Sprintf("%s %d %s becomes %s %s, %s rounded up", key, v, from, name, params[name], to))
			return
		}
		why = append(why, fmt.Sprintf("%s %d becomes %s %s", key, v, name, params[name]))
	}
	set(pf.IOPS, "", iops, iops, pf.MaxIOPS, pf.BaseIOPS, iopsKey, "", "", ownI)
	set(pf.Throughput, pf.ThroughputUnit, thr, convertThroughput(thr, spf, pf), pf.MaxThroughput, pf.BaseThroughput, thrKey, throughputUnit(spf), throughputUnit(pf), ownT)
	// checking if a value was written that the disk may not take, if so its said, once carry and fit are done
	defer func() {
		if pf.Dropped != "" && (params[pf.IOPS] != nil || params[pf.Throughput] != nil) {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s", ref, pf.Dropped))
		}
	}()
	// checking if it's a VolumeAttributesClass whose IOPS are its StorageClass's, if so SetDrift doesn't know them, and it's left as it is,
	// asked when its throughput needs more than the class's baseline IOPS give, at the target's ratio
	if vac && params[pf.IOPS] == nil {
		n, _ := strconv.Atoi(strings.TrimSuffix(fmt.Sprint(params[pf.Throughput]), pf.ThroughputUnit))
		cut = capped
		if r := pf.MaxThroughputPerIOPS; r > 0 && float64(n) > r*float64(pf.BaseIOPS) {
			cut = append(cut, fmt.Sprintf("its %s %d needs more than %d IOPS, at most %g %s an IOPS, and it sets none, so its claims' StorageClass sets them, which SetDrift can't say gives enough", pf.Throughput, n, pf.BaseIOPS, r, throughputUnit(pf)))
		}
		return why, cut
	}
	// invoking fit to make the values ones the class's smallest claim takes, with the IOPS its throughput needs, its defined below
	fitWhy, fitCut := fit(pf, params, claims)
	why, cut = append(why, fitWhy...), append(capped, fitCut...)
	// checking if the target's disks get their throughput from their IOPS, like io2's, if so what the IOPS written give is compared with the source's throughput, and asked when it's less
	if pf.Throughput == "" && thr > 0 {
		gotI, _ := strconv.Atoi(fmt.Sprint(params[pf.IOPS]))
		want := convertThroughput(thr, spf, pf)
		// checking if the mode keeps the source's floor, if so the IOPS are raised to those that give its throughput, where every claim takes them, and that costs more
		if got, ok := pf.ThroughputFor(gotI, false); ok && got < want && t.mode == ModeSourceFloor {
			smallest := 0
			for _, ca := range claims {
				if ca.gi > 0 && (smallest == 0 || ca.gi < smallest) {
					smallest = ca.gi
				}
			}
			if n := pf.IOPSFor(want); n > gotI && (pf.MaxIOPSAt(smallest) == 0 || n <= pf.MaxIOPSAt(smallest)) {
				if g, ok := pf.ThroughputFor(n, false); ok && g >= want {
					params[pf.IOPS], gotI = strconv.Itoa(n), n
					t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s is %d, the IOPS that give the source's throughput %d %s on %s's %s class, as --mode source-floor asks. IOPS above the baseline cost more", ref, pf.IOPS, n, want, throughputUnit(pf), t.tgt.Name, tt.Tier))
				}
			}
		}
		if got, ok := pf.ThroughputFor(gotI, false); ok && got < want {
			cut = append(cut, fmt.Sprintf("its %d IOPS give %d %s on %s's %s class where the source's gives %d %s", gotI, got, throughputUnit(pf), t.tgt.Name, tt.Tier, want, throughputUnit(pf)))
		} else if ok {
			why = append(why, fmt.Sprintf("%s's %s class gives %d %s at %s %d, holding the source's %d %s", t.tgt.Name, tt.Tier, got, throughputUnit(pf), pf.IOPS, gotI, want, throughputUnit(pf)))
		}
	}
	return why, cut
}

// fit takes the IOPS and throughput carry wrote on a class, and makes them ones every claim of it provisions with, within the class's MaxIOPSAt its smallest claim and RateAboveGi,
// its IOPS raised to take its throughput at MaxThroughputPerIOPS, like Premium SSD v2's 0.25 MB/s an IOPS, and its throughput raised to MinThroughputPerIOPS, like Hyperdisk Balanced's IOPS/256, which refuse a disk set outside them
// a class that takes no throughput, like io2, has its IOPS fitted alone, as its driver caps them by size without a word
// it gives back the reasons, and cut, what the values lost or a claim of a size SetDrift can't read may not take, for sizeFloor to ask, a class with no limit by size or ratio is left as it is
func fit(pf *capability.Performance, params map[string]any, claims []claimAt) (why, cut []string) {
	if pf.IOPS == "" || pf.MaxIOPSPerGi == 0 && pf.MaxThroughputPerIOPS == 0 && pf.MinThroughputPerIOPS == 0 && pf.RateAboveGi == 0 && pf.MinIOPS == 0 && pf.MinIOPSPerGi == 0 {
		return nil, nil
	}
	hasT := pf.Throughput != ""
	num := func(name, unit string) int {
		if name == "" {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSuffix(fmt.Sprint(params[name]), unit))
		return n
	}
	setI, setT := num(pf.IOPS, ""), num(pf.Throughput, pf.ThroughputUnit)
	wantI, wantT := max(setI, pf.BaseIOPS), max(setT, pf.BaseThroughput)
	// checking if neither is above the baseline, if so every disk takes them
	if wantI <= pf.BaseIOPS && wantT <= pf.BaseThroughput && !pf.BaseIOPSByGi {
		return nil, nil
	}
	smallest, largest, unread := 0, 0, false
	for _, ca := range claims {
		switch {
		case ca.gi == 0:
			unread = true
		case smallest == 0 || ca.gi < smallest:
			smallest = ca.gi
		}
		largest = max(largest, ca.gi)
	}
	// the IOPS are capped at what a disk of the smallest claim takes, MaxIOPS when no claim's size is known, and the throughput at the baseline at or below RateAboveGi
	limI, limT := wantI, wantT
	if m := pf.MaxIOPSAt(smallest); m > 0 {
		limI = m
	}
	if pf.MaxThroughput > 0 {
		limT = pf.MaxThroughput
	}
	if smallest > 0 && smallest <= pf.RateAboveGi {
		limT = min(limT, pf.BaseThroughput)
	}
	gotI := min(wantI, limI)
	gotT := wantT
	if hasT {
		// checking if the throughput needs more IOPS than the class has, at its ratio, if so they're raised, within the limit
		if r := pf.MaxThroughputPerIOPS; r > 0 {
			if need := int(math.Ceil(float64(wantT) / r)); need > gotI {
				gotI = min(need, limI)
			}
		}
		gotT = min(wantT, limT)
		if r := pf.MaxThroughputPerIOPS; r > 0 {
			gotT = min(gotT, int(r*float64(gotI)))
		}
		// checking if the IOPS need more throughput than is set, at the class's least ratio, if so it's raised, within the limit
		if r := pf.MinThroughputPerIOPS; r > 0 {
			if need := int(math.Ceil(r * float64(gotI))); need > gotT {
				gotT = min(need, limT)
				why = append(why, fmt.Sprintf("%s becomes %d%s, as %s %d need at least %g %s an IOPS", pf.Throughput, gotT, pf.ThroughputUnit, pf.IOPS, gotI, r, throughputUnit(pf)))
			}
		}
	}
	unit := throughputUnit(pf)
	// written is true when the class sets IOPS, as the source's carried, or fit raises them
	written := setI > 0 || gotI > pf.BaseIOPS
	var lowWhy string
	// checking if the IOPS written are below the least a disk of the largest claim takes, like Hyperdisk Extreme's 2 a GiB, if so they're raised to it, when the smallest still takes them
	if low := pf.MinIOPSAt(largest); written && low > gotI {
		if low <= limI {
			lowWhy = fmt.Sprintf("%s becomes %d, the least a disk of %d GiB, its largest claim, takes", pf.IOPS, low, largest)
			gotI = low
		} else {
			cut = append(cut, fmt.Sprintf("no one %s fits every claim: a disk of %d GiB takes at most %d IOPS, and one of %d GiB at least %d", pf.IOPS, smallest, limI, largest, low))
		}
	}
	// checking if the IOPS changed, if so they're written, unless the class sets none and a small disk gets fewer than its baseline anyway, like Hyperdisk Balanced at 4 GiB
	if (gotI != wantI || setI > 0 && gotI != setI) && (setI > 0 || gotI > pf.BaseIOPS) {
		params[pf.IOPS] = strconv.Itoa(gotI)
		switch {
		case lowWhy != "":
			why = append(why, lowWhy)
		case gotI > wantI:
			why = append(why, fmt.Sprintf("%s becomes %d, so the class takes its %d %s, at most %g %s an IOPS", pf.IOPS, gotI, wantT, unit, pf.MaxThroughputPerIOPS, unit))
		}
	}
	// checking if a claim's size isn't known and the IOPS written have a least a GiB, if so SetDrift can't say a larger claim takes them
	if unread && written && pf.MinIOPSPerGi > 0 {
		cut = append(cut, fmt.Sprintf("with a claim of a size SetDrift can't read, which may be larger than the %d GiB %d IOPS cover, at least %g a GiB", int(float64(gotI)/pf.MinIOPSPerGi), gotI, pf.MinIOPSPerGi))
	}
	if hasT && gotT != wantT {
		params[pf.Throughput] = strconv.Itoa(gotT) + pf.ThroughputUnit
	}
	if gotI < wantI || gotT < wantT {
		at := "for any claim"
		if smallest > 0 {
			at = fmt.Sprintf("at %d GiB, its smallest claim,", smallest)
		}
		if hasT {
			cut = append(cut, fmt.Sprintf("%s it takes %d IOPS and %d %s where the source's class sets %d IOPS and %d %s, so %s %d and %s %d are written", at, gotI, gotT, unit, wantI, wantT, unit, pf.IOPS, gotI, pf.Throughput, gotT))
		} else {
			cut = append(cut, fmt.Sprintf("%s it takes %d IOPS where the source's class sets %d IOPS, so %s %d is written", at, gotI, wantI, pf.IOPS, gotI))
		}
	}
	// checking if a claim's size isn't known and the values need a disk of some size, if so SetDrift can't say it takes them
	if unread && leastGi(pf, gotI, gotT) > 1 {
		cut = append(cut, fmt.Sprintf("with a claim of a size SetDrift can't read, which may be smaller than the %d GiB a disk needs to take %d IOPS and %d %s", leastGi(pf, gotI, gotT), gotI, gotT, unit))
	}
	return why, cut
}

// throughputUnit names the unit a class's throughput is in, MB/s of 10^6 bytes or MiB/s
func throughputUnit(pf *capability.Performance) string {
	if pf.ThroughputDecimal {
		return "MB/s"
	}
	return "MiB/s"
}

// convertThroughput takes a throughput in the source class's unit and gives it in the target's, rounded up so the target never gets less
func convertThroughput(v int, from, to *capability.Performance) int {
	bytes := func(pf *capability.Performance) int64 {
		if pf.ThroughputDecimal {
			return 1000000
		}
		return 1 << 20
	}
	fb, tb := bytes(from), bytes(to)
	if fb == tb {
		return v
	}
	return int((int64(v)*fb + tb - 1) / tb)
}

// hostCache says what a source class's cache for the disk on its node comes to on the target, a cache turned off is the same anywhere, one turned on is a note with the target's nearest
func (t *translator) hostCache(ref string, src *capability.StorageTier, params map[string]string) []string {
	if src == nil || src.HostCache == "" {
		return nil
	}
	v, ok := param(params, src.HostCache)
	if !ok {
		return nil
	}
	key := writtenKey(params, src.HostCache)
	// checking if it turns the cache off, if so nothing is lost
	if slices.ContainsFunc(src.HostCacheOff, func(off string) bool { return strings.EqualFold(off, v) }) {
		return []string{fmt.Sprintf("%s %s, no cache on the node, isn't written: %s's class keeps none either", key, v, t.tgt.Name)}
	}
	nearest := "set its equivalent by hand if the workload needs it"
	if t.tgt.Translate.DiskCache != "" {
		nearest = t.tgt.Translate.DiskCache
	}
	set := key + " " + v
	// checking if its a value SetDrift doesn't know, if so its never printed, whatever it holds
	if !slices.ContainsFunc(src.HostCacheOn, func(on string) bool { return strings.EqualFold(on, v) }) {
		set = fmt.Sprintf("%s to a value SetDrift doesn't know (%s)", key, strings.Join(slices.Concat(src.HostCacheOff, src.HostCacheOn), ", "))
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s sets %s, a cache for its disks on the node, which doesn't carry over to %s: %s", ref, set, t.tgt.Name, nearest))
	return nil
}

// zoneSetting says a source class's zone parameter that keeps each disk in one zone, like GKE's replication-type none, and notes a value SetDrift doesn't know
func (t *translator) zoneSetting(ref string, src *capability.StorageTier, params map[string]string) []string {
	if src == nil || src.ZoneParameter == "" {
		return nil
	}
	v, ok := param(params, src.ZoneParameter)
	if !ok {
		return nil
	}
	key := writtenKey(params, src.ZoneParameter)
	if strings.EqualFold(v, "none") {
		return []string{fmt.Sprintf("%s none keeps each disk in one zone, as %s's class does", key, t.tgt.Name)}
	}
	// a value SetDrift knows that keeps disks in several zones is the zone redundancy decision's, any other is said without printing it
	if slices.ContainsFunc(src.ZoneValues, func(z string) bool { return strings.EqualFold(z, v) }) {
		return nil
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s sets %s to a value SetDrift doesn't know (%s), so it doesn't carry over: check how many zones %s's class should keep its disks in", ref, key, strings.Join(src.ZoneValues, " or "), t.tgt.Name))
	return nil
}

// perfText writes IOPS and throughput for people, the throughput in the source class's unit, MiB/s or MB/s
func perfText(src *capability.StorageTier, iops, thr int) string {
	var parts []string
	if iops > 0 {
		parts = append(parts, fmt.Sprintf("%d IOPS", iops))
	}
	if thr > 0 {
		unit := "MiB/s"
		if src != nil && src.Performance != nil {
			unit = throughputUnit(src.Performance)
		}
		parts = append(parts, fmt.Sprintf("throughput %d %s", thr, unit))
	}
	return strings.Join(parts, " and ")
}

// floorText writes a source class's floor for people, what it sets, and its baseline for what it doesn't, like 3000 IOPS and throughput 140 MiB/s, its baseline with none set
func floorText(src *capability.StorageTier, iops, thr int) string {
	fi, ft, bi, bt := floorOf(src, iops, thr)
	var parts []string
	if fi > 0 {
		parts = append(parts, perfText(src, fi, 0))
	}
	if ft > 0 {
		parts = append(parts, perfText(src, 0, ft))
	}
	text := strings.Join(parts, " and ")
	switch {
	case bi && bt:
		text += ", its baseline with neither set"
	case bi && fi > 0:
		text += ", the IOPS its baseline with none set"
	case bt && ft > 0 && src.Performance.Throughput == "":
		text += ", the throughput its IOPS give"
	case bt && ft > 0:
		text += ", the throughput its baseline with none set"
	}
	return text
}

// carryBase sets the target class's IOPS and throughput to the source's baseline where the source sets neither and the target's own baseline is less, for source-floor, and gives back what it says
// a source disk got its baseline without it set, like Hyperdisk Balanced's 140 MiB/s, and a target class whose baseline is less, like gp3's 125, would write it below the source's
func (t *translator) carryBase(src, tt *capability.StorageTier, params map[string]any, iops, thr int) []string {
	pf := tt.Performance
	if t.mode != ModeSourceFloor || pf == nil || src == nil || src.Performance == nil {
		return nil
	}
	sp := src.Performance
	fi, ft, _, _ := floorOf(src, iops, thr)
	var why []string
	// set writes one baseline value, v in the source's unit and tv in the target's, when the target takes it and gives less on its own
	set := func(name, unit string, v, tv, base, maxV int, what, from, to string) {
		// checking if the target takes it, gives less on its own, and takes this much, if not theres nothing to set
		if v == 0 || name == "" || tv <= base || (maxV > 0 && tv > maxV) {
			return
		}
		params[name] = strconv.Itoa(tv) + unit
		shown := fmt.Sprintf("%d IOPS", v)
		if what == "throughput" {
			shown = fmt.Sprintf("throughput %d %s", v, from)
			if from != to {
				shown += fmt.Sprintf(" (%d %s)", tv, to)
			}
		}
		how := "without it set, its baseline"
		switch {
		case what == "throughput" && sp.Throughput == "":
			how = "from its IOPS"
		case what == "IOPS" && sp.IOPS == "" && len(sp.PerThroughput) > 0:
			how = "from its throughput"
		}
		why = append(why, fmt.Sprintf("the source's disks got %s %s, so %s is %s, as --mode source-floor asks", shown, how, name, params[name]))
	}
	if iops == 0 {
		set(pf.IOPS, "", fi, fi, pf.BaseIOPS, pf.MaxIOPS, "IOPS", "", "")
	}
	if thr == 0 {
		set(pf.Throughput, pf.ThroughputUnit, ft, convertThroughput(ft, sp, pf), pf.BaseThroughput, pf.MaxThroughput, "throughput", throughputUnit(sp), throughputUnit(pf))
	}
	return why
}

// fit raises a written class's IOPS to the least its throughput needs, or its throughput to the least its IOPS need, so the cloud doesn't refuse the disk, and says it costs more
// under source-floor a class whose throughput follows its IOPS, like io2, gets the IOPS for the source's floor too, it also says where the baseline is the node's, not the disk's
func (t *translator) fit(ref string, src, tt *capability.StorageTier, params map[string]any, iops, thr int) {
	pf := tt.Performance
	if pf == nil {
		return
	}
	t.perNodeNote(ref, tt)
	if pf.IOPS == "" {
		return
	}
	// num reads a written value, the class's baseline when its not written
	num := func(name string, base int) int {
		if v, ok := params[name]; ok && name != "" {
			n, _ := strconv.Atoi(strings.TrimSuffix(fmt.Sprint(v), pf.ThroughputUnit))
			return n
		}
		return base
	}
	at, rate := num(pf.IOPS, pf.BaseIOPS), num(pf.Throughput, pf.BaseThroughput)
	if pf.Throughput == "" {
		rate = 0
		if _, ft, _, _ := floorOf(src, iops, thr); t.mode == ModeSourceFloor && ft > 0 && src != nil && src.Performance != nil {
			rate = convertThroughput(ft, src.Performance, pf)
		}
	}
	unit := throughputUnit(pf)
	if n := pf.IOPSFor(rate); n > 0 && n > at && (pf.MaxIOPS == 0 || n <= pf.MaxIOPS) {
		params[pf.IOPS], at = strconv.Itoa(n), n
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s is %d, the least %s takes for throughput %d %s, so the disk isn't refused. IOPS above the baseline cost more", ref, pf.IOPS, n, t.tgt.Name, rate, unit))
	}
	// checking if the IOPS need more throughput than is written, at the class's least ratio, like Hyperdisk Balanced's IOPS/256, if so it's raised
	if r := pf.MinThroughputPerIOPS; r > 0 && pf.Throughput != "" && int(math.Ceil(r*float64(at))) > rate {
		n := int(math.Ceil(r * float64(at)))
		params[pf.Throughput] = strconv.Itoa(n) + pf.ThroughputUnit
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s is %d %s, the least %s takes for %d IOPS, so the disk isn't refused. Throughput above the baseline costs more", ref, pf.Throughput, n, unit, t.tgt.Name, at))
	}
}

// perNodeNote says, under source-floor, when a written class's baseline is the node's, shared by every disk of the type it attaches, like pd-ssd's
func (t *translator) perNodeNote(ref string, tt *capability.StorageTier) {
	if pf := tt.Performance; pf != nil && pf.PerNode != "" && t.mode == ModeSourceFloor {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's %s class %s", ref, t.tgt.Name, tt.Tier, pf.PerNode))
	}
}

// costNote says when a written class's IOPS or throughput are above the target's free baseline, which bills by what's provisioned above it, like gp3's or Premium SSD v2's
func (t *translator) costNote(ref string, tt *capability.StorageTier, params map[string]any) {
	pf := tt.Performance
	if pf == nil {
		return
	}
	// num reads a written value, zero when its not written
	num := func(name string) int {
		v, ok := params[name]
		if !ok || name == "" {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSuffix(fmt.Sprint(v), pf.ThroughputUnit))
		return n
	}
	var above []string
	if n := num(pf.IOPS); pf.BaseIOPS > 0 && n > pf.BaseIOPS {
		above = append(above, fmt.Sprintf("%s %d is above its free %d", pf.IOPS, n, pf.BaseIOPS))
	}
	if n := num(pf.Throughput); pf.BaseThroughput > 0 && n > pf.BaseThroughput {
		above = append(above, fmt.Sprintf("%s %d %s is above its free %d", pf.Throughput, n, throughputUnit(pf), pf.BaseThroughput))
	}
	if len(above) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s on %s's %s class, which costs more", ref, strings.Join(above, " and "), t.tgt.Name, tt.Tier))
	}
}

// derivedNote says, under --mode match, when the source's throughput followed its IOPS, like io2's, and the class written gives less, since match carries only what the source class sets
func (t *translator) derivedNote(ref string, src, tt *capability.StorageTier, params map[string]any, iops, thr int) {
	if t.mode != ModeMatch || src == nil || src.Performance == nil || tt.Performance == nil || thr > 0 || iops == 0 {
		return
	}
	spf, pf := src.Performance, tt.Performance
	had := spf.ThroughputAt(iops)
	if spf.Throughput != "" || had == 0 {
		return
	}
	want := convertThroughput(had, spf, pf)
	// gets is what the class written gives, its throughput set or its baseline, or what its own IOPS give
	gets := pf.BaseThroughput
	if pf.Throughput != "" {
		if v, ok := params[pf.Throughput]; ok {
			gets, _ = strconv.Atoi(strings.TrimSuffix(fmt.Sprint(v), pf.ThroughputUnit))
		}
	} else {
		n := pf.BaseIOPS
		if v, ok := params[pf.IOPS]; ok && pf.IOPS != "" {
			n, _ = strconv.Atoi(fmt.Sprint(v))
		}
		gets = pf.ThroughputAt(n)
	}
	if gets >= want {
		return
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the source's disks got throughput %d %s from their %d IOPS, which --mode match doesn't carry, it carries what the class sets, and %s's %s class gives %d %s. Use --mode source-floor to carry it, or set it by hand",
		ref, had, throughputUnit(spf), iops, t.tgt.Name, tt.Tier, gets, throughputUnit(pf)))
}

// specialTier takes a class's target tier and, when its disks need nodes most clusters don't have, like Hyperdisk Extreme's machine types or Ultra Disk's node pool, has the user decide before its written, in every mode
// its claims would hang at attach on any other node, so its never written silently: with-nodes writes it, below-source writes the highest tier under it that any node attaches, leave-out takes the class out
// stop is true when its left out
func (t *translator) specialTier(p *Patch, ref string, c map[string]any, tt *capability.StorageTier, why []string) (*capability.StorageTier, []string, bool) {
	if tt == nil || tt.Needs == "" {
		return tt, why, false
	}
	// invoking belowTier for the tier written instead, its defined below
	below := t.belowTier(tt)
	opts := []string{WithNodes, LeaveOut}
	instead := ""
	if below != nil {
		opts = []string{WithNodes, BelowSource, LeaveOut}
		instead = fmt.Sprintf(", below-source writes the %s class (%s), which any node attaches, and leaves the rest to set by hand", below.Tier, formatParams(below.Class.Parameters))
	}
	what := fmt.Sprintf("%s would be written as %s's %s class (%s). %s. with-nodes writes it, for a cluster that has those nodes%s, leave-out takes the class out",
		ref, t.tgt.Name, tt.Tier, formatParams(tt.Class.Parameters), strings.Join(slices.DeleteFunc([]string{tt.Needs, tierLimits(tt), tt.Cost}, func(s string) bool { return s == "" }), ". "), instead)
	switch t.decide(Decision{Feature: "storage-tier/" + qualifiedName(p), What: what, Options: opts, Basis: Fingerprint(c)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return tt, why, true
	case BelowSource:
		why = append(why, fmt.Sprintf("written as the %s class, which any node attaches, not the %s class, as decided: %s", below.Tier, tt.Tier, tt.Needs))
		return below, why, false
	case WithNodes:
		why = append(why, fmt.Sprintf("written as the %s class, as decided, for nodes that attach it: %s", tt.Tier, tt.Needs))
		if tt.Cost != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s", ref, tt.Cost))
		}
	}
	return tt, why, false
}

// belowTier takes a tier whose disks need nodes most clusters don't have and gives back the highest tier of the target under it whose disks any node attaches, nil when there's none
func (t *translator) belowTier(tt *capability.StorageTier) *capability.StorageTier {
	at := slices.Index(tierRank, tt.Tier)
	for i := at - 1; i >= 0; i-- {
		if b := t.targetTier(tierRank[i]); b != nil && b.Needs == "" {
			return b
		}
	}
	return nil
}

// tierLimits says the sizes and IOPS per GiB a tier's disks take, like Hyperdisk Extreme's 64 GiB at least and 2 to 1,200 IOPS per GiB, empty when it says none
func tierLimits(tt *capability.StorageTier) string {
	var ls []string
	if tt.MinSizeGi > 0 {
		ls = append(ls, fmt.Sprintf("its disks are %d GiB at least", tt.MinSizeGi))
	}
	if pf := tt.Performance; pf != nil {
		switch {
		case pf.MinIOPSPerGi > 0 && pf.MaxIOPSPerGi > 0:
			ls = append(ls, fmt.Sprintf("they take %g to %d IOPS per GiB", pf.MinIOPSPerGi, pf.MaxIOPSPerGi))
		case pf.MaxIOPSPerGi > 0:
			ls = append(ls, fmt.Sprintf("they take %d IOPS per GiB at most", pf.MaxIOPSPerGi))
		}
	}
	return strings.Join(ls, ", and ")
}

// sizeFit takes a written class, its name and the sizes its claims ask for, and keeps it within what its cloud takes for disks of those sizes, so a claim isn't refused at create
// IOPS under the least the largest claim takes are raised, and said to cost more, a claim smaller than the class's smallest disk or too small for its IOPS is said, its cloud refuses it, and a claim can't be resized by the translation
func (t *translator) sizeFit(ref, cls string, tt *capability.StorageTier, params map[string]any) {
	pf := tt.Performance
	least, ok := t.claimMin[cls]
	if !ok {
		return
	}
	most := t.claimMax[cls]
	// checking if a claim is smaller than the class's smallest disk, with no tier to fall back to, if so its said
	if tt.MinSizeGi > 0 && least < tt.MinSizeGi && tt.Fallback == "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: a claim of it asks for %d GiB, and %s's %s disks are %d GiB at least, so %s refuses it and the claim stays Pending. Raise its claims to %d GiB or more", ref, least, t.tgt.Name, tt.Tier, tt.MinSizeGi, t.tgt.Name, tt.MinSizeGi))
	}
	if pf == nil || pf.IOPS == "" {
		return
	}
	at := pf.BaseIOPS
	v, set := params[pf.IOPS]
	if set {
		at, _ = strconv.Atoi(fmt.Sprint(v))
	}
	// checking if the largest claim needs more IOPS than written, like Hyperdisk Extreme's 2 per GiB, if so theyre raised
	if n := int(math.Ceil(pf.MinIOPSPerGi * float64(most))); n > at && (pf.MaxIOPS == 0 || n <= pf.MaxIOPS) {
		params[pf.IOPS], at = strconv.Itoa(n), n
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s is %d, the least %s takes for its %d GiB claim, %g IOPS per GiB, so the disk isn't refused. IOPS above the baseline cost more", ref, pf.IOPS, n, t.tgt.Name, most, pf.MinIOPSPerGi))
	}
	// checking if the smallest claim is too small for the IOPS, like gp3's 500 per GiB, if so its said
	// a class that sets no IOPS gets what its disk's size gives, so only IOPS written are checked, like Hyperdisk Balanced's 2,000 on a 4 GiB disk
	if top := pf.MaxIOPSAt(least); set && pf.MaxIOPSPerGi > 0 && top > 0 && at > top {
		need := (at + pf.MaxIOPSPerGi - 1) / pf.MaxIOPSPerGi
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: a claim of it asks for %d GiB, and %s takes %d IOPS per GiB at most, so %d IOPS need %d GiB, and %s refuses the claim, which stays Pending. Raise its claims to %d GiB or more", ref, least, t.tgt.Name, pf.MaxIOPSPerGi, at, need, t.tgt.Name, need))
	}
}

// attachNote says, for a written class, what a node needs to attach its tier's disks that some clusters don't have, like Premium SSD v2's zonal nodes
func (t *translator) attachNote(ref string, tt *capability.StorageTier) {
	if tt != nil && tt.Attach != "" {
		t.r.Notes = append(t.r.Notes, ref+": "+tt.Attach)
	}
}

// sizeNote says, under source-floor, a source class whose disks went by their size, which isn't carried, so a large disk may get less
func (t *translator) sizeNote(ref string, src *capability.StorageTier, params map[string]string) {
	if t.mode != ModeSourceFloor || src == nil {
		return
	}
	v, _ := param(params, src.Parameter)
	for k, text := range src.BySize {
		if strings.EqualFold(k, v) {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s, which --mode source-floor doesn't carry, it carries what the class sets and its baseline. Check the claims of its larger disks get what they need on %s", ref, text, t.tgt.Name))
			return
		}
	}
}

// tierOf takes a source class's provisioner and parameters and gives back its storage tier, with the platform's entry for it, invoking TierOf, its defined in pkg/capability/readers.go
func (t *translator) tierOf(prov string, params map[string]string) (string, *capability.StorageTier) {
	return t.m.TierOf(prov, params)
}

// param reads a StorageClass parameter without regard to case, invoking capability.Param, its defined in pkg/capability/readers.go
func param(params map[string]string, name string) (string, bool) {
	return capability.Param(params, name)
}

// service carries a load balancer's exposure, internal or external, over to the target, written explicitly, since each platform defaults differently and an internal load balancer must never become public
func (t *translator) service(p *Patch, ref string, o *unstructured.Unstructured) {
	typ, _, _ := unstructured.NestedString(o.Object, "spec", "type")
	cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	if typ != "LoadBalancer" && cls == "" {
		return
	}
	ann := o.GetAnnotations()
	// asked counts the decisions so far, so those this Service raises can be told apart
	asked := len(t.r.Decisions)
	// failing closed, on a known source only its own cloud's keys did anything, so every other cloud's load balancer key goes before anything else reads the Service, the target's own included, and each is said as ignored
	// the target then gets only the keys translate writes below from what the source's own controller did, and a translation within one cloud keeps them, theyre the source's own
	// own is the annotations the source's controller read, exposure still reads them all, a reading already ignores other clouds' keys but for the cloud whose class the Service names
	// invoking SourceIgnoredKeys, its defined in pkg/capability/lbkeys.go
	ignored := t.m.SourceIgnoredKeys(ann, t.from)
	own := maps.Clone(ann)
	for _, k := range ignored {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
		delete(own, k)
	}
	if len(ignored) > 0 {
		what, them := "another cloud's load balancer annotation", "it"
		if len(ignored) > 1 {
			what, them = "other clouds' load balancer annotations", "them"
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s (%s), which %s's own load balancer controllers ignored, so %s did nothing there and SetDrift didn't carry %s to %s", ref, what, strings.Join(ignored, ", "), t.sourceName(), them, them, t.tgt.Name))
	}
	// what the target-access decision did, the object already reads as it left it, unknownSourceKeys is in access.go
	forced, tgtKeys := t.unknown.choice, t.unknown.gone
	// invoking exposure to read whether the source load balancer is internal or external, its defined below
	exp, source, why := t.exposure(cls, ann)
	// checking if the decision keeps it internal, if so that's its exposure, never public, whatever the keys say
	if forced == Internal {
		exp, source, why = Internal, "your decision on "+t.tgt.Name+"'s own keys, from an export that doesn't say its cloud", ""
	}
	// checking if the exposure couldn't be read, if so the user decides, with no default, told why
	// checking if the source platform isn't known and no cloud's exposure key says anything, if so internal is only the safe reading, the target's default may be public, so its asked with internal as the default
	// a target-access decision that kept it internal already answered it
	if exp == Internal && forced != Internal && t.m.For(t.from) == nil && !slices.ContainsFunc(slices.Collect(maps.Keys(ann)), func(k string) bool {
		return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) })
	}) {
		exp, why = "", "The export doesn't say which cloud it came from, and no exposure key on it says internal or external"
	}
	// decided says the decision below gives the exposure, so target-defaults doesn't ask of it again
	decided := exp == ""
	if exp == "" {
		what := fmt.Sprintf("%s's load balancer exposure can't be read. %s. Choose internal or external for %s. An internal load balancer must never become public by a guess", ref, why, t.tgt.Name)
		// with no source platform nothing proves it public, so its written internal by default, else the translation holds for the answer
		def := ""
		if t.m.For(t.from) == nil {
			def = Internal
			what = fmt.Sprintf("%s's load balancer exposure can't be read. %s. With no source platform nothing proves it public, so it's written internal on %s by default. Choose external only if it should be reachable from the internet", ref, why, t.tgt.Name)
		}
		exp = t.decide(Decision{Feature: "exposure/" + qualified(o), What: what, Options: []string{Internal, External}, Default: def, Basis: Fingerprint(o.Object)})
		source = "your decision"
	}
	want := t.tgt.Translate.LoadBalancer.Class
	// invoking lbClass for the class the target's load balancers get, across clouds, the profile's, else decided when the target's kinds of cluster serve different ones, its defined below
	// while its undecided the exposure is read for the target's own class, and no class is written, the translation stops for the decision
	settled := true
	if t.from != t.to {
		var w string
		if w, settled = t.lbClass(); settled {
			want = w
		}
	}
	// checking if the mode takes the target's defaults, if so the target's default exposure is written, for its class where it has one, targetExposure is in modes.go
	// an exposure the decision above gave is the answer, so target-defaults asks nothing more of it under the same feature
	if exp != "" && !decided && t.mode == ModeTargetDefaults && forced != Internal {
		lb := t.tgt.Translate.LoadBalancer
		def := lb.Default
		if d, ok := lb.ClassDefaults[want]; ok && want != "" {
			def = d
		}
		exp, source = t.targetExposure("exposure/"+qualified(o), ref, exp, def, o.Object)
	}
	// the exposure is undecided until its written below
	t.meant["Service/"+qualified(o)] = ""
	// invoking serviceTLS and serviceAccess for whether it refused plain connections and who it let in, theyre defined in access.go
	if t.serviceTLS(p, ref, o, own) {
		return
	}
	was := exp
	exp, gone := t.serviceAccess(p, ref, o, own, exp, tgtKeys)
	if gone {
		return
	}
	if exp != was {
		source = "your decision, " + t.tgt.Name + " can't narrow who connects as the source did"
	}
	switch {
	// a translation within one cloud moves only a class of the platform's own to the target variant's, sameLoadBalancerClass is in variant.go
	case t.from == t.to:
		t.sameLoadBalancerClass(p, cls)
	// the target names its own class, like EKS Auto Mode's eks.amazonaws.com/nlb, so a Service without one or with another platform's gets it
	// checking if the class is still to be decided, if so none is written
	case !settled:
	case want != "" && cls == "":
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/loadBalancerClass", Value: want})
		p.Why = append(p.Why, fmt.Sprintf("load balancer class %s added: %s's load balancer controller serves it", want, t.tgt.Name))
	case want != "" && t.foreign(t.m.LoadBalancerClassOwners(cls)):
		p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/loadBalancerClass", Value: want})
		p.Why = append(p.Why, fmt.Sprintf("load balancer class %s becomes %s, %s's", cls, want, t.tgt.Name))
	case cls != "" && t.foreign(t.m.LoadBalancerClassOwners(cls)):
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/loadBalancerClass"})
		p.Why = append(p.Why, fmt.Sprintf("load balancer class %s removed: %s gives a Service its load balancer without one", cls, t.tgt.Name))
	}
	// every other platform's load balancer annotation goes, the target reads none of them
	// what isn't its exposure, which is written for the target below, is said, like a certificate, a health check or a static address
	// an idle timeout of the source's own is carried, converted to the target's unit, and said only when it can't be carried as it was
	// any idle timeout key counts as set, even one for a single listener, so the default's note is only for a Service setting none on any
	var dropped []string
	// linked are the dropped keys that built a private link to the load balancer, by what they built
	linked := map[string][]string{}
	// written are the dropped keys the source's load balancer controller wrote itself, said only in the reason
	var written []string
	var idles []idleHit
	// sources are the load balancers it may have had, and unread the idle timeout keys of the source's own that none of them applied, unreadIdle when one holds a timeout
	sources := t.m.IdleControllers(cls, own, t.from, t.comps)
	var unread []string
	unreadIdle := false
	for _, k := range slices.Sorted(maps.Keys(own)) {
		// invoking idleTimeout to read whether the annotation sets a platform's idle timeout, its defined below
		src, value, unit, others := t.idleTimeout(k, own[k])
		owners := t.m.LoadBalancerKeyOwners(k)
		// checking if the key is the source's own but its load balancer didn't apply it, like a Classic one's key on an NLB or a listener the Service doesn't have
		if t.from != t.to && t.m.For(t.from) != nil && !t.idleApplied(o, own, sources, k, src != nil) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			unread = append(unread, k)
			unreadIdle = unreadIdle || src != nil
			continue
		}
		if src != nil {
			idles = append(idles, idleHit{key: k, value: value, unit: unit, from: src})
		}
		if t.foreign(owners) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			switch {
			case src != nil:
				// checking if the key's list holds other attributes too, if so theyre said with the other dropped settings, by name
				if len(others) > 0 {
					dropped = append(dropped, fmt.Sprintf("%s's %s", k, strings.Join(others, ", ")))
				}
			// checking if the platform's load balancer controller wrote the key itself, naming a cloud resource it built, if so it goes without a note, the target's controller builds its own
			case slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsWritten(k) }):
				written = append(written, k)
			// invoking privateLinkOf and checking if the key builds another platform's private link, if so its said with how the target builds one, its defined below
			case t.privateLinkOf(k) != nil:
				pl := t.privateLinkOf(k)
				linked[pl.What] = append(linked[pl.What], k)
			// invoking IsExposureKey, its defined in pkg/capability/readers.go
			// an access control, or a key SetDrift doesn't know, is serviceAccess's, never dropped as a setting
			case !slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) }) && !t.serviceAccessKey(k):
				dropped = append(dropped, k)
			}
		}
	}
	if len(written) > 0 {
		p.Why = append(p.Why, fmt.Sprintf("annotation %s removed: the source's load balancer controller wrote it for a load balancer it built, %s's controller builds its own", strings.Join(written, ", "), t.tgt.Name))
	}
	// checking if the source cloud isn't known and an exposure key made it internal, if so its said, every cloud's keys were read and an internal one wins, the safe side
	if t.m.For(t.from) == nil && exp == "internal" && !strings.HasPrefix(source, "your decision") {
		if keys := slices.DeleteFunc(slices.Sorted(maps.Keys(ann)), func(k string) bool {
			return !slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) })
		}); len(keys) > 0 {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the export doesn't say which cloud it came from, so SetDrift read every cloud's exposure keys (%s) and kept it internal, the safe reading. If the source cloud ignored them and it was public there, make the translated Service public by hand", ref, strings.Join(keys, ", ")))
		}
	}
	if len(unread) > 0 {
		var names []string
		for _, s := range sources {
			names = append(names, s.Name)
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its %s on %s didn't apply %s, so SetDrift didn't carry it to %s", ref, strings.Join(slices.Compact(names), " or "), t.sourceName(), strings.Join(unread, ", "), t.tgt.Name))
	}
	if len(dropped) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer settings (%s) were dropped, set %s's equivalents for them (a certificate, health checks, a static address, source ranges) by hand", ref, strings.Join(dropped, ", "), t.tgt.Name))
	}
	// going through the private links the Service had built, each said with the target's own way to build one
	for _, what := range slices.Sorted(maps.Keys(linked)) {
		t.r.Notes = append(t.r.Notes, t.privateLinkNote(ref, what, linked[what]))
	}
	// the idle timeout is carried whatever the exposure, it says nothing of who can connect
	switch {
	case t.from == t.to:
	// checking if the Service set an idle timeout of its source's own, if so its carried, invoking carryIdle, its defined in idle.go
	case len(idles) > 0 || unreadIdle:
		t.carryIdle(p, ref, o, own, idles, sources)
	// checking if its load balancer on the source kept a default longer than the target's, if so that default is carried, a shorter one would cut connections the source kept, invoking idleLonger, its defined in idle.go
	case typ == "LoadBalancer" && t.idleLonger(ref, o, own, sources):
		t.carryIdle(p, ref, o, own, nil, sources)
	// a load balancer Service setting none whose default isn't longer on the source, its default changes, said once for every such Service after the objects
	case typ == "LoadBalancer":
		t.idleDefault = append(t.idleDefault, qualified(o))
	}
	// the exposure on the source, empty while its undecided, which the written object is checked against
	t.meant["Service/"+qualified(o)] = exp
	// invoking personChose for an exposure a person answered, never a default or the mode, its defined in exposureoverride.go
	if t.personChose(asked) && exp != "" {
		t.chose["Service/"+qualified(o)] = exp
	}
	// checking if the exposure is still undecided, if so its exposure isn't written, the translation stops for the decision
	if exp == "" {
		return
	}
	// invoking exposureAnnotations for what writes the exposure, its defined below
	wantAnn := t.exposureAnnotations(exp, classAfter(p, cls))
	// the target's own exposure keys the Service carries and the translation doesn't write go, so none of them can build another exposure than the one written
	// like GKE's networking.gke.io/load-balancer-type: Internal on a Service the user chose external for, where external writes no key
	for _, k := range t.tgt.Translate.LoadBalancer.ExposureKeys() {
		if _, carried := ann[k.Annotation]; !carried || opAtPath(p, "/metadata/annotations/"+escape(k.Annotation)) {
			continue
		}
		if _, written := wantAnn[k.Annotation]; written {
			continue
		}
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k.Annotation)})
		p.Why = append(p.Why, fmt.Sprintf("annotation %s removed: the exposure is written for %s", k.Annotation, t.tgt.Name))
	}
	for _, k := range slices.Sorted(maps.Keys(wantAnn)) {
		if len(ann) == 0 && !hasAddedAnnotations(p) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: wantAnn[k]})
	}
	// invoking matchClass so a class the target keeps can't build another exposure than the one written, its defined below
	t.matchClass(p, cls, exp, wantAnn)
	if len(p.Ops) > 0 {
		p.Why = append(p.Why, fmt.Sprintf("%s load balancer (%s), written explicitly for %s", exp, source, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is an %s load balancer on %s; its address will be new, so point DNS and clients at it", ref, exp, t.tgt.Name))
	}
}

// exposureAnnotations gives back the annotations that write exposure exp on the target, for a Service with class cls once patched
// an internal one naming no class gets the internal value of each key the target's own cloud provider reads that the exposure doesn't write, so every controller that may serve it builds it internal
// within EKS, the legacy provider reads only aws-load-balancer-internal, so a Service written with the scheme alone would come out public there
func (t *translator) exposureAnnotations(exp, cls string) map[string]string {
	lb := t.tgt.Translate.LoadBalancer
	if exp != Internal {
		return lb.External
	}
	out := maps.Clone(lb.Internal)
	if out == nil {
		out = map[string]string{}
	}
	if cls != "" {
		return out
	}
	for _, k := range lb.ExposureKeys() {
		if _, written := out[k.Annotation]; written || !slices.Contains(lb.ProviderKeys, k.Annotation) || len(k.InternalValues) == 0 {
			continue
		}
		out[k.Annotation] = k.InternalValues[0]
	}
	return out
}

// matchClass takes a Service's patch, its class on the source, the exposure written and its annotations, and makes the class the target keeps build that exposure
// a class whose controller doesn't read the annotations written decides alone, like GKE's l4-regional-external, which ingress-gce reads before networking.gke.io/load-balancer-type
// so a class building the other exposure becomes the target's class for this one, its counterpart, or goes when the target has none
func (t *translator) matchClass(p *Patch, cls, exp string, written map[string]string) {
	lb := t.tgt.Translate.LoadBalancer
	kept := classAfter(p, cls)
	builds, ok := lb.ClassDefaults[kept]
	// checking if the target knows what the kept class builds, and it differs from what was written
	if kept == "" || !ok || builds == exp {
		return
	}
	// checking if the class's controller reads one of the annotations written, if so they decide and the class agrees
	if slices.ContainsFunc(lb.ClassKeys[kept], func(k string) bool { _, w := written[k]; return w }) {
		return
	}
	// a class of the target profile's that would build an internal Service public is refused, never asked about, and the note names it
	if c, ok := t.profileLBClass(); ok && c == kept && exp == Internal {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the target profile's target.loadBalancerClass %s was refused for it, %s builds that class %s whatever the annotations say, and it's internal. Nothing was asked", p.Kind+" "+strings.TrimPrefix(p.Namespace+"/"+p.Name, "/"), kept, t.tgt.Name, builds))
	}
	if other := lb.ClassCounterparts[kept]; other != "" && lb.ClassDefaults[other] == exp {
		setClass(p, other)
		p.Why = append(p.Why, fmt.Sprintf("load balancer class %s becomes %s: %s builds the class's own exposure, %s, whatever the annotations say, and this one is %s", kept, other, t.tgt.Name, builds, exp))
		return
	}
	setClass(p, "")
	p.Why = append(p.Why, fmt.Sprintf("load balancer class %s removed: %s builds it %s whatever the annotations say, and this one is %s", kept, t.tgt.Name, builds, exp))
}

// profileLBClass gives back the load balancer class the target profile names, empty for none, and whether it names one
func (t *translator) profileLBClass() (string, bool) {
	if t.profile == nil || t.profile.Target.LoadBalancerClass == "" {
		return "", false
	}
	if c := t.profile.Target.LoadBalancerClass; c != NoLoadBalancerClass {
		return c, true
	}
	return "", true
}

// lbClass gives back the load balancer class a translation across clouds writes on load balancer Services, empty for none, and whether its settled
// the target profile's loadBalancerClass says first, then its variant; without either, a target whose kinds of cluster serve different classes, like EKS Auto Mode's and the Load Balancer Controller's, is asked once, naming the Services
// a class only one kind of cluster serves is never guessed, the Service would stay Pending on any other with no error
// the options are the target's kinds of cluster by their names in the capability map, and none, so a choice is checked against the target's, not every decision's
func (t *translator) lbClass() (string, bool) {
	if t.lbAnswered {
		return t.lbWant, t.lbOK
	}
	t.lbAnswered = true
	t.lbWant, t.lbOK = t.tgt.Translate.LoadBalancer.Class, true
	if c, ok := t.profileLBClass(); ok {
		t.lbWant = c
		return t.lbWant, t.lbOK
	}
	if t.profile != nil && t.profile.Target.Variant != "" {
		return t.lbWant, t.lbOK
	}
	tgt := t.m.For(t.to)
	byVariant := map[string]string{}
	classes := map[string]bool{}
	var opts []string
	// going through the target's kinds of cluster for the class each serves
	for _, v := range tgt.Variants {
		cls := cmp.Or(v.LoadBalancerClass, tgt.Translate.LoadBalancer.Class)
		byVariant[v.Name] = cls
		classes[cls] = true
		if cls != "" {
			opts = append(opts, v.Name)
		}
	}
	// checking if they all serve one class, if so its written as always
	if len(classes) < 2 {
		return t.lbWant, t.lbOK
	}
	var each []string
	for _, v := range opts {
		each = append(each, fmt.Sprintf("%s writes %s", v, byVariant[v]))
	}
	opts = append(opts, NoLoadBalancerClass)
	what := fmt.Sprintf("%s's kinds of cluster serve different load balancer classes (%s), and a Service with a class only another kind serves stays Pending with no error. It's for the load balancer Services %s. %s leaves them with no class, for a cluster whose controller takes them by their annotations, like the AWS Load Balancer Controller with aws-load-balancer-type external, or the legacy cloud provider. Set target.variant or target.loadBalancerClass in the target profile to answer for every translation",
		t.tgt.Name, strings.Join(each, "; "), strings.Join(t.lbServices, ", "), NoLoadBalancerClass)
	c := t.decide(Decision{Feature: LoadBalancerClassFeature, What: what, Options: opts, Basis: Fingerprint([]string{string(t.to)})})
	switch {
	case c == "":
		// undecided, nothing is written for the class and the translation stops
		t.lbWant, t.lbOK = "", false
	case c == NoLoadBalancerClass:
		t.lbWant = ""
	case slices.Contains(opts, c):
		t.lbWant = byVariant[c]
	default:
		// a choice that isn't one of the target's kinds of cluster, from a decisions file of an older capability map, is asked again
		t.r.Decisions[len(t.r.Decisions)-1].Previous, t.r.Decisions[len(t.r.Decisions)-1].Choose = c, ""
		t.lbWant, t.lbOK = "", false
	}
	return t.lbWant, t.lbOK
}

// loadBalancerServices gives back the export's load balancer Services, namespace/name, the ones the load balancer class decision is for
func loadBalancerServices(objs []*unstructured.Unstructured) []string {
	var out []string
	for _, o := range objs {
		if o.GetKind() != "Service" || o.GetAPIVersion() != "v1" {
			continue
		}
		if typ, _, _ := unstructured.NestedString(o.Object, "spec", "type"); typ == "LoadBalancer" {
			out = append(out, qualified(o))
		}
	}
	slices.Sort(out)
	return out
}

// opAtPath tells if a patch already has an op at a path
func opAtPath(p *Patch, path string) bool {
	return slices.ContainsFunc(p.Ops, func(o Op) bool { return o.Path == path })
}

// classAfter gives back the load balancer class a Service has once its patch applies, its source class cls unless an op sets or removes it
func classAfter(p *Patch, cls string) string {
	for _, op := range p.Ops {
		if op.Path != "/spec/loadBalancerClass" {
			continue
		}
		cls = ""
		if v, ok := op.Value.(string); ok && op.Op != "remove" {
			cls = v
		}
	}
	return cls
}

// setClass makes a Service's patch leave it with class cls, none when empty, changing the patch's own op on the class where it has one
func setClass(p *Patch, cls string) {
	const path = "/spec/loadBalancerClass"
	i := slices.IndexFunc(p.Ops, func(o Op) bool { return o.Path == path })
	switch {
	// the patch doesn't touch the class, so the source's is there to replace or remove
	case i < 0 && cls == "":
		p.Ops = append(p.Ops, Op{Op: "remove", Path: path})
	case i < 0:
		p.Ops = append(p.Ops, Op{Op: "replace", Path: path, Value: cls})
	// the patch adds the class to a Service that had none, so none is left by not adding it
	case cls == "" && p.Ops[i].Op == "add":
		p.Ops = slices.Delete(p.Ops, i, i+1)
	case cls == "":
		p.Ops[i] = Op{Op: "remove", Path: path}
	default:
		p.Ops[i].Value = cls
	}
}

// privateLinkOf takes a Service annotation and gives back the private link of the platform whose annotations it starts like, nil when its none
func (t *translator) privateLinkOf(k string) *capability.PrivateLink {
	for _, pl := range t.m.Platforms {
		if l := pl.Translate.LoadBalancer.PrivateLink; l != nil && l.Prefix != "" && strings.HasPrefix(k, l.Prefix) {
			return l
		}
	}
	return nil
}

// privateLinkNote says the dropped keys that built a private link to a load balancer, like an Azure Private Link service, and how the target builds one
func (t *translator) privateLinkNote(ref, what string, keys []string) string {
	n := fmt.Sprintf("%s: its %s (%s) was dropped, nothing on %s builds it from these annotations", ref, what, strings.Join(keys, ", "), t.tgt.Name)
	// checking if SetDrift knows how the target builds one, if so its said, else its left to set by hand
	if l := t.tgt.Translate.LoadBalancer.PrivateLink; l != nil && l.Set != "" {
		return n + ". On " + t.tgt.Name + ", " + l.Set + ". Its consumers then connect to the new one, not the " + what
	}
	return n + ". Build " + t.tgt.Name + "'s private equivalent by hand"
}

// idleTimeout takes a Service annotation and gives back the platform whose load balancer idle timeout it sets, with its value, unit and the other attributes its list holds, nil when it sets none
func (t *translator) idleTimeout(k, v string) (*capability.Platform, string, string, []string) {
	for i := range t.m.Platforms {
		pl := &t.m.Platforms[i]
		// invoking Read for the timeout the annotation sets on this platform, its defined in pkg/capability/capability.go
		if value, unit, others, ok := pl.Translate.LoadBalancer.IdleTimeout.Read(k, v); ok {
			return pl, value, unit, others
		}
	}
	return nil, "", "", nil
}

// idleTimeoutNote says a dropped idle timeout with its value on a target with no setting for it, a declared loss
func (t *translator) idleTimeoutNote(ref, k, value, unit string, src *capability.Platform) {
	set := fmt.Sprintf("%s: %s, in %s", k, value, unit)
	// checking if the value isn't a whole number, if so only the key is named, whatever it holds is never printed
	if value == "" {
		set = fmt.Sprintf("%s, whose value isn't a whole number of %s", k, unit)
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer idle timeout (%s) was dropped, and SetDrift knows no annotation that sets one on %s", ref, set, t.tgt.Name))
}

// idleDefaults says once that the load balancer idle timeout default changes, for the Services moving between clouds that set none
func (t *translator) idleDefaults() {
	from, to := t.m.For(t.from), t.tgt.Translate.LoadBalancer.IdleTimeout
	// checking if there are no such Services or SetDrift doesn't know either platform's default, if so there's nothing to say
	if len(t.idleDefault) == 0 || from == nil || from.Translate.LoadBalancer.IdleTimeout == nil || to == nil {
		return
	}
	label := "Service "
	if len(t.idleDefault) > 1 {
		label = "Services "
	}
	was := from.Translate.LoadBalancer.IdleTimeout.SourceDefault
	if was == "" {
		was = from.Translate.LoadBalancer.IdleTimeout.Default
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s%s: the load balancer idle timeout default changes, none is set. On %s %s; on %s %s. If a client holds a connection idle for longer, set it on %s with %s",
		label, strings.Join(t.idleDefault, ", "), from.Name, was, t.tgt.Name, to.Default, t.tgt.Name, to.Set))
}

// hasAddedAnnotations tells if a patch already creates the annotations map
func hasAddedAnnotations(p *Patch) bool {
	return slices.ContainsFunc(p.Ops, func(o Op) bool { return o.Op == "add" && o.Path == "/metadata/annotations" })
}

// exposure reads a Service's exposure on the source by only the keys the source's own controllers read, as ExposureProof does, and says what it went by and, for a decision, why, invoking SourceExposure, its defined in pkg/capability/readers.go
// the source's components count, a Service naming no class from a source running a class mutator, or one whose components aren't known, may have taken an internal class there
// another cloud's exposure key is one the source ignored, so it says neither internal nor public, ForeignExposureKeys names them
func (t *translator) exposure(cls string, ann map[string]string) (exposure, source, why string) {
	own := maps.Clone(ann)
	for _, k := range t.m.ForeignExposureKeys(cls, ann, t.from) {
		delete(own, k)
	}
	return t.m.SourceExposure(cls, own, t.from, t.comps)
}

// identity records the decision for a ServiceAccount carrying another platform's cloud identity
func (t *translator) identity(p *Patch, ref string, o *unstructured.Unstructured) {
	// invoking mappedIdentity for the target profile's map entry for this ServiceAccount, its defined in mapping.go
	if t.mappedIdentity(p, ref, o) {
		return
	}
	// invoking podIdentity for a role an EKS Pod Identity association gives it, which wins over an IRSA annotation, its defined below
	role, assoc := t.podIdentityOf(ref, o)
	for _, k := range slices.Sorted(maps.Keys(o.GetAnnotations())) {
		owners := t.m.ServiceAccountAnnotationOwners(k)
		if !t.foreign(owners) {
			continue
		}
		// checking if its an IRSA annotation an association's role decided over, if so only a store reading the annotation itself is asked about, invoking storeRole, its defined below
		if assoc && slices.Contains(owners, platform.EKS) {
			t.storeRole(p, ref, o, k, role)
			continue
		}
		src, dst := clouds(t.m, owners), clouds(t.m, []platform.Distribution{t.to})
		what := fmt.Sprintf("%s uses the %s identity %s (%s), and its Pods call %s services with it. keep-source federates the %s cluster to that identity, so the same calls work unchanged. Moving to %s services and %s identity is a change to the app, outside SetDrift", ref, src, o.GetAnnotations()[k], k, src, t.tgt.Name, dst, text.A(dst))
		// checking if its IRSA on an export that didnt read AWS, where an association it can't see would win, if so its said
		if slices.Contains(owners, platform.EKS) && t.from == platform.EKS && !t.cloudRead && t.podIdentityAgentMayRun() {
			what += ". The export didn't read AWS, so an EKS Pod Identity association for it can't be seen, and one would take precedence over the annotation: export again with --cloud to check"
		}
		if t.decide(Decision{Feature: "identity/" + qualified(o), What: what, Options: []string{KeepSource, LeaveOut}, Default: KeepSource, Basis: Fingerprint(o.Object)}) == KeepSource {
			t.keepIdentity(ref, o, k)
		}
	}
}

// podIdentityOf takes a ServiceAccount and, when --cloud read an EKS Pod Identity association for it on a move off AWS, records the decision for the association's role, and tells if it did
// the association's role is the one its Pods' containers run as, the webhook gives it precedence over an IRSA annotation naming another, aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/handler/handler.go:450-475
// the annotation's role is still the one what reads the annotation itself runs as, a Secrets Store CSI mount of an AWS class without usePodIdentity, aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176 and 252-280,
// which secretProviderClass moves to the target's provider, and an External Secrets store or generator naming the ServiceAccount, which storeRole asks about
// an association lives in the EKS API and names no annotation, so without this the ServiceAccount would go without the role silently
// it gives back the association's role, empty when --cloud couldn't read it
func (t *translator) podIdentityOf(ref string, o *unstructured.Unstructured) (string, bool) {
	ann := o.GetAnnotations()
	irsa := ""
	if c := t.m.Cloud(capability.AWS); c != nil {
		irsa = c.Identity.Annotation
	}
	role, ok := t.podIdentity[qualified(o)]
	// checking if a report of an older export names a role the annotation doesnt, if so its an association's, the only other way an AWS report is made (pkg/identity/report.go's fromAWS)
	for _, r := range t.awsRoles[qualified(o)] {
		if !ok && r != ann[irsa] {
			role, ok = r, true
		}
	}
	if !ok || !t.foreign([]platform.Distribution{platform.EKS}) {
		return "", false
	}
	// checking if --cloud saw the association but couldn't read its role, if so theres no role to keep, and the annotation's isn't the one its Pods ran as
	if role == "" {
		what := fmt.Sprintf("%s has an EKS Pod Identity association, which --cloud saw but couldn't describe, so its role isn't known. Its Pods ran as that role, which takes precedence over any %s annotation, so on %s it would have none. Export again with --cloud and eks:DescribePodIdentityAssociation allowed, or give it its %s identity in the target profile's map.identities, or choose none if it uses no AWS API",
			ref, irsa, t.tgt.Name, t.tgt.Name)
		if t.decide(Decision{Feature: "identity-trace/" + qualified(o), What: what, Options: []string{NoIdentity}, Basis: Fingerprint(o.Object)}) == NoIdentity {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s uses no AWS identity, as decided", ref))
		}
		return "", true
	}
	what := fmt.Sprintf("%s gets the AWS role %s from an EKS Pod Identity association, which --cloud read, and its Pods call AWS services with it", ref, role)
	// checking if an IRSA annotation names another role, if so its said which one the Pods ran as
	if v := ann[irsa]; v != "" && v != role {
		what += fmt.Sprintf(". Its Pods' containers run as the association's role, which takes precedence over its %s annotation (%s). What reads the annotation itself ran as %s, a Secrets Store CSI mount of an AWS class without usePodIdentity, which translate moves to %s's provider, and an External Secrets store or generator naming this ServiceAccount, asked about in identity-store/%s when the export has one", irsa, v, v, t.tgt.Name, qualified(o))
	}
	dst := clouds(t.m, []platform.Distribution{t.to})
	what += fmt.Sprintf(". keep-source federates the %s cluster to that role, so the same calls work unchanged. Moving to %s services and %s identity is a change to the app, outside SetDrift", t.tgt.Name, dst, text.A(dst))
	if t.decide(Decision{Feature: "identity/" + qualified(o), What: what, Options: []string{KeepSource, LeaveOut}, Default: KeepSource, Basis: Fingerprint([]any{o.Object, role})}) == KeepSource {
		t.kept[o.GetNamespace()+"/"+o.GetName()] = Identity{Namespace: o.GetNamespace(), ServiceAccount: o.GetName(), Cloud: capability.AWS, ID: role, annotations: ann, audience: audienceOf(t.m.Cloud(capability.AWS).Identity, ann)}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s keeps its AWS role %s from its EKS Pod Identity association: in AWS, have the role trust the %s cluster's OIDC issuer for it, as RESTORE.md shows", ref, role, t.tgt.Name))
	}
	return role, true
}

// storeRole takes a ServiceAccount with an EKS Pod Identity association, its IRSA annotation k and the association's role, and asks about the annotation's role when an External Secrets store or generator authenticates as the ServiceAccount
// External Secrets reads the role from the annotation alone, never an association, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:56 and 269-296, and saRefs pins the others,
// so keeping only the association's role would break them, and it's a decision with no default
func (t *translator) storeRole(p *Patch, ref string, o *unstructured.Unstructured, k, role string) {
	v := o.GetAnnotations()[k]
	var stores, known []string
	cluster := false
	all := t.jwtStores["*/"+o.GetName()]
	for i, st := range append(slices.Clone(t.jwtStores[qualified(o)]), all...) {
		// checking if the store's secret-store decision is equivalent, if so it moves to the target's secret manager and doesn't authenticate as this ServiceAccount there
		if t.storeMoves(st) {
			continue
		}
		stores = append(stores, st.GetKind()+" "+qualified(st))
		// checking if it authenticates in the namespace of whatever uses it, if so the users the export shows that would use this ServiceAccount are only told, those in its namespace and cluster-scoped ones
		if i >= len(t.jwtStores[qualified(o)]) {
			cluster = true
			for _, u := range t.storeUsers[st.GetKind()+"/"+st.GetName()] {
				if u.namespace == "" || u.namespace == o.GetNamespace() {
					known = append(known, u.ref)
				}
			}
		}
	}
	stores = slices.Compact(slices.Sorted(slices.Values(stores)))
	if v == "" || v == role || len(stores) == 0 {
		return
	}
	names := esObjects(stores)
	what := fmt.Sprintf("%s has the IRSA role %s (%s) as well as its EKS Pod Identity association's role. The External Secrets %s may authenticate as it, and External Secrets reads the role from the annotation alone, so what authenticated as it ran as %s",
		ref, v, k, names, v)
	if cluster {
		slices.Sort(known)
		known = slices.Compact(known)
		users := "nothing"
		if len(known) > 0 {
			users = strings.Join(known, ", ")
		}
		what += fmt.Sprintf(". A cluster-wide one that names no namespace for its ServiceAccount authenticates as the ServiceAccount of that name in the namespace of whatever uses it. Of what uses one in %s, the export shows %s, and anything else there that uses one authenticates as this ServiceAccount too", o.GetNamespace(), users)
	}
	what += fmt.Sprintf(". keep-source keeps that role for them too, federating the %s cluster to it; leave-out takes the annotation off, and they fail until they authenticate another way", t.tgt.Name)
	switch t.decide(Decision{Feature: "identity-store/" + qualified(o), What: what, Options: []string{KeepSource, LeaveOut}, Basis: Fingerprint([]any{o.Object, stores})}) {
	case KeepSource:
		// kept beside the association's role under a key of its own, so RESTORE.md trusts both and the Pods are still given the association's
		t.kept[qualified(o)+" external-secrets"] = Identity{Namespace: o.GetNamespace(), ServiceAccount: o.GetName(), Cloud: capability.AWS, ID: v, stores: stores, annotations: o.GetAnnotations(), audience: audienceOf(t.m.Cloud(capability.AWS).Identity, o.GetAnnotations())}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s keeps its AWS role %s for the External Secrets %s: in AWS, have the role trust the %s cluster's OIDC issuer for it, as RESTORE.md shows", ref, v, names, t.tgt.Name))
	case LeaveOut:
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
		p.Why = append(p.Why, "its IRSA role "+v+" is left out, as decided, and the External Secrets "+names+" that authenticate as it fail until they authenticate another way")
	}
}

// esObjects names External Secrets stores and generators for people, like stores SecretStore shop/orders, ClusterSecretStore shared, from their kind and name
func esObjects(objs []string) string {
	noun := "stores"
	if slices.ContainsFunc(objs, func(s string) bool {
		return !strings.HasPrefix(s, "SecretStore ") && !strings.HasPrefix(s, "ClusterSecretStore ")
	}) {
		noun = "stores and generators"
	}
	if len(objs) == 1 {
		noun = map[bool]string{true: "store", false: "generator"}[strings.HasPrefix(objs[0], "SecretStore ") || strings.HasPrefix(objs[0], "ClusterSecretStore ")]
	}
	return noun + " " + strings.Join(objs, ", ")
}

// storeMoves tells if an External Secrets store's secret-store decision is equivalent, chosen for the store as it is now, so it moves to the target's secret manager
// only a store has that decision, a generator of the same name never reads it
func (t *translator) storeMoves(o *unstructured.Unstructured) bool {
	if o.GroupVersionKind().Group != "external-secrets.io" || (o.GetKind() != "SecretStore" && o.GetKind() != "ClusterSecretStore") {
		return false
	}
	d, ok := t.chosen["secret-store/"+qualified(o)]
	if !ok || d.Choose != Equivalent {
		return false
	}
	basis := Fingerprint(o.Object)
	if t.mode != ModeMatch {
		basis = Fingerprint([]string{basis, t.mode})
	}
	return d.Basis == "" || d.Basis == basis
}

// esGroup tells if an object is External Secrets', a store, generator or anything else in its API groups, of any version
func esGroup(o *unstructured.Unstructured) bool {
	g := o.GroupVersionKind().Group
	return g == "external-secrets.io" || g == "generators.external-secrets.io"
}

// saRefs takes an object's spec and gives back every serviceAccountRef with a name in it, at any depth, so a provider or generator SetDrift doesn't know is covered too
// External Secrets' providers that read a ServiceAccount's eks.amazonaws.com/role-arn all name it in a serviceAccountRef, pinned at external-secrets/external-secrets@v3.0.0:
// AWS providers/v1/aws/auth/auth.go:85, :198 and :269-296, Vault's AWS IAM auth providers/v1/vault/iamauth/iamauth.go:54 and 164-200 with providers/v1/vault/provider.go:116-124 for its generator,
// and Akeyless providers/v1/akeyless/aws_cloud_id.go:82-105
func saRefs(v any) []map[string]any {
	var out []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["serviceAccountRef"].(map[string]any); ok {
			if name, _ := ref["name"].(string); name != "" {
				out = append(out, ref)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = append(out, saRefs(v[k])...)
		}
	case []any:
		for _, it := range v {
			out = append(out, saRefs(it)...)
		}
	}
	return out
}

// wildcard tells if an External Secrets object authenticates as a ServiceAccount it names in the namespace of whatever uses it, a ClusterSecretStore ref naming no namespace, or any other cluster-scoped kind, like a ClusterGenerator
// a namespaced store or generator uses its own namespace, and a ClusterSecretStore the ref's namespace when it names one, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:278-281
func wildcard(o *unstructured.Unstructured, ref map[string]any) bool {
	if o.GetNamespace() != "" {
		return false
	}
	ns, _ := ref["namespace"].(string)
	return o.GetKind() != "ClusterSecretStore" || ns == ""
}

// jwtStoresOf takes the objects and gives back the External Secrets objects that may authenticate as a ServiceAccount, by the namespace/name of each ServiceAccount they name
// every object in External Secrets' API groups counts, and every serviceAccountRef in its spec, so a provider or generator SetDrift doesn't know never drops the question
// one that authenticates in the namespace of whatever uses it is keyed */name, matching the ServiceAccount in every namespace, so a user the export doesn't show never drops it either
func jwtStoresOf(objs []*unstructured.Unstructured) map[string][]*unstructured.Unstructured {
	out := map[string][]*unstructured.Unstructured{}
	for _, o := range objs {
		if !esGroup(o) {
			continue
		}
		seen := map[string]bool{}
		for _, ref := range saRefs(o.Object["spec"]) {
			ns := o.GetNamespace()
			if wildcard(o, ref) {
				ns = "*"
			} else if ns == "" {
				ns, _ = ref["namespace"].(string)
			}
			key := ns + "/" + ref["name"].(string)
			if !seen[key] {
				seen[key] = true
				out[key] = append(out[key], o)
			}
		}
	}
	return out
}

// storeUser is an External Secrets object the export shows using a store or generator, and its namespace, empty for a cluster-scoped one like a ClusterExternalSecret, which may make users in any
type storeUser struct{ ref, namespace string }

// storeUsersOf takes the objects and gives back, by the kind/name of the store or generator they name, the External Secrets objects the export shows using one, for the decision's text only
// a use is any secretStoreRef, storeRef or generatorRef in the spec, or an item of secretStoreRefs, that names a kind and name, a ref by label selector isn't counted
func storeUsersOf(objs []*unstructured.Unstructured) map[string][]storeUser {
	out := map[string][]storeUser{}
	var walk func(o *unstructured.Unstructured, v any, ref bool)
	walk = func(o *unstructured.Unstructured, v any, ref bool) {
		switch v := v.(type) {
		case map[string]any:
			if ref {
				kind, _ := v["kind"].(string)
				if name, _ := v["name"].(string); kind != "" && name != "" {
					out[kind+"/"+name] = append(out[kind+"/"+name], storeUser{o.GetKind() + " " + qualified(o), o.GetNamespace()})
				}
			}
			for _, k := range slices.Sorted(maps.Keys(v)) {
				walk(o, v[k], k == "secretStoreRef" || k == "secretStoreRefs" || k == "storeRef" || k == "generatorRef")
			}
		case []any:
			for _, it := range v {
				walk(o, it, ref)
			}
		}
	}
	for _, o := range objs {
		if !esGroup(o) {
			continue
		}
		spec := o.Object["spec"]
		walk(o, spec, false)
	}
	return out
}

// podIdentityAgentMayRun tells if the source may have run the EKS Pod Identity Agent, which every association needs, true unless the source's components are known and neither the agent nor EKS Auto Mode, which runs the agent on its own nodes, is among them
// https://docs.aws.amazon.com/eks/latest/userguide/pod-id-agent-setup.html read 2026-12-29
// https://docs.aws.amazon.com/eks/latest/userguide/automode.html read 2026-12-29
func (t *translator) podIdentityAgentMayRun() bool {
	return !t.comps.Known || slices.ContainsFunc(t.comps.Names, func(n string) bool {
		return n == "eks-pod-identity-agent" || n == "eks-auto-mode" || strings.HasPrefix(n, "eks-auto-mode-")
	})
}

// keepIdentity keeps a ServiceAccount's identity of another cloud, the one its annotation k names, so its Pods get what that cloud's webhook would give them
func (t *translator) keepIdentity(ref string, o *unstructured.Unstructured, k string) {
	// invoking keptIdentity to read the identity, its defined in identity.go
	if id, ok := keptIdentity(t.m, o); ok {
		t.kept[o.GetNamespace()+"/"+o.GetName()] = id
	}
	src := clouds(t.m, t.m.ServiceAccountAnnotationOwners(k))
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s keeps its %s identity: in %s, trust the %s cluster's OIDC issuer for it, as RESTORE.md shows", ref, src, src, t.tgt.Name))
}

// secretStore records the decision for an External Secrets store of another platform's secret manager
func (t *translator) secretStore(ref string, o *unstructured.Unstructured) {
	prov, _, _ := unstructured.NestedMap(o.Object, "spec", "provider")
	for _, k := range slices.Sorted(maps.Keys(prov)) {
		owners := t.m.SecretStoreProviderOwners(k)
		// a store of the target's own secret manager reads the target cloud
		if len(owners) > 0 && !t.foreign(owners) {
			t.stores = append(t.stores, storeUse{o: o, cloud: t.tgt.Cloud})
		}
		if !t.foreign(owners) {
			continue
		}
		src, dst := clouds(t.m, owners), clouds(t.m, []platform.Distribution{t.to})
		what := fmt.Sprintf("%s reads secrets from %s's secret manager (provider %s). keep-source keeps reading it, federating the %s cluster to it. equivalent means moving the secrets to %s's secret manager yourself (SetDrift never copies secret values) and pointing the store there", ref, src, k, t.tgt.Name, dst)
		// keep-source reads the source's cloud, equivalent the target's
		cloud := t.cloudOf(owners)
		if t.decide(Decision{Feature: "secret-store/" + qualified(o), What: what, Options: []string{KeepSource, Equivalent}, Default: KeepSource, Basis: Fingerprint(o.Object)}) == Equivalent {
			cloud = t.tgt.Cloud
		}
		t.stores = append(t.stores, storeUse{o: o, cloud: cloud})
	}
}

// clouds writes the clouds of platforms for people, like AWS, for wording about their services
func clouds(m *capability.Map, ds []platform.Distribution) string {
	var out []string
	for _, d := range ds {
		if c := m.CloudName(d); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return strings.Join(out, " and ")
}

// names writes platforms for people, like EKS and AKS
func names(m *capability.Map, ds []platform.Distribution) string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Name()
		if p := m.For(d); p != nil {
			out[i] = p.Name
		}
	}
	return strings.Join(out, " and ")
}

// qualified names an object namespace/name, or name for a cluster-scoped one
func qualified(o *unstructured.Unstructured) string {
	if o.GetNamespace() == "" {
		return o.GetName()
	}
	return o.GetNamespace() + "/" + o.GetName()
}

// qualifiedName is qualified for a patch's object
func qualifiedName(p *Patch) string {
	if p.Namespace == "" {
		return p.Name
	}
	return p.Namespace + "/" + p.Name
}

// escape writes a key for a JSON pointer, ~ as ~0 and / as ~1
func escape(k string) string {
	return strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
}

// formatParams writes parameters as k=v, sorted
func formatParams(p map[string]string) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(p)) {
		out = append(out, k+"="+p[k])
	}
	return strings.Join(out, ", ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
