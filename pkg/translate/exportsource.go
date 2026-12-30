// reads what an export recorded about its source for a translation, its platform, its shape, the objects it held back, its identities, volumes and the generic set's directories

package translate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	apiresource "k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/imageref"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/platform"
	clusterprofile "setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// snapshotsDir is the folder in the export's root where setdrift export puts its snapshot, beside clusters/
const snapshotsDir = "snapshots"

// SourcePlatform takes the capability map and what the export recorded, and gives back the platform whose directory the export's platform set is, Unknown when it recorded none
func SourcePlatform(m *capability.Map, info *kustomize.ExportInfo) platform.Distribution {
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

// exportSource takes the cluster's directory, what the export recorded, the source's shape, the objects the export builds and the options, and gathers what the translation knows about the source
func exportSource(root string, info *kustomize.ExportInfo, shape Shape, objs []*unstructured.Unstructured, opts Options) (Source, error) {
	known := Source{}
	// checking if the export recorded the source's region and network policy engine, if so the translation uses them
	if info != nil {
		known.Region, known.NetworkPolicy, known.CloudRead = info.Region, info.NetworkPolicy, info.CloudRead
		known.NetworkPolicyVersions, known.NetworkPolicySettings = info.NetworkPolicyVersions, info.NetworkPolicySettings
		known.KubernetesVersion = info.KubernetesVersion
	}
	known.Zones, known.ZonesRead = shape.AvailabilityZones, shape.Nodes > 0
	known.Profile, known.Mode = opts.Profile, opts.Mode
	known.Ranges = Ranges{Pods: shape.PodCIDRs, Services: shape.ServiceCIDRs, Nodes: shape.NodeCIDRs}
	known.Components, known.ComponentsKnown, known.WorkloadIdentity, known.ComponentVersions = shape.Components, shape.ComponentsKnown, shape.WorkloadIdentity, shape.ComponentVersions
	known.Addons, known.AddonsRead = shape.Addons, shape.AddonsRead
	known.PodIdentity, known.StorageClasses = shape.PodIdentity, shape.StorageClasses
	// invoking allBuilt for whether the export builds every Ingress the snapshot holds, its defined below
	// the export leaves some out, with --unmanaged-only, reference-only in redacted/, or the platform's and hooks', and a member it doesn't build is one the translation can't read
	known.IngressesKnown = shape.IngressesKnown && allBuilt(shape.Ingresses, objs)
	if shape.MarkedRead {
		known.Nodes = &Nodes{Platforms: shape.Platforms, Marked: shape.Marked}
	}
	var err error
	// invoking heldObjects to read the cloud-resource objects export held back, its defined below
	if known.Held, err = heldObjects(root); err != nil {
		return known, err
	}
	// invoking identityReports to read what each identity may do, from the export's platform/<cloud>/identities/, its defined below
	if known.Identities, err = identityReports(root); err != nil {
		return known, err
	}
	// checking if the export holds identity reports, if so it read the cloud, which an export from before cloudRead was recorded doesnt say
	known.CloudRead = known.CloudRead || len(known.Identities) > 0
	return known, nil
}

// exportSnapshot takes the cluster's directory and the export info, and reads the snapshot the export took, from snapshots/ in the export's root, named by when it was taken
// it gives back nil when theres none or it cant be read, the shape is then empty and the target's create command leaves those out
func exportSnapshot(root string, info *kustomize.ExportInfo) *snapshotv1alpha1.Snapshot {
	// checking if the export recorded when it was taken, the snapshot is named by it
	if info == nil || info.ExportedAt == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, info.ExportedAt)
	if err != nil {
		return nil
	}
	// the export's root is two levels up from clusters/<cluster>, the error is dropped, filepath.Glob only fails on a malformed pattern and this one is fixed
	m, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(root)), snapshotsDir, at.UTC().Format("2006-01-02T150405Z")+"-*.pb"))
	// checking if the snapshot is there, export --no-snapshot leaves it out
	if len(m) == 0 {
		return nil
	}
	// checking if its a regular file, a link could point outside the export
	if fi, err := os.Lstat(m[0]); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(m[0]) //#nosec G304 -- the export's own snapshot, a regular file found by the time the export recorded
	if err != nil {
		return nil
	}
	// invoking snapshot.Parse to decode it, its defined in pkg/snapshot/snapshot.go
	s, err := snapshot.Parse(raw)
	if err != nil {
		return nil
	}
	return s
}

// lbcNamespace is where the AWS Load Balancer Controller runs, the namespace its chart and EKS's docs install it in
const lbcNamespace = "kube-system"

// componentsKnown takes the source's snapshot and tells if its profile's components are all of what ran, so a component it doesn't list didn't
// the pipeline builds a profile for every capture, so its the scope that tells, a capture of the whole cluster that read the controller's namespace, every type in it
// a nil scope, as for export --from-dir, namespaces asked for with -n, or the namespaces the credentials could read leave the controller unseen
func componentsKnown(s *snapshotv1alpha1.Snapshot) bool {
	sc := s.GetScope()
	if s.GetInventory().GetProfile() == nil || sc.GetMode() != snapshot.ScopeCluster || slices.Contains(sc.GetUnreadable(), lbcNamespace) {
		return false
	}
	// checking if a type went unread in the controller's namespace or in all of them, if so its Deployment may be among them
	return !slices.ContainsFunc(sc.GetUnread(), func(u *snapshotv1alpha1.Unread) bool {
		return u.GetNamespace() == lbcNamespace || u.GetNamespace() == ""
	})
}

// ingressKind tells if a group and kind are an Ingress's, networking.k8s.io or the older extensions
func ingressKind(group, kind string) bool {
	return kind == "Ingress" && (group == "networking.k8s.io" || group == "extensions")
}

// allBuilt takes the snapshot's Ingresses, as namespace/name, and the objects the export builds, and tells if every one is among them
func allBuilt(ingresses []string, objs []*unstructured.Unstructured) bool {
	built := map[string]bool{}
	for _, o := range objs {
		if gvk := o.GroupVersionKind(); ingressKind(gvk.Group, gvk.Kind) {
			built[o.GetNamespace()+"/"+o.GetName()] = true
		}
	}
	return !slices.ContainsFunc(ingresses, func(i string) bool { return !built[i] })
}

// ingressesKnown takes the source's snapshot and tells if the capture read every Ingress in the cluster, so an IngressGroup member it doesn't hold didn't exist
// an IngressGroup spans namespaces, so only a capture of the whole cluster that listed Ingresses, with no namespace unreadable, no Ingress list refused or left out and no Ingress left out by its owner, shows them all
// a snapshot from before the listed types or the owned drops were recorded doesn't say, so its unknown
func ingressesKnown(s *snapshotv1alpha1.Snapshot) bool {
	sc := s.GetScope()
	if sc.GetMode() != snapshot.ScopeCluster || len(sc.GetUnreadable()) > 0 {
		return false
	}
	// checking if the capture recorded what it left out by owner and left out an Ingress, like a cert-manager solver's, which the snapshot then doesn't hold
	if sc.GetOwnedDropped() == nil || slices.ContainsFunc(sc.GetOwnedDropped().GetTypes(), func(d *snapshotv1alpha1.DroppedType) bool { return ingressKind(d.GetGroup(), d.GetKind()) }) {
		return false
	}
	ingress := func(group, kind string) bool {
		return group == "networking.k8s.io" && (kind == "Ingress" || kind == "" || kind == "*")
	}
	if !slices.ContainsFunc(sc.GetListed(), func(l *snapshotv1alpha1.ListedType) bool {
		return l.GetGroup() == "networking.k8s.io" && l.GetKind() == "Ingress"
	}) {
		return false
	}
	if slices.ContainsFunc(sc.GetSkipped(), func(k *snapshotv1alpha1.SkippedType) bool { return ingress(k.GetGroup(), k.GetKind()) }) {
		return false
	}
	// a namespace the capture's settings left out is unread as kind "*" with any group
	return !slices.ContainsFunc(sc.GetUnread(), func(u *snapshotv1alpha1.Unread) bool {
		return ingress(u.GetGroup(), u.GetKind()) || u.GetKind() == "*"
	})
}

// ShapeOf takes the source's snapshot and gives back the source cluster's shape, its ranges, components and nodes, an empty shape for nil
func ShapeOf(s *snapshotv1alpha1.Snapshot) Shape {
	var sh Shape
	if s == nil {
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
	// invoking componentsKnown for whether the profile's components are all of what ran, its defined below
	sh.ComponentsKnown = componentsKnown(s)
	sh.WorkloadIdentity = s.GetInventory().GetProfile().GetWorkloadIdentity()
	// checking if the export read the GKE cluster from its cloud, the cluster's version says the read went through, if so its add-ons are known
	if g := s.GetInventory().GetGcp(); g.GetKubernetesVersion() != "" {
		sh.Addons, sh.AddonsRead = g.GetAddons(), true
	}
	// going through the EKS Pod Identity associations --cloud read, each one's role, empty when it couldn't be described
	for _, a := range s.GetInventory().GetAws().GetPodIdentityAssociations() {
		if sh.PodIdentity == nil {
			sh.PodIdentity = map[string]string{}
		}
		sh.PodIdentity[a.GetNamespace()+"/"+a.GetServiceAccount()] = a.GetRoleArn()
	}
	// going through the StorageClasses the profile records, the source's own, which say a built-in class's form better than its nodes and version do
	for _, c := range s.GetInventory().GetProfile().GetStorageClasses() {
		if sh.StorageClasses == nil {
			sh.StorageClasses = map[string]capability.StorageClass{}
		}
		sh.StorageClasses[c.GetName()] = capability.StorageClass{Provisioner: c.GetProvisioner(), Parameters: c.GetParameters(), Default: c.GetDefault()}
	}
	n := s.GetInventory().GetNodes()
	sh.Nodes, sh.Zones = int(n.GetCount()), len(n.GetZones())
	// going through the zones for the availability zones, AKS labels a node in a pool without zones with its fault domain's number, like 0:
	// "If the node is not running with availability zone, then it returns fault domain", GetZoneByNodeName in cloud-provider-azure's pkg/provider/azure_vmss.go, read 2026-12-29
	for z := range n.GetZones() {
		if strings.Trim(z, "0123456789") != "" {
			sh.AvailabilityZones++
		}
	}
	sh.MarkedRead = n.GetMarkedRead()
	// invoking ingressesKnown for whether the capture read every Ingress, its defined below
	sh.IngressesKnown = ingressesKnown(s)
	for _, r := range s.GetResources() {
		// invoking schema.ParseGroupVersion for the resource's group, its defined in k8s.io/apimachinery
		if gv, err := schema.ParseGroupVersion(r.GetApiVersion()); err == nil && ingressKind(gv.Group, r.GetKind()) {
			sh.Ingresses = append(sh.Ingresses, r.GetNamespace()+"/"+r.GetName())
		}
	}
	for k, c := range n.GetPlatforms() {
		if sh.Platforms == nil {
			sh.Platforms = map[string]int{}
		}
		sh.Platforms[k] = int(c)
	}
	for k, c := range n.GetMarked() {
		if sh.Marked == nil {
			sh.Marked = map[string]int{}
		}
		sh.Marked[k] = int(c)
	}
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
		if !slices.Contains(clusterprofile.WorkloadKinds, group+"/"+r.GetKind()) {
			continue
		}
		var m map[string]any
		// checking if the manifest decodes, one that doesnt is left out, and its component then shows no version
		if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil {
			continue
		}
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: m}))
	}
	// invoking clusterprofile.ImageVersions to read the versions, its defined in pkg/profile/components.go
	return clusterprofile.ImageVersions(objs)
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
