// Package capability knows what belongs to each cloud's Kubernetes, the names and markers only that platform acts on, like a load balancer class, a storage provisioner or an identity annotation
// its the capability map of v0.3.0, as data, one YAML file per platform under platforms/
// Misfits uses it to find the objects that name something the target platform doesnt have, so they would apply cleanly there and not work
package capability

import (
	"embed"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
)

//go:embed platforms/*.yaml clouds/*.yaml policies.yaml features.yaml permissions.yaml locations.yaml keys/*.yaml secretsources.yaml
var files embed.FS

// Platform is one platform's markers, read from its YAML file
type Platform struct {
	// Distribution is the platform, like eks, matching platform.Distribution
	Distribution platform.Distribution `json:"distribution"`
	// Name is how its written for people, like EKS
	Name string `json:"name"`
	// Cloud is the id of the cloud the platform runs on, like aws, a file under clouds/, or none
	Cloud string `json:"cloud"`
	// Aliases are what --to accepts for it besides its distribution, like aws for eks
	Aliases []string `json:"aliases,omitempty"`
	// Code is the platform's short code in a translation's name, like e for EKS in te2g (EKS to GKE)
	Code string `json:"code"`
	// Variants are the kinds of cluster the platform comes in, like EKS standard and Auto Mode, the first is its default and what a translation writes without a target profile naming another
	Variants  []Variant `json:"variants"`
	Markers   Markers   `json:"markers"`
	Translate Translate `json:"translate"`
	// CloudResources are the operators on this cloud that create and manage real cloud resources from objects in the cluster, like ACK
	CloudResources []CloudResourceOperator `json:"cloudResources,omitempty"`
	// ConfigMaps are the kube-system ConfigMaps the platform's own components keep, like EKS's coredns
	ConfigMaps []OwnConfigMap `json:"ownConfigMaps,omitempty"`
	// ReadConfigMaps are kube-system ConfigMaps of yours the platform's components read, like AKS's coredns-custom
	ReadConfigMaps []ReadConfigMap `json:"readConfigMaps,omitempty"`
}

// Variant is one kind of cluster a platform comes in, and what a translation writes differently for it than for the platform's default
type Variant struct {
	// Name is how a target profile names it, like auto-mode
	Name string `json:"name"`
	// Title is how people read it, like Autopilot, Name when empty
	Title string `json:"title,omitempty"`
	// Provisioners replace a provisioner the platform writes with the variant's, like Auto Mode's EBS driver with the standard one, in every class and the snapshot driver
	Provisioners map[string]string `json:"provisioners,omitempty"`
	// LoadBalancerClass is the variant's load balancer class in place of the platform's
	LoadBalancerClass string `json:"loadBalancerClass,omitempty"`
	// NoNodePools says the variant has no node pools a workload can select, like GKE Autopilot, so a pool label is dropped with a note
	NoNodePools bool `json:"noNodePools,omitempty"`
	// Network is the create command's network flags, for a platform whose command SetDrift writes, like AKS's
	Network string `json:"network,omitempty"`
	// NoDefaultClass says the variant's clusters come with no default StorageClass, like EKS's, so claims naming no class need one
	NoDefaultClass bool `json:"noDefaultClass,omitempty"`
	// EnforcesNetworkPolicies says the variant's clusters enforce NetworkPolicies from the start, like GKE Autopilot's Dataplane V2
	EnforcesNetworkPolicies bool `json:"enforcesNetworkPolicies,omitempty"`
	// IngressClass is the IngressClass and its params the variant's clusters don't come with and its Ingresses need, like Auto Mode's, nil when its controller brings its own
	IngressClass *IngressClassWrite `json:"ingressClass,omitempty"`
}

// Gateway is the exposure each of a platform's GatewayClasses builds a Gateway with, by class name, and its internal class for one kept off the internet
type Gateway struct {
	Classes       map[string]string `json:"classes"`
	InternalClass string            `json:"internalClass,omitempty"`
}

// IngressClassWrite is an IngressClass a translation writes for the platform's class, with the params object it names
type IngressClassWrite struct {
	Controller string `json:"controller"`
	// ParamsAPIVersion and ParamsKind are the params object's, Params its spec
	ParamsAPIVersion string         `json:"paramsAPIVersion,omitempty"`
	ParamsKind       string         `json:"paramsKind,omitempty"`
	Params           map[string]any `json:"params,omitempty"`
}

// VariantNames gives back the names of the platform's variants, in order
func (p *Platform) VariantNames() []string {
	var out []string
	for _, v := range p.Variants {
		out = append(out, v.Name)
	}
	return out
}

// Variant gives back the variant of that name, the default for an empty name, nil when the platform has none of that name
func (p *Platform) Variant(name string) *Variant {
	for i := range p.Variants {
		if p.Variants[i].Name == name || (name == "" && i == 0) {
			return &p.Variants[i]
		}
	}
	return nil
}

// CloudResourceOperator is an operator that creates a real cloud resource for each of its objects, like an S3 bucket for an ACK Bucket, and keeps managing it
// its objects are never applied to a second cluster on their own, two controllers would manage one resource, and deleting the object from either can delete the resource
type CloudResourceOperator struct {
	// Name is how its written for people, like AWS Controllers for Kubernetes (ACK)
	Name string `json:"name"`
	// GroupSuffixes recognize its API groups, the group itself or a suffix after a dot, ExceptSuffixes are groups under them that arent its own
	GroupSuffixes  []string `json:"groupSuffixes"`
	ExceptSuffixes []string `json:"exceptSuffixes,omitempty"`
	// ExceptKinds are kinds that are its own install and config objects or another product's objects rather than cloud resources
	// a bare kind, like Crossplane's ProviderConfig, matches only in its root groups, the GroupSuffixes themselves, and a group/Kind entry, like storage.azure.com/Cache, matches only that group
	ExceptKinds []string `json:"exceptKinds,omitempty"`
	// Retain is the setting that makes deleting an object leave its cloud resource in place
	Retain Setting `json:"retain"`
	// Adopt is the setting that makes an object on another cluster take over the existing resource instead of creating one, empty when the operator takes it over by itself, AdoptNote says how
	Adopt     *Setting `json:"adopt,omitempty"`
	AdoptNote string   `json:"adoptNote"`
	// StayKinds are held-back kinds that are never applied to another cluster, like ACK's AdoptedResource, which only points at an object the operator makes, StayNote says why and what moves instead
	// they match as ExceptKinds do, a bare kind only in the root groups
	StayKinds []string `json:"stayKinds,omitempty"`
	StayNote  string   `json:"stayNote,omitempty"`
}

// Stays tells if an object of a group and kind is one of StayKinds, held back but never applied to another cluster
func (o *CloudResourceOperator) Stays(group, kind string) bool {
	return slices.Contains(o.StayKinds, group+"/"+kind) || (slices.Contains(o.GroupSuffixes, group) && slices.Contains(o.StayKinds, kind))
}

// Setting is an annotation or a spec field set to a value
type Setting struct {
	// Annotation or Field, a dotted path like spec.deletionPolicy, is what gets set
	Annotation string `json:"annotation,omitempty"`
	Field      string `json:"field,omitempty"`
	Value      string `json:"value"`
}

// String writes the setting as a person sets it, like the annotation services.k8s.aws/deletion-policy: retain
func (s Setting) String() string {
	if s.Annotation != "" {
		return "the annotation `" + s.Annotation + ": " + s.Value + "`"
	}
	return "`" + s.Field + ": " + s.Value + "`"
}

// matches tells if an API group is this operator's
func (o *CloudResourceOperator) matches(group string) bool {
	under := func(sfx []string) bool {
		return slices.ContainsFunc(sfx, func(s string) bool { return group == s || strings.HasSuffix(group, "."+s) })
	}
	return group != "" && under(o.GroupSuffixes) && !under(o.ExceptSuffixes)
}

// manages tells if an object of a group and kind is one of this operator's cloud resources, not one of its own install or config objects
func (o *CloudResourceOperator) manages(group, kind string) bool {
	return o.matches(group) && !o.excepts(group, kind)
}

// excepts tells if a kind in a group is one of ExceptKinds, a bare kind in a root group or a group/Kind entry for exactly that group
func (o *CloudResourceOperator) excepts(group, kind string) bool {
	return slices.Contains(o.ExceptKinds, group+"/"+kind) || (slices.Contains(o.GroupSuffixes, group) && slices.Contains(o.ExceptKinds, kind))
}

// CloudResourceOperator gives back the operator whose cloud resource an object of a group and kind is, and its platform, nil when its no cloud-resource operator's
func (m *Map) CloudResourceOperator(group, kind string) (*CloudResourceOperator, *Platform) {
	for i := range m.Platforms {
		for j := range m.Platforms[i].CloudResources {
			if m.Platforms[i].CloudResources[j].manages(group, kind) {
				return &m.Platforms[i].CloudResources[j], &m.Platforms[i]
			}
		}
	}
	return nil, nil
}

// Translate holds how a translation reads this platform's settings and writes them for it
type Translate struct {
	// Dir is where a translation for this platform goes in an export, like platform/gcp/gke
	Dir     string        `json:"dir"`
	Storage []StorageTier `json:"storage,omitempty"`
	// Network is the limits on the target cluster's pod and Service ranges, what a translation keeping the source's is checked against
	Network Network `json:"network"`
	// DefaultClass is the StorageClass a new cluster of the platform marks default, which --mode target-defaults writes, nil when the platform names none
	DefaultClass *DefaultClass `json:"defaultClass,omitempty"`
	// BuiltinClasses are the StorageClasses claims of this platform name without the input holding them, read when a claim's class isn't in the export
	BuiltinClasses []BuiltinClass `json:"builtinClasses,omitempty"`
	LoadBalancer   LoadBalancer   `json:"loadBalancer"`
	Ingress        Ingress        `json:"ingress"`
	// Gateway is how the platform's Gateway API classes build a Gateway's exposure, nil where SetDrift knows none of its classes
	Gateway *Gateway `json:"gateway,omitempty"`
	// StorageBySize is what a disk type whose performance is its size's gives at each size, by the tier parameter's value, like Premium_LRS, so a class moved to or from one is compared at its claims' sizes
	StorageBySize map[string]SizePerformance `json:"storageBySize,omitempty"`
	// AccessEffects says what each of its load balancer and Ingress annotations does to who can connect, read in effects.go
	AccessEffects AccessEffects `json:"accessEffects"`
	// SnapshotDriver is the VolumeSnapshotClass driver of the platform's block storage
	SnapshotDriver string          `json:"snapshotDriver,omitempty"`
	Nodes          NodeTranslation `json:"nodes"`
	// DiskCache says what the platform offers for a disk cache on the node, for a note when a source class sets one
	DiskCache string `json:"diskCache,omitempty"`
	// DiskName is what its block storage's disks are called, like an AWS EBS volume, for the volumes that stay behind
	DiskName string `json:"diskName"`
	// OIDCIssuerCommand prints a new cluster's OIDC issuer, for the clouds that trust it
	OIDCIssuerCommand string `json:"oidcIssuerCommand"`
	// Images is how RESTORE.md copies images to the platform's registry
	Images ImageCopy `json:"images"`
	// CreateCommand is the strategy that writes RESTORE.md's command creating the target cluster, none where it points to the cloud's docs
	CreateCommand string `json:"createCommand"`
	// NetworkPolicy is how the platform enforces NetworkPolicies
	NetworkPolicy NetworkPolicy `json:"networkPolicy"`
	// LeaveOut are the platform's own objects, which nothing reads on another, left out of a translation to another
	LeaveOut []OwnObject `json:"leaveOut,omitempty"`
	// KeyDefaults says what the code does with a key whose docs say otherwise, like a default or a spelling, said when a translation drops the key, so the target is set to what the source had
	// a key with a placeholder, like {port}, matches any value there, and a parameter matches in any case, as the drivers read them
	KeyDefaults map[string]string `json:"keyDefaults,omitempty"`
	// DefaultDeny are the Pod labels that make the platform deny a Pod's traffic with no NetworkPolicy object, like AKS's enable-default-deny
	DefaultDeny []PodDefaultDeny `json:"defaultDeny,omitempty"`
}

// PodDefaultDeny is a Pod label the platform reads to deny the Pod's ingress and egress itself
type PodDefaultDeny struct {
	// Label is the key, Bool the value turning it on, read with strconv.ParseBool
	Label string `json:"label"`
	Bool  string `json:"bool"`
	// What says where it applies, for the decision
	What string `json:"what"`
	// Nodes are the node labels a Pod must be pinned to, by nodeSelector or required node affinity, for the platform to enforce it, like Windows nodes, empty for every Pod
	Nodes map[string]string `json:"nodes,omitempty"`
	// Mark is a node label the nodes must carry too, whatever its value, for the platform to enforce it, like AKS's SwiftV2 node pools', read from the snapshot's node counts by the node's kubernetes.io/os, so it must be one inventory.MarkLabels lists
	Mark string `json:"mark,omitempty"`
	// UnsureWith are Pod labels whose presence may take the Pod out of the label's reach, like AKS's SwiftV2 Pods with a network interface of their own, so the decision has no default
	UnsureWith []string `json:"unsureWith,omitempty"`
}

// StorageTier is one kind of storage on a platform, how a StorageClass for it is recognized and how one is written
// tiers are matched by capability, the same tier name on two platforms means the same kind of disk or share
type StorageTier struct {
	// Tier names the kind of storage, hdd, general-ssd, premium-ssd, extreme or shared-file
	Tier string `json:"tier"`
	// Provisioners and the Parameter with one of its Values recognize a class of this tier, matched without regard to case
	Provisioners []string `json:"provisioners"`
	Parameter    string   `json:"parameter,omitempty"`
	Values       []string `json:"values,omitempty"`
	// Default means a class of one of these provisioners without the parameter is this tier, as the driver's default
	Default bool `json:"default,omitempty"`
	// DriverDefault is the Parameter's value the driver takes when a class doesn't set it, like disk.csi.azure.com's StandardSSD_LRS, read for what such a class gives, empty when the tier's provisioners differ
	DriverDefault string `json:"driverDefault,omitempty"`
	// Class is what a StorageClass of this tier is written as on this platform
	Class StorageClass `json:"class"`
	// Performance names the class's IOPS and throughput parameters and their limits, so a source class's values carry over, nil when the platform's class sets none
	Performance *Performance `json:"performance,omitempty"`
	// PromoteAbove and Promote write the tier Promote instead when the carried IOPS are above PromoteAbove, like AKS's Ultra Disk above Premium SSD v2's maximum
	PromoteAbove int    `json:"promoteAbove,omitempty"`
	Promote      string `json:"promote,omitempty"`
	// MinSizeGi is the smallest volume the class gives, and Fallback the tier written instead when a claim of the class asks for less, like st1's 125 GiB
	MinSizeGi int    `json:"minSizeGi,omitempty"`
	Fallback  string `json:"fallback,omitempty"`
	// Needs is what the tier's disks need of the nodes that most clusters don't have, like Hyperdisk Extreme's machine types of 60 vCPUs or more or Ultra Disk's node pool,
	// a class of the tier is never written without asking, since its claims would hang at attach on any other node, empty for a tier any node attaches
	Needs string `json:"needs,omitempty"`
	// Cost is how the tier's disks bill, said with Needs when it's asked about
	Cost string `json:"cost,omitempty"`
	// Attach is what a node needs to attach the tier's disks that some clusters don't have, said in a note when the class is written, like Premium SSD v2's zonal nodes, empty for none
	Attach string `json:"attach,omitempty"`
	// ZoneRedundant are values of Parameter whose disks are kept in several zones, which a translation says loudly when the target's aren't
	ZoneRedundant []string `json:"zoneRedundant,omitempty"`
	// ZoneParameter is a second parameter read for ZoneRedundant's values, like GKE's replication-type beside its type
	ZoneParameter string `json:"zoneParameter,omitempty"`
	// Redundant is the class this tier is written as when its disks must stay in several zones, like GKE's regional persistent disk, nil when the platform keeps a disk in one zone
	Redundant *StorageClass `json:"redundant,omitempty"`
	// NonZonal is the class written instead when the target profile names no zones, for a class whose disks attach only to VMs in a zone, nil when any VM takes them
	// its performance is the disk size's, so none carries
	NonZonal *StorageClass `json:"nonZonal,omitempty"`
	// TypeUnknown means the disk type a class of this entry provisions is picked when it's made, like GKE's dynamic by the node's machine, so what a source disk of it had isn't known, and a move from it asks
	TypeUnknown bool `json:"typeUnknown,omitempty"`
	// MayComeOutAs is a disk type the class may provision that takes no IOPS or throughput, like pd-balanced for GKE's dynamic class on a machine without Hyperdisk, empty when it always takes them
	// a VolumeAttributesClass setting them on such a disk is refused, so its claim stays Pending
	MayComeOutAs string `json:"mayComeOutAs,omitempty"`
	// RedundantPerformance is what Redundant's disks get, its baseline, and the parameters it takes, nil when it takes none and its baseline isn't documented
	// source-floor writes Redundant only when it holds the source's IOPS and throughput, or the baseline its disks got, else the zones are asked about
	RedundantPerformance *Performance `json:"redundantPerformance,omitempty"`
	// BySize says, by the value of Parameter, a disk type whose performance goes by its size, which the default class path of source-floor can't carry, "" for a class without it
	BySize map[string]string `json:"bySize,omitempty"`
	// ZoneByHand is how to keep the tier's disks in several zones by hand, with its caveats, when translate can't write it, like AKS's ZRS disks, which only regions with zones have
	ZoneByHand string `json:"zoneByHand,omitempty"`
	// Shape are the class's own parameters that make it this tier, not a user's tuning, so a translation doesn't list them as not carried, like GKE's pd-type
	Shape []string `json:"shape,omitempty"`
	// ZoneValues are the values of ZoneParameter SetDrift knows, like GKE's none and regional-pd, a value outside them is never printed
	ZoneValues []string `json:"zoneValues,omitempty"`
	// HostCache is the parameter that sets a cache for the disk on its node, like Azure's cachingMode, HostCacheOff its values that leave it off and HostCacheOn those that turn it on
	// a value in neither is never printed
	HostCache    string   `json:"hostCache,omitempty"`
	HostCacheOff []string `json:"hostCacheOff,omitempty"`
	HostCacheOn  []string `json:"hostCacheOn,omitempty"`
	// Builds are the parameters that have the driver build or name cloud resources outside the cluster, like Azure Files' storage account, each with what it is
	Builds map[string]string `json:"builds,omitempty"`
	// Encryption is the parameter of the tier's class that asks for encryption at rest, set in the class, which a decision can take off, empty when the tier has none
	Encryption string `json:"encryption,omitempty"`
	// Setup says what to set up on the platform for the tier's storage, for a decision when its the target and the source's class built its own
	Setup string `json:"setup,omitempty"`
}

// BuiltinClass is a StorageClass known by its name on a platform, one its clusters come with or the name its docs give, so a claim naming it can be translated without the class in the export
type BuiltinClass struct {
	// Name is the class's name, like managed-csi
	Name string `json:"name"`
	// Class is what the class is, its provisioner and parameters
	Class StorageClass `json:"class"`
	// OnCluster means a new cluster of the platform comes with it, so a translation to the platform needs to write nothing for it
	OnCluster bool `json:"onCluster,omitempty"`
	// SourceOnly means the name is read as this platform's only when the source is the platform, since others use it too, like GKE's standard, kind's default
	SourceOnly bool `json:"sourceOnly,omitempty"`
	// VolumeBindingMode and AllowVolumeExpansion are the class's own, when they arent the API server's defaults, Immediate and unset
	// a class by its name that sets them the same is still the built-in
	VolumeBindingMode    string `json:"volumeBindingMode,omitempty"`
	AllowVolumeExpansion bool   `json:"allowVolumeExpansion,omitempty"`
	// Zoned is the class a cluster in availability zones comes with instead, from a Kubernetes version on, like AKS's ZRS disks from 1.29, nil when the class is the same everywhere
	Zoned *ZonedClass `json:"zoned,omitempty"`
	// Since is the Kubernetes version clusters come with it from, like 1.35 for AKS's managed-csi-premium-v2, empty when every supported version does
	Since string `json:"since,omitempty"`
}

// ZonedClass is the class a built-in is on a cluster in availability zones, from a Kubernetes version on
type ZonedClass struct {
	// From is the first Kubernetes minor version, like 1.29
	From string `json:"from"`
	// Class is the driver and parameters there, the driver the built-in's when empty
	Class StorageClass `json:"class"`
}

// Known tells if the built-in's driver and parameters are documented, a built-in without them guards its name only: a class or claim by it is asked about, never guessed
func (b *BuiltinClass) Known() bool {
	return b != nil && b.Class.Provisioner != "" && len(b.Class.Parameters) > 0
}

// ZonedParameters gives back the parameters the built-in has on a cluster in availability zones, nil when its the same everywhere
func (b *BuiltinClass) ZonedParameters() map[string]string {
	if b == nil || b.Zoned == nil {
		return nil
	}
	return b.Zoned.Class.Parameters
}

// DefaultClass is the StorageClass a new cluster of a platform marks default, by its name and tier
type DefaultClass struct {
	// Name is the class's name on a new cluster, like standard-rwo, empty when the platform marks none default
	Name string `json:"name,omitempty"`
	// Marked is the name of the class a new cluster really marks default, when its another with the same disks, like AKS's default beside managed-csi, empty when its Name
	Marked string `json:"marked,omitempty"`
	// Tier is the storage tier it is, and Class how it's written, the tier's class when nil
	Tier  string        `json:"tier"`
	Class *StorageClass `json:"class,omitempty"`
	// Performance is what a disk of it gets, source-floor writes another class for a source that had more
	Performance *Performance `json:"performance,omitempty"`
}

// Performance is how a class sets its disks' IOPS and throughput
type Performance struct {
	// IOPS and Throughput are the parameter names, IOPSPerGi a parameter that sets IOPS by size instead, which no other platform reads
	IOPS       string `json:"iops,omitempty"`
	Throughput string `json:"throughput,omitempty"`
	IOPSPerGi  string `json:"iopsPerGi,omitempty"`
	// ThroughputUnit is the suffix the throughput value is written with, like GKE's Mi, empty for a bare number
	ThroughputUnit string `json:"throughputUnit,omitempty"`
	// ThroughputDecimal means the throughput is in MB/s of 10^6 bytes, like Azure's disks, otherwise its in MiB/s, like EBS's and GKE's
	ThroughputDecimal bool `json:"throughputDecimal,omitempty"`
	// Quantity means the driver reads its IOPS and throughput as Kubernetes quantities, like GKE's, so 250Mi, 0.25Gi and 262144000 are all 250 MiB/s and 3k is 3,000 IOPS, each rounded up
	// otherwise theyre whole numbers only, like EBS's and Azure Disk's, whose drivers refuse a unit
	Quantity bool `json:"quantity,omitempty"`
	// MaxIOPS and MaxThroughput are the most a disk of the class takes, a carried value above them is capped and said
	MaxIOPS       int `json:"maxIOPS,omitempty"`
	MaxThroughput int `json:"maxThroughput,omitempty"`
	// BaseIOPS and BaseThroughput are what a disk of the class gets without them set, a source value equal to them isn't carried, the target's class gives the same
	BaseIOPS       int `json:"baseIOPS,omitempty"`
	BaseThroughput int `json:"baseThroughput,omitempty"`
	// PerIOPS is the throughput the IOPS give, the most of each rate's, a class that takes a throughput is written with no more, like gp3's 0.25 MiB/s per IOPS, one that takes none gets it, like io2's
	PerIOPS []Rate `json:"perIOPS,omitempty"`
	// PerThroughput is the IOPS the throughput gives, the most of each rate's, for a class that takes no IOPS, like Hyperdisk Throughput's 4 per MiB/s up to 9,600
	PerThroughput []Rate `json:"perThroughput,omitempty"`
	// PerNode says when the baseline is shared by every disk of the type on a node, said when the class is written
	PerNode string `json:"perNode,omitempty"`
	// Dropped says when a disk of the class takes neither value and gets the baseline, so only the baseline is sure
	Dropped string `json:"dropped,omitempty"`
	// MaxIOPSPerGi is the most IOPS a disk takes for each GiB of its size, its BaseIOPS taken at any size, and MaxThroughputPerIOPS the most throughput it takes for each IOPS set,
	// in the class's unit, like gp3's and Premium SSD v2's 500 and 0.25, so a class raised to hold a source disk's performance is one every claim of it provisions with, zero when SetDrift doesn't raise the class
	MaxIOPSPerGi         int     `json:"maxIOPSPerGi,omitempty"`
	MaxThroughputPerIOPS float64 `json:"maxThroughputPerIOPS,omitempty"`
	// RateAboveGi is the size, in GiB, at or below which neither rate applies, a disk that small taking only its BaseIOPS and BaseThroughput, like Premium SSD v2's 6, zero when the rates apply at any size
	RateAboveGi int `json:"rateAboveGi,omitempty"`
	// BaseIOPSByGi means a disk too small for its BaseIOPS at MaxIOPSPerGi gets only MaxIOPSPerGi a GiB, like Hyperdisk Balanced's 2,000 IOPS at 4 GiB, otherwise its BaseIOPS hold at any size, like gp3's
	BaseIOPSByGi bool `json:"baseIOPSByGi,omitempty"`
	// MinThroughputPerIOPS is the least throughput a disk takes for each IOPS set, in the class's unit, like Hyperdisk Balanced's 1/256 MiB/s, a throughput set below it is refused, zero when there's none
	MinThroughputPerIOPS float64 `json:"minThroughputPerIOPS,omitempty"`
	// MinIOPS and MinIOPSPerGi are the least IOPS a disk takes, in all and for each GiB of its size, like Hyperdisk Extreme's 128 and 2 a GiB, an IOPS set below them refused
	MinIOPS      int     `json:"minIOPS,omitempty"`
	MinIOPSPerGi float64 `json:"minIOPSPerGi,omitempty"`
	// DefaultIOPSPerGi and DefaultThroughputPerGi are what a disk above DefaultAboveGi GiB gets for each GiB when its class sets none, on top of BaseIOPS and BaseThroughput,
	// like Hyperdisk Balanced's 6 IOPS and 1.5 MiB/s, capped at MaxIOPS and MaxThroughput, zero when a disk gets only its baseline
	DefaultIOPSPerGi       float64 `json:"defaultIOPSPerGi,omitempty"`
	DefaultThroughputPerGi float64 `json:"defaultThroughputPerGi,omitempty"`
	DefaultAboveGi         int     `json:"defaultAboveGi,omitempty"`
	// ThroughputByIOPS is the throughput a disk gets from its IOPS when the class takes no throughput, in the class's unit, like io2's 0.256 MiB/s an IOPS up to 4,000, each step for IOPS up to its UpToIOPS
	ThroughputByIOPS []IOPSThroughput `json:"throughputByIOPS,omitempty"`
	// Attributes are the names a VolumeAttributesClass gives the IOPS and throughput, and the throughput's unit, when the driver's differ from its StorageClass's, empty when theyre the same
	Attributes *Attributes `json:"attributes,omitempty"`
}

// IOPSThroughput is one step of the throughput a disk gets from its IOPS, PerIOPS for each IOPS up to UpToIOPS, capped at Max
type IOPSThroughput struct {
	UpToIOPS int     `json:"upToIOPS"`
	PerIOPS  float64 `json:"perIOPS"`
	Max      int     `json:"max"`
}

// ThroughputFor is the throughput a disk gets from iops IOPS, in the class's unit, ok false when its throughput doesn't come from its IOPS or iops is above every step
// source rounds up, so what the source's disk gave is never read as less, and the target's rounds down, so what it gives is never read as more
func (p *Performance) ThroughputFor(iops int, source bool) (thr int, ok bool) {
	if p == nil || iops <= 0 {
		return 0, false
	}
	for _, s := range p.ThroughputByIOPS {
		if iops <= s.UpToIOPS {
			v := math.Floor(s.PerIOPS * float64(iops))
			if source {
				v = math.Ceil(s.PerIOPS * float64(iops))
			}
			return min(int(v), s.Max), true
		}
	}
	return 0, false
}

// MaxIOPSAt is the most IOPS a disk of gi GiB takes, by MaxIOPS, MaxIOPSPerGi, BaseIOPSByGi and RateAboveGi, zero when nothing limits it, gi 0 when its size isn't known
func (p *Performance) MaxIOPSAt(gi int) int {
	if p == nil {
		return 0
	}
	lim := p.MaxIOPS
	lower := func(v int) {
		if lim == 0 || v < lim {
			lim = v
		}
	}
	if gi > 0 && p.MaxIOPSPerGi > 0 {
		per := p.MaxIOPSPerGi * gi
		if !p.BaseIOPSByGi {
			per = max(per, p.BaseIOPS)
		}
		lower(per)
	}
	if gi > 0 && gi <= p.RateAboveGi {
		lower(p.BaseIOPS)
	}
	return lim
}

// MinIOPSAt is the least IOPS a disk of gi GiB takes set, by MinIOPS, MinIOPSPerGi, and BaseIOPSAt where BaseIOPSByGi says set IOPS start at the baseline, like Hyperdisk Balanced's 3,000 from 6 GiB
func (p *Performance) MinIOPSAt(gi int) int {
	if p == nil {
		return 0
	}
	low := p.MinIOPS
	if gi > 0 {
		low = max(low, int(math.Ceil(p.MinIOPSPerGi*float64(gi))))
		if p.BaseIOPSByGi {
			low = max(low, p.BaseIOPSAt(gi))
		}
	}
	return low
}

// DefaultAt is the IOPS and throughput a disk of gi GiB gets when its class sets neither, its baseline, and above DefaultAboveGi its default rates a GiB on top, ok false when they don't go by its size there
func (p *Performance) DefaultAt(gi int) (iops, thr int, ok bool) {
	if p == nil {
		return 0, 0, false
	}
	iops, thr = p.BaseIOPSAt(gi), p.BaseThroughput
	if gi <= p.DefaultAboveGi || p.DefaultIOPSPerGi == 0 && p.DefaultThroughputPerGi == 0 {
		return iops, thr, false
	}
	iops += int(math.Floor(p.DefaultIOPSPerGi * float64(gi)))
	thr += int(math.Floor(p.DefaultThroughputPerGi * float64(gi)))
	if p.MaxIOPS > 0 {
		iops = min(iops, p.MaxIOPS)
	}
	if p.MaxThroughput > 0 {
		thr = min(thr, p.MaxThroughput)
	}
	return iops, thr, true
}

// BaseIOPSAt is the IOPS a disk of gi GiB gets without them set, its BaseIOPS, or less where BaseIOPSByGi holds a small disk to MaxIOPSPerGi
func (p *Performance) BaseIOPSAt(gi int) int {
	if p == nil {
		return 0
	}
	if p.BaseIOPSByGi && gi > 0 && p.MaxIOPSPerGi > 0 {
		return min(p.BaseIOPS, p.MaxIOPSPerGi*gi)
	}
	return p.BaseIOPS
}

// SizePerformance is what a disk type gives by its size, each size the smallest disk Azure, or another cloud, provisions for a claim up to it
// a disk type listed with no sizes goes by its size too, and SetDrift doesn't know what it gives, so a class moved to or from it is asked about
type SizePerformance struct {
	// ThroughputDecimal means the throughput is in MB/s of 10^6 bytes, like Azure's disks, otherwise its in MiB/s
	ThroughputDecimal bool `json:"throughputDecimal,omitempty"`
	// UpTo means the figures are the most a disk gives, not what it's guaranteed, like Azure's Standard SSD and HDD, so on the target SetDrift can't say it holds anything
	UpTo bool `json:"upTo,omitempty"`
	// Bursts means a disk bursts above the figures for a while, like gp2's and st1's credits, which SetDrift doesn't count, its baseline compared on both sides, and a decision says so
	Bursts bool `json:"bursts,omitempty"`
	// Sizes are in order of size, a disk above the largest is one SetDrift doesn't know
	Sizes []DiskSize `json:"sizes"`
}

// DiskSize is one size of a disk type, what a disk up to UpToGi gives, IOPS and Throughput plus the per-GiB rates for each GiB, capped at the maximums
// a value with neither a number nor a rate is one the cloud doesn't say, like gp2's throughput between 170 and 334 GiB, which only bursts to 250 MiB/s
type DiskSize struct {
	UpToGi          int     `json:"upToGi"`
	IOPS            int     `json:"iops,omitempty"`
	Throughput      int     `json:"throughput,omitempty"`
	IOPSPerGi       float64 `json:"iopsPerGi,omitempty"`
	ThroughputPerGi float64 `json:"throughputPerGi,omitempty"`
	MaxIOPS         int     `json:"maxIOPS,omitempty"`
	MaxThroughput   int     `json:"maxThroughput,omitempty"`
	// WriteIOPSPerGi and MaxWriteIOPS are the rate and most for writes, when the cloud gives writes more than reads, like pd-standard's,
	// read on the source, where the workload may have used them, the target is read at the reads' lower rate
	WriteIOPSPerGi float64 `json:"writeIOPSPerGi,omitempty"`
	MaxWriteIOPS   int     `json:"maxWriteIOPS,omitempty"`
	// MaxReadThroughput is the most throughput for reads, when the cloud gives reads more than writes, like pd-standard's 1,200 MiB/s to its writes' 400,
	// read on the source, where the workload may have used it, the target is read at MaxThroughput, the writes' lower most
	MaxReadThroughput int `json:"maxReadThroughput,omitempty"`
	// SharedIOPS and SharedThroughput are a baseline the instance's disks of the type share, added to the rates, like pd-balanced's 3,000 IOPS and 140 MiB/s,
	// read on the source as what one disk may have had, up to them, the target is read at its rates alone, what a disk is sure of beside others
	SharedIOPS       int `json:"sharedIOPS,omitempty"`
	SharedThroughput int `json:"sharedThroughput,omitempty"`
	// ThroughputUpTo means the throughput is the most a disk gives, not what it's sure of, like gp2's 128 MiB/s up to 170 GiB, read on the source and not known on the target, as a table's UpTo
	ThroughputUpTo bool `json:"throughputUpTo,omitempty"`
}

// Gives is what a disk of gi GiB of this size gives, its IOPS and throughput, each ok false when the cloud doesn't say
// source is true when it's the source's disk, whose writes count where they're higher than its reads, and its shared baseline, its reads' higher throughput and its "up to" throughput count too
func (d DiskSize) Gives(gi int, source bool) (iops, thr int, iopsOK, thrOK bool) {
	at := func(base int, rate float64, most int) (int, bool) {
		if base == 0 && rate == 0 {
			return 0, false
		}
		// rounding up on the source, so what it gave is never read as less, and down on the target, so what it gives is never read as more
		per := math.Floor(rate * float64(gi))
		if source {
			per = math.Ceil(rate * float64(gi))
		}
		v := base + int(per)
		if most > 0 && v > most {
			v = most
		}
		return v, true
	}
	base, thrBase, thrMost := d.IOPS, d.Throughput, d.MaxThroughput
	// checking if it's the source's disk, if so the shared baseline and the reads' higher throughput count, as what the workload may have had
	if source {
		base, thrBase = base+d.SharedIOPS, thrBase+d.SharedThroughput
		if d.MaxReadThroughput > 0 {
			thrMost = d.MaxReadThroughput
		}
	}
	iops, iopsOK = at(base, d.IOPSPerGi, d.MaxIOPS)
	if w, ok := at(base, d.WriteIOPSPerGi, d.MaxWriteIOPS); source && ok && w > iops {
		iops, iopsOK = w, true
	}
	thr, thrOK = at(thrBase, d.ThroughputPerGi, thrMost)
	// checking if the throughput is only the most the target's disk gives, if so it isn't known
	if !source && d.ThroughputUpTo {
		thr, thrOK = 0, false
	}
	return iops, thr, iopsOK, thrOK
}

// At gives back what a disk of gi GiB gives, the first size holding it, ok false when it's above the largest
func (s SizePerformance) At(gi int) (DiskSize, bool) {
	for _, d := range s.Sizes {
		if gi <= d.UpToGi {
			return d, true
		}
	}
	return DiskSize{}, false
}

// BySize gives back the size table of a tier parameter's value, matched without regard to case, ok false when its performance isn't its size's
func (t *Translate) BySize(value string) (SizePerformance, bool) {
	for k, v := range t.StorageBySize {
		if strings.EqualFold(k, value) {
			return v, true
		}
	}
	return SizePerformance{}, false
}

// Rate is throughput for each IOPS, in the class's unit, up to Max, none when zero
type Rate struct {
	Rate float64 `json:"rate"`
	Max  int     `json:"max,omitempty"`
}

// ThroughputAt gives back the throughput n IOPS give by PerIOPS, zero when it has none
func (pf *Performance) ThroughputAt(n int) int {
	best := 0
	for _, r := range pf.PerIOPS {
		v := int(math.Floor(float64(n)*r.Rate + 1e-9))
		if r.Max > 0 {
			v = min(v, r.Max)
		}
		best = max(best, v)
	}
	return best
}

// IOPSAt gives back the IOPS throughput v gives by PerThroughput, zero when it has none
func (pf *Performance) IOPSAt(v int) int {
	best := 0
	for _, r := range pf.PerThroughput {
		n := int(math.Floor(float64(v)*r.Rate + 1e-9))
		if r.Max > 0 {
			n = min(n, r.Max)
		}
		best = max(best, n)
	}
	return best
}

// IOPSFor gives back the least IOPS that give throughput v by PerIOPS, zero when none do
func (pf *Performance) IOPSFor(v int) int {
	least := 0
	for _, r := range pf.PerIOPS {
		if r.Max == 0 || v <= r.Max {
			if n := int(math.Ceil(float64(v)/r.Rate - 1e-9)); least == 0 || n < least {
				least = n
			}
		}
	}
	return least
}

// Attributes are a driver's VolumeAttributesClass parameter names for IOPS and throughput
type Attributes struct {
	IOPS       string `json:"iops,omitempty"`
	Throughput string `json:"throughput,omitempty"`
	// ThroughputUnit is the suffix the throughput is written with, like GKE's Mi, empty for a bare number
	ThroughputUnit string `json:"throughputUnit,omitempty"`
}

// ForAttributes gives back the performance as a VolumeAttributesClass's parameters hold it, its own names and throughput unit when it has them
func (p *Performance) ForAttributes() *Performance {
	if p == nil || p.Attributes == nil {
		return p
	}
	cp := *p
	cp.IOPS, cp.Throughput, cp.ThroughputUnit, cp.IOPSPerGi = p.Attributes.IOPS, p.Attributes.Throughput, p.Attributes.ThroughputUnit, ""
	return &cp
}

// StorageClass is a provisioner with its parameters
type StorageClass struct {
	Provisioner string            `json:"provisioner"`
	Parameters  map[string]string `json:"parameters,omitempty"`
	// Default means a source cluster marked it its default class, as its snapshot records, the platform tables never set it
	Default bool `json:"default,omitempty"`
}

// LoadBalancer says how a Service's exposure, internal or external, reads and is written on a platform
type LoadBalancer struct {
	// Annotation holds the exposure, with InternalValues or ExternalValues
	Annotation     string   `json:"annotation"`
	InternalValues []string `json:"internalValues,omitempty"`
	ExternalValues []string `json:"externalValues,omitempty"`
	// Exact says the annotation's values match only as written, like the Load Balancer Controller's scheme, so any other spelling is a decision
	Exact bool `json:"exact,omitempty"`
	// Older are older annotations the platform still reads for the exposure, like the legacy cloud provider's, each with its own values
	Older []ExposureKey `json:"older,omitempty"`
	// ClassDefaults is the exposure a load balancer class gives without the annotation, internal or external
	ClassDefaults map[string]string `json:"classDefaults,omitempty"`
	// ClassCounterparts are, for each class that decides alone, the platform's class building the other exposure with the same controller, like GKE's l4-regional-internal for l4-regional-external
	ClassCounterparts map[string]string `json:"classCounterparts,omitempty"`
	// ClassKeys are the exposure annotations each class's controller reads, by class, like the Load Balancer Controller's scheme and legacy internal key, a class not in it decides alone and its annotations count for nothing, as on GKE
	ClassKeys map[string][]string `json:"classKeys,omitempty"`
	// Types is the annotation that picks which provisioner builds a Service naming no class, like EKS's aws-load-balancer-type, nil where the platform has none
	Types *ProvisionerTypes `json:"types,omitempty"`
	// Mutators are the components that give a LoadBalancer Service naming no class their own class when the Service is created, like the AWS Load Balancer Controller's webhook or Auto Mode's default class
	Mutators []ClassMutator `json:"mutators,omitempty"`
	// ProviderKeys are the exposure annotations the platform's own cloud provider reads for a Service no other controller takes, like the legacy AWS provider's aws-load-balancer-internal, every exposure key when empty
	ProviderKeys []string `json:"providerKeys,omitempty"`
	// Held are family keys left out of Settings on purpose, each with what it does, so a Service carrying one is a decision that says so
	Held []HeldKey `json:"held,omitempty"`
	// Family are the prefixes of the platform's load balancer annotations, and Settings the keys among them known to leave the exposure alone, a prefix when it ends in - or .
	// a Service carrying a family key that's none of these, the exposure keys or Types never gets Default, its exposure is a decision
	Family   []string `json:"family,omitempty"`
	Settings []string `json:"settings,omitempty"`
	// Written are the keys the platform's own load balancer controller writes on a Service once it has built the load balancer, each naming a cloud resource it made, a prefix when it ends in - or .
	// on another platform nothing reads them and the target's controller builds its own, so a translation removes them without a note
	Written []string `json:"written,omitempty"`
	// Default is the exposure with no class and no family annotation but Settings, internal or external
	Default string `json:"default"`
	// Internal and External are the annotations a translation writes for each
	Internal map[string]string `json:"internal,omitempty"`
	External map[string]string `json:"external,omitempty"`
	// Class is the load balancer class a translation writes, empty when the platform gives a Service its load balancer without one
	Class string `json:"class,omitempty"`
	// IdleTimeout is how long the platform's load balancers keep an idle connection and the annotations that set it, nil where SetDrift doesn't know it
	IdleTimeout *IdleTimeout `json:"idleTimeout,omitempty"`
	// PrivateLink is how the platform publishes a load balancer to other networks privately, nil where SetDrift doesn't know it
	PrivateLink *PrivateLink `json:"privateLink,omitempty"`
	// Access are the platform's keys that narrow who can reach a load balancer, read in access.go, a translation never drops one as a setting
	Access []AccessKey `json:"access,omitempty"`
	// RangesOnly is what the platform needs written so its source ranges keep out its own network too, nil where they always do
	RangesOnly *RangesOnly `json:"rangesOnly,omitempty"`
	// UnionRanges says the platform lets in the ranges of spec.loadBalancerSourceRanges and of the source-ranges annotation together, as AKS does, where the others read the annotation only with the field empty
	UnionRanges bool `json:"unionRanges,omitempty"`
	// TLS is how the platform's load balancer terminates TLS itself, nil where it can't, so a Service whose every port it served as TLS asks on a target without it
	TLS *ServiceTLS `json:"tls,omitempty"`
}

// RangesOnly is the annotation a platform reads to let only a Service's source ranges in, where its default lets in its own network as well
type RangesOnly struct {
	Annotation string `json:"annotation"`
	Value      string `json:"value"`
	// What says what the platform lets in without it, for the decision
	What string `json:"what"`
}

// ServiceTLS is the annotations that make a platform's load balancer terminate TLS
type ServiceTLS struct {
	// Certificate turns it on, Ports picks the ports, every port when unset or *
	Certificate string `json:"certificate"`
	Ports       string `json:"ports,omitempty"`
}

// PrivateLink says how a platform publishes a load balancer to other networks privately
type PrivateLink struct {
	// Prefix starts the annotations that have the platform build it, like AKS's azure-pls-, and What names what they build, for a note when the platform is the source
	Prefix string `json:"prefix,omitempty"`
	What   string `json:"what,omitempty"`
	// Set says how to build it on the platform, for a note when the platform is the target
	Set string `json:"set"`
}

// IdleTimeout says how a platform's load balancer idle timeout is set and what it is without a setting
type IdleTimeout struct {
	// Keys are the annotations that set it
	Keys []IdleTimeoutKey `json:"keys"`
	// Set says how to set it on the platform, for a note when the platform is the target
	Set string `json:"set"`
	// Default says what the load balancer a translation writes for the platform does without it, for a note when the platform is the target
	Default string `json:"default"`
	// SourceDefault says what the platform's load balancers do without it, for a note when the platform is the source, Default when empty
	SourceDefault string `json:"sourceDefault,omitempty"`
	// Controllers are the load balancers the platform builds for a Service, by the controller building each, with the key it reads and what it keeps without it
	Controllers []IdleController `json:"controllers,omitempty"`
}

// IdleController is the idle timeout of one of a platform's load balancers, picked by a Service's class or, naming none, by its type annotation
type IdleController struct {
	// Name names the load balancer for people, like NLB
	Name    string   `json:"name"`
	Classes []string `json:"classes,omitempty"`
	// Types are the values of the type annotation it serves a Service naming no class for, "" for none or one no other entry names
	Types []string `json:"types,omitempty"`
	// Annotation is the one of Keys it reads, empty when it reads none
	Annotation string `json:"annotation,omitempty"`
	// Seconds is what it keeps without a value it takes
	Seconds int `json:"seconds"`
}

// IdleTimeoutKey is one annotation that sets a load balancer's idle timeout
type IdleTimeoutKey struct {
	// Annotation is the key, or with Prefix the start of keys like the listener attributes' .TCP-80
	Annotation string `json:"annotation"`
	Prefix     bool   `json:"prefix,omitempty"`
	// Attribute is the attribute holding it in a key=value list, like tcp.idle_timeout.seconds, empty when the value is the timeout itself
	Attribute string `json:"attribute,omitempty"`
	// Unit is the unit of its value, minutes or seconds
	Unit string `json:"unit"`
	// Min and Max are the range the platform takes, in Unit, zero where SetDrift doesn't know one, a translation for the platform keeps the value written inside them
	Min int `json:"min,omitempty"`
	Max int `json:"max,omitempty"`
}

// Read takes a Service annotation and gives back the idle timeout it sets, its unit and the names of the other attributes its list holds, ok false when it sets none
// the value is given back only when its a whole number, empty otherwise, so a note never prints whatever else the annotation holds
func (it *IdleTimeout) Read(k, v string) (value, unit string, others []string, ok bool) {
	if it == nil {
		return "", "", nil, false
	}
	for _, key := range it.Keys {
		// checking if the annotation isn't this key, if so the next one is tried
		if k != key.Annotation && !(key.Prefix && strings.HasPrefix(k, key.Annotation)) {
			continue
		}
		if key.Attribute == "" {
			return wholeNumber(v), key.Unit, nil, true
		}
		// checking each attribute in the list, if one is the timeout its value is given back, with the names of the rest
		unnamed := false
		for _, kv := range strings.Split(v, ",") {
			a, val, found := strings.Cut(kv, "=")
			a = strings.TrimSpace(a)
			switch {
			case found && a == key.Attribute:
				value, ok = wholeNumber(val), true
			// an entry without a name or an = isn't printed, its text may be anything
			case !found || a == "":
				unnamed = unnamed || strings.TrimSpace(kv) != ""
			default:
				others = append(others, a)
			}
		}
		if unnamed {
			others = append(others, "an unnamed entry")
		}
		if ok {
			return value, key.Unit, others, true
		}
	}
	return "", "", nil, false
}

// KeyOf gives back the key an annotation is, by its name or prefix, whatever its value holds, ok false when it's none
func (it *IdleTimeout) KeyOf(k string) (IdleTimeoutKey, bool) {
	if it == nil {
		return IdleTimeoutKey{}, false
	}
	for _, key := range it.Keys {
		if k == key.Annotation || (key.Prefix && strings.HasPrefix(k, key.Annotation)) {
			return key, true
		}
	}
	return IdleTimeoutKey{}, false
}

// wholeNumber takes a value and gives it back trimmed when its a whole number, empty when it isnt one
func wholeNumber(v string) string {
	v = strings.TrimSpace(v)
	if _, err := strconv.Atoi(v); err != nil {
		return ""
	}
	return v
}

// ExposureKey is one more annotation a platform reads a load balancer's exposure from, with the values that make it internal or external
type ExposureKey struct {
	Annotation     string   `json:"annotation"`
	InternalValues []string `json:"internalValues,omitempty"`
	ExternalValues []string `json:"externalValues,omitempty"`
	// Exact means the platform reads the values as written, so a value that matches one only without regard to case is a decision
	Exact bool `json:"exact,omitempty"`
}

// ProvisionerTypes is the annotation whose values hand a Service naming no class to a provisioner, with each value the platform knows
type ProvisionerTypes struct {
	Annotation string            `json:"annotation"`
	Values     []ProvisionerType `json:"values"`
}

// HeldKey is a load balancer annotation left out of the settings on purpose, a prefix when it ends in - or ., with what it does, for the decision's reason
type HeldKey struct {
	Key  string `json:"key"`
	What string `json:"what"`
}

// ClassMutator is a component that sets a load balancer class on a Service naming none
type ClassMutator struct {
	// Component is the profile's name for it, like aws-load-balancer-controller, and Class the class its webhook sets, whose exposure is in ClassDefaults
	Component string `json:"component"`
	// What names it for people, like AWS Load Balancer Controller
	What  string `json:"what"`
	Class string `json:"class"`
	// OnCreate says it sets the class only on a Service as its created, so one a cluster holds naming no class never got it
	OnCreate bool `json:"onCreate,omitempty"`
}

// ProvisionerType is one value of a ProvisionerTypes annotation, matched as written
type ProvisionerType struct {
	Value string `json:"value"`
	// Controller is the feature table's row for the controller the value hands the Service to, empty when its the platform's own cloud provider
	Controller string `json:"controller,omitempty"`
	// Default is the exposure the provisioner gives with no exposure annotation, internal or external
	Default string `json:"default"`
}

// Ingress says how an Ingress's controller and exposure read and are written on a platform
type Ingress struct {
	// ClassName is the ingressClassName a translation writes, unless ClassAnnotation says the platform reads the class from the kubernetes.io/ingress.class annotation, with InternalClass or ExternalClass
	ClassName       string `json:"className,omitempty"`
	ClassAnnotation bool   `json:"classAnnotation,omitempty"`
	InternalClass   string `json:"internalClass,omitempty"`
	ExternalClass   string `json:"externalClass,omitempty"`
	// ExposureAnnotation is the annotation a translation rewrites for the exposure rather than drops, Default is the exposure the platform's controller gives an Ingress that sets none, which --mode target-defaults writes
	ExposureAnnotation string `json:"exposureAnnotation,omitempty"`
	Default            string `json:"default"`
	// Controllers are the platform's Ingress controllers and how each decides exposure on a source, read by IngressServedBy and ReadIngressExposure in ingress.go
	Controllers []IngressReader `json:"controllers,omitempty"`
	// InternalUnsupported means the platform's controller offers no internal Ingress, so an internal one is a decision
	InternalUnsupported bool `json:"internalUnsupported,omitempty"`
	// Internal and External are the annotations a translation writes for each
	Internal map[string]string `json:"internal,omitempty"`
	External map[string]string `json:"external,omitempty"`
	// SourceRanges is the annotation a translation writes an Ingress's source ranges in, comma-separated, empty when the platform's controller has none
	SourceRanges string `json:"sourceRanges,omitempty"`
	// HTTPSOnly are the annotations a translation writes for an Ingress that refuses plain HTTP, HTTPSRedirect for one that redirects it, nil when the platform's controller has none
	HTTPSOnly     map[string]string `json:"httpsOnly,omitempty"`
	HTTPSRedirect map[string]string `json:"httpsRedirect,omitempty"`
	// HTTPSNeeds says what the target needs for HTTPS-only to come up, like a certificate for the hosts, for a note
	HTTPSNeeds string `json:"httpsNeeds,omitempty"`
	// Always are the annotations a translation writes on every Ingress it moves, like the AWS Load Balancer Controller's ip target type for ClusterIP backends
	Always map[string]string `json:"always,omitempty"`
	// BackendProtocol is the annotation a translation writes the backends' protocol in, with HTTPS its value for HTTPS, and HealthCheckPath the one for the health check path
	BackendProtocol string `json:"backendProtocol,omitempty"`
	HTTPSValue      string `json:"httpsValue,omitempty"`
	HealthCheckPath string `json:"healthCheckPath,omitempty"`
}

// IngressClassOwners gives back the platforms an ingress class name belongs to, as the kubernetes.io/ingress.class annotation or ingressClassName names it
func (m *Map) IngressClassOwners(c string) []platform.Distribution {
	return m.owners(c, func(k Markers) []string { return k.IngressClassAnnotations }, false)
}

// IngressControllerOwners gives back the platforms an IngressClass controller belongs to
func (m *Map) IngressControllerOwners(c string) []platform.Distribution {
	return m.owners(c, func(k Markers) []string { return k.IngressControllers }, false)
}

// IngressAnnotationOwners gives back the platforms an Ingress annotation belongs to, by prefix
func (m *Map) IngressAnnotationOwners(a string) []platform.Distribution {
	return m.owners(a, func(k Markers) []string { return k.IngressAnnotationPrefixes }, true)
}

// NodeTranslation says which node labels name a pool and which mark spot capacity on a platform
type NodeTranslation struct {
	// Pools are the label keys that name a node pool, the first is the one a translation writes
	Pools []string `json:"pools,omitempty"`
	// Spot are the labels that mark spot capacity, the first is the one a translation writes
	Spot []SpotLabel `json:"spot,omitempty"`
	// GPUCount are the labels holding a node's number of GPUs, the first is the one a translation writes
	GPUCount []string `json:"gpuCount,omitempty"`
	// GPUTaints are the taints the platform's docs put on GPU nodes, as key=value:Effect like a pool's, so a GPU pool on one cloud pairs with one on another
	GPUTaints []string `json:"gpuTaints,omitempty"`
	// GPUCountZero means the platform sets the count on nodes without GPUs too, as 0, where others leave the label off
	// so a selector for nodes without GPUs is DoesNotExist on one and In 0 on the other
	GPUCountZero bool `json:"gpuCountZero,omitempty"`
	// GPUPoolLabels are labels the platform writes on its node pools' GPU nodes and leaves off the others, so a node pool term for nodes without GPUs asks they don't exist
	GPUPoolLabels []string `json:"gpuPoolLabels,omitempty"`
	// InstanceTypeLabels are the platform's own labels naming a node's instance type, read beside node.kubernetes.io/instance-type, which a translation writes
	InstanceTypeLabels []string `json:"instanceTypeLabels,omitempty"`
	// InstanceTypes are the platform's common instance types by shape, so a selector on another platform's type becomes the nearest of these
	InstanceTypes []InstanceShape `json:"instanceTypes,omitempty"`
	// ShapeLabels are the platform's own labels holding part of an instance type's shape, its vCPUs, memory or family, so a requirement on another platform's becomes the target's
	ShapeLabels []ShapeLabel `json:"shapeLabels,omitempty"`
	// NodeClasses are the node classes a Karpenter NodePool's nodeClassRef names on the platform, by variant, so a NodePool of another cloud's points at the target's own
	NodeClasses []NodeClass `json:"nodeClasses,omitempty"`
}

// NodeClass is the node class a NodePool's nodeClassRef names on a platform's variant, like Auto Mode's NodeClass default
type NodeClass struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	// Name is the class the platform makes itself, empty when it makes none and the NodePool keeps the name its source gave
	Name string `json:"name,omitempty"`
	// Variant is the variant it's for, like auto-mode, empty for every variant
	Variant string `json:"variant,omitempty"`
	// Check is what the README tells the user to create or check before the NodePool is applied
	Check string `json:"check"`
	// Labels means its provisioner writes node labels under the class's own group, which only the nodes it makes carry, not a node pool's
	Labels bool `json:"labels,omitempty"`
}

// ShapeLabel is a node label holding one part of an instance type's shape, like Karpenter's karpenter.k8s.aws/instance-cpu
// the first label of a kind for the target's variant is the one a translation writes
type ShapeLabel struct {
	Key string `json:"key"`
	// Of is what it holds, cpu for vCPUs, memory for MiB, the unit every Karpenter provider uses, or family
	Of string `json:"of"`
	// Variant is the variant whose nodes carry it, like auto-mode, empty for every variant
	Variant string `json:"variant,omitempty"`
	// FamilyOf is a family label's pattern, its first group is a type name's family, like m7i from m7i.large
	FamilyOf string `json:"familyOf,omitempty"`
	// familyPattern is FamilyOf compiled, when the map is checked
	familyPattern *regexp.Regexp
}

// Shape label kinds, what a ShapeLabel holds
const (
	ShapeCPU    = "cpu"
	ShapeMemory = "memory"
	ShapeFamily = "family"
)

// FamilyIn takes an instance type's name and gives back its family as the label says it, empty when the name doesnt match
func (l *ShapeLabel) FamilyIn(name string) string {
	if l.familyPattern == nil {
		return ""
	}
	if m := l.familyPattern.FindStringSubmatch(name); len(m) > 1 {
		return m[1]
	}
	return ""
}

// InstanceShape is one shape of instance type, its family, architecture, vCPUs and memory, and the names of the types with that shape
// the first name is the one a translation writes, the others are read, like older generations of the same size
type InstanceShape struct {
	// Family is general, compute, memory or burstable
	Family   string   `json:"family"`
	Arch     string   `json:"arch"`
	VCPU     int      `json:"vcpu"`
	MemoryGi float64  `json:"memoryGi"`
	Names    []string `json:"names"`
}

// SpotLabel is a label marking spot capacity, Taint means the platform taints spot nodes with the same value, so Pods need a toleration
// the taint's key is the label's, unless TaintKey names another, like AKS's spot taint, still on its deprecated scalesetpriority key
// SpotOnly means only spot nodes carry the label, but for the OnDemandOn ones, so DoesNotExist on it keeps Pods off spot
// OnDemand is the label's value for on-demand capacity, so selecting it keeps Pods off spot, empty when it has none
// OnDemandOn names the on-demand nodes that carry a SpotOnly label anyway, with its OnDemand value, so DoesNotExist on it kept Pods off them too, like AKS node auto-provisioning's
type SpotLabel struct {
	Key        string `json:"key"`
	Value      string `json:"value"`
	Taint      bool   `json:"taint,omitempty"`
	TaintKey   string `json:"taintKey,omitempty"`
	SpotOnly   bool   `json:"spotOnly,omitempty"`
	OnDemand   string `json:"onDemand,omitempty"`
	OnDemandOn string `json:"onDemandOn,omitempty"`
}

// TaintedBy gives back the key of the taint on spot nodes
func (s SpotLabel) TaintedBy() string {
	if s.TaintKey != "" {
		return s.TaintKey
	}
	return s.Key
}

// TaintMeaning takes a node taint as key=value:Effect and gives back what it marks on any platform, spot or gpu, empty when no platform names it
// spot taints come from the spot labels with a taint, GPU taints from each platform's list, so the same capacity tainted differently on two clouds compares equal
func (m *Map) TaintMeaning(t string) string {
	// going through the platforms, checking their spot and GPU taints
	for _, p := range m.Platforms {
		n := p.Translate.Nodes
		// checking if its one of the platform's spot taints
		for _, s := range n.Spot {
			if s.Taint && t == s.TaintedBy()+"="+s.Value+":NoSchedule" {
				return "spot"
			}
		}
		// checking if its one of the platform's GPU taints
		if slices.Contains(n.GPUTaints, t) {
			return "gpu"
		}
	}
	return ""
}

// UnknownCode stands for a source on no known platform in a translation's name, like tx2g
const UnknownCode = "x"

// TranslationCode names a translation by its platforms' codes, t, the source's, 2, the target's, like te2g for EKS to GKE
func (m *Map) TranslationCode(from, to platform.Distribution) string {
	code := func(d platform.Distribution) string {
		if p := m.For(d); p != nil && p.Code != "" {
			return p.Code
		}
		return UnknownCode
	}
	return "t" + code(from) + "2" + code(to)
}

// TranslationAnnotation is what a translation's overlay stamps on every object it applies, with the translation's code, like setdrift.io/translation: te2g
// so the target cluster's objects say they arrived through a translation, diff leaves it out of a comparison as SetDrift's own bookkeeping
const TranslationAnnotation = "setdrift.io/translation"

// SourceClassAnnotation is what translations before v0.5.0 recorded on a class they rewrote: the original's platform, provisioner, driver or provider, and parameters as JSON
// retired: a translation removes it, setdrift target-profile --platform reads it once, and diff leaves it out like TranslationAnnotation
const SourceClassAnnotation = "setdrift.io/source-class"

// TranslationsDir is the directory of a cluster's directory that holds its translations, each in translations/<code>
const TranslationsDir = "translations"

// TranslationDir is where a translation from one platform to another goes in a cluster's directory, like translations/te2g
func (m *Map) TranslationDir(from, to platform.Distribution) string {
	return TranslationsDir + "/" + m.TranslationCode(from, to)
}

// KeyDefault gives back what the platform's code does with key k where its docs say otherwise, from its keyDefaults, empty when it lists none
func (pl *Platform) KeyDefault(k string) string {
	if pl == nil {
		return ""
	}
	for pat, d := range pl.Translate.KeyDefaults {
		parts := placeholder.Split(pat, -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		if regexp.MustCompile("(?i)^" + strings.Join(parts, ".+") + "$").MatchString(k) {
			return d
		}
	}
	return ""
}

// For gives back the platform's entry, nil when the map has none
func (m *Map) For(d platform.Distribution) *Platform {
	for i := range m.Platforms {
		if m.Platforms[i].Distribution == d {
			return &m.Platforms[i]
		}
	}
	return nil
}

// Markers are the names and markers only this platform acts on
// a name in more than one platform's file, like Karpenter's on EKS and AKS, belongs to each of them
type Markers struct {
	FinalizerPrefixes            []string `json:"finalizerPrefixes,omitempty"`
	LoadBalancerClasses          []string `json:"loadBalancerClasses,omitempty"`
	ServiceAnnotationPrefixes    []string `json:"serviceAnnotationPrefixes,omitempty"`
	IngressControllers           []string `json:"ingressControllers,omitempty"`
	IngressAnnotationPrefixes    []string `json:"ingressAnnotationPrefixes,omitempty"`
	IngressClassAnnotations      []string `json:"ingressClassAnnotations,omitempty"`
	GatewayControllerPrefixes    []string `json:"gatewayControllerPrefixes,omitempty"`
	StorageProvisioners          []string `json:"storageProvisioners,omitempty"`
	ServiceAccountAnnotations    []string `json:"serviceAccountAnnotations,omitempty"`
	PodLabels                    []string `json:"podLabels,omitempty"`
	PodAnnotations               []string `json:"podAnnotations,omitempty"`
	NodeLabelPrefixes            []string `json:"nodeLabelPrefixes,omitempty"`
	SecretStoreProviders         []string `json:"secretStoreProviders,omitempty"`
	SecretProviderClassProviders []string `json:"secretProviderClassProviders,omitempty"`
	// SecretGenerators are the External Secrets generator kinds that read the platform's cloud, like ECRAuthorizationToken, so one naming no ServiceAccount is known to run as the controller's identity there
	SecretGenerators []string `json:"secretGenerators,omitempty"`
	APIGroupSuffixes []string `json:"apiGroupSuffixes,omitempty"`
}

// Map is every platform's markers and every cloud's settings
type Map struct {
	Platforms []Platform
	Clouds    []Cloud
	// Policies are the network policy kinds and the engines that enforce them, from policies.yaml
	Policies Policies
	// Features are the clouds' service mesh, monitoring, ingress, load balancing, DNS and registry features and what each is on the other platforms, from features.yaml
	Features []Feature
	// Permissions are what an identity may do, by each cloud's action, from permissions.yaml
	Permissions []Permission
	// Locations are where cloud keys sit on an object, from locations.yaml
	Locations Locations
	// Owned are the keys, values and groups each platform owns, from keys/*.yaml, generated from the cloud keys catalog
	Owned map[platform.Distribution]Owned
	// SecretSources are the External Secrets generators and providers that don't run with a cloud identity, from secretsources.yaml
	SecretSources SecretSources
}

// SecretSources are the External Secrets generator kinds and store providers that don't run with a cloud identity of their own, any other naming no credential runs as the controller's
type SecretSources struct {
	LocalGenerators []string `json:"localGenerators"`
	LocalProviders  []string `json:"localProviders"`
}

// LocalSecretGenerator tells if an External Secrets generator kind runs with no cloud identity, like Password, false for any other, one a later release adds among them
func (m *Map) LocalSecretGenerator(kind string) bool {
	return slices.Contains(m.SecretSources.LocalGenerators, kind)
}

// LocalSecretProvider tells if an External Secrets store's provider, its key under spec.provider, runs with no cloud identity, like fake
func (m *Map) LocalSecretProvider(name string) bool {
	return slices.Contains(m.SecretSources.LocalProviders, name)
}

// Load reads the platforms and clouds embedded in the binary, and checks them
// its an error when a file doesnt parse or a platform or cloud misses a setting, which a test catches before a release
func Load() (*Map, error) {
	m := &Map{}
	// invoking read to read each file of a directory into a value of its own, its defined below
	if err := read("clouds", func(name string, b []byte) error {
		var c Cloud
		err := strict(name, b, &c)
		m.Clouds = append(m.Clouds, c)
		return err
	}); err != nil {
		return nil, err
	}
	if err := read("platforms", func(name string, b []byte) error {
		var p Platform
		err := strict(name, b, &p)
		m.Platforms = append(m.Platforms, p)
		return err
	}); err != nil {
		return nil, err
	}
	// invoking deriveReaders for the Ingress readers like another, its defined below
	if err := m.deriveReaders(); err != nil {
		return nil, err
	}
	// invoking readPolicies for the policy table, its defined in policies.go
	p, err := readPolicies()
	if err != nil {
		return nil, err
	}
	m.Policies = p
	// invoking readFeatures for the feature table, its defined in features.go
	if m.Features, err = readFeatures(); err != nil {
		return nil, err
	}
	// invoking readPermissions for the identity table, its defined in permissions.go
	if m.Permissions, err = readPermissions(); err != nil {
		return nil, err
	}
	// the External Secrets generators and providers that don't run with a cloud identity
	b, err := files.ReadFile("secretsources.yaml")
	if err != nil {
		return nil, err
	}
	if err := strict("secretsources.yaml", b, &m.SecretSources); err != nil {
		return nil, fmt.Errorf("secretsources.yaml: %w", err)
	}
	// invoking readKeys for where cloud keys sit and who owns them, its defined in keys.go
	if err := m.readKeys(); err != nil {
		return nil, err
	}
	if err := m.checkKeys(); err != nil {
		return nil, err
	}
	// invoking checkEffects for every catalog key's access effect, its defined in effects.go
	if err := m.checkEffects(); err != nil {
		return nil, err
	}
	// invoking check for every required setting and strategy, its defined in clouds.go
	return m, m.check()
}

// deriveReaders fills in each Ingress reader like another of its platform from that one's lists
func (m *Map) deriveReaders() error {
	for i := range m.Platforms {
		cs := m.Platforms[i].Translate.Ingress.Controllers
		for j := range cs {
			if cs[j].Like == "" {
				continue
			}
			k := slices.IndexFunc(cs, func(r IngressReader) bool { return r.Controller == cs[j].Like })
			if k < 0 || cs[k].Like != "" {
				return fmt.Errorf("%s: Ingress reader %s is like %s, which isn't a reader of its own", m.Platforms[i].Distribution, cs[j].Controller, cs[j].Like)
			}
			cs[j].derive(&cs[k])
		}
	}
	return nil
}

// read reads each embedded file in dir and hands it to take
func read(dir string, take func(name string, b []byte) error) error {
	// invoking files.ReadDir to list the embedded files
	entries, err := files.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		b, err := files.ReadFile(name)
		if err != nil {
			return err
		}
		// read strictly, invoking strict, so a misspelled key fails instead of being ignored, its defined in decode.go
		if err := take(name, b); err != nil {
			return fmt.Errorf("capability map %s/%s: %w", dir, e.Name(), err)
		}
	}
	return nil
}

// name gives back how a distribution is written for people, its own Name when the map has it
func (m *Map) name(d platform.Distribution) string {
	for _, p := range m.Platforms {
		if p.Distribution == d {
			return p.Name
		}
	}
	// checking if the platform package knows the name, if not the bare value is used
	if n := d.Name(); n != "" {
		return n
	}
	return string(d)
}

// owners gives back the platforms whose markers hold a value, picked by pick from each platform's markers, matched exactly or by prefix
func (m *Map) owners(value string, pick func(Markers) []string, prefix bool) []platform.Distribution {
	var out []platform.Distribution
	for _, p := range m.Platforms {
		// checking each of the platform's markers of this kind against the value
		for _, v := range pick(p.Markers) {
			if value == v || (prefix && strings.HasPrefix(value, v)) {
				out = append(out, p.Distribution)
				break
			}
		}
	}
	return out
}

// ownersOfGroup gives back the platforms an API group belongs to, matching the group itself or a suffix after a dot
func (m *Map) ownersOfGroup(group string) []platform.Distribution {
	if group == "" {
		return nil
	}
	var out []platform.Distribution
	for _, p := range m.Platforms {
		// a cloud-resource operator's groups are the platform's too
		mine := slices.ContainsFunc(p.CloudResources, func(o CloudResourceOperator) bool { return o.matches(group) })
		for _, s := range p.Markers.APIGroupSuffixes {
			if group == s || strings.HasSuffix(group, "."+s) {
				mine = true
				break
			}
		}
		if mine {
			out = append(out, p.Distribution)
		}
	}
	return out
}

// identityReason starts the reason a ServiceAccount's cloud identity annotation gives, OnlyIdentity looks for it
const identityReason = "identity annotation "

// OnlyIdentity tells if every reason is a ServiceAccount's cloud identity annotation, a kept identity works once the cloud trusts the new cluster, so these say nothing more
func OnlyIdentity(reasons []string) bool {
	// checking each reason starts as the identity annotation's does, no reasons at all isnt an identity
	for _, r := range reasons {
		if !strings.HasPrefix(r, identityReason) {
			return false
		}
	}
	return len(reasons) > 0
}

// Misfit is an object that names something the target platform doesnt have, so it would apply there and not work
type Misfit struct {
	// Ref names the object as verify does, like apps/v1 Deployment sd-apps/web
	Ref string
	// Reasons say what it names, whose it is and what happens on the target, one line each
	Reasons []string
}

// Object is the part of an object Misfits reads, an unstructured object's content with its kind and group
type Object struct {
	Ref     string
	Group   string
	Kind    string
	Content map[string]any
}

// Misfits checks objects against the target platform and gives back those that name another platform's markers
// target is the distribution the objects would be applied to, with Unknown nothing is checked, since no platform can be told apart
func (m *Map) Misfits(objs []Object, target platform.Distribution) []Misfit {
	if target == platform.Unknown {
		return nil
	}
	var out []Misfit
	// invoking DefinedIn for the export's object names, a claim naming a class in the export is judged on the class, its defined in keys.go
	defined := DefinedIn(objs)
	for _, o := range objs {
		// invoking reasons to list what the object names that the target lacks, its defined below
		if rs := m.reasons(o, target, defined); len(rs) > 0 {
			out = append(out, Misfit{Ref: o.Ref, Reasons: rs})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// reasons lists what one object names that belongs to other platforms and not the target
//
//revive:disable-next-line:cognitive-complexity one independent rule per kind, clearest as one switch
func (m *Map) reasons(o Object, target platform.Distribution, defined Defined) []string {
	var rs []string
	// seen holds the values a reason was given for, so the key tables dont give a second one
	seen := map[string]bool{}
	// foreign adds a reason when the value belongs to platforms that dont include the target
	foreign := func(what, value string, owners []platform.Distribution, effect string) {
		if len(owners) == 0 || slices.Contains(owners, target) || seen[value] {
			return
		}
		seen[value] = true
		names := make([]string, len(owners))
		for i, d := range owners {
			names[i] = m.name(d)
		}
		rs = append(rs, fmt.Sprintf("%s %s belongs to %s, and on %s %s", what, value, strings.Join(names, " and "), m.name(target), effect))
	}
	c := o.Content

	// a finalizer another platform's controller would remove, on the target nothing does, so deleting the object hangs
	for _, f := range stringsAt(c, "metadata", "finalizers") {
		foreign("finalizer", f, m.owners(f, func(k Markers) []string { return k.FinalizerPrefixes }, true), "no controller removes it, so deleting the object hangs")
	}
	// the object's own kind, like a Karpenter NodePool or an ACK Bucket
	foreign("its API group", o.Group, m.ownersOfGroup(o.Group), "no controller serves or acts on it")

	switch {
	case o.Group == "" && o.Kind == "Service":
		cls, _ := str(c, "spec", "loadBalancerClass")
		foreign("load balancer class", cls, m.owners(cls, func(k Markers) []string { return k.LoadBalancerClasses }, false), "no controller gives the Service an address")
		for _, a := range keys(c, "metadata", "annotations") {
			foreign("annotation", a, m.owners(a, func(k Markers) []string { return k.ServiceAnnotationPrefixes }, true), "no controller reads it, so the load balancer it describes (internal or public, its subnet, its certificate) isn't what you get")
		}
	case o.Group == "networking.k8s.io" && o.Kind == "IngressClass":
		ctl, _ := str(c, "spec", "controller")
		foreign("ingress controller", ctl, m.IngressControllerPlatforms(ctl), "no controller serves this class")
	case o.Group == "networking.k8s.io" && o.Kind == "Ingress":
		ann := annotations(c)
		if cls := ann["kubernetes.io/ingress.class"]; cls != "" {
			foreign("ingress class", cls, m.owners(cls, func(k Markers) []string { return k.IngressClassAnnotations }, false), "no controller serves this Ingress")
		}
		for _, a := range slices.Sorted(maps.Keys(ann)) {
			foreign("annotation", a, m.owners(a, func(k Markers) []string { return k.IngressAnnotationPrefixes }, true), "no controller reads it")
		}
	case o.Group == "gateway.networking.k8s.io" && o.Kind == "GatewayClass":
		ctl, _ := str(c, "spec", "controllerName")
		foreign("gateway controller", ctl, m.owners(ctl, func(k Markers) []string { return k.GatewayControllerPrefixes }, true), "no controller serves this class")
	case o.Group == "storage.k8s.io" && o.Kind == "StorageClass":
		p, _ := str(c, "provisioner")
		foreign("provisioner", p, m.owners(p, func(k Markers) []string { return k.StorageProvisioners }, false), "claims for this class wait forever")
	case o.Group == "snapshot.storage.k8s.io" && o.Kind == "VolumeSnapshotClass":
		d, _ := str(c, "driver")
		foreign("snapshot driver", d, m.owners(d, func(k Markers) []string { return k.StorageProvisioners }, false), "no snapshot can be taken")
	case o.Group == "" && o.Kind == "ServiceAccount":
		for _, a := range keys(c, "metadata", "annotations") {
			foreign(strings.TrimSpace(identityReason), a, m.owners(a, func(k Markers) []string { return k.ServiceAccountAnnotations }, false), "no component gives its Pods those cloud credentials")
		}
	case o.Group == "external-secrets.io" && (o.Kind == "SecretStore" || o.Kind == "ClusterSecretStore"):
		for _, p := range keys(c, "spec", "provider") {
			foreign("secret store provider", p, m.owners(p, func(k Markers) []string { return k.SecretStoreProviders }, false), "it can't authenticate as the source cluster did")
		}
	case o.Group == "secrets-store.csi.x-k8s.io" && o.Kind == "SecretProviderClass":
		p, _ := str(c, "spec", "provider")
		foreign("secret provider", p, m.owners(p, func(k Markers) []string { return k.SecretProviderClassProviders }, false), "no provider for it is installed")
	}

	// a Pod template, in a Pod, a workload or a Job, may pin cloud node labels, a cloud identity label or a cloud volume annotation
	// invoking podSpecAndMeta to find it, its defined below
	if spec, meta := podSpecAndMeta(o); spec != nil {
		for _, l := range keys(meta, "labels") {
			foreign("Pod label", l, m.owners(l, func(k Markers) []string { return k.PodLabels }, false), "no controller acts on it")
		}
		for _, a := range keys(meta, "annotations") {
			foreign("Pod annotation", a, m.owners(a, func(k Markers) []string { return k.PodAnnotations }, false), "no controller acts on it")
		}
		// invoking nodeKeys to list the node labels and taints the Pods ask for, its defined below
		for _, k := range nodeKeys(spec) {
			foreign("node label", k, m.owners(k, func(k Markers) []string { return k.NodeLabelPrefixes }, true), "no node carries it, so its Pods may never schedule, or lose the placement asked for")
		}
	}
	// every other cloud key the key tables know, in any place locations.yaml names, invoking Findings, its defined in keys.go
	for _, f := range m.Findings(o, defined) {
		foreign(f.Location.What, f.Key, f.Owners, f.Location.Effect)
	}
	return slices.Compact(rs)
}

// podSpecAndMeta finds the Pod spec and Pod metadata in an object, the object's own for a Pod, the template's for workloads, a CronJob's job template's
func podSpecAndMeta(o Object) (spec, meta map[string]any) {
	c := o.Content
	switch o.Kind {
	case "Pod":
		spec, _ = c["spec"].(map[string]any)
		meta, _ = c["metadata"].(map[string]any)
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		spec = mapAt(c, "spec", "template", "spec")
		meta = mapAt(c, "spec", "template", "metadata")
	case "CronJob":
		spec = mapAt(c, "spec", "jobTemplate", "spec", "template", "spec")
		meta = mapAt(c, "spec", "jobTemplate", "spec", "template", "metadata")
	}
	return spec, meta
}

// nodeKeys lists the node label keys a Pod spec selects on or tolerates, from its nodeSelector, its node affinity and its tolerations, sorted
func nodeKeys(spec map[string]any) []string {
	set := map[string]bool{}
	for _, k := range keys(spec, "nodeSelector") {
		set[k] = true
	}
	// each node selector term of required and preferred node affinity, its match expressions name label keys
	terms, _ := anyAt(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms").([]any)
	if prefs, ok := anyAt(spec, "affinity", "nodeAffinity", "preferredDuringSchedulingIgnoredDuringExecution").([]any); ok {
		for _, p := range prefs {
			if pm, ok := p.(map[string]any); ok {
				terms = append(terms, pm["preference"])
			}
		}
	}
	for _, t := range terms {
		tm, _ := t.(map[string]any)
		exprs, _ := tm["matchExpressions"].([]any)
		for _, e := range exprs {
			if em, ok := e.(map[string]any); ok {
				if k, ok := em["key"].(string); ok {
					set[k] = true
				}
			}
		}
	}
	tols, _ := spec["tolerations"].([]any)
	for _, t := range tols {
		if tm, ok := t.(map[string]any); ok {
			if k, ok := tm["key"].(string); ok && k != "" {
				set[k] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// anyAt walks nested maps by steps and gives back what is there, nil when a step is missing
func anyAt(m map[string]any, steps ...string) any {
	var cur any = m
	for _, p := range steps {
		cm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = cm[p]
	}
	return cur
}

// mapAt is anyAt for a map
func mapAt(m map[string]any, steps ...string) map[string]any {
	v, _ := anyAt(m, steps...).(map[string]any)
	return v
}

// str is anyAt for a string
func str(m map[string]any, steps ...string) (string, bool) {
	v, ok := anyAt(m, steps...).(string)
	return v, ok
}

// keys gives back the sorted keys of the map at steps
func keys(m map[string]any, steps ...string) []string {
	return slices.Sorted(maps.Keys(mapAt(m, steps...)))
}

// stringsAt gives back the strings in the list at steps
func stringsAt(m map[string]any, steps ...string) []string {
	l, _ := anyAt(m, steps...).([]any)
	var out []string
	for _, v := range l {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// annotations gives back an object's annotations as strings
func annotations(c map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range mapAt(c, "metadata", "annotations") {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// the owners of each kind of marker, for translate

// GroupOwners gives back the platforms an API group belongs to
func (m *Map) GroupOwners(group string) []platform.Distribution {
	return m.tableOwners("groups", group)
}

// BuiltinClass takes a StorageClass name and the source platform, and gives back the platform whose built-in class it is and the class, nil when no platform has one by that name
// a name marked SourceOnly is only read from that platform's own source
func (m *Map) BuiltinClass(name string, from platform.Distribution) (platform.Distribution, *BuiltinClass) {
	// going through the platforms and their built-in classes
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		for j := range pl.Translate.BuiltinClasses {
			b := &pl.Translate.BuiltinClasses[j]
			// checking if its the name, and the source can read it
			if b.Name == name && (!b.SourceOnly || from == pl.Distribution) {
				return pl.Distribution, b
			}
		}
	}
	return platform.Unknown, nil
}

// ProvisionerOwners gives back the platforms a storage provisioner belongs to
func (m *Map) ProvisionerOwners(p string) []platform.Distribution {
	return m.tableOwners("values", p)
}

// LoadBalancerClassOwners gives back the platforms a load balancer class belongs to
func (m *Map) LoadBalancerClassOwners(c string) []platform.Distribution {
	return m.tableOwners("values", c)
}

// ServiceAnnotationOwners gives back the platforms a Service annotation belongs to, by prefix
func (m *Map) ServiceAnnotationOwners(a string) []platform.Distribution {
	return m.tableOwners("keys", a)
}

// ServiceAccountAnnotationOwners gives back the platforms a ServiceAccount's identity annotation belongs to
func (m *Map) ServiceAccountAnnotationOwners(a string) []platform.Distribution {
	return m.owners(a, func(k Markers) []string { return k.ServiceAccountAnnotations }, false)
}

// SecretStoreProviderOwners gives back the platforms an External Secrets provider belongs to
func (m *Map) SecretStoreProviderOwners(p string) []platform.Distribution {
	return m.owners(p, func(k Markers) []string { return k.SecretStoreProviders }, false)
}

// SecretGeneratorOwners gives back the platforms an External Secrets generator kind reads the cloud of, none for one that isn't cloud-bound, like Password
func (m *Map) SecretGeneratorOwners(kind string) []platform.Distribution {
	return m.owners(kind, func(k Markers) []string { return k.SecretGenerators }, false)
}

// FinalizerOwners gives back the platforms a finalizer belongs to, by prefix
func (m *Map) FinalizerOwners(f string) []platform.Distribution {
	return m.tableOwners("keys", f)
}

// SecretProviderClassOwners gives back the platforms a Secrets Store CSI provider belongs to
func (m *Map) SecretProviderClassOwners(p string) []platform.Distribution {
	return m.owners(p, func(k Markers) []string { return k.SecretProviderClassProviders }, false)
}

// NodeLabelOwners gives back the platforms a node label key belongs to, by prefix
func (m *Map) NodeLabelOwners(k string) []platform.Distribution {
	return m.tableOwners("keys", k)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
