// tests Collect against a fake ARM, so they run without Azure

package azureinventory

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeARM answers Get from a map of path, without the api-version, to JSON, and records the paths it was asked for
type fakeARM struct {
	// the JSON to answer each path with
	pages map[string]string
	// the error to answer a path with, before its page
	fails map[string]error
	// every path Get was asked for, in order
	asked []string
}

// Get takes a path, records it, and reads its page into out
// it fails when the path has no api-version, a nextLink aside, and answers a path it doesnt know with a 404 like ARM
func (f *fakeARM) Get(_ context.Context, path string, out any) error {
	f.asked = append(f.asked, path)
	u, err := url.Parse(path)
	if err != nil {
		return err
	}
	q := u.Query()
	// checking if the api-version is missing from a path that isnt the nextLink, if so get forgot to add it
	if q.Get("api-version") == "" && !strings.Contains(path, "page=2") {
		return errors.New("no api-version in " + path)
	}
	// keying the page by the path and any query but the api-version
	q.Del("api-version")
	key := u.Path
	// checking if a query is left, like a filter, if so its part of the key
	if len(q) > 0 {
		key += "?" + q.Encode()
	}
	// checking if the test set this path to fail, if so its error goes back
	if err := f.fails[key]; err != nil {
		return err
	}
	body, ok := f.pages[key]
	// checking if the path isnt one the fake knows, if so it answers 404 like ARM
	if !ok {
		return &Error{Status: 404, Code: "NotFound", Message: key}
	}
	return json.Unmarshal([]byte(body), out)
}

// the ids the fixture uses, the subscription, the cluster's issuer, and the orders identity's client and principal ids
const (
	sub     = "00000000-0000-0000-0000-000000000000"
	issuer  = "https://eastus.oic.prod-aks.azure.com/tenant/issuer-id/"
	ordersC = "11111111-1111-1111-1111-111111111111"
	ordersP = "22222222-2222-2222-2222-222222222222"
)

// cluster is the AKS cluster the tests read
var cluster = Cluster{Subscription: sub, ResourceGroup: "acme-prod", Name: "prod"}

// fixture gives back a fake ARM holding the cluster, two pages of identities, the orders identity's credentials and role assignment, and its role
// the cluster's system pool has a minCount without the autoscaler, and one add-on carries config, so the tests can check both are dropped
func fixture() *fakeARM {
	ids := "/subscriptions/" + sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities"
	orders := "/subscriptions/" + sub + "/resourceGroups/acme-identities/providers/Microsoft.ManagedIdentity/userAssignedIdentities/orders"
	reader := "/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"
	return &fakeARM{pages: map[string]string{
		cluster.Path(): `{"id":"` + cluster.Path() + `","location":"eastus","sku":{"tier":"Standard"},"properties":{
			"kubernetesVersion":"1.31","currentKubernetesVersion":"1.31.2","nodeResourceGroup":"MC_acme-prod_prod_eastus",
			"oidcIssuerProfile":{"enabled":true,"issuerURL":"` + issuer + `"},"securityProfile":{"workloadIdentity":{"enabled":true}},
			"networkProfile":{"networkPlugin":"azure","networkPluginMode":"overlay","networkPolicy":"cilium","networkDataplane":"cilium",
				"podCidr":"10.244.0.0/16","serviceCidr":"10.0.0.0/16","dnsServiceIP":"10.0.0.10","outboundType":"loadBalancer"},
			"addonProfiles":{"azureKeyvaultSecretsProvider":{"enabled":true,"config":{"enableSecretRotation":"true"}},"azurepolicy":{"enabled":false}},
			"agentPoolProfiles":[{"name":"user","mode":"User","vmSize":"Standard_D4s_v5","osType":"Linux","count":3,"enableAutoScaling":true,"minCount":2,"maxCount":6,"availabilityZones":["1","2"]},
				{"name":"system","mode":"System","vmSize":"Standard_D2s_v5","osType":"Linux","count":2,"minCount":9}]}}`,
		ids: `{"value":[{"id":"/subscriptions/` + sub + `/resourceGroups/acme-identities/providers/Microsoft.ManagedIdentity/userAssignedIdentities/other","name":"other","properties":{"clientId":"33333333-3333-3333-3333-333333333333"}}],
			"nextLink":"https://management.azure.com` + ids + `?page=2"}`,
		ids + "?page=2": `{"value":[{"id":"` + orders + `","name":"orders","properties":{"clientId":"` + strings.ToUpper(ordersC) + `","principalId":"` + ordersP + `"}}]}`,
		orders + "/federatedIdentityCredentials": `{"value":[
			{"name":"prod-orders","properties":{"issuer":"` + strings.TrimSuffix(issuer, "/") + `","subject":"system:serviceaccount:shop:orders","audiences":["api://AzureADTokenExchange"]}},
			{"name":"staging-orders","properties":{"issuer":"https://westus.oic.prod-aks.azure.com/tenant/other/","subject":"system:serviceaccount:shop:orders"}}]}`,
		"/subscriptions/" + sub + "/providers/Microsoft.Authorization/roleAssignments?%24filter=assignedTo%28%27" + ordersP + "%27%29": `{"value":[
			{"properties":{"roleDefinitionId":"` + reader + `","scope":"/subscriptions/` + sub + `/resourceGroups/acme-data/providers/Microsoft.Storage/storageAccounts/acmeorders"}}]}`,
		reader: `{"properties":{"roleName":"Storage Blob Data Reader","permissions":[{"actions":["Microsoft.Storage/storageAccounts/blobServices/containers/read"],
			"dataActions":["Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"],"notActions":[],"notDataActions":[]}]}}`,
	}}
}

// serviceAccount takes a namespace, name and client id, and gives back a ServiceAccount resource naming that client id for workload identity
func serviceAccount(ns, name, clientID string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: ns, Name: name,
		ManifestJson: `{"metadata":{"name":"` + name + `","namespace":"` + ns + `","annotations":{"azure.workload.identity/client-id":"` + clientID + `"}}}`}
}

// check that Collect reads the cluster's settings and the identities its ServiceAccounts name, across pages, with only credentials for this issuer
func TestCollect(t *testing.T) {
	arm := fixture()
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{
		serviceAccount("shop", "orders", ordersC),
		serviceAccount("shop", "ghost", "44444444-4444-4444-4444-444444444444"),
	}}
	if err := Collect(context.Background(), arm, cluster, snap); err != nil {
		t.Fatal(err)
	}
	inv := snap.Inventory.Azure
	// checking if any of the cluster's settings are wrong, the running version winning over the one asked for
	if inv.Location != "eastus" || inv.KubernetesVersion != "1.31.2" || inv.SkuTier != "Standard" || inv.OidcIssuer != issuer || !inv.WorkloadIdentity ||
		inv.NodeResourceGroup != "MC_acme-prod_prod_eastus" {
		t.Errorf("settings: %+v", inv)
	}
	// checking if the network settings are wrong
	if n := inv.Network; n.Plugin != "azure" || n.PluginMode != "overlay" || n.Policy != "cilium" || n.PodCidr != "10.244.0.0/16" || n.DnsServiceIp != "10.0.0.10" {
		t.Errorf("network: %+v", n)
	}
	// checking if other add-ons than the one turned on are kept
	if !slices.Equal(inv.Addons, []string{"azureKeyvaultSecretsProvider"}) {
		t.Errorf("addons: %v", inv.Addons)
	}
	// checking if the pools arent sorted by name, or the system pool kept a minCount without the autoscaler
	if len(inv.NodePools) != 2 || inv.NodePools[0].Name != "system" || inv.NodePools[0].MinCount != 0 || inv.NodePools[1].MaxCount != 6 {
		t.Errorf("node pools: %+v", inv.NodePools)
	}
	// checking if the cluster isnt marked AKS with its resource id as its provider id
	if snap.Cluster.Platform != "aks" || snap.Cluster.ProviderId != cluster.Path() {
		t.Errorf("cluster: %+v", snap.Cluster)
	}
	// checking if other than the orders identity was found
	if len(inv.ManagedIdentities) != 1 {
		t.Fatalf("identities: %+v", inv.ManagedIdentities)
	}
	mi := inv.ManagedIdentities[0]
	// checking if the identity's name, resource group or ServiceAccounts are wrong
	if mi.Name != "orders" || mi.ResourceGroup != "acme-identities" || !slices.Equal(mi.ServiceAccounts, []string{"shop/orders"}) {
		t.Errorf("identity: %+v", mi)
	}
	// checking if the credential for the other cluster's issuer was kept
	if len(mi.FederatedCredentials) != 1 || mi.FederatedCredentials[0].Subject != "system:serviceaccount:shop:orders" {
		t.Errorf("federated credentials: %+v", mi.FederatedCredentials)
	}
	// checking if the role assignment lacks its role's name, scope or data actions
	if len(mi.RoleAssignments) != 1 || mi.RoleAssignments[0].Role != "Storage Blob Data Reader" || !strings.HasSuffix(mi.RoleAssignments[0].Scope, "/acmeorders") ||
		!slices.Equal(mi.RoleAssignments[0].DataActions, []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"}) {
		t.Errorf("role assignments: %+v", mi.RoleAssignments)
	}
	// checking if the client id no identity has isnt the one error
	if len(inv.Errors) != 1 || !strings.Contains(inv.Errors[0], "44444444-4444-4444-4444-444444444444 (named by shop/ghost): not found") {
		t.Errorf("errors: %v", inv.Errors)
	}
	// checking if the add-on's configuration reached the inventory
	if b, _ := json.Marshal(inv); strings.Contains(string(b), "enableSecretRotation") {
		t.Error("add-on configuration kept")
	}
}

// check that a refused read is recorded and the rest still read, and that only the cluster read is terminal
func TestCollectFailures(t *testing.T) {
	arm := fixture()
	// refusing the identities list
	arm.fails = map[string]error{"/subscriptions/" + sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities": &Error{Status: 403, Code: "AuthorizationFailed", Message: "no"}}
	snap := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{serviceAccount("shop", "orders", ordersC)}}
	if err := Collect(context.Background(), arm, cluster, snap); err != nil {
		t.Fatal(err)
	}
	// checking if the refusal isnt the one error, in its short form
	if e := snap.Inventory.Azure.Errors; len(e) != 1 || e[0] != "managed identities: Azure returned HTTP 403 AuthorizationFailed" {
		t.Errorf("errors: %v", e)
	}
	// failing the cluster read instead, which should be terminal
	arm.fails = map[string]error{cluster.Path(): &Error{Status: 404, Code: "ResourceNotFound", Message: "no"}}
	if err := Collect(context.Background(), arm, cluster, &snapshotv1alpha1.Snapshot{}); err == nil || !strings.Contains(err.Error(), "reading AKS cluster prod") {
		t.Errorf("got %v, want the cluster read's error", err)
	}
}

// check that an identity's federated credentials count as read only when the list was read and the cluster's issuer is known
// a failed list or an unknown issuer leaves none matched, which RESTORE.md must not take for "no credential trusts the source"
func TestFederatedCredentialsRead(t *testing.T) {
	ordersID := "/subscriptions/" + sub + "/resourceGroups/acme-identities/providers/Microsoft.ManagedIdentity/userAssignedIdentities/orders"
	for _, c := range []struct {
		name   string
		change func(*fakeARM)
		read   bool
		errs   int
	}{
		{"read", func(*fakeARM) {}, true, 0},
		{"list refused", func(a *fakeARM) {
			a.fails = map[string]error{ordersID + "/federatedIdentityCredentials": &Error{Status: 403, Code: "AuthorizationFailed", Message: "no"}}
		}, false, 1},
		{"issuer unknown", func(a *fakeARM) {
			a.pages[cluster.Path()] = strings.Replace(a.pages[cluster.Path()], `"issuerURL":"`+issuer+`"`, `"issuerURL":""`, 1)
		}, false, 1},
	} {
		arm := fixture()
		c.change(arm)
		snap := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{serviceAccount("shop", "orders", ordersC)}}
		if err := Collect(context.Background(), arm, cluster, snap); err != nil {
			t.Fatal(err)
		}
		inv := snap.Inventory.Azure
		if len(inv.ManagedIdentities) != 1 || inv.ManagedIdentities[0].FederatedCredentialsRead != c.read || len(inv.Errors) != c.errs {
			t.Errorf("%s: identities %v, errors %v", c.name, inv.ManagedIdentities, inv.Errors)
		}
	}
}

// check that no ServiceAccount naming a client id means no identity reads at all
func TestNoIdentitiesNoReads(t *testing.T) {
	arm := fixture()
	if err := Collect(context.Background(), arm, cluster, &snapshotv1alpha1.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	// checking if anything beyond the cluster was asked for
	if len(arm.asked) != 1 {
		t.Errorf("asked %v, want the cluster only", arm.asked)
	}
}

// check that the HTTP client never sends a token outside ARM, a nextLink elsewhere is refused before any token is asked for
func TestTokenStaysWithARM(t *testing.T) {
	// an httpARM with no credential, so asking for a token would panic
	a := &httpARM{}
	// checking if a URL outside ARM isnt refused
	if err := a.Get(context.Background(), "https://example.com/steal", nil); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("got %v", err)
	}
}

// check that FindByNodeGroup finds the cluster keeping its nodes in a custom group or AKS's default, across pages, and refuses a group no cluster keeps
func TestFindByNodeGroup(t *testing.T) {
	const clusters = "/subscriptions/" + sub + "/providers/Microsoft.ContainerService/managedClusters"
	const rg = "/subscriptions/" + sub + "/resourceGroups/"
	arm := &fakeARM{pages: map[string]string{
		clusters: `{"value":[{"id":"` + rg + `acme-prod/providers/Microsoft.ContainerService/managedClusters/prod","name":"prod","location":"eastus",
			"properties":{"nodeResourceGroup":"acme-prod-nodes"}}],"nextLink":"https://management.azure.com` + clusters + `?page=2"}`,
		clusters + "?page=2": `{"value":[{"id":"` + rg + `acme-shop/providers/Microsoft.ContainerService/managedClusters/shop","name":"shop","location":"westus2",
			"properties":{"nodeResourceGroup":"MC_acme-shop_shop_westus2"}}]}`,
	}}
	for _, c := range []struct {
		name, nodeGroup string
		want            Cluster
		location, err   string
	}{
		{name: "a custom node resource group", nodeGroup: "ACME-PROD-NODES",
			want: Cluster{Subscription: sub, ResourceGroup: "acme-prod", Name: "prod", NodeResourceGroup: "acme-prod-nodes"}, location: "eastus"},
		{name: "the default node resource group, on the second page", nodeGroup: "MC_acme-shop_shop_westus2",
			want: Cluster{Subscription: sub, ResourceGroup: "acme-shop", Name: "shop", NodeResourceGroup: "MC_acme-shop_shop_westus2"}, location: "westus2"},
		{name: "a group no cluster keeps", nodeGroup: "acme-other", err: "0 AKS clusters"},
	} {
		got, location, err := FindByNodeGroup(context.Background(), arm, sub, c.nodeGroup)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want || location != c.location {
			t.Errorf("%s: got %+v, %q, %v, want %+v, %q", c.name, got, location, err, c.want, c.location)
		}
	}
	// a failed list is an error, not an empty answer
	if _, _, err := FindByNodeGroup(context.Background(), &fakeARM{}, sub, "acme-prod-nodes"); err == nil || !strings.Contains(err.Error(), "listing the AKS clusters") {
		t.Errorf("a failed list: got %v", err)
	}
}

// check that ReadCluster refuses a cluster that doesnt keep its nodes in the nodes' group, and reads one that does
func TestReadClusterNodeGroup(t *testing.T) {
	arm := fixture()
	ok := cluster
	ok.NodeResourceGroup = "mc_acme-prod_prod_eastus"
	if err := ReadCluster(context.Background(), arm, ok); err != nil {
		t.Errorf("the cluster's own node group: %v", err)
	}
	wrong := cluster
	wrong.NodeResourceGroup = "acme-prod-nodes"
	if err := ReadCluster(context.Background(), arm, wrong); err == nil || !strings.Contains(err.Error(), "but this cluster's nodes are in acme-prod-nodes") {
		t.Errorf("another cluster's node group: got %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
