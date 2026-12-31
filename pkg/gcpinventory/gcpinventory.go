// Package gcpinventory reads, read-only, what Google Cloud holds about a GKE cluster outside the cluster, for the restore playbook
// the cluster's settings, and the IAM its ServiceAccounts use with Workload Identity Federation for GKE, through a Google service account or granted to them directly
// it calls Google's REST APIs directly, three kinds of read, rather than through the Google Cloud client libraries, to keep the binary small
// a failed call is recorded in the inventory's errors and the other calls still run
package gcpinventory

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// API is how Collect reads Google Cloud, the cli passes the HTTP client in google.go and tests pass a fake
type API interface {
	// Get reads the URL into out
	Get(ctx context.Context, u string, out any) error
	// Post sends body to the URL and reads the answer into out, a getIamPolicy read is a POST
	Post(ctx context.Context, u string, body, out any) error
}

// the IAM permission of each read Collect makes, Reads lists them all, docs/cli/permissions/gcp.md documents exactly these
const (
	readCluster       = "container.clusters.get"
	readAccountPolicy = "iam.serviceAccounts.getIamPolicy"
	readProjectPolicy = "resourcemanager.projects.getIamPolicy"
	readRole          = "iam.roles.get"
)

// Reads gives back the IAM permission of every read Collect can make, sorted, for the permissions docs and their test
func Reads() []string {
	out := []string{readCluster, readAccountPolicy, readProjectPolicy, readRole}
	slices.Sort(out)
	return out
}

// Permission takes a URL Collect reads and gives back the IAM permission the read needs, empty for a URL Collect never reads
// the cloud read records each call's outcome under its permission, so the record names exactly what to grant
func Permission(u string) string {
	host, path, _ := strings.Cut(strings.TrimPrefix(u, "https://"), "/")
	// checking which API the URL is on, and on IAM which of its two reads it is
	switch {
	case host == "container.googleapis.com":
		return readCluster
	case host == "cloudresourcemanager.googleapis.com" && strings.HasSuffix(path, ":getIamPolicy"):
		return readProjectPolicy
	case host == "iam.googleapis.com" && strings.Contains(path, "/serviceAccounts/") && strings.HasSuffix(path, ":getIamPolicy"):
		return readAccountPolicy
	case host == "iam.googleapis.com" && (strings.HasPrefix(path, "v1/roles/") || strings.Contains(path, "/roles/")):
		return readRole
	}
	return ""
}

// Cluster names the GKE cluster to read
type Cluster struct {
	// the project id, the location (a region or zone) and the cluster's name
	Project, Location, Name string
}

// URL gives back the cluster's URL in GKE's API
func (c Cluster) URL() string {
	return "https://container.googleapis.com/v1/projects/" + url.PathEscape(c.Project) + "/locations/" + url.PathEscape(c.Location) + "/clusters/" + url.PathEscape(c.Name)
}

// workloadIdentityUser is the role that lets a ServiceAccount act as a Google service account
const workloadIdentityUser = "roles/iam.workloadIdentityUser"

// gkeCluster is the part of a GKE cluster Collect reads, add-on and node settings beyond these are left out
type gkeCluster struct {
	// the region or zone the cluster runs in
	Location string `json:"location"`
	// the control plane's kubernetes version
	CurrentMasterVersion string `json:"currentMasterVersion"`
	// the VPC network and subnetwork the cluster is on
	Network    string `json:"network"`
	Subnetwork string `json:"subnetwork"`
	// the release channel, like REGULAR
	ReleaseChannel struct {
		Channel string `json:"channel"`
	} `json:"releaseChannel"`
	// whether its an Autopilot cluster
	Autopilot struct {
		Enabled bool `json:"enabled"`
	} `json:"autopilot"`
	// the workload pool, set when Workload Identity Federation is on
	WorkloadIdentityConfig struct {
		WorkloadPool string `json:"workloadPool"`
	} `json:"workloadIdentityConfig"`
	// the dataplane, ADVANCED_DATAPATH for Dataplane V2, and whether new nodes have only private addresses, unset on a cluster set up the older way
	NetworkConfig struct {
		DatapathProvider          string `json:"datapathProvider"`
		DefaultEnablePrivateNodes *bool  `json:"defaultEnablePrivateNodes"`
	} `json:"networkConfig"`
	// the NetworkPolicy enforcement of the legacy dataplane, Calico
	NetworkPolicy struct {
		Provider string `json:"provider"`
		Enabled  bool   `json:"enabled"`
	} `json:"networkPolicy"`
	// the pod and service ranges
	IPAllocationPolicy struct {
		ClusterIpv4CidrBlock  string `json:"clusterIpv4CidrBlock"`
		ServicesIpv4CidrBlock string `json:"servicesIpv4CidrBlock"`
	} `json:"ipAllocationPolicy"`
	// whether the nodes have only private addresses, the deprecated field networkConfig.defaultEnablePrivateNodes replaces
	PrivateClusterConfig struct {
		EnablePrivateNodes bool `json:"enablePrivateNodes"`
	} `json:"privateClusterConfig"`
	// each add-on's settings by name, settings reads only whether its on
	AddonsConfig map[string]map[string]any `json:"addonsConfig"`
	// the node pools, their machine type, size, autoscaling bounds and zones
	NodePools []struct {
		Name   string `json:"name"`
		Config struct {
			MachineType string `json:"machineType"`
			Spot        bool   `json:"spot"`
			Preemptible bool   `json:"preemptible"`
		} `json:"config"`
		InitialNodeCount int32 `json:"initialNodeCount"`
		Autoscaling      struct {
			Enabled      bool  `json:"enabled"`
			MinNodeCount int32 `json:"minNodeCount"`
			MaxNodeCount int32 `json:"maxNodeCount"`
		} `json:"autoscaling"`
		Locations []string `json:"locations"`
	} `json:"nodePools"`
}

// policy is an IAM policy, its bindings of a role to members
type policy struct {
	// each binding, a role, its members and the title of its condition when it has one
	Bindings []struct {
		Role      string   `json:"role"`
		Members   []string `json:"members"`
		Condition *struct {
			Title string `json:"title"`
		} `json:"condition"`
	} `json:"bindings"`
}

// ReadCluster reads the cluster once, the check the cli makes before the cluster read so bad credentials or a wrong cluster fail fast
func ReadCluster(ctx context.Context, api API, c Cluster) error {
	var gc gkeCluster
	return api.Get(ctx, c.URL(), &gc)
}

// Collect takes the API, the GKE cluster and the snapshot, and reads the Google Cloud side of the cluster into snap.Inventory.Gcp
// it gives back an error only when the cluster cant be read or ctx is done, every other failure is recorded in the inventory's errors
func Collect(ctx context.Context, api API, c Cluster, snap *snapshotv1alpha1.Snapshot) error {
	// checking if the snapshot has no inventory yet, if so one is started for the Google Cloud part to go in
	if snap.Inventory == nil {
		snap.Inventory = &snapshotv1alpha1.Inventory{}
	}
	inv := &snapshotv1alpha1.GcpInventory{ProjectId: c.Project, Location: c.Location, ClusterName: c.Name}
	snap.Inventory.Gcp = inv
	// fail records a failed call in the inventory's errors, so the other calls still run
	fail := func(what string, err error) {
		inv.Errors = append(inv.Errors, fmt.Sprintf("%s: %s", what, short(err)))
	}
	// reading the cluster, the only call whose failure is a terminal error, the identity reads need its workload pool
	var gc gkeCluster
	if err := api.Get(ctx, c.URL(), &gc); err != nil {
		return fmt.Errorf("reading GKE cluster %s in %s, project %s: %w", c.Name, c.Location, c.Project, err)
	}
	// invoking settings to take the cluster's settings, its defined below
	settings(inv, &gc)
	// checking if the snapshot has a cluster, if so its marked as GKE
	if snap.Cluster != nil {
		snap.Cluster.Platform = "gke"
	}
	// invoking identities for the IAM the ServiceAccounts use, its defined below
	identities(ctx, api, c, snap.Resources, inv, fail)
	// after a ctrl-c every call fails at once, so the export stops rather than write an inventory of "context canceled"
	return ctx.Err()
}

// disabledStyle are the add-ons the API turns off with disabled set to true, on unless it says so, the others are on only with enabled set to true
var disabledStyle = map[string]bool{
	"httpLoadBalancing":        true,
	"horizontalPodAutoscaling": true,
	"kubernetesDashboard":      true,
	"networkPolicyConfig":      true,
	"cloudRunConfig":           true,
}

// onByDefault are the add-ons GKE turns on unless asked not to, so one the API leaves out is on
// HttpLoadBalancing, "This add-on is enabled by default", https://cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress read 2026-12-29
// a disabled field left out is false, so the add-on is on, as the JSON form of the API omits a false field
var onByDefault = map[string]bool{"httpLoadBalancing": true}

// settings copies the cluster's settings into the inventory, pools sorted by name and add-ons that are turned on
func settings(inv *snapshotv1alpha1.GcpInventory, gc *gkeCluster) {
	inv.Location = cmp.Or(gc.Location, inv.Location)
	inv.KubernetesVersion = gc.CurrentMasterVersion
	inv.ReleaseChannel = gc.ReleaseChannel.Channel
	inv.Autopilot = gc.Autopilot.Enabled
	inv.WorkloadPool = gc.WorkloadIdentityConfig.WorkloadPool
	n := &snapshotv1alpha1.GkeNetwork{Network: gc.Network, Subnetwork: gc.Subnetwork, DatapathProvider: gc.NetworkConfig.DatapathProvider,
		PodCidr: gc.IPAllocationPolicy.ClusterIpv4CidrBlock, ServiceCidr: gc.IPAllocationPolicy.ServicesIpv4CidrBlock,
		PrivateNodes: gc.PrivateClusterConfig.EnablePrivateNodes}
	// checking if the cluster sets private nodes the current way, if so that wins over the deprecated field
	if p := gc.NetworkConfig.DefaultEnablePrivateNodes; p != nil {
		n.PrivateNodes = *p
	}
	// checking if Calico enforces NetworkPolicies, if so its provider is kept, Dataplane V2 enforces them without this
	if gc.NetworkPolicy.Enabled {
		n.NetworkPolicy = cmp.Or(gc.NetworkPolicy.Provider, "CALICO")
	}
	inv.Network = n
	// going through the add-ons, keeping those turned on, by name only
	for name, a := range gc.AddonsConfig {
		disabled, _ := a["disabled"].(bool)
		enabled, _ := a["enabled"].(bool)
		// checking if the add-on is on, by disabled being false or enabled being true depending on its style
		if disabledStyle[name] && !disabled || !disabledStyle[name] && enabled {
			inv.Addons = append(inv.Addons, name)
		}
	}
	// an add-on on by default the API leaves out is on, never read as off
	for name := range onByDefault {
		if _, ok := gc.AddonsConfig[name]; !ok {
			inv.Addons = append(inv.Addons, name)
		}
	}
	sort.Strings(inv.Addons)
	// going through the node pools, each copied into the inventory
	for _, np := range gc.NodePools {
		pool := &snapshotv1alpha1.GkeNodePool{Name: np.Name, MachineType: np.Config.MachineType, Count: np.InitialNodeCount,
			Locations: np.Locations, Spot: np.Config.Spot || np.Config.Preemptible}
		// checking if the autoscaler runs the pool, if so its bounds are kept
		if np.Autoscaling.Enabled {
			pool.MinCount, pool.MaxCount = np.Autoscaling.MinNodeCount, np.Autoscaling.MaxNodeCount
		}
		inv.NodePools = append(inv.NodePools, pool)
	}
	sort.Slice(inv.NodePools, func(i, j int) bool { return inv.NodePools[i].Name < inv.NodePools[j].Name })
}

// identities finds the Google service accounts the ServiceAccounts name, which of them each lets act as it, and the roles the project grants them
// with a workload pool it also finds the roles the project grants ServiceAccounts directly, as the pool's principals
func identities(ctx context.Context, api API, c Cluster, resources []*snapshotv1alpha1.Resource, inv *snapshotv1alpha1.GcpInventory, fail func(string, error)) {
	// invoking namedAccounts for the accounts the ServiceAccounts name, its defined below
	users := namedAccounts(resources)
	// checking if no account is named and theres no pool to grant to directly, if so theres no IAM to read
	if len(users) == 0 && inv.WorkloadPool == "" {
		return
	}
	// invoking accountUsers and projectRoles, each defined below, a failure reading the project ends the identity reads
	accountUsers(ctx, api, users, inv, fail)
	if !projectRoles(ctx, api, c, inv, fail) {
		return
	}
	// invoking roles for the permissions of every role found, its defined below
	roles(ctx, api, inv, fail)
}

// namedAccounts takes the snapshot's resources and gives back each Google service account the ServiceAccounts name, by email, with the ServiceAccounts naming it
func namedAccounts(resources []*snapshotv1alpha1.Resource) map[string][]string {
	users := map[string][]string{}
	// going over the snapshot's resources looking for ServiceAccounts that name a Google service account
	for _, r := range resources {
		// checking if its a core ServiceAccount, if so its annotation is read
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking kube.ManifestAnnotation and checking if it names an email, its defined in internal/kube/kube.go
			if email := strings.ToLower(kube.ManifestAnnotation(r.ManifestJson, capability.IdentityAnnotation(capability.GCP))); email != "" {
				users[email] = append(users[email], r.Namespace+"/"+r.Name)
			}
		}
	}
	return users
}

// accountUsers adds each named account to the inventory, with the ServiceAccounts of this cluster's pool its IAM policy lets act as it
func accountUsers(ctx context.Context, api API, users map[string][]string, inv *snapshotv1alpha1.GcpInventory, fail func(string, error)) {
	// going through the named accounts in order, reading who may act as each
	for _, email := range slices.Sorted(maps.Keys(users)) {
		ga := &snapshotv1alpha1.GoogleServiceAccount{Email: email, ServiceAccounts: users[email]}
		inv.GoogleServiceAccounts = append(inv.GoogleServiceAccounts, ga)
		// checking if the account is in another project than the cluster's, if so its recorded and not read, invoking accountProject, its defined below
		// a ServiceAccount annotation can name any account, and anyone who can write one in a namespace could otherwise have the read record the IAM policy of an account they choose
		if project := accountProject(email); project != "" && inv.ProjectId != "" && project != inv.ProjectId {
			fail("IAM policy of "+email, fmt.Errorf("not read: project %s is not the cluster's (%s)", project, inv.ProjectId))
			continue
		}
		var p policy
		// reading the account's IAM policy, projects/- lets IAM find the account in whichever project its in
		// a failure is recorded and the next account is read
		if err := api.Post(ctx, "https://iam.googleapis.com/v1/projects/-/serviceAccounts/"+url.PathEscape(email)+":getIamPolicy", struct{}{}, &p); err != nil {
			fail("IAM policy of "+email, err)
			continue
		}
		// going through the account's bindings
		for _, b := range p.Bindings {
			// checking if its the workload identity user role, if so poolMembers gives the ServiceAccounts of this cluster's pool it names, its defined below
			if b.Role == workloadIdentityUser {
				ga.WorkloadIdentityUsers = append(ga.WorkloadIdentityUsers, poolMembers(b.Members, inv.WorkloadPool)...)
			}
		}
		sort.Strings(ga.WorkloadIdentityUsers)
	}
}

// accountProject takes a Google service account's email and gives back the project it names, <name>@<project>.iam.gserviceaccount.com, empty for an email that names none, like a default compute account
func accountProject(email string) string {
	_, domain, _ := strings.Cut(email, "@")
	project, ok := strings.CutSuffix(domain, ".iam.gserviceaccount.com")
	// checking if its a user-made account, the only kind whose email names its project
	if !ok {
		return ""
	}
	return project
}

// projectRoles reads the project's IAM policy and keeps the roles of the named accounts and of the pool's principals, giving back false when it cant be read
func projectRoles(ctx context.Context, api API, c Cluster, inv *snapshotv1alpha1.GcpInventory, fail func(string, error)) bool {
	var p policy
	// asking for version 3 so conditional bindings come back as they are
	body := map[string]any{"options": map[string]any{"requestedPolicyVersion": 3}}
	// reading the project's IAM policy, a failure is recorded
	if err := api.Post(ctx, "https://cloudresourcemanager.googleapis.com/v1/projects/"+url.PathEscape(c.Project)+":getIamPolicy", body, &p); err != nil {
		fail("IAM policy of project "+c.Project, err)
		return false
	}
	// going through the project's bindings, keeping the roles of the named accounts and of the pool's principals
	for _, b := range p.Bindings {
		role := b.Role
		// checking if the binding has a condition, if so its title goes with the role
		if b.Condition != nil && b.Condition.Title != "" {
			role += " (when " + b.Condition.Title + ")"
		}
		// going through the binding's members
		for _, m := range b.Members {
			// checking if its a Google service account, if so the role goes to it when its one of the named accounts
			if email, ok := strings.CutPrefix(strings.ToLower(m), "serviceaccount:"); ok {
				// looking for the named account with this email
				for _, ga := range inv.GoogleServiceAccounts {
					// checking if its this account, if so it gets the role
					if ga.Email == email {
						ga.ProjectRoles = append(ga.ProjectRoles, role)
					}
				}
				continue
			}
			// invoking principal and checking if its a ServiceAccount of this cluster's pool, its defined below
			if sa := principal(m, inv.WorkloadPool); sa != "" {
				inv.DirectGrants = append(inv.DirectGrants, &snapshotv1alpha1.WorkloadGrant{ServiceAccount: sa, Role: role})
			}
		}
	}
	// sorting what was found, so the inventory reads the same every time
	for _, ga := range inv.GoogleServiceAccounts {
		sort.Strings(ga.ProjectRoles)
	}
	sort.Slice(inv.DirectGrants, func(i, j int) bool {
		a, b := inv.DirectGrants[i], inv.DirectGrants[j]
		return a.ServiceAccount < b.ServiceAccount || a.ServiceAccount == b.ServiceAccount && a.Role < b.Role
	})
	return true
}

// roles reads the permissions of each role the inventory names, once each, for the identity report
func roles(ctx context.Context, api API, inv *snapshotv1alpha1.GcpInventory, fail func(string, error)) {
	names := map[string]bool{}
	// add takes a role as the inventory names it, without the condition its binding has
	add := func(r string) {
		name, _, _ := strings.Cut(r, " (when ")
		names[name] = true
	}
	// collecting the roles of the named accounts
	for _, ga := range inv.GoogleServiceAccounts {
		for _, r := range ga.ProjectRoles {
			add(r)
		}
	}
	// collecting the roles granted to ServiceAccounts directly
	for _, g := range inv.DirectGrants {
		add(g.Role)
	}
	// going through the roles in order, predefined ones are roles/<id> and custom ones projects/<project>/roles/<id>, both read the same way
	for _, name := range slices.Sorted(maps.Keys(names)) {
		var role struct {
			IncludedPermissions []string `json:"includedPermissions"`
		}
		// reading the role, a failure is recorded and the next role is read
		if err := api.Get(ctx, "https://iam.googleapis.com/v1/"+name, &role); err != nil {
			fail("role "+name, err)
			continue
		}
		sort.Strings(role.IncludedPermissions)
		inv.Roles = append(inv.Roles, &snapshotv1alpha1.GcpRole{Name: name, Permissions: role.IncludedPermissions})
	}
}

// poolMembers gives back the ServiceAccounts of pool among members, each serviceAccount:<pool>[<namespace>/<name>], as namespace/name
func poolMembers(members []string, pool string) []string {
	var out []string
	// checking if the cluster has a pool, without one no member is its
	if pool == "" {
		return nil
	}
	prefix := "serviceAccount:" + pool + "["
	// going through the members, keeping this pool's
	for _, m := range members {
		// checking if its a member of this pool, if so its namespace/name is kept
		if rest, ok := strings.CutPrefix(m, prefix); ok && strings.HasSuffix(rest, "]") {
			out = append(out, strings.TrimSuffix(rest, "]"))
		}
	}
	return out
}

// principal gives back the ServiceAccount a principal of pool names, as namespace/name, or namespace/* for every ServiceAccount of a namespace, empty when its not one of the pool's
// principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/subject/ns/<namespace>/sa/<name>
// principalSet://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/namespace/<namespace>
func principal(member, pool string) string {
	// checking if the cluster has a pool, without one no principal is its
	if pool == "" {
		return ""
	}
	marker := "/workloadIdentityPools/" + pool + "/"
	i := strings.Index(member, marker)
	// checking if its not a principal of this pool, if so it names no ServiceAccount here
	if i < 0 || !strings.HasPrefix(member, "principal://") && !strings.HasPrefix(member, "principalSet://") {
		return ""
	}
	parts := strings.Split(member[i+len(marker):], "/")
	// checking which shape it is, one ServiceAccount or every ServiceAccount of a namespace
	switch {
	case len(parts) == 5 && parts[0] == "subject" && parts[1] == "ns" && parts[3] == "sa":
		return parts[2] + "/" + parts[4]
	case len(parts) == 2 && parts[0] == "namespace":
		return parts[1] + "/*"
	}
	return ""
}

// short gives back the error as its structure alone, a cloud's error as its HTTP status and the service's code, never the message the service sent, which can quote what was asked for
// invoking redact.Scrub, its defined in pkg/redact/errtext.go
func short(err error) string {
	return redact.Scrub(err)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
