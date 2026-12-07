// Package azureinventory reads, read-only, what Azure holds about an AKS cluster outside the cluster, for the restore playbook
// the cluster's settings, and the managed identities its ServiceAccounts use with workload identity, their federated credentials and role assignments
// it calls Azure Resource Manager's REST API directly, a handful of GETs, rather than through the Azure SDK, to keep the binary small
// a failed call is recorded in the inventory's errors and the other calls still run
package azureinventory

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ARM is how Collect reads Azure Resource Manager, the cli passes the HTTP client in arm.go and tests pass a fake
type ARM interface {
	// Get reads one resource or one page of a list into out, path is an ARM path with its query, or a list's nextLink
	Get(ctx context.Context, path string, out any) error
}

// read is one kind of ARM read Collect makes, with the Azure RBAC action it needs and the API version it asks for
type read struct {
	action, apiVersion string
}

// the reads Collect makes, Reads lists them all, docs/permissions/azure.md documents exactly these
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
	slices.Sort(out)
	return out
}

// Cluster names the AKS cluster to read
type Cluster struct {
	Subscription, ResourceGroup, Name string
}

// clientIDAnnotation is the ServiceAccount annotation naming the managed identity it uses with workload identity, by its client id
const clientIDAnnotation = "azure.workload.identity/client-id"

// Path gives back the cluster's ARM resource path, which is also its resource id
func (c Cluster) Path() string {
	return "/subscriptions/" + c.Subscription + "/resourceGroups/" + c.ResourceGroup + "/providers/Microsoft.ContainerService/managedClusters/" + c.Name
}

// get reads path with r's API version into out
func get(ctx context.Context, arm ARM, r read, path string, out any) error {
	sep := "?"
	// checking if the path already has a query, if so the version is added to it
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return arm.Get(ctx, path+sep+"api-version="+r.apiVersion, out)
}

// list reads every page of the list at path with r's API version, following nextLink, and gives back the items
func list[T any](ctx context.Context, arm ARM, r read, path string) ([]T, error) {
	var all []T
	var page struct {
		Value    []T    `json:"value"`
		NextLink string `json:"nextLink"`
	}
	// reading the first page, then each page the one before links to
	err := get(ctx, arm, r, path, &page)
	for {
		if err != nil {
			return all, err
		}
		all = append(all, page.Value...)
		// checking if theres another page
		if page.NextLink == "" {
			return all, nil
		}
		next := page.NextLink
		page.Value, page.NextLink = nil, ""
		err = arm.Get(ctx, next, &page)
	}
}

// managedCluster is the part of an AKS managed cluster Collect reads, configuration values like add-on settings are left out, they can hold secrets
type managedCluster struct {
	ID       string `json:"id"`
	Location string `json:"location"`
	Sku      struct {
		Tier string `json:"tier"`
	} `json:"sku"`
	Properties struct {
		KubernetesVersion        string `json:"kubernetesVersion"`
		CurrentKubernetesVersion string `json:"currentKubernetesVersion"`
		NodeResourceGroup        string `json:"nodeResourceGroup"`
		OidcIssuerProfile        struct {
			Enabled   bool   `json:"enabled"`
			IssuerURL string `json:"issuerURL"`
		} `json:"oidcIssuerProfile"`
		SecurityProfile struct {
			WorkloadIdentity struct {
				Enabled bool `json:"enabled"`
			} `json:"workloadIdentity"`
		} `json:"securityProfile"`
		NetworkProfile struct {
			NetworkPlugin     string `json:"networkPlugin"`
			NetworkPluginMode string `json:"networkPluginMode"`
			NetworkPolicy     string `json:"networkPolicy"`
			NetworkDataplane  string `json:"networkDataplane"`
			PodCidr           string `json:"podCidr"`
			ServiceCidr       string `json:"serviceCidr"`
			DNSServiceIP      string `json:"dnsServiceIP"`
			OutboundType      string `json:"outboundType"`
		} `json:"networkProfile"`
		AddonProfiles map[string]struct {
			Enabled bool `json:"enabled"`
		} `json:"addonProfiles"`
		AgentPoolProfiles []struct {
			Name              string   `json:"name"`
			Mode              string   `json:"mode"`
			VMSize            string   `json:"vmSize"`
			OSType            string   `json:"osType"`
			Count             int32    `json:"count"`
			EnableAutoScaling bool     `json:"enableAutoScaling"`
			MinCount          int32    `json:"minCount"`
			MaxCount          int32    `json:"maxCount"`
			AvailabilityZones []string `json:"availabilityZones"`
		} `json:"agentPoolProfiles"`
	} `json:"properties"`
}

// ReadCluster reads the managed cluster once, the check the cli makes before the cluster read so bad credentials or a wrong cluster fail fast
func ReadCluster(ctx context.Context, arm ARM, c Cluster) error {
	var mc managedCluster
	return get(ctx, arm, readCluster, c.Path(), &mc)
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
	// the only call whose failure is a terminal error, nothing makes sense without the cluster
	var mc managedCluster
	if err := get(ctx, arm, readCluster, c.Path(), &mc); err != nil {
		return fmt.Errorf("reading AKS cluster %s in resource group %s: %w", c.Name, c.ResourceGroup, err)
	}
	// invoking settings to take the cluster's settings, its defined below
	settings(inv, &mc)
	// checking if the snapshot has a cluster, if so its marked as AKS, with the resource id as its provider id when it has none
	if snap.Cluster != nil {
		snap.Cluster.Platform = "aks"
		if snap.Cluster.ProviderId == "" {
			snap.Cluster.ProviderId = mc.ID
		}
	}
	// invoking identities for the managed identities the ServiceAccounts name, its defined below
	identities(ctx, arm, c, snap.Resources, inv, fail)
	// after a ctrl-c every call fails at once, so the export stops rather than write an inventory of "context canceled"
	return ctx.Err()
}

// settings copies the managed cluster's settings into the inventory, pools sorted by name and add-ons that are turned on
func settings(inv *snapshotv1alpha1.AzureInventory, mc *managedCluster) {
	p := mc.Properties
	inv.Location = mc.Location
	inv.KubernetesVersion = cmpOr(p.CurrentKubernetesVersion, p.KubernetesVersion)
	inv.NodeResourceGroup = p.NodeResourceGroup
	inv.SkuTier = mc.Sku.Tier
	// checking if the OIDC issuer is on, workload identity's federated credentials trust it
	if p.OidcIssuerProfile.Enabled {
		inv.OidcIssuer = p.OidcIssuerProfile.IssuerURL
	}
	inv.WorkloadIdentity = p.SecurityProfile.WorkloadIdentity.Enabled
	n := p.NetworkProfile
	inv.Network = &snapshotv1alpha1.AksNetwork{Plugin: n.NetworkPlugin, PluginMode: n.NetworkPluginMode, Policy: n.NetworkPolicy, Dataplane: n.NetworkDataplane,
		PodCidr: n.PodCidr, ServiceCidr: n.ServiceCidr, DnsServiceIp: n.DNSServiceIP, OutboundType: n.OutboundType}
	// going through the add-ons, keeping those turned on, by name only
	for name, a := range p.AddonProfiles {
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
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		ClientID    string `json:"clientId"`
		PrincipalID string `json:"principalId"`
	} `json:"properties"`
}

// federated is the part of a federated identity credential Collect reads
type federated struct {
	Name       string `json:"name"`
	Properties struct {
		Issuer    string   `json:"issuer"`
		Subject   string   `json:"subject"`
		Audiences []string `json:"audiences"`
	} `json:"properties"`
}

// roleAssignment is the part of a role assignment Collect reads
type roleAssignment struct {
	Properties struct {
		RoleDefinitionID string `json:"roleDefinitionId"`
		Scope            string `json:"scope"`
	} `json:"properties"`
}

// identities finds the managed identities the ServiceAccounts name by client id, with their federated credentials naming this cluster's issuer and their role assignments
// identities are found by listing the subscription's, ARM has no lookup by client id
func identities(ctx context.Context, arm ARM, c Cluster, resources []*snapshotv1alpha1.Resource, inv *snapshotv1alpha1.AzureInventory, fail func(string, error)) {
	users := map[string][]string{} // client id to the ServiceAccounts naming it
	// going over the snapshot's resources looking for ServiceAccounts that name a client id
	for _, r := range resources {
		// checking if its a core ServiceAccount
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking annotation and checking if it names a client id, its defined in arm.go
			if id := strings.ToLower(annotation(r.ManifestJson, clientIDAnnotation)); id != "" {
				users[id] = append(users[id], r.Namespace+"/"+r.Name)
			}
		}
	}
	// checking if any do, if not theres nothing to look up
	if len(users) == 0 {
		return
	}
	all, err := list[identity](ctx, arm, readIdentities, "/subscriptions/"+c.Subscription+"/providers/Microsoft.ManagedIdentity/userAssignedIdentities")
	if err != nil {
		fail("managed identities", err)
		return
	}
	roleDefs := map[string]roleDef{} // role definition id to its name and permissions, each read once
	// going through the subscription's identities, keeping those the ServiceAccounts name
	for _, id := range all {
		sas, ok := users[strings.ToLower(id.Properties.ClientID)]
		if !ok {
			continue
		}
		delete(users, strings.ToLower(id.Properties.ClientID))
		mi := &snapshotv1alpha1.ManagedIdentity{Name: id.Name, ResourceGroup: resourceGroupOf(id.ID), ClientId: id.Properties.ClientID,
			PrincipalId: id.Properties.PrincipalID, ServiceAccounts: sas}
		inv.ManagedIdentities = append(inv.ManagedIdentities, mi)
		// invoking federatedCredentials and roleAssignments, theyre defined below
		federatedCredentials(ctx, arm, id.ID, inv.OidcIssuer, mi, fail)
		roleAssignments(ctx, arm, c.Subscription, roleDefs, mi, fail)
	}
	// going through the client ids no identity in the subscription has, in order, each is recorded so RESTORE.md says so
	for _, id := range sortedKeys(users) {
		fail("managed identity with client id "+id+" (named by "+strings.Join(users[id], ", ")+")", errors.New("not found in the subscription"))
	}
	sort.Slice(inv.ManagedIdentities, func(i, j int) bool { return inv.ManagedIdentities[i].Name < inv.ManagedIdentities[j].Name })
}

// federatedCredentials reads the identity's federated credentials, keeping those that trust issuer, this cluster's
func federatedCredentials(ctx context.Context, arm ARM, identityID, issuer string, mi *snapshotv1alpha1.ManagedIdentity, fail func(string, error)) {
	creds, err := list[federated](ctx, arm, readFederated, identityID+"/federatedIdentityCredentials")
	if err != nil {
		fail("federated credentials of "+mi.Name, err)
		return
	}
	// going through the credentials, keeping those that trust this cluster's issuer
	for _, f := range creds {
		// checking if it names the issuer, Azure keeps the trailing slash as given so both forms match
		if issuer != "" && strings.TrimSuffix(f.Properties.Issuer, "/") == strings.TrimSuffix(issuer, "/") {
			mi.FederatedCredentials = append(mi.FederatedCredentials, &snapshotv1alpha1.FederatedCredential{
				Name: f.Name, Subject: f.Properties.Subject, Audiences: f.Properties.Audiences})
		}
	}
}

// roleDef is a role definition's name and permissions, as Collect keeps them
type roleDef struct {
	name                                             string
	actions, notActions, dataActions, notDataActions []string
}

// roleAssignments reads the role assignments of the identity's principal anywhere in the subscription, with each role's name and permissions
func roleAssignments(ctx context.Context, arm ARM, subscription string, defs map[string]roleDef, mi *snapshotv1alpha1.ManagedIdentity, fail func(string, error)) {
	filter := url.QueryEscape("assignedTo('" + mi.PrincipalId + "')")
	as, err := list[roleAssignment](ctx, arm, readRoleAssignments, "/subscriptions/"+subscription+"/providers/Microsoft.Authorization/roleAssignments?$filter="+filter)
	if err != nil {
		fail("role assignments of "+mi.Name, err)
		return
	}
	// going through the assignments, naming each one's role
	for _, a := range as {
		id := a.Properties.RoleDefinitionID
		// checking if the role isnt known yet, if so its read once
		if _, ok := defs[id]; !ok {
			defs[id] = roleDefinition(ctx, arm, id, fail)
		}
		d := defs[id]
		mi.RoleAssignments = append(mi.RoleAssignments, &snapshotv1alpha1.RoleAssignment{Role: d.name, Scope: a.Properties.Scope,
			Actions: d.actions, NotActions: d.notActions, DataActions: d.dataActions, NotDataActions: d.notDataActions})
	}
	sort.Slice(mi.RoleAssignments, func(i, j int) bool {
		a, b := mi.RoleAssignments[i], mi.RoleAssignments[j]
		return a.Scope < b.Scope || a.Scope == b.Scope && a.Role < b.Role
	})
}

// roleDefinition reads a role definition's name and permissions, a role that cant be read goes by its id with no permissions
func roleDefinition(ctx context.Context, arm ARM, id string, fail func(string, error)) roleDef {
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
	d := roleDef{name: cmpOr(rd.Properties.RoleName, lastSegment(id))}
	// going through its permission blocks, a role can have several
	for _, p := range rd.Properties.Permissions {
		d.actions = append(d.actions, p.Actions...)
		d.notActions = append(d.notActions, p.NotActions...)
		d.dataActions = append(d.dataActions, p.DataActions...)
		d.notDataActions = append(d.notDataActions, p.NotDataActions...)
	}
	return d
}

// resourceGroupOf gives back the resource group an ARM resource id names, empty when it names none
func resourceGroupOf(id string) string {
	parts := strings.Split(id, "/")
	// going through the parts for the one after resourceGroups
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

// lastSegment gives back the last part of an ARM id, a role definition's guid
func lastSegment(id string) string { return id[strings.LastIndex(id, "/")+1:] }

// cmpOr gives back the first of values that isnt empty
func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// sortedKeys gives back m's keys in order
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// short gives back an ARM error's code and message, or the error as is, so the inventory's errors stay one line
func short(err error) string {
	var e *Error
	// checking if its an ARM error, if so its code and message are enough
	if errors.As(err, &e) {
		return e.Code + ", " + e.Message
	}
	return err.Error()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
