// Package azureinventory reads, read-only, what Azure holds about an AKS cluster outside the cluster, for the restore playbook
// it reads the cluster's settings, and the managed identities its ServiceAccounts use with workload identity, their federated credentials and role assignments
// it calls Azure Resource Manager's REST API directly, a handful of GETs, rather than through the Azure SDK, to keep the binary small
// a failed call is recorded in the inventory's errors and the other calls still run
package azureinventory

import (
	"cmp"
	"context"
	"errors"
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

// ARM is how Collect reads Azure Resource Manager, the cli passes the HTTP client in arm.go and tests pass a fake
type ARM interface {
	// Get reads one resource or one page of a list into out, path is an ARM path with its query, or a list's nextLink
	Get(ctx context.Context, path string, out any) error
}

// read is one kind of ARM read Collect makes, with the Azure RBAC action it needs and the API version it asks for
type read struct {
	// the Azure RBAC action the read needs, and the api-version it asks ARM for
	action, apiVersion string
}

// the reads Collect makes, Reads lists them all, docs/cli/permissions/azure.md documents exactly these
var (
	readCluster         = read{"Microsoft.ContainerService/managedClusters/read", "2024-09-01"}
	readIdentities      = read{"Microsoft.ManagedIdentity/userAssignedIdentities/read", "2023-01-31"}
	readFederated       = read{"Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials/read", "2023-01-31"}
	readRoleAssignments = read{"Microsoft.Authorization/roleAssignments/read", "2022-04-01"}
	readRoleDefinitions = read{"Microsoft.Authorization/roleDefinitions/read", "2022-04-01"}
)

// Reads gives back the Azure RBAC action of every read Collect can make, sorted, for the permissions docs and their test
func Reads() []string {
	var out []string
	// going through every read
	for _, r := range []read{readCluster, readIdentities, readFederated, readRoleAssignments, readRoleDefinitions} {
		out = append(out, r.action)
	}
	// sorting so the docs test compares them in a fixed order
	slices.Sort(out)
	return out
}

// Permission takes an ARM path or nextLink that Collect reads and gives back the Azure RBAC action the read needs, empty for a path Collect never reads
// the cloud read records each call's outcome under its action, so the record names exactly what to grant
func Permission(path string) string {
	p, _, _ := strings.Cut(strings.ToLower(path), "?")
	// going through the reads, the federated credentials first since their path is under an identity's
	for _, r := range []read{readFederated, readRoleDefinitions, readRoleAssignments, readIdentities, readCluster} {
		// the action names the path's provider and type, like Microsoft.ManagedIdentity/userAssignedIdentities
		typ := strings.ToLower(strings.TrimSuffix(r.action, "/read"))
		// checking if its the federated credentials, which sit under an identity with their own type name
		if r == readFederated {
			typ = "/federatedidentitycredentials"
		}
		if strings.Contains(p, typ) {
			return r.action
		}
	}
	return ""
}

// Cluster names the AKS cluster to read
type Cluster struct {
	// the subscription id, the resource group and the cluster's name, together they make its resource path
	Subscription, ResourceGroup, Name string
	// the resource group the cluster's nodes are in, when known, ReadCluster checks the cluster keeps its nodes there
	NodeResourceGroup string
}

// Path gives back the cluster's ARM resource path, which is also its resource id
func (c Cluster) Path() string {
	return "/subscriptions/" + c.Subscription + "/resourceGroups/" + c.ResourceGroup + "/providers/Microsoft.ContainerService/managedClusters/" + c.Name
}

// get takes a read and an ARM path, adds the read's api-version to the path and reads it into out
func get(ctx context.Context, arm ARM, r read, path string, out any) error {
	sep := "?"
	// checking if the path already has a query, if so the version is added to it
	if strings.Contains(path, "?") {
		sep = "&"
	}
	// invoking arm.Get with the versioned path, the HTTP one is defined in arm.go
	return arm.Get(ctx, path+sep+"api-version="+r.apiVersion, out)
}

// list takes a read and the path of a list, reads every page of it following nextLink, and gives back the items
// on a failed page it gives back the items read so far with the error
func list[T any](ctx context.Context, arm ARM, r read, path string) ([]T, error) {
	var all []T
	// one page of an ARM list
	var page struct {
		// the page's items
		Value []T `json:"value"`
		// the full URL of the next page, empty on the last one
		NextLink string `json:"nextLink"`
	}
	// reading the first page, then each page the one before links to
	err := get(ctx, arm, r, path, &page)
	for {
		// checking if the last read failed, if so the items so far go back with the error
		if err != nil {
			return all, err
		}
		all = append(all, page.Value...)
		// checking if theres no next page, if so the items go back
		if page.NextLink == "" {
			return all, nil
		}
		next := page.NextLink
		// clearing the page so the next read doesnt keep this one's fields
		page.Value, page.NextLink = nil, ""
		err = arm.Get(ctx, next, &page)
	}
}

// managedCluster is the part of an AKS managed cluster Collect reads, configuration values like add-on settings are left out, they can hold secrets
type managedCluster struct {
	// the cluster's resource id, which becomes its provider id
	ID string `json:"id"`
	// the Azure region, like eastus
	Location string `json:"location"`
	// the pricing tier
	Sku struct {
		// Free, Standard or Premium
		Tier string `json:"tier"`
	} `json:"sku"`
	// the cluster's settings
	Properties struct {
		// the version asked for
		KubernetesVersion string `json:"kubernetesVersion"`
		// the version running, which wins when set
		CurrentKubernetesVersion string `json:"currentKubernetesVersion"`
		// the resource group AKS keeps the nodes and their disks in
		NodeResourceGroup string `json:"nodeResourceGroup"`
		// the cluster's OIDC issuer, which workload identity's federated credentials trust
		OidcIssuerProfile struct {
			// whether the issuer is on
			Enabled bool `json:"enabled"`
			// the issuer's URL
			IssuerURL string `json:"issuerURL"`
		} `json:"oidcIssuerProfile"`
		// the security settings, of which only workload identity is read
		SecurityProfile struct {
			// the workload identity settings
			WorkloadIdentity struct {
				// whether workload identity is on
				Enabled bool `json:"enabled"`
			} `json:"workloadIdentity"`
		} `json:"securityProfile"`
		// the network settings
		NetworkProfile struct {
			// the network plugin, like azure or kubenet
			NetworkPlugin string `json:"networkPlugin"`
			// the plugin mode, like overlay
			NetworkPluginMode string `json:"networkPluginMode"`
			// the NetworkPolicy engine, like azure, calico or cilium
			NetworkPolicy string `json:"networkPolicy"`
			// the dataplane, like cilium
			NetworkDataplane string `json:"networkDataplane"`
			// the range Pods get addresses from
			PodCidr string `json:"podCidr"`
			// the range Services get addresses from
			ServiceCidr string `json:"serviceCidr"`
			// the address of the cluster's DNS Service
			DNSServiceIP string `json:"dnsServiceIP"`
			// how traffic leaves the cluster, like loadBalancer
			OutboundType string `json:"outboundType"`
		} `json:"networkProfile"`
		// the add-ons by name, only whether each is on is read since their config can hold secrets
		AddonProfiles map[string]struct {
			// whether the add-on is on
			Enabled bool `json:"enabled"`
		} `json:"addonProfiles"`
		// the node pools
		AgentPoolProfiles []struct {
			// the pool's name
			Name string `json:"name"`
			// System or User
			Mode string `json:"mode"`
			// the VM size, like Standard_D4s_v5
			VMSize string `json:"vmSize"`
			// Linux or Windows
			OSType string `json:"osType"`
			// how many nodes the pool has
			Count int32 `json:"count"`
			// whether the autoscaler runs the pool
			EnableAutoScaling bool `json:"enableAutoScaling"`
			// the autoscaler's lower bound
			MinCount int32 `json:"minCount"`
			// the autoscaler's upper bound
			MaxCount int32 `json:"maxCount"`
			// the zones the nodes run in
			AvailabilityZones []string `json:"availabilityZones"`
		} `json:"agentPoolProfiles"`
	} `json:"properties"`
}

// ReadCluster takes ARM and the cluster and reads the managed cluster once, giving back the error when it cant
// the cli makes this check before the cluster read, so bad credentials or a wrong cluster fail fast
// when the nodes' resource group is known, the cluster must keep its nodes there, so a wrong name or group never reads another cluster
func ReadCluster(ctx context.Context, arm ARM, c Cluster) error {
	var mc managedCluster
	// invoking get to read the cluster, its defined above
	if err := get(ctx, arm, readCluster, c.Path(), &mc); err != nil {
		return err
	}
	// checking if the nodes are in a group this cluster doesnt keep its nodes in, if so its another cluster than the one exported
	if c.NodeResourceGroup != "" && !strings.EqualFold(mc.Properties.NodeResourceGroup, c.NodeResourceGroup) {
		return fmt.Errorf("it keeps its nodes in resource group %s, but this cluster's nodes are in %s", mc.Properties.NodeResourceGroup, c.NodeResourceGroup)
	}
	return nil
}

// listedCluster is the part of a managed cluster in the subscription's list that FindByNodeGroup reads
type listedCluster struct {
	// the cluster's resource id, which names its resource group
	ID string `json:"id"`
	// the cluster's name
	Name string `json:"name"`
	// the Azure region, like eastus
	Location string `json:"location"`
	// the settings, of which only the node resource group is read
	Properties struct {
		// the resource group AKS keeps the nodes in, MC_<resource group>_<cluster>_<location> unless the cluster was made with another
		NodeResourceGroup string `json:"nodeResourceGroup"`
	} `json:"properties"`
}

// FindByNodeGroup takes ARM, a subscription and the resource group a cluster's nodes are in, and finds the AKS cluster that keeps its nodes there
// it lists the subscription's managed clusters and matches each one's nodeResourceGroup, so a custom node group works like AKS's MC_ default
// it gives back the cluster, with that node group, and its region, or an error when no cluster the credentials can read keeps its nodes there
func FindByNodeGroup(ctx context.Context, arm ARM, subscription, nodeGroup string) (Cluster, string, error) {
	// invoking list for every managed cluster in the subscription, its defined above
	all, err := list[listedCluster](ctx, arm, readCluster, "/subscriptions/"+subscription+"/providers/Microsoft.ContainerService/managedClusters")
	if err != nil {
		return Cluster{}, "", fmt.Errorf("listing the AKS clusters in subscription %s: %w", subscription, err)
	}
	var found []listedCluster
	// going through the clusters, keeping those that keep their nodes in the group, which AKS allows only one to
	for _, mc := range all {
		// checking if this cluster keeps its nodes in the group
		if strings.EqualFold(mc.Properties.NodeResourceGroup, nodeGroup) {
			found = append(found, mc)
		}
	}
	// checking if exactly one does, anything else is an error rather than a guess
	if len(found) != 1 {
		return Cluster{}, "", fmt.Errorf("%d AKS clusters you can read in subscription %s keep their nodes in resource group %s", len(found), subscription, nodeGroup)
	}
	mc := found[0]
	c := Cluster{Subscription: subscription, Name: mc.Name, NodeResourceGroup: mc.Properties.NodeResourceGroup}
	parts := strings.Split(mc.ID, "/")
	// going through the id's parts for the resource group, which follows resourceGroups
	for i := 0; i+1 < len(parts); i++ {
		// checking if this part names the resource group
		if strings.EqualFold(parts[i], "resourceGroups") {
			c.ResourceGroup = parts[i+1]
			break
		}
	}
	// checking if the id named no group or name, if so ARM gave back something other than a managed cluster
	if c.ResourceGroup == "" || c.Name == "" {
		return Cluster{}, "", fmt.Errorf("the AKS cluster keeping its nodes in resource group %s has an id without a resource group or name: %s", nodeGroup, mc.ID)
	}
	return c, mc.Location, nil
}

// Collect takes ARM, the AKS cluster and the snapshot, and reads the Azure side of the cluster into snap.Inventory.Azure
// it gives back an error only when the cluster cant be read or ctx is done, every other failure is recorded in the inventory's errors
func Collect(ctx context.Context, arm ARM, c Cluster, snap *snapshotv1alpha1.Snapshot) error {
	// checking if the snapshot has no inventory yet, if so one is started for the Azure part to go in
	if snap.Inventory == nil {
		snap.Inventory = &snapshotv1alpha1.Inventory{}
	}
	inv := &snapshotv1alpha1.AzureInventory{SubscriptionId: c.Subscription, ResourceGroup: c.ResourceGroup, ClusterName: c.Name}
	snap.Inventory.Azure = inv
	// fail records a failed call in the inventory's errors, so the other calls still run
	fail := func(what string, err error) {
		inv.Errors = append(inv.Errors, fmt.Sprintf("%s: %s", what, short(err)))
	}
	// invoking get to read the cluster, the only call whose failure is a terminal error, since every other read needs it
	var mc managedCluster
	if err := get(ctx, arm, readCluster, c.Path(), &mc); err != nil {
		return fmt.Errorf("reading AKS cluster %s in resource group %s: %w", c.Name, c.ResourceGroup, err)
	}
	// invoking settings to take the cluster's settings, its defined below
	settings(inv, &mc)
	// checking if the snapshot has a cluster, if so its marked as AKS, with the resource id as its provider id when it has none
	if snap.Cluster != nil {
		snap.Cluster.Platform = "aks"
		// checking if the cluster has no provider id yet, if so the resource id becomes it
		if snap.Cluster.ProviderId == "" {
			snap.Cluster.ProviderId = mc.ID
		}
	}
	// invoking identities for the managed identities the ServiceAccounts name, its defined below
	identities(ctx, arm, c, snap.Resources, inv, fail)
	// after a ctrl-c every call fails at once, so the export stops rather than write an inventory of "context canceled"
	return ctx.Err()
}

// settings takes the inventory and the managed cluster, and copies the cluster's settings into the inventory for the restore playbook
// pools are sorted by name and only add-ons that are turned on are kept
func settings(inv *snapshotv1alpha1.AzureInventory, mc *managedCluster) {
	p := mc.Properties
	inv.Location = mc.Location
	// invoking cmp.Or to prefer the running version over the one asked for
	inv.KubernetesVersion = cmp.Or(p.CurrentKubernetesVersion, p.KubernetesVersion)
	inv.NodeResourceGroup = p.NodeResourceGroup
	inv.SkuTier = mc.Sku.Tier
	// checking if the OIDC issuer is on, if so its URL is kept, workload identity's federated credentials trust it
	if p.OidcIssuerProfile.Enabled {
		inv.OidcIssuer = p.OidcIssuerProfile.IssuerURL
	}
	inv.WorkloadIdentity = p.SecurityProfile.WorkloadIdentity.Enabled
	n := p.NetworkProfile
	inv.Network = &snapshotv1alpha1.AksNetwork{Plugin: n.NetworkPlugin, PluginMode: n.NetworkPluginMode, Policy: n.NetworkPolicy, Dataplane: n.NetworkDataplane,
		PodCidr: n.PodCidr, ServiceCidr: n.ServiceCidr, DnsServiceIp: n.DNSServiceIP, OutboundType: n.OutboundType}
	// going through the add-ons, keeping those turned on, by name only
	for name, a := range p.AddonProfiles {
		// checking if the add-on is on, if so its name is kept
		if a.Enabled {
			inv.Addons = append(inv.Addons, name)
		}
	}
	sort.Strings(inv.Addons)
	// going through the node pools
	for _, ap := range p.AgentPoolProfiles {
		pool := &snapshotv1alpha1.AksNodePool{Name: ap.Name, Mode: ap.Mode, VmSize: ap.VMSize, OsType: ap.OSType, Count: ap.Count, Zones: ap.AvailabilityZones}
		// checking if the autoscaler runs the pool, if so its bounds are kept
		if ap.EnableAutoScaling {
			pool.MinCount, pool.MaxCount = ap.MinCount, ap.MaxCount
		}
		inv.NodePools = append(inv.NodePools, pool)
	}
	sort.Slice(inv.NodePools, func(i, j int) bool { return inv.NodePools[i].Name < inv.NodePools[j].Name })
}

// identity is the part of a user-assigned managed identity Collect reads
type identity struct {
	// the identity's resource id, which names its resource group
	ID string `json:"id"`
	// the identity's name
	Name string `json:"name"`
	// the ids it goes by
	Properties struct {
		// the client id ServiceAccounts name it by
		ClientID string `json:"clientId"`
		// the principal id its role assignments are made to
		PrincipalID string `json:"principalId"`
	} `json:"properties"`
}

// federated is the part of a federated identity credential Collect reads
type federated struct {
	// the credential's name
	Name string `json:"name"`
	// what the credential trusts
	Properties struct {
		// the OIDC issuer it trusts, a cluster's
		Issuer string `json:"issuer"`
		// the subject it trusts, like system:serviceaccount:<namespace>:<name>
		Subject string `json:"subject"`
		// the token audiences it accepts
		Audiences []string `json:"audiences"`
	} `json:"properties"`
}

// roleAssignment is the part of a role assignment Collect reads
type roleAssignment struct {
	// what the assignment grants and where
	Properties struct {
		// the id of the role granted
		RoleDefinitionID string `json:"roleDefinitionId"`
		// the resource id the role is granted on
		Scope string `json:"scope"`
	} `json:"properties"`
}

// identities takes the snapshot's resources and finds the managed identities the ServiceAccounts name by client id, for the restore playbook
// each comes with its federated credentials naming this cluster's issuer and its role assignments
// identities are found by listing the subscription's, ARM has no lookup by client id
func identities(ctx context.Context, arm ARM, c Cluster, resources []*snapshotv1alpha1.Resource, inv *snapshotv1alpha1.AzureInventory, fail func(string, error)) {
	// users maps a client id to the ServiceAccounts naming it
	users := map[string][]string{}
	// going over the snapshot's resources looking for ServiceAccounts that name a client id
	for _, r := range resources {
		// checking if its a core ServiceAccount
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking kube.ManifestAnnotation and checking if it names a client id, its defined in internal/kube/kube.go
			if id := strings.ToLower(kube.ManifestAnnotation(r.ManifestJson, capability.IdentityAnnotation(capability.Azure))); id != "" {
				users[id] = append(users[id], r.Namespace+"/"+r.Name)
			}
		}
	}
	// checking if no ServiceAccount names a client id, if so identities stops without listing any
	if len(users) == 0 {
		return
	}
	// invoking list to read every user-assigned identity in the subscription, its defined above
	all, err := list[identity](ctx, arm, readIdentities, "/subscriptions/"+c.Subscription+"/providers/Microsoft.ManagedIdentity/userAssignedIdentities")
	// checking if the list failed, if so its recorded and identities stops
	if err != nil {
		fail("managed identities", err)
		return
	}
	// roleDefs maps a role definition id to its name and permissions, so each role is read once
	roleDefs := map[string]roleDef{}
	// going through the subscription's identities, keeping those the ServiceAccounts name
	for _, id := range all {
		sas, ok := users[strings.ToLower(id.Properties.ClientID)]
		// checking if no ServiceAccount names this identity, if so its skipped
		if !ok {
			continue
		}
		// dropping the client id as found, so the ones left after the loop are the ones missing
		delete(users, strings.ToLower(id.Properties.ClientID))
		mi := &snapshotv1alpha1.ManagedIdentity{Name: id.Name, ResourceGroup: resourceGroupOf(id.ID), ClientId: id.Properties.ClientID,
			PrincipalId: id.Properties.PrincipalID, ServiceAccounts: sas}
		inv.ManagedIdentities = append(inv.ManagedIdentities, mi)
		// invoking federatedCredentials and roleAssignments, theyre defined below
		federatedCredentials(ctx, arm, id.ID, inv.OidcIssuer, mi, fail)
		roleAssignments(ctx, arm, c.Subscription, roleDefs, mi, fail)
	}
	// going through the client ids no identity in the subscription has, in order, each is recorded so RESTORE.md says so
	for _, id := range slices.Sorted(maps.Keys(users)) {
		fail("managed identity with client id "+id+" (named by "+strings.Join(users[id], ", ")+")", errors.New("not found in the subscription"))
	}
	// sorting by name so the inventory comes out the same every run
	sort.Slice(inv.ManagedIdentities, func(i, j int) bool { return inv.ManagedIdentities[i].Name < inv.ManagedIdentities[j].Name })
}

// federatedCredentials takes an identity's resource id and this cluster's issuer, and reads into mi the identity's federated credentials that trust that issuer
// those are what let the cluster's ServiceAccounts act as the identity
func federatedCredentials(ctx context.Context, arm ARM, identityID, issuer string, mi *snapshotv1alpha1.ManagedIdentity, fail func(string, error)) {
	// invoking list to read the credentials, its defined above
	creds, err := list[federated](ctx, arm, readFederated, identityID+"/federatedIdentityCredentials")
	// checking if the list failed, if so its recorded and federatedCredentials stops
	if err != nil {
		fail("federated credentials of "+mi.Name, err)
		return
	}
	// checking if the cluster's issuer is known, if not no credential can be matched to it, so they count as not read
	if issuer == "" {
		fail("federated credentials of "+mi.Name, errors.New("not matched: the cluster's OIDC issuer is unknown"))
		return
	}
	// the list was read and the issuer is known, so the credentials kept are all of those that trust it
	mi.FederatedCredentialsRead = true
	// going through the credentials, keeping those that trust this cluster's issuer
	for _, f := range creds {
		// checking if it names this cluster's issuer, if so its kept, the trailing slash is trimmed on both since Azure keeps it as given
		if strings.TrimSuffix(f.Properties.Issuer, "/") == strings.TrimSuffix(issuer, "/") {
			mi.FederatedCredentials = append(mi.FederatedCredentials, &snapshotv1alpha1.FederatedCredential{
				Name: f.Name, Subject: f.Properties.Subject, Audiences: f.Properties.Audiences})
		}
	}
}

// roleDef is a role definition's name and permissions, as Collect keeps them
type roleDef struct {
	// the role's name, or its id when it couldnt be read
	name string
	// the role's permissions, every block's joined
	actions, notActions, dataActions, notDataActions []string
}

// roleAssignments takes the subscription and an identity, and reads into mi the role assignments of its principal anywhere in the subscription, with each role's name and permissions
// defs keeps the role definitions read so far, so a role several assignments share is read once
func roleAssignments(ctx context.Context, arm ARM, subscription string, defs map[string]roleDef, mi *snapshotv1alpha1.ManagedIdentity, fail func(string, error)) {
	// filtering to the assignments made to the identity's principal
	filter := url.QueryEscape("assignedTo('" + mi.PrincipalId + "')")
	// invoking list to read them, its defined above
	as, err := list[roleAssignment](ctx, arm, readRoleAssignments, "/subscriptions/"+subscription+"/providers/Microsoft.Authorization/roleAssignments?$filter="+filter)
	// checking if the list failed, if so its recorded and roleAssignments stops
	if err != nil {
		fail("role assignments of "+mi.Name, err)
		return
	}
	// going through the assignments, naming each one's role
	for _, a := range as {
		id := a.Properties.RoleDefinitionID
		// checking if the role isnt known yet, if so invoking roleDefinition to read it once, its defined below
		if _, ok := defs[id]; !ok {
			defs[id] = roleDefinition(ctx, arm, id, fail)
		}
		d := defs[id]
		mi.RoleAssignments = append(mi.RoleAssignments, &snapshotv1alpha1.RoleAssignment{Role: d.name, Scope: a.Properties.Scope,
			Actions: d.actions, NotActions: d.notActions, DataActions: d.dataActions, NotDataActions: d.notDataActions})
	}
	// sorting by scope then role so the inventory comes out the same every run
	sort.Slice(mi.RoleAssignments, func(i, j int) bool {
		a, b := mi.RoleAssignments[i], mi.RoleAssignments[j]
		return a.Scope < b.Scope || a.Scope == b.Scope && a.Role < b.Role
	})
}

// roleDefinition takes a role definition's id and gives back its name and permissions
// a role that cant be read goes by the last part of its id with no permissions, and the failure goes to fail
func roleDefinition(ctx context.Context, arm ARM, id string, fail func(string, error)) roleDef {
	// the part of a role definition roleDefinition reads, its name and permission blocks
	var rd struct {
		Properties struct {
			RoleName    string `json:"roleName"`
			Permissions []struct {
				Actions        []string `json:"actions"`
				NotActions     []string `json:"notActions"`
				DataActions    []string `json:"dataActions"`
				NotDataActions []string `json:"notDataActions"`
			} `json:"permissions"`
		} `json:"properties"`
	}
	// checking if the read failed, if so the role goes by its id and the failure is recorded
	if err := get(ctx, arm, readRoleDefinitions, id, &rd); err != nil {
		fail("role definition "+lastSegment(id), err)
		return roleDef{name: lastSegment(id)}
	}
	d := roleDef{name: cmp.Or(rd.Properties.RoleName, lastSegment(id))}
	// going through its permission blocks, a role can have several
	for _, p := range rd.Properties.Permissions {
		d.actions = append(d.actions, p.Actions...)
		d.notActions = append(d.notActions, p.NotActions...)
		d.dataActions = append(d.dataActions, p.DataActions...)
		d.notDataActions = append(d.notDataActions, p.NotDataActions...)
	}
	return d
}

// resourceGroupOf takes an ARM resource id and gives back the resource group it names, empty when it names none
func resourceGroupOf(id string) string {
	parts := strings.Split(id, "/")
	// going through the parts for the one after resourceGroups
	for i := 0; i+1 < len(parts); i++ {
		// checking if this part is resourceGroups in any case, if so the next part is the group
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

// lastSegment takes an ARM id and gives back its last part, for a role definition the guid
func lastSegment(id string) string { return id[strings.LastIndex(id, "/")+1:] }

// short gives back the error as its structure alone, a cloud's error as its HTTP status and the service's code, never the message the service sent, which can quote what was asked for
// invoking redact.Scrub, its defined in pkg/redact/errtext.go
func short(err error) string {
	return redact.Scrub(err)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
