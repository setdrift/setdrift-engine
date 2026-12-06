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
	pages map[string]string
	fails map[string]error
	asked []string
}

func (f *fakeARM) Get(_ context.Context, path string, out any) error {
	f.asked = append(f.asked, path)
	u, err := url.Parse(path)
	if err != nil {
		return err
	}
	q := u.Query()
	if q.Get("api-version") == "" && !strings.Contains(path, "page=2") {
		return errors.New("no api-version in " + path)
	}
	q.Del("api-version")
	key := u.Path
	if len(q) > 0 {
		key += "?" + q.Encode()
	}
	if err := f.fails[key]; err != nil {
		return err
	}
	body, ok := f.pages[key]
	if !ok {
		return &Error{Status: 404, Code: "NotFound", Message: key}
	}
	return json.Unmarshal([]byte(body), out)
}

const (
	sub     = "00000000-0000-0000-0000-000000000000"
	issuer  = "https://eastus.oic.prod-aks.azure.com/tenant/issuer-id/"
	ordersC = "11111111-1111-1111-1111-111111111111"
	ordersP = "22222222-2222-2222-2222-222222222222"
)

var cluster = Cluster{Subscription: sub, ResourceGroup: "acme-prod", Name: "prod"}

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
	if inv.Location != "eastus" || inv.KubernetesVersion != "1.31.2" || inv.SkuTier != "Standard" || inv.OidcIssuer != issuer || !inv.WorkloadIdentity ||
		inv.NodeResourceGroup != "MC_acme-prod_prod_eastus" {
		t.Errorf("settings: %+v", inv)
	}
	if n := inv.Network; n.Plugin != "azure" || n.PluginMode != "overlay" || n.Policy != "cilium" || n.PodCidr != "10.244.0.0/16" || n.DnsServiceIp != "10.0.0.10" {
		t.Errorf("network: %+v", n)
	}
	if !slices.Equal(inv.Addons, []string{"azureKeyvaultSecretsProvider"}) {
		t.Errorf("addons: %v", inv.Addons)
	}
	if len(inv.NodePools) != 2 || inv.NodePools[0].Name != "system" || inv.NodePools[0].MinCount != 0 || inv.NodePools[1].MaxCount != 6 {
		t.Errorf("node pools: %+v", inv.NodePools)
	}
	if snap.Cluster.Platform != "aks" || snap.Cluster.ProviderId != cluster.Path() {
		t.Errorf("cluster: %+v", snap.Cluster)
	}
	if len(inv.ManagedIdentities) != 1 {
		t.Fatalf("identities: %+v", inv.ManagedIdentities)
	}
	mi := inv.ManagedIdentities[0]
	if mi.Name != "orders" || mi.ResourceGroup != "acme-identities" || !slices.Equal(mi.ServiceAccounts, []string{"shop/orders"}) {
		t.Errorf("identity: %+v", mi)
	}
	if len(mi.FederatedCredentials) != 1 || mi.FederatedCredentials[0].Subject != "system:serviceaccount:shop:orders" {
		t.Errorf("federated credentials: %+v", mi.FederatedCredentials)
	}
	if len(mi.RoleAssignments) != 1 || mi.RoleAssignments[0].Role != "Storage Blob Data Reader" || !strings.HasSuffix(mi.RoleAssignments[0].Scope, "/acmeorders") ||
		!slices.Equal(mi.RoleAssignments[0].DataActions, []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"}) {
		t.Errorf("role assignments: %+v", mi.RoleAssignments)
	}
	if len(inv.Errors) != 1 || !strings.Contains(inv.Errors[0], "44444444-4444-4444-4444-444444444444 (named by shop/ghost): not found") {
		t.Errorf("errors: %v", inv.Errors)
	}
	// the add-on's configuration is never read into the snapshot
	if b, _ := json.Marshal(inv); strings.Contains(string(b), "enableSecretRotation") {
		t.Error("add-on configuration kept")
	}
}

// check that a refused read is recorded and the rest still read, and that only the cluster read is terminal
func TestCollectFailures(t *testing.T) {
	arm := fixture()
	arm.fails = map[string]error{"/subscriptions/" + sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities": &Error{Status: 403, Code: "AuthorizationFailed", Message: "no"}}
	snap := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{serviceAccount("shop", "orders", ordersC)}}
	if err := Collect(context.Background(), arm, cluster, snap); err != nil {
		t.Fatal(err)
	}
	if e := snap.Inventory.Azure.Errors; len(e) != 1 || e[0] != "managed identities: AuthorizationFailed, no" {
		t.Errorf("errors: %v", e)
	}
	arm.fails = map[string]error{cluster.Path(): &Error{Status: 404, Code: "ResourceNotFound", Message: "no"}}
	if err := Collect(context.Background(), arm, cluster, &snapshotv1alpha1.Snapshot{}); err == nil || !strings.Contains(err.Error(), "reading AKS cluster prod") {
		t.Errorf("got %v, want the cluster read's error", err)
	}
}

// check that no ServiceAccount naming a client id means no identity reads at all
func TestNoIdentitiesNoReads(t *testing.T) {
	arm := fixture()
	if err := Collect(context.Background(), arm, cluster, &snapshotv1alpha1.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if len(arm.asked) != 1 {
		t.Errorf("asked %v, want the cluster only", arm.asked)
	}
}

// check that the HTTP client never sends a token outside ARM, a nextLink elsewhere is refused before any token is asked for
func TestTokenStaysWithARM(t *testing.T) {
	a := &httpARM{}
	if err := a.Get(context.Background(), "https://example.com/steal", nil); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("got %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
