// collects from a live kubernetes API server, as opposed to a directory of manifests which files.go reads
// it discovers the types, works out what the credentials may read, lists everything and fetches what the export needs in full

package collect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/pager"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/ownership"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the collector's defaults, used when the matching ClusterCollector field is zero
const (
	// DefaultPageSize is how many objects each list call asks for
	DefaultPageSize = 500
	// DefaultHydrateGetLimit caps the metadata-only objects fetched one GET at a time, above it every object of the type is listed in full instead
	DefaultHydrateGetLimit = 100
	// DefaultConcurrency is how many types are listed at once
	DefaultConcurrency = 8
	// DefaultOwnerGetLimit caps the GETs for controller owners missing from the lists, see resolveOwners
	DefaultOwnerGetLimit = 200
)

// runtimeState lists the types that hold runtime state rather than configuration, objects not to export, like Events which are noisy and gone soon
// each is given by resource for the cluster collector, which lists by resource, and by kind for FileSource, which reads objects without discovery
var runtimeState = []struct {
	// the type's api group, its resource name for listing and its kind for files
	group, resource, kind string
}{
	{"", "events", "Event"},
	{"events.k8s.io", "events", "Event"},
	// one per node, registered by the kubelet or a node provisioner
	{"", "nodes", "Node"},
	{"storage.k8s.io", "csinodes", "CSINode"},
	{"storage.k8s.io", "volumeattachments", "VolumeAttachment"},
	{"storage.k8s.io", "csistoragecapacities", "CSIStorageCapacity"},
	{"resource.k8s.io", "resourceslices", "ResourceSlice"},
	{"karpenter.sh", "nodeclaims", "NodeClaim"},
	{"vpcresources.k8s.aws", "cninodes", "CNINode"},
	{"eks.amazonaws.com", "cninodes", "CNINode"},
	{"eks.amazonaws.com", "nodediagnostics", "NodeDiagnostic"},
	{"acn.azure.com", "nodenetworkconfigs", "NodeNetworkConfig"},
	{"multitenancy.acn.azure.com", "nodeinfo", "NodeInfo"},
	// AKS writes these from the cluster's extensions in Azure, and ExtensionConfig holds their protected parameters
	{"aks.clusterconfig.azure.com", "extensionconfigs", "ExtensionConfig"},
	{"aks.clusterconfig.azure.com", "configsyncstatuses", "ConfigSyncStatus"},
	{"certificates.k8s.io", "certificatesigningrequests", "CertificateSigningRequest"},
	// leader election and node heartbeats
	{"coordination.k8s.io", "leases", "Lease"},
	{"coordination.k8s.io", "leasecandidates", "LeaseCandidate"},
	// one PodMetrics per Pod and NodeMetrics per Node, computed live
	{"metrics.k8s.io", "pods", "PodMetrics"},
	{"metrics.k8s.io", "nodes", "NodeMetrics"},
	// allocated per Service IP
	{"networking.k8s.io", "ipaddresses", "IPAddress"},
	// deprecated, computed on read
	{"", "componentstatuses", "ComponentStatus"},
}

// runtimeState as lookups, by resource and by kind, filled in by init below
var (
	skipResources = map[schema.GroupResource]bool{}
	skipKinds     = map[schema.GroupKind]bool{}
)

// init fills skipResources and skipKinds from runtimeState, so DefaultSkip and DefaultSkipKind are map lookups
func init() {
	// adding each runtime state type to both lookups
	for _, t := range runtimeState {
		skipResources[schema.GroupResource{Group: t.group, Resource: t.resource}] = true
		skipKinds[schema.GroupKind{Group: t.group, Kind: t.kind}] = true
	}
}

// skipGroups are the API groups never read, whatever their types, since their schemas are closed or their types aren't configuration
// clusterconfig.azure.com holds Azure Arc's ExtensionConfigs and AKS's FluxConfigs, which carry the protected settings and Git credentials Azure sends the cluster
// (https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange); aks.clusterconfig.azure.com is AKS's own, listed by type above too
// tap.linkerd.io is linkerd-viz's aggregated API, which streams live requests and their headers, traffic rather than configuration
var skipGroups = map[string]bool{"aks.clusterconfig.azure.com": true, "clusterconfig.azure.com": true, "tap.linkerd.io": true}

// NeverReadGroup tells if the collector never reads any type of group, by skipGroups
func NeverReadGroup(group string) bool { return skipGroups[group] }

// DefaultSkip tells if the collector leaves out a type by default, one that holds runtime state rather than configuration, or one of a group it never reads
func DefaultSkip(gr schema.GroupResource) bool { return skipResources[gr] || skipGroups[gr.Group] }

// DefaultSkipKind is DefaultSkip by kind, for objects read without discovery
func DefaultSkipKind(gk schema.GroupKind) bool { return skipKinds[gk] || skipGroups[gk.Group] }

// metadataOnlyTypes are high-volume types whose objects are usually children of others
// theyre listed metadata-only first, and fetched in full only when no collected object owns them
var metadataOnlyTypes = map[schema.GroupResource]bool{
	{Group: "", Resource: "pods"}:                           true,
	{Group: "apps", Resource: "replicasets"}:                true,
	{Group: "apps", Resource: "controllerrevisions"}:        true,
	{Group: "batch", Resource: "jobs"}:                      true,
	{Group: "discovery.k8s.io", Resource: "endpointslices"}: true,
}

// DefaultMetadataOnly tells if the collector lists a type metadata-only first, by default
func DefaultMetadataOnly(gr schema.GroupResource) bool { return metadataOnlyTypes[gr] }

// ClusterCollector lists every listable resource in a cluster, the clients and the knobs for how it lists
type ClusterCollector struct {
	// discovery finds the types
	Discovery discover.Interface
	// the dynamic client reads any type as Unstructured
	Dynamic dynamic.Interface
	// turns on metadata-only listing for the MetadataOnly types, nil lists everything in full
	Metadata metadata.Interface

	// limits the read to these namespaces, empty means all namespaces
	Namespaces []string
	// FallbackNamespace is exported instead of the full cluster when Namespaces is empty and the caller may not list Namespaces, their access is limited to some namespaces
	// the cli passes the kubeconfig context's namespace, empty means fail with a ScopeError instead
	FallbackNamespace string
	// RequireNamespaces makes a requested or fallback namespace that doesnt exist a NamespaceError, found before anything is listed
	// without it a missing namespace is a NAMESPACE_NOT_FOUND finding, the cli sets it
	RequireNamespaces bool
	// objects per list call, zero means DefaultPageSize
	PageSize int64
	// Skip tells the types not to list, nil means DefaultSkip
	Skip func(schema.GroupResource) bool
	// MetadataOnly tells the types to list metadata-only first, nil means DefaultMetadataOnly
	MetadataOnly func(schema.GroupResource) bool
	// the most stubs fetched one GET at a time per type, zero means DefaultHydrateGetLimit
	HydrateGetLimit int
	// Concurrency is how many types are listed at once, zero means DefaultConcurrency
	// the client's QPS and burst limits still apply
	Concurrency int
	// OwnerGetLimit caps the GETs for missing controller owners, zero means DefaultOwnerGetLimit, negative turns them off
	OwnerGetLimit int
	// Limits leave Secret or ConfigMap values, namespaces and kinds out of what is read, the zero value reads everything, limits.go defines them
	Limits Limits
	// Redact drops an object's secret values as its list page arrives, after Limits, nil leaves them all to the redact stage
	Redact func(*resource.Object)

	// readable is set on the collector scope gives back when it reads the namespaces the credentials can read, rather than the ones asked for
	// no type is listed across them then, scope found the credentials may not read across the cluster
	readable bool
	// across remembers which types an access review allowed listing across namespaces, Collect sets it
	across *acrossChecks
	// guard holds back the lists a retry makes on a guess, in namespaces a rules review didnt answer for, see retryGuard in retry.go, nil lists every namespace
	guard *retryGuard
}

// partialType groups the metadata-only stubs of one type, so hydrate can fetch them in full by type
type partialType struct {
	// the type's group, version and resource, for the GETs and lists
	gvr schema.GroupVersionResource
	// the type's kind, set on each object fetched
	kind string
	// tells if the type lives in namespaces, so a fetch goes to the stub's namespace
	namespaced bool
	// the stubs, Partial until hydrate fills them in
	objects []*resource.Object
}

// typeInfo is a discovered type
type typeInfo struct {
	// the type's group, version and resource, what the clients list
	gvr schema.GroupVersionResource
	// the type's kind, set on each listed object
	kind string
	// tells if the type lives in namespaces, cluster-scoped types are skipped when namespaces are given
	namespaced bool
	// true once a list of it succeeded, so resolveOwners can tell an owner deleted from an owner whose type wasnt collected
	listed bool
}

// listTask is one type to list
type listTask struct {
	// the type to list
	info *typeInfo
	// lists the type metadata-only, into stubs
	metadataOnly bool
}

// listResult is what one listTask gave back
type listResult struct {
	// the full objects, for a full list
	objects []*resource.Object
	// the stubs, for a metadata-only list
	partial *partialType
	// the error the list failed with, an error about this type only leaves the other types listed
	err error
	// denied are the namespaces that refused the list with Forbidden, when others allowed it
	denied []string
	// unknown are the namespaces of denied where core Secrets werent tried, as the rules review answered incomplete, so its not known if theyre refused
	unknown []string
	// notTried are the namespaces a retry didnt try, as its guard reached its limit, so its not known if theyre refused, never in denied
	notTried []string
}

// finding codes the cli reads
const (
	// ListDenied is the code of the finding naming the types a namespace refused to list, when others allowed them
	ListDenied = "LIST_DENIED"
	// ListNotTried is the code of the finding on a type a retry didnt try in some namespaces, as its guard reached its limit, so the export may lack it there
	ListNotTried = "LIST_NOT_TRIED"
	// NamespaceScopedAccess is the code of the finding on a capture that read only the kubeconfig context's namespace
	NamespaceScopedAccess = "NAMESPACE_SCOPED_ACCESS"
	// SecretsNotListed is the code of the finding on a read the cluster refused core Secrets to, in some namespaces or all
	// its expected of a view-only role, like EKS's AmazonEKSViewPolicy, so it isnt incomplete, the scope still records Secrets as unread
	SecretsNotListed = "SECRETS_NOT_LISTED"
)

// secretsRefused is the message of a SecretsNotListed finding, with where they werent listed after "listed"
const secretsRefused = "Secrets weren't listed%s (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"

// secretsUnknown is the message of a SecretsNotListed finding where the cluster couldnt say which namespaces allow them, as a webhook authorizer like EKS's answers every rules review incomplete
// after where, the count of namespaces not tried, then where it did refuse them, if anywhere
const secretsUnknown = "Secrets weren't listed%s (the cluster couldn't say which namespaces allow them, so they weren't tried in %s%s)"

// secretsMessage takes where Secrets werent listed, after "listed", the namespaces they werent listed in and those of them the cluster couldnt answer for, and gives back the SecretsNotListed message
// it claims a refusal only when the cluster answered for every namespace
func secretsMessage(where string, denied, unknown []string) string {
	// checking if the cluster answered for every namespace, if so they were refused
	if len(unknown) == 0 {
		return fmt.Sprintf(secretsRefused, where)
	}
	refused := ""
	// checking if some namespaces did refuse them, if so the message says how many
	if n := len(denied) - len(unknown); n > 0 {
		refused = "; its role refuses them in " + text.Plural(n, "namespace", "namespaces")
	}
	return fmt.Sprintf(secretsUnknown, where, text.Plural(len(unknown), "namespace", "namespaces"), refused)
}

// coreSecrets tells if a resource is the core group's Secrets, the one type whose refusal leaves an export complete
func coreSecrets(gvr schema.GroupVersionResource) bool {
	return gvr.Group == "" && gvr.Resource == "secrets"
}

// Collect reads the cluster, it makes ClusterCollector a Collector
// in order it gets the server version, discovery, what the credentials may read (scope), the lists (at most Concurrency at a time), then the requested Namespace objects, missing owners and the full objects behind the metadata-only stubs that are kept
func (c *ClusterCollector) Collect(ctx context.Context) (*Result, error) {
	res := &Result{}
	// checking if the server version can be read, an unknown version is a warning, not a terminal error
	if v, err := c.Discovery.ServerVersionWithContext(ctx); err != nil {
		res.warnError("SERVER_VERSION_UNKNOWN", "", err)
	} else {
		res.KubernetesVersion = v.GitVersion
	}
	res.Live = true
	// invoking discover to find every listable type, its defined below
	discovered, kinds, unavailable, err := c.discover(ctx, res)
	if err != nil {
		return nil, err
	}
	// invoking scope to work out what the credentials may read, its defined below
	// a caller who may only read some namespaces lists with a collector scoped to them
	sc, err := c.scope(ctx, res, kinds)
	if err != nil {
		return nil, err
	}
	// giving this read its own memory of which types may be listed across namespaces, on a copy so the caller's collector is left as it was
	run := *sc
	run.across = &acrossChecks{allowed: map[schema.GroupResource]bool{}}
	sc = &run
	// invoking tasks to pick the types to list, and the ones the limits leave out, its defined below
	tasks, limited, skipped := sc.tasks(discovered)
	// invoking listAll to list them, its defined below
	results, err := sc.listAll(ctx, tasks)
	if err != nil {
		return nil, err
	}
	// invoking retryFailed to list again the types that failed, where theres another way to read them, its defined in retry.go
	sc.retryFailed(ctx, res, tasks, results)
	// invoking merge to add the lists to res in a stable order, its defined below
	partials, listed := sc.merge(ctx, res, tasks, results)
	// checking if theres a scope, if so the types left out on purpose, and the groups discovery couldnt read, go with it
	if res.Scope != nil {
		res.Scope.Skipped = skipped
		res.Scope.Unread = append(res.Scope.Unread, unavailable...)
	}
	// invoking limited to record what the limits left out, its defined below
	sc.limited(res, limited)
	// checking if no type at all could be listed, if so its a terminal error since an empty export would look like an empty cluster
	if listed == 0 && len(tasks) > 0 {
		// invoking IsPermission to check if the first failure was a refusal, its defined in access.go
		// if so the error names the credentials, through Identity, its defined in access.go
		if IsPermission(results[0].err) {
			return nil, &NoAccessError{Identity: Identity(ctx, sc.Dynamic, results[0].err), Namespaces: sc.namespaces(), Err: results[0].err}
		}
		return nil, fmt.Errorf("no resource type could be listed; first error: %w", redact.Described(results[0].err))
	}
	// invoking getNamespaces to add the requested Namespace objects, its defined below
	if err := sc.getNamespaces(ctx, res, kinds); err != nil {
		return nil, err
	}
	// invoking resolveOwners to look up controller owners missing from the lists, its defined below
	if err := sc.resolveOwners(ctx, res, kinds); err != nil {
		return nil, err
	}
	// invoking hydrate to fetch in full the stubs the export keeps, its defined below
	if err := sc.hydrate(ctx, res, partials); err != nil {
		return nil, err
	}
	// invoking serverTime for the API server's time once every read is done, its defined below
	res.ServerTime = c.serverTime(ctx)
	return res, nil
}

// serverTime asks the API server its version once more, after the lists, and gives back the time in its response's Date header, or zero when it gave none
// every managedFields time read was set before it by the server's own clock, so its an upper bound for them, a write time later than it is no time to trust
func (c *ClusterCollector) serverTime(ctx context.Context) time.Time {
	st, ok := c.Discovery.(interface{ ServerTime() (time.Time, bool) })
	// checking if discovery doesnt read the Date header, like a fake in tests, if so the time isnt known
	if !ok {
		return time.Time{}
	}
	// checking if the server couldnt be asked, if so the time isnt known, a time from before the lists isnt an upper bound
	if _, err := c.Discovery.ServerVersionWithContext(ctx); err != nil {
		return time.Time{}
	}
	t, _ := st.ServerTime()
	return t
}

// discover gives back every listable type the server serves, one version per API group, and the same keyed by group and kind
// the by-kind map is for resolveOwners, since owner references name a kind, not a resource
// and an Unread entry, kind empty, for each group discovery couldnt read any version of, since its kinds arent known
func (c *ClusterCollector) discover(ctx context.Context, res *Result) ([]*typeInfo, map[schema.GroupKind]*typeInfo, []*snapshotv1alpha1.Unread, error) {
	// invoking discover.PreferredResources for the preferred version of each group, its defined in internal/discover/preferred.go
	lists, err := discover.PreferredResources(ctx, c.Discovery)
	// checking if discovery failed in some way
	if err != nil {
		// invoking discover.IsPartial to check if only some groups failed, its defined in internal/discover/preferred.go
		// if every group failed, or it wasnt partial, thats a terminal error
		if !discover.IsPartial(err) || len(lists) == 0 {
			return nil, nil, nil, fmt.Errorf("discovering API resources: %w", redact.Described(err))
		}
		// an aggregated API like metrics-server may be registered but unreachable, a warning, not a terminal error
		// invoking metricsOnly to tell if only the metrics APIs failed, which hold live metrics and nothing an export writes, its defined below
		if metricsOnly(err) {
			res.warnError(MetricsUnavailable, "", err)
		} else {
			res.warnError("DISCOVERY_PARTIAL", "", err)
		}
	}
	kinds := map[schema.GroupKind]*typeInfo{}
	var discovered []*typeInfo
	// going through each group version discovery found
	for _, list := range lists {
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		// checking if the group version doesnt parse, if so its skipped with a warning
		if err != nil {
			res.warn("DISCOVERY_BAD_GROUP_VERSION", "discovery gave a group version that doesn't parse")
			continue
		}
		// going through each resource of that group version
		for _, r := range list.APIResources {
			// checking if its a subresource, or not listable like SubjectAccessReview, if so its skipped
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "get") {
				continue
			}
			// invoking plainKind to check the kind looks like a real kind name, its defined below
			// kinds name files of the export and an aggregated API server can serve any text, so an odd one is not read
			if !plainKind(r.Kind) {
				res.warn("DISCOVERY_BAD_KIND", fmt.Sprintf("%s: resource %s has kind %q, not a plain name: not read", list.GroupVersion, r.Name, r.Kind))
				continue
			}
			info := &typeInfo{gvr: gv.WithResource(r.Name), kind: r.Kind, namespaced: r.Namespaced}
			kinds[schema.GroupKind{Group: gv.Group, Kind: r.Kind}] = info
			discovered = append(discovered, info)
		}
	}
	// invoking undiscovered for the groups that couldnt be read, its defined below
	return discovered, kinds, undiscovered(lists, err), nil
}

// MetricsUnavailable is the code of the finding on a discovery that failed only for the metrics APIs, which hold live metrics and nothing an export writes, so the export lacks nothing
const MetricsUnavailable = "METRICS_API_UNAVAILABLE"

// metricsGroups are the aggregated APIs that serve live metrics, computed on read, metrics-server's and the custom and external metrics adapters'
var metricsGroups = map[string]bool{"metrics.k8s.io": true, "custom.metrics.k8s.io": true, "external.metrics.k8s.io": true}

// metricsOnly takes discovery's error and tells if every group version it failed for is one of metricsGroups
func metricsOnly(err error) bool {
	var p *discover.PartialError
	// checking if its the partial error, if not it cant be told
	if !errors.As(err, &p) || len(p.Failed) == 0 {
		return false
	}
	// going through each failed group version, any other group means the export lacks it
	for gvs := range p.Failed {
		if gv, err := schema.ParseGroupVersion(gvs); err != nil || !metricsGroups[gv.Group] {
			return false
		}
	}
	return true
}

// undiscovered takes what discovery read and its error, and gives back an Unread entry, kind empty, per group whose every version failed, sorted by group
// a group with one version read still has its types listed from it, so its left out
func undiscovered(lists []*metav1.APIResourceList, err error) []*snapshotv1alpha1.Unread {
	var p *discover.PartialError
	// checking if some group versions failed, if not theres nothing to record
	if !errors.As(err, &p) {
		return nil
	}
	read := map[string]bool{}
	// recording each group a version was read of
	for _, l := range lists {
		// checking if the group version parses, a bad one was warned about and names no group
		if gv, err := schema.ParseGroupVersion(l.GroupVersion); err == nil {
			read[gv.Group] = true
		}
	}
	failed := map[string]snapshotv1alpha1.UnreadReason{}
	// going through each failed group version, keeping the groups none of whose versions were read
	for gvs, gerr := range p.Failed {
		gv, err := schema.ParseGroupVersion(gvs)
		// checking if it doesnt parse or its group was read in another version, if so its skipped
		if err != nil || read[gv.Group] {
			continue
		}
		// invoking discoveryReason to say why, its defined below
		why := discoveryReason(gerr)
		// checking if another version of the group gave a reason that ranks higher, if so it stays, so the answer doesnt depend on map order
		if prev, ok := failed[gv.Group]; ok && discoveryRank[prev] >= discoveryRank[why] {
			continue
		}
		failed[gv.Group] = why
	}
	groups := make([]string, 0, len(failed))
	// collecting the groups so theyre sorted
	for g := range failed {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	out := make([]*snapshotv1alpha1.Unread, 0, len(groups))
	// adding each groups entry
	for _, g := range groups {
		out = append(out, &snapshotv1alpha1.Unread{Group: g, Reason: failed[g]})
	}
	return out
}

// discoveryRank orders the reasons a group's versions can fail with, the group gets the highest, an unavailable API first as the group as a whole was down
var discoveryRank = map[snapshotv1alpha1.UnreadReason]int{
	snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_FOUND:       1,
	snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN:       2,
	snapshotv1alpha1.UnreadReason_UNREAD_REASON_API_UNAVAILABLE: 3,
}

// discoveryReason gives why discovery couldnt read a group version, unavailable unless the API server refused it or no longer serves it
// a group version fails discovery mostly when its an aggregated API, like metrics.k8s.io, whose server is down or whose APIService isnt Available
func discoveryReason(err error) snapshotv1alpha1.UnreadReason {
	// checking what the API server said
	switch {
	case apierrors.IsForbidden(err):
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN
	case apierrors.IsNotFound(err):
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_FOUND
	default:
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_API_UNAVAILABLE
	}
}

// plainKind tells if kind is an ascii letter followed by letters and digits, as every kubernetes kind is
func plainKind(kind string) bool {
	// checking each character
	for i, r := range kind {
		// checking if its a letter, or a digit past the first character, anything else fails
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return kind != ""
}

// tasks gives back the types to list, sorted since discovery order varies and sorting keeps the result the same every run
// the types the limits leave out, as Unread entries with the kind discovery gives
// and the types left out on purpose, with why, sorted the same way
func (c *ClusterCollector) tasks(discovered []*typeInfo) ([]listTask, []*snapshotv1alpha1.Unread, []*snapshotv1alpha1.SkippedType) {
	var tasks []listTask
	var limited []*snapshotv1alpha1.Unread
	var skipped []*snapshotv1alpha1.SkippedType
	// going through each discovered type
	for _, info := range discovered {
		gk := schema.GroupKind{Group: info.gvr.Group, Kind: info.kind}
		// invoking skip to check if the type is left out, its defined below
		if c.skip(info.gvr.GroupResource()) {
			skipped = append(skipped, &snapshotv1alpha1.SkippedType{Group: gk.Group, Kind: gk.Kind, Reason: snapshotv1alpha1.SkipReason_SKIP_REASON_RUNTIME_STATE})
			continue
		}
		// invoking SkipKind to check if the limits leave the type out, its defined in limits.go
		if c.Limits.SkipKind(gk) {
			why := snapshotv1alpha1.UnreadReason_UNREAD_REASON_EXCLUDED
			// invoking ByDesign to check if its never read by design, like Secrets for the agent, rather than by a setting, its defined in limits.go
			if c.Limits.ByDesign(gk) {
				why = snapshotv1alpha1.UnreadReason_UNREAD_REASON_BY_DESIGN
			}
			limited = append(limited, &snapshotv1alpha1.Unread{Group: gk.Group, Kind: gk.Kind, Reason: why})
			continue
		}
		// checking if namespaces were given and the type is cluster-scoped, if so its not read
		if !info.namespaced && len(c.Namespaces) > 0 {
			// checking if its Namespace, if so its not recorded, since getNamespaces reads the ones asked for by name
			if gk != (schema.GroupKind{Kind: "Namespace"}) {
				skipped = append(skipped, &snapshotv1alpha1.SkippedType{Group: gk.Group, Kind: gk.Kind, Reason: snapshotv1alpha1.SkipReason_SKIP_REASON_CLUSTER_SCOPED})
			}
			continue
		}
		// invoking metadataOnly to pick how to list it, only when theres a metadata client, its defined below
		tasks = append(tasks, listTask{info: info, metadataOnly: c.Metadata != nil && c.metadataOnly(info.gvr.GroupResource())})
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].info.gvr.String() < tasks[j].info.gvr.String() })
	sort.Slice(skipped, func(i, j int) bool {
		return skipped[i].Group < skipped[j].Group || (skipped[i].Group == skipped[j].Group && skipped[i].Kind < skipped[j].Kind)
	})
	return tasks, limited, skipped
}

// limited takes the types the limits left out and records them, with the excluded namespaces, as unread in the scope, so a diff never counts them as deleted
// and adds a READ_LIMITED finding saying what the limits left out
func (c *ClusterCollector) limited(res *Result, types []*snapshotv1alpha1.Unread) {
	// invoking Describe to say what the limits leave out, its defined in limits.go
	what := c.Limits.Describe()
	// checking if the limits leave nothing out, if so theres nothing to record
	if what == "" {
		return
	}
	// checking if theres a scope, the cluster collector always sets one
	if res.Scope != nil {
		// invoking unreadNamespaces for the excluded namespaces, its defined in limits.go
		res.Scope.Unread = append(append(res.Scope.Unread, types...), c.Limits.unreadNamespaces()...)
	}
	res.Findings = append(res.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     ReadLimited,
		Message:  "the capture's settings left out " + what,
	})
}

// merge adds the lists' objects to res in task order, so the result doesnt depend on which list finished first, and records what couldnt be read
// it gives back the metadata-only types, and how many types were listed
func (c *ClusterCollector) merge(ctx context.Context, res *Result, tasks []listTask, results []listResult) ([]*partialType, int) {
	var partials []*partialType
	listed := 0
	// the types refused in some of the namespaces read, by namespace
	deniedIn := map[string][]string{}
	// what couldnt be read, and what was, for the scope
	var unread []*snapshotv1alpha1.Unread
	var listedTypes []*snapshotv1alpha1.ListedType
	// going through each result, in task order
	for i, r := range results {
		gvr := tasks[i].info.gvr
		// checking if a retry left namespaces untried and listed it in none, if so its unread as not tried, Secrets too, so no limit hides behind a refusal, invoking notTriedMessage, its defined in retry.go
		if r.err != nil && len(r.notTried) > 0 {
			res.warn(ListNotTried, notTriedMessage(gvr.GroupResource(), r))
			unread = append(unread, &snapshotv1alpha1.Unread{Group: gvr.Group, Kind: tasks[i].info.kind, Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_TRIED})
			continue
		}
		// checking if the list failed, an error the API server gave for one type is a warning and the type is recorded as unread
		// checking if its core Secrets the cluster refused, if so thats what a view-only role does, and the finding says so without an error
		if r.err != nil && apierrors.IsForbidden(r.err) && coreSecrets(gvr) {
			// invoking secretsMessage for the wording, its defined above, it says the cluster couldnt say where its rules reviews were incomplete
			res.warn(SecretsNotListed, secretsMessage("", r.denied, r.unknown))
			unread = append(unread, &snapshotv1alpha1.Unread{Group: gvr.Group, Kind: tasks[i].info.kind, Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN})
			continue
		}
		if r.err != nil {
			res.warnError("LIST_FAILED", gvr.String(), r.err)
			// invoking unreadReason to say why, its defined below
			unread = append(unread, &snapshotv1alpha1.Unread{Group: gvr.Group, Kind: tasks[i].info.kind, Reason: unreadReason(r.err)})
			continue
		}
		tasks[i].info.listed = true
		listed++
		listedTypes = append(listedTypes, &snapshotv1alpha1.ListedType{Group: gvr.Group, Kind: tasks[i].info.kind})
		// checking if a retry left namespaces untried, if so its unread there as not tried, with a finding of its own, never a refusal
		if len(r.notTried) > 0 {
			res.warn(ListNotTried, notTriedMessage(gvr.GroupResource(), r))
			for _, ns := range r.notTried {
				unread = append(unread, &snapshotv1alpha1.Unread{Namespace: ns, Group: gvr.Group, Kind: tasks[i].info.kind, Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_TRIED})
			}
		}
		// checking if its core Secrets some namespaces refused, if so they get a finding of their own, as view-only roles refuse them
		if len(r.denied) > 0 && coreSecrets(gvr) {
			res.warn(SecretsNotListed, secretsMessage(" in "+text.Plural(len(r.denied), "namespace", "namespaces")+": "+truncateList(r.denied, 12), r.denied, r.unknown))
		}
		// recording each namespace that refused this type
		for _, ns := range r.denied {
			// checking if its core Secrets, if so its unread there without a LIST_DENIED finding
			if !coreSecrets(gvr) {
				deniedIn[ns] = append(deniedIn[ns], gvr.GroupResource().String())
			}
			unread = append(unread, &snapshotv1alpha1.Unread{Namespace: ns, Group: gvr.Group, Kind: tasks[i].info.kind, Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN})
		}
		// checking if it was a metadata-only list, if so its stubs are kept aside for hydrate as well
		if r.partial != nil {
			partials = append(partials, r.partial)
			res.Objects = append(res.Objects, r.partial.objects...)
		} else {
			res.Objects = append(res.Objects, r.objects...)
		}
	}
	// checking if scope recorded what is read, if so the unread types go with it
	if res.Scope != nil {
		res.Scope.Unread = unread
		res.Scope.Listed = listedTypes
	}
	// invoking warnDenied to add a finding for each namespace that refused some types, its defined below
	c.warnDenied(ctx, res, deniedIn)
	return partials, listed
}

// unreadReason gives why a list failed, for its Unread entry
func unreadReason(err error) snapshotv1alpha1.UnreadReason {
	// checking what the API server said, anything but a refusal, a missing type or an unavailable API is an error
	switch {
	case apierrors.IsForbidden(err):
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN
	case apierrors.IsNotFound(err):
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_FOUND
	case apierrors.IsServiceUnavailable(err):
		// a 503, what the API server answers for an aggregated API whose server is down
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_API_UNAVAILABLE
	default:
		return snapshotv1alpha1.UnreadReason_UNREAD_REASON_ERROR
	}
}

// warnDenied adds a LIST_DENIED finding for each namespace that refused some types, naming the credentials when known
func (c *ClusterCollector) warnDenied(ctx context.Context, res *Result, deniedIn map[string][]string) {
	// checking if no namespace refused a type, if so theres no finding to add
	if len(deniedIn) == 0 {
		return
	}
	identity := ""
	// checking if scope already found who the credentials are, if so thats reused
	if res.Scope != nil {
		identity = res.Scope.Identity
	}
	// checking if the identity is still unknown, if so we ask the cluster
	if identity == "" {
		// invoking Identity to ask the cluster who we are, its defined in access.go
		identity = Identity(ctx, c.Dynamic)
		// checking if theres a scope to keep the answer in
		if res.Scope != nil {
			res.Scope.Identity = identity
		}
	}
	who := "these credentials"
	// checking if we know who the credentials belong to, if so the finding names them
	if identity != "" {
		who += " (" + identity + ")"
	}
	nss := make([]string, 0, len(deniedIn))
	// collecting the namespaces, to sort them for a stable order
	for ns := range deniedIn {
		nss = append(nss, ns)
	}
	sort.Strings(nss)
	// adding one finding per namespace, truncateList caps the types named, its defined in access.go
	for _, ns := range nss {
		res.warn(ListDenied, fmt.Sprintf("in namespace %s, %s may not list %s, so they were not read there: %s",
			ns, who, text.Plural(len(deniedIn[ns]), "type", "types"), truncateList(deniedIn[ns], 12)))
	}
}

// hydrate fetches in full the metadata-only objects the ownership stage will keep, those with no controller owner or one not collected
// it must decide the way ownership.ControllerOwnerResolver does, or snapshot.Build rejects a stub left metadata-only
// it goes in rounds, since an object found gone can leave its children needing a fetch next round
func (c *ClusterCollector) hydrate(ctx context.Context, res *Result, partials []*partialType) error {
	// checking if there were no metadata-only lists, if so theres no stub to fetch
	if len(partials) == 0 {
		return nil
	}
	limit := c.HydrateGetLimit
	// checking if the limit was left unset, if so the default applies
	if limit == 0 {
		limit = DefaultHydrateGetLimit
	}

	// gone marks stubs that went away, theyre dropped at the end
	gone := map[*resource.Object]bool{}
	// unreadable marks gone objects that couldnt be fetched, as opposed to deleted ones, their children are kept, not dropped as garbage
	unreadable := map[*resource.Object]bool{}
	// tried marks stubs already fetched or attempted, so each is tried once
	tried := map[*resource.Object]bool{}
	// repeating rounds until one fetches no stub
	for {
		// recomputed every round, objects removed last round no longer count as owners
		present := make(map[types.UID]bool, len(res.Objects))
		goneStatus := map[types.UID]resource.OwnerStatus{}
		// sorting each object into present, gone unreadable or gone deleted
		for _, o := range res.Objects {
			// checking which of those it is
			switch {
			case !gone[o]:
				present[o.GetUID()] = true
			case unreadable[o]:
				goneStatus[o.GetUID()] = resource.OwnerNotCollected
			default:
				goneStatus[o.GetUID()] = resource.OwnerDeleted
			}
		}

		fetched := false
		// going through each metadata-only type
		for _, pt := range partials {
			// invoking toFetch to pick this type's stubs to fetch this round, its defined below
			need := toFetch(pt, gone, tried, present, goneStatus)
			// checking if none need fetching, if so the type is done this round
			if len(need) == 0 {
				continue
			}
			fetched = true

			var err error
			// checking if few enough are needed to GET them one by one
			if limit > 0 && len(need) <= limit {
				// invoking hydrateByGet to fetch each one by name, its defined below
				err = c.hydrateByGet(ctx, pt, need, gone)
			} else {
				// invoking hydrateByList to list every object of the type in full instead, its defined below
				err = c.hydrateByList(ctx, pt, need, gone)
			}
			// checking if the fetch failed
			if err != nil {
				// invoking kube.IsObjectError to check if the error is about this type only, its defined in internal/kube/kube.go
				// if so its a warning, the stubs are marked gone and unreadable and their children are fetched next round
				if kube.IsObjectError(err) {
					// checking if its core Secrets the cluster refused to get, if so its what a view-only role does, as for a refused list
					// the scope records Secrets as unread, so the pipeline still finds the Secrets the objects name, for RESTORE.md
					if apierrors.IsForbidden(err) && coreSecrets(pt.gvr) {
						res.warn(SecretsNotListed, fmt.Sprintf(secretsRefused, " in full"))
						if res.Scope != nil {
							res.Scope.Unread = append(res.Scope.Unread, &snapshotv1alpha1.Unread{Group: pt.gvr.Group, Kind: pt.kind, Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN})
						}
					} else {
						res.warnError("HYDRATE_FAILED", pt.gvr.String(), err)
					}
					// marking each needed stub that is still a stub gone and unreadable, the ones fetched in full before the failure are kept
					for _, o := range need {
						// checking if it was fetched in full, if so its kept
						if !o.Partial {
							continue
						}
						gone[o] = true
						unreadable[o] = true
					}
					continue
				}
				return fmt.Errorf("fetching %s: %w", pt.gvr, redact.Described(err))
			}
		}
		// checking if this round fetched no stub, if so were done
		if !fetched {
			break
		}
	}
	// checking if any stubs went away, if so theyre removed from the objects
	if len(gone) > 0 {
		res.Objects = slices.DeleteFunc(res.Objects, func(o *resource.Object) bool { return gone[o] })
	}
	return nil
}

// toFetch gives back pt's stubs to fetch in full this round, and marks them tried
// those are the ones the ownership stage will keep, and the children of objects that went away this run, which may have gone too (cascading deletion) or still exist as garbage the ownership stage drops
func toFetch(pt *partialType, gone, tried map[*resource.Object]bool, present map[types.UID]bool, goneStatus map[types.UID]resource.OwnerStatus) map[types.UID]*resource.Object {
	need := map[types.UID]*resource.Object{}
	// going through each stub of the type
	for _, o := range pt.objects {
		// checking if its already gone or tried, if so its skipped
		if gone[o] || tried[o] {
			continue
		}
		ownerGone := false
		// checking if it has a controller owner
		if owner := metav1.GetControllerOfNoCopy(o); owner != nil {
			var st resource.OwnerStatus
			// checking if that owner went away, if so the stub takes on why
			if st, ownerGone = goneStatus[owner.UID]; ownerGone {
				o.OwnerStatus = st
			}
		}
		// checking if the owner went away, or else the same rule the ownership stage drops by
		// invoking ownership.IsChild for that rule, its defined in pkg/ownership/ownership.go
		if ownerGone || !ownership.IsChild(o, present) {
			need[o.GetUID()] = o
			tried[o] = true
		}
	}
	return need
}

// hydrateByGet fetches each needed stub by name, marking gone the ones deleted or recreated since the list
func (c *ClusterCollector) hydrateByGet(ctx context.Context, pt *partialType, need map[types.UID]*resource.Object, gone map[*resource.Object]bool) error {
	var failed error
	// fetching each stub
	for _, o := range need {
		u, err := c.Dynamic.Resource(pt.gvr).Namespace(o.GetNamespace()).Get(ctx, o.GetName(), metav1.GetOptions{})
		// checking what the GET gave back
		switch {
		// checking if its not found, if so its gone, deleted since the list
		case apierrors.IsNotFound(err):
			gone[o] = true
		// checking if the server refused this one object, if so the error is kept and the other stubs are still fetched, this one stays a stub
		case err != nil && kube.IsObjectError(err):
			// checking if its the first refusal, if so its the one reported
			if failed == nil {
				failed = err
			}
		case err != nil:
			return err
		case u.GetUID() != o.GetUID():
			// deleted and recreated since the list, the new object wasnt part of this capture
			gone[o] = true
		default:
			// invoking setFull to put the full object in place of the stub, its defined below
			setFull(o, u, pt)
		}
	}
	return failed
}

// hydrateByList lists every object of the type in full, filling in the needed stubs by uid, a stub not in the list is gone
func (c *ClusterCollector) hydrateByList(ctx context.Context, pt *partialType, need map[types.UID]*resource.Object, gone map[*resource.Object]bool) error {
	seen := map[types.UID]bool{}
	// invoking listFull with a keep func that fills the stubs as the items go by, its defined below
	_, err := c.listFull(ctx, pt.gvr, pt.kind, pt.namespaced, func(u *unstructured.Unstructured) bool {
		// checking if this item is one of the needed stubs, if so setFull fills it in, its defined below
		if o, ok := need[u.GetUID()]; ok {
			setFull(o, u, pt)
			seen[u.GetUID()] = true
		}
		return false // false so listFull keeps no item, setFull already updated the stub in place
	}, func(string) {}) // a namespace that refused the list had no stubs to fill
	if err != nil {
		return err
	}
	// marking gone each needed stub the list didnt have
	for uid, o := range need {
		// checking if the list didnt have it
		if !seen[uid] {
			gone[o] = true
		}
	}
	return nil
}

// setFull replaces the stub o with its full object u, setting the api version and kind the stub had
func setFull(o *resource.Object, u *unstructured.Unstructured, pt *partialType) {
	u.SetAPIVersion(pt.gvr.GroupVersion().String())
	u.SetKind(pt.kind)
	o.Unstructured = u
	o.Partial = false
	// invoking CompactManagedFields for the full object's managedFields, its defined in pkg/resource/resource.go
	o.CompactManagedFields()
}

// newObject wraps u as a resource.Object with its managedFields moved out of the manifest, as every collected object is
// a large cluster's managedFields, held as decoded JSON, would take more memory than the rest of its objects
func newObject(u *unstructured.Unstructured) *resource.Object {
	o := resource.New(u)
	// invoking CompactManagedFields to parse them once and drop the decoded JSON, its defined in pkg/resource/resource.go
	o.CompactManagedFields()
	return o
}

// listFull is a paged list of gvr through the dynamic client, keep filters the items when set, as hydrateByList does
// denied hears about each namespace that refused the list
func (c *ClusterCollector) listFull(ctx context.Context, gvr schema.GroupVersionResource, kind string, namespaced bool, keep func(*unstructured.Unstructured) bool, denied func(ns string)) ([]*resource.Object, error) {
	var out []*resource.Object
	gr := gvr.GroupResource()
	// invoking withSelector to leave the excluded namespaces out of the request, its defined in limits.go
	opts := metav1.ListOptions{FieldSelector: c.Limits.withSelector("", gr, namespaced)}
	// invoking paginateExcluding with a page func for each namespace and a func for each item, its defined below
	err := c.paginateExcluding(ctx, gr, namespaced, opts, func(ns string) pager.ListPageFunc {
		return func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			return c.Dynamic.Resource(gvr).Namespace(ns).List(ctx, opts)
		}
	}, func(obj runtime.Object) error {
		u, ok := obj.(*unstructured.Unstructured)
		// checking if the item isnt Unstructured, the dynamic client always gives that so anything else is a terminal error
		if !ok {
			return fmt.Errorf("unexpected list item type %T", obj)
		}
		// invoking Excluded to check if the server sent an excluded namespace's object anyway, if so its dropped, its defined in limits.go
		if c.Limits.Excluded(gr, u) {
			return nil
		}
		// setting the api version and kind on each item by hand, some list items lack them
		u.SetAPIVersion(gvr.GroupVersion().String())
		u.SetKind(kind)
		o := newObject(u)
		// invoking Trim to drop the values the limits leave out, before anything else sees the item, its defined in limits.go
		c.Limits.Trim(o)
		// checking if theres a filter and it leaves this item out
		if keep != nil && !keep(u) {
			return nil
		}
		// checking if theres a redact func, if so the values go now rather than after the whole cluster is read
		if c.Redact != nil {
			c.Redact(o)
		}
		out = append(out, o)
		return nil
	}, denied)
	return out, err
}

// listMetadata lists pt.gvr metadata-only, into stubs in pt.objects, and for pods also tags the terminated ones with their phase
func (c *ClusterCollector) listMetadata(ctx context.Context, pt *partialType, denied func(ns string)) error {
	// invoking eachMetadata to page through the metadata, its defined below
	err := c.eachMetadata(ctx, pt.gvr, pt.namespaced, metav1.ListOptions{}, func(pom *metav1.PartialObjectMetadata) error {
		// turning the partial object metadata into a stub Unstructured, holding only metadata and marked Partial
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&pom.ObjectMeta)
		if err != nil {
			return err
		}
		u := &unstructured.Unstructured{Object: map[string]any{"metadata": m}}
		u.SetAPIVersion(pt.gvr.GroupVersion().String())
		u.SetKind(pt.kind)
		o := newObject(u)
		o.Partial = true
		pt.objects = append(pt.objects, o)
		return nil
	}, denied)
	// checking if the list failed or the type isnt pods, either way were done
	if err != nil || pt.gvr.GroupResource() != podsResource {
		return err
	}
	// invoking tagPodPhases to mark the terminated pods, its defined below
	return c.tagPodPhases(ctx, pt, pt.namespaced)
}

// podsResource is the core pods type, the one listMetadata tags phases on
var podsResource = schema.GroupResource{Resource: "pods"}

// tagPodPhases sets status.phase on terminated pod stubs, for TERMINATED_PODS_TO_CLEANUP
// the metadata API gives back no status, so it lists the Succeeded and Failed pods by field selector
func (c *ClusterCollector) tagPodPhases(ctx context.Context, pt *partialType, namespaced bool) error {
	byUID := make(map[types.UID]*resource.Object, len(pt.objects))
	// indexing the stubs by uid
	for _, o := range pt.objects {
		byUID[o.GetUID()] = o
	}
	// listing the pods in each terminated phase
	for _, phase := range []string{"Succeeded", "Failed"} {
		opts := metav1.ListOptions{FieldSelector: "status.phase=" + phase}
		// invoking eachMetadata to page through the pods in this phase, its defined below
		err := c.eachMetadata(ctx, pt.gvr, namespaced, opts, func(pom *metav1.PartialObjectMetadata) error {
			// checking if this pod has a stub, if so the phase goes on it
			if o, ok := byUID[pom.UID]; ok {
				_ = unstructured.SetNestedField(o.Object, phase, "status", "phase") // cant fail, a stub has no status yet
			}
			return nil
		}, func(string) {})
		if err != nil {
			return err
		}
	}
	return nil
}

// eachMetadata is listFull's paging, metadata-only, calling fn with each item
func (c *ClusterCollector) eachMetadata(ctx context.Context, gvr schema.GroupVersionResource, namespaced bool, opts metav1.ListOptions, fn func(*metav1.PartialObjectMetadata) error, denied func(ns string)) error {
	gr := gvr.GroupResource()
	// invoking withSelector to leave the excluded namespaces out of the request, its defined in limits.go
	opts.FieldSelector = c.Limits.withSelector(opts.FieldSelector, gr, namespaced)
	// invoking paginateExcluding with a page func for each namespace and a func for each item, its defined below
	return c.paginateExcluding(ctx, gr, namespaced, opts, func(ns string) pager.ListPageFunc {
		return func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			return c.Metadata.Resource(gvr).Namespace(ns).List(ctx, opts)
		}
	}, func(obj runtime.Object) error {
		pom, ok := obj.(*metav1.PartialObjectMetadata)
		// checking if the item isnt PartialObjectMetadata, the metadata client always gives that so anything else is a terminal error
		if !ok {
			return fmt.Errorf("unexpected list item type %T", obj)
		}
		// invoking excluded to check if the server sent an excluded namespace's object anyway, if so its dropped, its defined in limits.go
		if c.Limits.excluded(gr, pom.Namespace, pom.Name) {
			return nil
		}
		return fn(pom)
	}, denied)
}

// paginateExcluding is paginate with the excluded namespaces in opts' field selector
// a type whose server refuses the selector, like one serving only metadata.name, is listed again without it, the item funcs drop the excluded namespaces
// so the server sends that type's objects in those namespaces, and the collector never keeps them
func (c *ClusterCollector) paginateExcluding(ctx context.Context, gr schema.GroupResource, namespaced bool, opts metav1.ListOptions, page func(ns string) pager.ListPageFunc, fn func(runtime.Object) error, denied func(ns string)) error {
	err := c.paginate(ctx, gr, namespaced, opts, page, fn, denied)
	// checking if the exclusions are in the selector and the server refused it as a bad request, if so the list is made again without them
	if err == nil || len(c.Limits.ExcludeNamespaces) == 0 || !apierrors.IsBadRequest(err) || !strings.Contains(opts.FieldSelector, "!=") {
		return err
	}
	// invoking withoutExclusions to take the exclusion terms off the selector, its defined in limits.go
	opts.FieldSelector = c.Limits.withoutExclusions(opts.FieldSelector)
	return c.paginate(ctx, gr, namespaced, opts, page, fn, denied)
}

// paginate wraps client-go's pager, once per namespace for namespaced types when namespaces are set (or once across them all, see paginateAcross), otherwise once for all namespaces
// listing several namespaces, one that refuses the type with Forbidden is skipped and passed to denied, when set, since a role can allow ConfigMaps in one namespace and not another
// the type fails only if every namespace refuses it
func (c *ClusterCollector) paginate(ctx context.Context, gr schema.GroupResource, namespaced bool, opts metav1.ListOptions, page func(ns string) pager.ListPageFunc, fn func(runtime.Object) error, denied func(ns string)) error {
	namespaces := []string{metav1.NamespaceAll}
	// checking if the type is namespaced and namespaces were given, if so each is listed on its own, unless one list across them all is cheaper
	if namespaced && len(c.Namespaces) > 0 {
		// invoking namespaces for them without repeats, its defined below
		namespaces = c.namespaces()
		// invoking paginateAcross to try one list across every namespace, its defined below
		if done, err := c.paginateAcross(ctx, gr, opts, page, fn, namespaces); done {
			return err
		}
	}
	var refused []string
	var first error
	tried := 0
	// listing each namespace page by page
	for _, ns := range namespaces {
		// checking if a retry's guard holds this namespace back, if so its not listed, the guard records it, invoking try, its defined in retry.go
		if c.guard != nil && !c.guard.try(ns) {
			continue
		}
		tried++
		p := pager.New(page(ns))
		// invoking pageSize for the page size, its defined below
		p.PageSize = c.pageSize()
		err := p.EachListItem(ctx, opts, fn)
		// checking if a retry's guard counts it, invoking done, its defined in retry.go
		if c.guard != nil {
			c.guard.done(ns, err)
		}
		// checking if listing this namespace failed
		if err != nil {
			// checking if the failure cant be skipped, no denied func, a single list, or not a Forbidden, if so it goes back as is
			if denied == nil || len(namespaces) == 1 || !apierrors.IsForbidden(err) {
				return err
			}
			refused = append(refused, ns)
			// checking if this is the first refusal, if so its kept to give back when every namespace refuses
			if first == nil {
				first = err
			}
		}
	}
	// checking if every namespace tried refused, if so the type fails with the first refusal, a guard that held back every namespace leaves none tried and no error
	if tried > 0 && len(refused) == tried {
		return first
	}
	// passing each refused namespace to denied
	for _, ns := range refused {
		denied(ns)
	}
	return nil
}

// pageSize gives c.PageSize, or DefaultPageSize when its left unset
func (c *ClusterCollector) pageSize() int64 {
	// checking if the page size was left unset, if so the default applies
	if c.PageSize == 0 {
		return DefaultPageSize
	}
	return c.PageSize
}

// paginateAcross lists a namespaced type across every namespace at once and passes fn only the items in namespaces, the rest are dropped before fn sees them
// per namespace a type costs at least one request each, so with many namespaces and few objects one list across them all is far cheaper
// its first page is also the check that the credentials may list across the cluster, so it costs nothing extra when they may
// done is false when the lists per namespace should run instead, nothing was passed to fn then
// that is with one namespace, when the first page fails (refused, or any other error, which the lists per namespace then report as they always have)
// when the server ignored the page size, when the whole list would take more pages than there are namespaces, or the server doesnt say how many are left (it doesnt with a selector)
// a later page that fails, even when the list expired, fails the type with an acrossError, as an expired list per namespace fails it too
// the items before it already went to fn, holding them back to retry per namespace would hold them with their full managedFields
// so its never more requests than the lists per namespace, and never reads more than one page per namespace asked for
// its never tried for a type in neverAcross, nor with the readable namespaces, nor when an access review says the list across would be refused
// so namespace-scoped credentials, the usual reason for -n, make no list that is sure to be refused
func (c *ClusterCollector) paginateAcross(ctx context.Context, gr schema.GroupResource, opts metav1.ListOptions, page func(ns string) pager.ListPageFunc, fn func(runtime.Object) error, namespaces []string) (bool, error) {
	// checking if theres only one namespace, if so its list is the cheapest
	if len(namespaces) < 2 {
		return false, nil
	}
	// checking if the type is never listed across, or the namespaces are the readable ones, which means the credentials may not read across the cluster
	if neverAcross[gr] || c.readable {
		return false, nil
	}
	// invoking mayListAcross to ask once per type if the list across would be allowed, its defined below
	if !c.mayListAcross(ctx, gr) {
		return false, nil
	}
	size := c.pageSize()
	first := opts
	first.Limit = size
	obj, err := page(metav1.NamespaceAll)(ctx, first)
	// checking if the first page failed, if so the lists per namespace run, and say why if it fails there too
	if err != nil {
		return false, nil
	}
	// invoking acrossFits to check the whole list is worth reading across, its defined below
	next, ok := acrossFits(obj, size, len(namespaces))
	if !ok {
		return false, nil
	}
	want := make(map[string]bool, len(namespaces))
	// marking each namespace asked for
	for _, ns := range namespaces {
		want[ns] = true
	}
	// keep passes fn the items in a namespace asked for, the rest are dropped here
	keep := func(o runtime.Object) error {
		m, err := meta.Accessor(o)
		if err != nil {
			return err
		}
		// checking if the item is outside the namespaces asked for, if so its dropped
		if !want[m.GetNamespace()] {
			return nil
		}
		// invoking detach so the item doesnt hold its page, and the dropped items in it, in memory, its defined below
		return fn(detach(o))
	}
	// going through the first page's items
	if err := meta.EachListItem(obj, keep); err != nil {
		return true, err
	}
	// checking if theres more than the first page, if so the rest is listed from where it ended
	if next != "" {
		p := pager.New(page(metav1.NamespaceAll))
		p.PageSize = size
		opts.Continue = next
		err := p.EachListItem(ctx, opts, keep)
		// checking if a later page got an answer from the server, an expired list, a refusal or an error, if so its this type's failure, not a refusal of every namespace
		if err != nil && kube.IsObjectError(err) {
			return true, &acrossError{err: err}
		}
		return true, err
	}
	return true, nil
}

// neverAcross are the types always listed per namespace, since a list across brings the objects in the namespaces not asked for into the process before theyre dropped
// Secrets hold secret values, Helm's release records and service account tokens included, and a secret value outside the namespaces asked for must never be moved
// other types arent here, a ConfigMap isnt meant to hold secret values and the ones it does hold are redacted like any other
var neverAcross = map[schema.GroupResource]bool{{Resource: "secrets"}: true}

// acrossChecks remembers, per type, if an access review allowed the list across namespaces, so each type is asked about once
type acrossChecks struct {
	mu      sync.Mutex
	allowed map[schema.GroupResource]bool
}

// mayListAcross tells if the credentials may list gr across every namespace, from a SelfSubjectAccessReview, which is never refused, so it leaves no refusal in the audit log
// an unknown answer counts as no, the lists per namespace are always right, the one across is only cheaper
func (c *ClusterCollector) mayListAcross(ctx context.Context, gr schema.GroupResource) bool {
	// checking if theres no memory of the answers, as outside Collect, if so the review is sent every time
	if c.across == nil {
		// invoking Can to ask, its defined in access.go
		allowed, known := Can(ctx, c.Dynamic, "list", gr.Group, gr.Resource, metav1.NamespaceAll)
		return allowed && known
	}
	c.across.mu.Lock()
	defer c.across.mu.Unlock()
	// checking if this type was asked about already
	if allowed, ok := c.across.allowed[gr]; ok {
		return allowed
	}
	// invoking Can to ask, its defined in access.go
	allowed, known := Can(ctx, c.Dynamic, "list", gr.Group, gr.Resource, metav1.NamespaceAll)
	c.across.allowed[gr] = allowed && known
	return allowed && known
}

// acrossFits takes the first page of a list across namespaces and tells if the rest is worth reading that way, and the continue token to read it from
// not when the server ignored the page size, which would read a whole cluster's objects at once
// and not when the rest would take more pages than there are namespaces, or the server doesnt say how many are left
func acrossFits(obj runtime.Object, size int64, namespaces int) (string, bool) {
	list, err := meta.ListAccessor(obj)
	// checking if the answer isnt a list, or has more items than asked for, if so the lists per namespace run
	if err != nil || int64(meta.LenList(obj)) > size {
		return "", false
	}
	next := list.GetContinue()
	// checking if the first page was the whole list, if so it fits
	if next == "" {
		return "", true
	}
	left := list.GetRemainingItemCount()
	// checking if the count left is unknown, or would take more pages than there are namespaces
	if left == nil || 1+(*left+size-1)/size > int64(namespaces) {
		return "", false
	}
	return next, true
}

// detach gives back a list item that no longer points into its page, so the page and the items dropped from it can be freed
func detach(o runtime.Object) runtime.Object {
	// checking the item's type, the dynamic and metadata clients give these two
	switch v := o.(type) {
	case *unstructured.Unstructured:
		return &unstructured.Unstructured{Object: v.Object}
	case *metav1.PartialObjectMetadata:
		c := *v
		return &c
	default:
		return o.DeepCopyObject()
	}
}

// acrossError is a list across namespaces that failed after its first page was allowed
// its an answer from the server about this type, so the type is recorded as unread and the others are still read
// its never a refusal, the first page was allowed, so it doesnt read as these credentials being unable to list anything in the namespaces
type acrossError struct {
	// what the later page failed with
	err error
}

// Error says the list across namespaces failed part way, and why, invoking redact.ErrorText for the class of the later page's error, never its text, its defined in pkg/redact/errtext.go
func (e *acrossError) Error() string { return e.text() }

// text is the error's own words and the class of the later page's error
func (e *acrossError) text() string {
	return "listing across the requested namespaces failed after the first page: " + redact.ErrorText(e.err)
}

// DescribeError is Error, so redact.ErrorText keeps the wording and not just the status
func (e *acrossError) DescribeError() string { return e.text() }

// Status makes it an API server answer, which kube.IsObjectError looks for
// an unavailable API and a missing type keep their codes, so the type is unread for the same reason as from a first page, anything else, a refusal too, is code 500, an error
func (e *acrossError) Status() metav1.Status {
	st := metav1.Status{Status: metav1.StatusFailure, Code: http.StatusInternalServerError, Message: e.text()}
	// checking what the later page failed with
	switch {
	case apierrors.IsServiceUnavailable(e.err):
		st.Code, st.Reason = http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable
	case apierrors.IsNotFound(e.err):
		st.Code, st.Reason = http.StatusNotFound, metav1.StatusReasonNotFound
	}
	return st
}

// skip tells if a type is left out, using c.Skip, which replaces DefaultSkip rather than adding to it
func (c *ClusterCollector) skip(gr schema.GroupResource) bool {
	// checking if a Skip func was given, if so it decides alone
	if c.Skip != nil {
		return c.Skip(gr)
	}
	return DefaultSkip(gr)
}

// metadataOnly tells if a type is listed metadata-only first, using c.MetadataOnly, which replaces DefaultMetadataOnly
func (c *ClusterCollector) metadataOnly(gr schema.GroupResource) bool {
	// checking if a MetadataOnly func was given, if so it decides alone
	if c.MetadataOnly != nil {
		return c.MetadataOnly(gr)
	}
	return DefaultMetadataOnly(gr)
}

// namespaces gives back c.Namespaces without repeats, in the order given, through dedupe, its defined in access.go
func (c *ClusterCollector) namespaces() []string { return dedupe(c.Namespaces) }

// listAll runs the list tasks, at most c.Concurrency at a time
// a result's err is set only for an error about that type (kube.IsObjectError), any other error stops the rest and the first one is given back
func (c *ClusterCollector) listAll(ctx context.Context, tasks []listTask) ([]listResult, error) {
	n := c.Concurrency
	// checking if the concurrency was left unset or is negative, if so the default applies
	if n <= 0 {
		n = DefaultConcurrency
	}
	results := make([]listResult, len(tasks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(n)
	// listing each type in its own goroutine, each writes only its own slot of results
	for i := range tasks {
		g.Go(func() error {
			// invoking listOne to list the type, its defined below
			results[i] = c.listOne(gctx, tasks[i])
			// checking if it failed with an error not about this type, invoking kube.IsObjectError, its defined in internal/kube/kube.go
			// if so the run stops
			if err := results[i].err; err != nil && !kube.IsObjectError(err) {
				return fmt.Errorf("listing %s: %w", tasks[i].info.gvr, redact.Described(err))
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}

// listOne lists one type, metadata-only or in full, and records the namespaces that refused it
func (c *ClusterCollector) listOne(ctx context.Context, t listTask) listResult {
	var denied []string
	// deny records a namespace the credentials couldnt list the type in
	deny := func(ns string) { denied = append(denied, ns) }
	// checking if the type is listed metadata-only
	if t.metadataOnly {
		pt := &partialType{gvr: t.info.gvr, kind: t.info.kind, namespaced: t.info.namespaced}
		// invoking listMetadata to list the stubs, its defined above
		if err := c.listMetadata(ctx, pt, deny); err != nil {
			return listResult{err: err}
		}
		return listResult{partial: pt, denied: denied}
	}
	// invoking listFull to list the type in full, its defined above
	objs, err := c.listFull(ctx, t.info.gvr, t.info.kind, t.info.namespaced, nil, deny)
	return listResult{objects: objs, err: err, denied: denied}
}

// getNamespaces adds the requested Namespace objects themselves, since a namespaced read leaves out cluster-scoped types and so the Namespaces too
func (c *ClusterCollector) getNamespaces(ctx context.Context, res *Result, kinds map[schema.GroupKind]*typeInfo) error {
	info := kinds[schema.GroupKind{Kind: "Namespace"}]
	// checking if no namespaces were requested, the server has no Namespace type, or Namespaces are skipped, if so theres no Namespace object to add
	if len(c.Namespaces) == 0 || info == nil || c.skip(info.gvr.GroupResource()) {
		return nil
	}
	// getting each requested namespace, invoking namespaces for them without repeats, its defined above
	for _, ns := range c.namespaces() {
		u, err := c.Dynamic.Resource(info.gvr).Get(ctx, ns, metav1.GetOptions{})
		// checking what the GET gave back
		// a missing namespace or an error about this one, invoking kube.IsObjectError, its defined in internal/kube/kube.go, is a warning, anything else is a terminal error
		switch {
		case apierrors.IsNotFound(err):
			res.warn("NAMESPACE_NOT_FOUND", fmt.Sprintf("requested namespace %q does not exist", ns))
		case err != nil && kube.IsObjectError(err):
			res.warnError("NAMESPACE_GET_FAILED", fmt.Sprintf("namespace %q", ns), err)
		case err != nil:
			return fmt.Errorf("getting namespace %s: %w", ns, redact.Described(err))
		default:
			u.SetAPIVersion(info.gvr.GroupVersion().String())
			u.SetKind(info.kind)
			res.Objects = append(res.Objects, newObject(u))
		}
	}
	return nil
}

// resolveOwners looks up the controller owners missing from the lists, and sets each child's OwnerStatus from what it finds
// added owners can have missing owners too, so it repeats until a round adds no object
func (c *ClusterCollector) resolveOwners(ctx context.Context, res *Result, kinds map[schema.GroupKind]*typeInfo) error {
	limit := c.OwnerGetLimit
	// checking if the limit was left unset, if so the default applies
	if limit == 0 {
		limit = DefaultOwnerGetLimit
	}
	present := make(map[types.UID]bool, len(res.Objects))
	// marking every collected object present
	for _, o := range res.Objects {
		present[o.GetUID()] = true
	}
	examined := 0 // res.Objects before this index have been examined
	gets := 0
	// repeating while the last round added objects not yet examined
	for examined < len(res.Objects) {
		// missing is one owner not collected, with where to get it and the children waiting on it
		type missing struct {
			// the owner reference the children carry
			ref metav1.OwnerReference
			// the owner's type, for the GET
			info *typeInfo
			// the namespace to get it from, empty for a cluster-scoped owner
			ns string
			// the children whose OwnerStatus is set from what the GET finds
			children []*resource.Object
		}
		byOwner := map[types.UID]*missing{}
		// going through the objects not yet examined
		for _, o := range res.Objects[examined:] {
			// invoking ownership.IsChild to check if the owner is already accounted for, its defined in pkg/ownership/ownership.go
			if ownership.IsChild(o, present) {
				continue
			}
			owner := metav1.GetControllerOfNoCopy(o)
			// checking if the object has no controller owner, if so theres no owner to look up
			if owner == nil {
				continue
			}
			gv, err := schema.ParseGroupVersion(owner.APIVersion)
			info := kinds[schema.GroupKind{Group: gv.Group, Kind: owner.Kind}]
			// checking if the owner's type is unknown or wasnt listed, if so the owner counts as not collected
			if err != nil || info == nil || !info.listed {
				o.OwnerStatus = resource.OwnerNotCollected
				continue
			}
			m := byOwner[owner.UID]
			// checking if this owner is new this round, if so its added
			if m == nil {
				ns := ""
				// checking if the owner's type is namespaced, if so its in the child's namespace
				if info.namespaced {
					ns = o.GetNamespace()
				}
				m = &missing{ref: *owner, info: info, ns: ns}
				byOwner[owner.UID] = m
			}
			m.children = append(m.children, o)
		}
		examined = len(res.Objects)

		// sorting the uids, so the GET limit always picks the same owners
		uids := make([]types.UID, 0, len(byOwner))
		// collecting the uids
		for uid := range byOwner {
			uids = append(uids, uid)
		}
		sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
		// getting each missing owner
		for _, uid := range uids {
			m := byOwner[uid]
			// checking if GETs are off or the limit is used up, if so the rest stay OwnerUnknown
			if limit < 0 || gets >= limit {
				break // left OwnerUnknown
			}
			gets++
			u, err := c.Dynamic.Resource(m.info.gvr).Namespace(m.ns).Get(ctx, m.ref.Name, metav1.GetOptions{})
			status := resource.OwnerUnknown
			// checking what the GET gave back
			// not found or a different uid means the owner was deleted, an error about this one, invoking kube.IsObjectError, its defined in internal/kube/kube.go, leaves it unknown with a warning
			switch {
			case apierrors.IsNotFound(err):
				status = resource.OwnerDeleted
			case err != nil && kube.IsObjectError(err):
				res.warnError("OWNER_GET_FAILED", fmt.Sprintf("%s %s", m.info.gvr, m.ref.Name), err)
			case err != nil:
				return fmt.Errorf("getting %s %s: %w", m.info.gvr, m.ref.Name, redact.Described(err))
			case u.GetUID() != uid:
				status = resource.OwnerDeleted
			default:
				u.SetAPIVersion(m.info.gvr.GroupVersion().String())
				u.SetKind(m.info.kind)
				o := newObject(u)
				// invoking Trim to drop the values the limits leave out, its defined in limits.go
				c.Limits.Trim(o)
				// checking if theres a redact func, if so the owner's values go now too
				if c.Redact != nil {
					c.Redact(o)
				}
				res.Objects = append(res.Objects, o)
				present[uid] = true
			}
			// setting the status on each child of this owner
			for _, o := range m.children {
				o.OwnerStatus = status
			}
		}
	}
	return nil
}

// ScopeError means the caller may not list across the cluster (listing namespaces is forbidden), no namespaces were requested, and theres no fallback namespace
type ScopeError struct {
	// the refusal from the API server
	Err error
	// Identity is who the cluster says the credentials are, when known
	Identity string
}

// Error builds the message, saying namespaces to export must be given
func (e *ScopeError) Error() string {
	return "credentials can't list resources across the cluster (listing namespaces is forbidden); namespaces to export must be given: " + redact.ErrorText(e.Err)
}

// Unwrap gives back the refusal, so IsPermission still sees the Forbidden underneath
func (e *ScopeError) Unwrap() error { return e.Err }

// scope gives back the collector to list with, and records in res what it reads
// namespaces asked for must exist and be readable, or its a NamespaceError
// with none asked for, credentials that may not list namespaces read the fallback (the context's namespace), which must be readable, or get a ScopeError
// credentials that may list namespaces but not read across them read the namespaces they can, and the others are recorded as unreadable
func (c *ClusterCollector) scope(ctx context.Context, res *Result, kinds map[schema.GroupKind]*typeInfo) (*ClusterCollector, error) {
	info := kinds[schema.GroupKind{Kind: "Namespace"}]
	// checking if namespaces were asked for, if so theyre checked and read as given
	if len(c.Namespaces) > 0 {
		// invoking CheckNamespaces to make sure each can be read, its defined in access.go
		if err := CheckNamespaces(ctx, c.Dynamic, c.Namespaces, false, c.RequireNamespaces); err != nil {
			return nil, err
		}
		res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeNamespaces, Namespaces: c.namespaces()}
		return c, nil
	}
	// checking if the server has no Namespace type, if so theres no list to probe with and the cluster is read across every namespace
	if info == nil {
		res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}
		return c, nil
	}
	// probing with a one-item list of namespaces, metadata and full lists need the same list permission and the metadata one is cheaper
	var err error
	// checking if theres a metadata client to probe with
	if c.Metadata != nil {
		_, err = c.Metadata.Resource(info.gvr).List(ctx, metav1.ListOptions{Limit: 1})
	} else {
		_, err = c.Dynamic.Resource(info.gvr).List(ctx, metav1.ListOptions{Limit: 1})
	}
	// checking what the probe gave back
	switch {
	case apierrors.IsForbidden(err):
		// checking if theres no fallback namespace, if so its a ScopeError naming the credentials, through Identity, its defined in access.go
		if c.FallbackNamespace == "" {
			return nil, &ScopeError{Err: err, Identity: Identity(ctx, c.Dynamic, err)}
		}
		// invoking CheckNamespaces to make sure the fallback can be read, its defined in access.go
		if err := CheckNamespaces(ctx, c.Dynamic, []string{c.FallbackNamespace}, true, c.RequireNamespaces); err != nil {
			return nil, err
		}
		scoped := *c
		scoped.Namespaces = []string{c.FallbackNamespace}
		res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeContextNamespace, Namespaces: scoped.Namespaces, Identity: Identity(ctx, c.Dynamic, err)}
		// invoking accessHint to say what they can list there, its defined below
		res.warn(NamespaceScopedAccess, fmt.Sprintf(
			"credentials can't list resources across the cluster (listing namespaces is forbidden), so only namespace %q was exported; %s",
			c.FallbackNamespace, c.accessHint(ctx, c.FallbackNamespace)))
		return &scoped, nil
	case err != nil:
		// other errors show up in the lists themselves
		res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}
		return c, nil
	}
	// invoking CanReadCluster to check if they can read across every namespace, its defined in access.go
	if CanReadCluster(ctx, c.Dynamic) {
		res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}
		return c, nil
	}
	// namespaces can be listed but not read across, so the readable ones are read
	// invoking readableNamespaces to split them, its defined in access.go
	readable, unreadable, err := readableNamespaces(ctx, c.Dynamic)
	if err != nil {
		return nil, fmt.Errorf("listing namespaces: %w", redact.Described(err))
	}
	// invoking Identity to name the credentials in the findings, its defined in access.go
	identity := Identity(ctx, c.Dynamic)
	// checking if none can be read, if so its a terminal ReadNothingError
	if len(readable) == 0 {
		return nil, &ReadNothingError{Identity: identity, Namespaces: len(unreadable)}
	}
	scoped := *c
	scoped.Namespaces = readable
	scoped.readable = true
	// invoking ShownNames for the unreadable ones, no object of theirs is read so the scope is the only place they go, its defined in access.go
	res.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeReadableNamespaces, Namespaces: readable, Unreadable: ShownNames(unreadable), Identity: identity}
	// invoking truncateList to cap the namespaces named, its defined in access.go
	res.warn("NAMESPACE_READABLE_ONLY", fmt.Sprintf(
		"credentials can't read resources across the cluster, so the %d namespaces they can read were exported (%s), and cluster-scoped resources were not; "+
			"not readable with them: %s", len(readable), truncateList(readable, 10), truncateList(unreadable, 10)))
	return &scoped, nil
}

// maxHintTypes caps the types an access hint names
const maxHintTypes = 8

// rulesReviewGVR is how the dynamic client sends a SelfSubjectRulesReview, accessHint goes through it
var rulesReviewGVR = schema.GroupVersionResource{Group: "authorization.k8s.io", Version: "v1", Resource: "selfsubjectrulesreviews"}

// accessHint says what the caller may list in ns, from a SelfSubjectRulesReview, the API behind kubectl auth can-i --list
func (c *ClusterCollector) accessHint(ctx context.Context, ns string) string {
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectRulesReview",
		"spec":       map[string]any{"namespace": ns},
	}}
	out, err := c.Dynamic.Resource(rulesReviewGVR).Create(ctx, review, metav1.CreateOptions{})
	// checking if the review failed, if so the hint says its unknown
	if err != nil {
		return "what they can read in it is unknown (" + redact.ErrorText(err) + ")"
	}
	rules, _, _ := unstructured.NestedSlice(out.Object, "status", "resourceRules")
	seen := map[string]bool{}
	// going through each rule
	for _, r := range rules {
		m, _ := r.(map[string]any)
		verbs, _, _ := unstructured.NestedStringSlice(m, "verbs")
		// checking if the rule doesnt allow list, if so its skipped
		if !slices.Contains(verbs, "list") && !slices.Contains(verbs, "*") {
			continue
		}
		groups, _, _ := unstructured.NestedStringSlice(m, "apiGroups")
		resources, _, _ := unstructured.NestedStringSlice(m, "resources")
		// going through each group and resource the rule names
		for _, g := range groups {
			// pairing the group with each resource the rule names
			for _, r := range resources {
				// checking if its every resource in every group, if so they can list every type
				if r == "*" && g == "*" {
					return "in it they can list every type"
				}
				// checking if its a subresource, if so its skipped
				if strings.Contains(r, "/") {
					continue // subresource
				}
				// checking if its not the core group, if so the group goes on the name
				if g != "" {
					r += "." + g
				}
				seen[r] = true
			}
		}
	}
	// checking if no listable type was found, if so the hint says to check the namespace
	if len(seen) == 0 {
		return "they can't list anything in it either; check the namespace"
	}
	listable := slices.Sorted(maps.Keys(seen))
	more := ""
	// checking if there are more types than the hint names, if so it says how many more
	if len(listable) > maxHintTypes {
		more = fmt.Sprintf(" and %d more", len(listable)-maxHintTypes)
		listable = listable[:maxHintTypes]
	}
	return "in it they can list " + strings.Join(listable, ", ") + more
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
