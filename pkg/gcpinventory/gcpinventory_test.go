// tests Collect against a fake of Google's APIs, so they run without Google Cloud

package gcpinventory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeAPI answers from a map of URL to JSON, and records what it was asked
type fakeAPI struct {
	pages map[string]string
	fails map[string]error
	asked []string
}

func (f *fakeAPI) Get(_ context.Context, u string, out any) error {
	return f.answer("GET "+u, out)
}

func (f *fakeAPI) Post(_ context.Context, u string, _, out any) error {
	return f.answer("POST "+u, out)
}

func (f *fakeAPI) answer(key string, out any) error {
	f.asked = append(f.asked, key)
	if err := f.fails[key]; err != nil {
		return err
	}
	body, ok := f.pages[key]
	if !ok {
		return &Error{Code: 404, Status: "NOT_FOUND", Message: key}
	}
	return json.Unmarshal([]byte(body), out)
}

const (
	pool   = "example-project.svc.id.goog"
	orders = "orders@example-project.iam.gserviceaccount.com"
)

var cluster = Cluster{Project: "example-project", Location: "us-central1", Name: "prod"}

func fixture() *fakeAPI {
	return &fakeAPI{pages: map[string]string{
		"GET " + cluster.URL(): `{"location":"us-central1","currentMasterVersion":"1.31.4-gke.1000","network":"acme-vpc","subnetwork":"acme-prod",
			"releaseChannel":{"channel":"REGULAR"},"workloadIdentityConfig":{"workloadPool":"` + pool + `"},
			"networkConfig":{"datapathProvider":"ADVANCED_DATAPATH"},"networkPolicy":{},
			"ipAllocationPolicy":{"clusterIpv4CidrBlock":"10.4.0.0/14","servicesIpv4CidrBlock":"10.8.0.0/20"},
			"privateClusterConfig":{"enablePrivateNodes":true},
			"addonsConfig":{"httpLoadBalancing":{},"horizontalPodAutoscaling":{"disabled":true},"gcsFuseCsiDriverConfig":{"enabled":true},"gcpFilestoreCsiDriverConfig":{}},
			"nodePools":[{"name":"web","config":{"machineType":"e2-standard-4","spot":true},"initialNodeCount":1,"autoscaling":{"enabled":true,"minNodeCount":1,"maxNodeCount":5},"locations":["us-central1-a","us-central1-b"]},
				{"name":"default-pool","config":{"machineType":"e2-standard-2"},"initialNodeCount":2,"autoscaling":{"minNodeCount":9}}]}`,
		"POST https://iam.googleapis.com/v1/projects/-/serviceAccounts/" + orders + ":getIamPolicy": `{"bindings":[
			{"role":"roles/iam.workloadIdentityUser","members":["serviceAccount:` + pool + `[shop/orders]","serviceAccount:other-project.svc.id.goog[shop/orders]"]},
			{"role":"roles/iam.serviceAccountTokenCreator","members":["user:someone@example.com"]}]}`,
		"POST https://cloudresourcemanager.googleapis.com/v1/projects/example-project:getIamPolicy": `{"bindings":[
			{"role":"roles/storage.objectViewer","members":["serviceAccount:` + orders + `","serviceAccount:other@example-project.iam.gserviceaccount.com"]},
			{"role":"roles/pubsub.publisher","members":["principal://iam.googleapis.com/projects/0/locations/global/workloadIdentityPools/` + pool + `/subject/ns/shop/sa/cart"]},
			{"role":"roles/logging.logWriter","members":["principalSet://iam.googleapis.com/projects/0/locations/global/workloadIdentityPools/` + pool + `/namespace/shop"]},
			{"role":"roles/secretmanager.secretAccessor","members":["serviceAccount:` + orders + `"],"condition":{"title":"db only"}}]}`,
		"GET https://iam.googleapis.com/v1/roles/storage.objectViewer":         `{"name":"roles/storage.objectViewer","includedPermissions":["storage.objects.list","storage.objects.get"]}`,
		"GET https://iam.googleapis.com/v1/roles/secretmanager.secretAccessor": `{"includedPermissions":["secretmanager.versions.access"]}`,
		"GET https://iam.googleapis.com/v1/roles/pubsub.publisher":             `{"includedPermissions":["pubsub.topics.publish"]}`,
		"GET https://iam.googleapis.com/v1/roles/logging.logWriter":            `{"includedPermissions":["logging.logEntries.create"]}`,
	}}
}

func snapshot() *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
				ManifestJson: `{"metadata":{"name":"orders","namespace":"shop","annotations":{"iam.gke.io/gcp-service-account":"` + orders + `"}}}`},
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "cart", ManifestJson: `{"metadata":{"name":"cart","namespace":"shop"}}`},
		},
	}
}

// check that Collect reads the cluster's settings, the named account with who may act as it and its roles, and the pool's direct grants
func TestCollect(t *testing.T) {
	snap := snapshot()
	if err := Collect(context.Background(), fixture(), cluster, snap); err != nil {
		t.Fatal(err)
	}
	g := snap.Inventory.Gcp
	if snap.Cluster.Platform != "gke" || g.KubernetesVersion != "1.31.4-gke.1000" || g.ReleaseChannel != "REGULAR" || g.WorkloadPool != pool {
		t.Errorf("settings: %+v", g)
	}
	if n := g.Network; n.DatapathProvider != "ADVANCED_DATAPATH" || n.NetworkPolicy != "" || n.PodCidr != "10.4.0.0/14" || !n.PrivateNodes {
		t.Errorf("network: %+v", n)
	}
	if want := []string{"gcsFuseCsiDriverConfig", "httpLoadBalancing"}; !slices.Equal(g.Addons, want) {
		t.Errorf("add-ons %v, want %v", g.Addons, want)
	}
	if len(g.NodePools) != 2 || g.NodePools[0].Name != "default-pool" || g.NodePools[0].MaxCount != 0 || !g.NodePools[1].Spot || g.NodePools[1].MaxCount != 5 {
		t.Errorf("node pools: %+v", g.NodePools)
	}
	if len(g.GoogleServiceAccounts) != 1 {
		t.Fatalf("accounts: %+v", g.GoogleServiceAccounts)
	}
	ga := g.GoogleServiceAccounts[0]
	if !slices.Equal(ga.ServiceAccounts, []string{"shop/orders"}) || !slices.Equal(ga.WorkloadIdentityUsers, []string{"shop/orders"}) {
		t.Errorf("account users: %+v", ga)
	}
	if want := []string{"roles/secretmanager.secretAccessor (when db only)", "roles/storage.objectViewer"}; !slices.Equal(ga.ProjectRoles, want) {
		t.Errorf("project roles %v, want %v", ga.ProjectRoles, want)
	}
	var grants []string
	for _, d := range g.DirectGrants {
		grants = append(grants, d.ServiceAccount+" "+d.Role)
	}
	if want := []string{"shop/* roles/logging.logWriter", "shop/cart roles/pubsub.publisher"}; !slices.Equal(grants, want) {
		t.Errorf("direct grants %v, want %v", grants, want)
	}
	if len(g.Errors) != 0 {
		t.Errorf("errors: %v", g.Errors)
	}
	var roles []string
	for _, r := range g.Roles {
		roles = append(roles, r.Name+" "+strings.Join(r.Permissions, ","))
	}
	if want := []string{"roles/logging.logWriter logging.logEntries.create", "roles/pubsub.publisher pubsub.topics.publish",
		"roles/secretmanager.secretAccessor secretmanager.versions.access", "roles/storage.objectViewer storage.objects.get,storage.objects.list"}; !slices.Equal(roles, want) {
		t.Errorf("roles %v, want %v", roles, want)
	}
}

// check that an add-on's configuration never reaches the snapshot, only the add-on's name, even when the configuration holds a secret value
func TestAddonConfigDropped(t *testing.T) {
	f := fixture()
	key := "GET " + cluster.URL()
	// a configuration value standing in for a secret, unique so a leak is traceable
	f.pages[key] = strings.Replace(f.pages[key], `"gcsFuseCsiDriverConfig":{"enabled":true}`, `"gcsFuseCsiDriverConfig":{"enabled":true,"token":"VALgkeAddon4c19"}`, 1)
	// checking if the value was planted, if not the fixture changed and this test checks nothing
	if !strings.Contains(f.pages[key], "VALgkeAddon4c19") {
		t.Fatal("the fixture no longer has the add-on this test plants a value in")
	}
	snap := snapshot()
	if err := Collect(context.Background(), f, cluster, snap); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "VALgkeAddon4c19") {
		t.Error("add-on configuration value kept in the snapshot")
	}
	if !slices.Contains(snap.Inventory.Gcp.Addons, "gcsFuseCsiDriverConfig") {
		t.Errorf("add-ons %v, want gcsFuseCsiDriverConfig still listed", snap.Inventory.Gcp.Addons)
	}
}

// check that private nodes are read from networkConfig.defaultEnablePrivateNodes first, and from the deprecated privateClusterConfig only when its unset
func TestPrivateNodesField(t *testing.T) {
	for _, c := range []struct {
		name, network, private string
		want                   bool
	}{
		{"current field only", `"defaultEnablePrivateNodes":true`, `{}`, true},
		{"current field wins", `"defaultEnablePrivateNodes":false`, `{"enablePrivateNodes":true}`, false},
		{"deprecated field only", ``, `{"enablePrivateNodes":true}`, true},
		{"neither", ``, `{}`, false},
	} {
		f := fixture()
		key := "GET " + cluster.URL()
		network := `"datapathProvider":"ADVANCED_DATAPATH"`
		if c.network != "" {
			network += "," + c.network
		}
		page := strings.Replace(f.pages[key], `"networkConfig":{"datapathProvider":"ADVANCED_DATAPATH"}`, `"networkConfig":{`+network+`}`, 1)
		page = strings.Replace(page, `"privateClusterConfig":{"enablePrivateNodes":true}`, `"privateClusterConfig":`+c.private, 1)
		// checking if both fields were replaced, if not the fixture changed under this test
		if !strings.Contains(page, `"networkConfig":{`+network+`}`) || !strings.Contains(page, `"privateClusterConfig":`+c.private) {
			t.Fatal("the fixture no longer has the network fields this test replaces")
		}
		f.pages[key] = page
		snap := snapshot()
		if err := Collect(context.Background(), f, cluster, snap); err != nil {
			t.Fatal(err)
		}
		if got := snap.Inventory.Gcp.Network.PrivateNodes; got != c.want {
			t.Errorf("%s: private nodes %v, want %v", c.name, got, c.want)
		}
	}
}

// check that a refused read is recorded and the rest still run, and that only the cluster's own read stops the export
func TestCollectPartial(t *testing.T) {
	f := fixture()
	f.fails = map[string]error{"POST https://iam.googleapis.com/v1/projects/-/serviceAccounts/" + orders + ":getIamPolicy": &Error{Code: 403, Status: "PERMISSION_DENIED", Message: "no"}}
	snap := snapshot()
	if err := Collect(context.Background(), f, cluster, snap); err != nil {
		t.Fatal(err)
	}
	g := snap.Inventory.Gcp
	if len(g.Errors) != 1 || !strings.Contains(g.Errors[0], "IAM policy of "+orders+": Google Cloud returned HTTP 403 PERMISSION_DENIED") {
		t.Errorf("errors: %v", g.Errors)
	}
	if len(g.GoogleServiceAccounts[0].ProjectRoles) != 2 {
		t.Errorf("the project's policy wasn't read after the refusal: %+v", g.GoogleServiceAccounts[0])
	}
	f.fails = map[string]error{"GET " + cluster.URL(): &Error{Code: 403, Status: "PERMISSION_DENIED", Message: "no"}}
	if err := Collect(context.Background(), f, cluster, snapshot()); err == nil || !strings.Contains(err.Error(), "reading GKE cluster prod") {
		t.Errorf("a refused cluster read gave %v", err)
	}
}

// check that a cluster without a pool or named accounts makes no IAM read
func TestCollectNoIdentities(t *testing.T) {
	f := &fakeAPI{pages: map[string]string{"GET " + cluster.URL(): `{"location":"us-central1"}`}}
	snap := &snapshotv1alpha1.Snapshot{}
	if err := Collect(context.Background(), f, cluster, snap); err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 1 {
		t.Errorf("asked %v, want only the cluster", f.asked)
	}
}

// check that the HTTP client sends its token only to the APIs Collect reads
func TestRefusesOtherHosts(t *testing.T) {
	api := NewAPI(nil)
	for _, u := range []string{"https://example.com/x", "http://container.googleapis.com/v1/x", "https://container.googleapis.com.example.com/x"} {
		if err := api.Get(context.Background(), u, &struct{}{}); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%s gave %v, want a refusal", u, err)
		}
	}
}

// check that the HttpLoadBalancing add-on is on when the API leaves it out or leaves out its disabled field, and off only when disabled is true
// https://cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress read 2026-12-29, "This add-on is enabled by default"
func TestHTTPLoadBalancingDefault(t *testing.T) {
	for name, tc := range map[string]struct {
		config map[string]map[string]any
		on     bool
	}{
		"left out":          {map[string]map[string]any{}, true},
		"no disabled field": {map[string]map[string]any{"httpLoadBalancing": {}}, true},
		"disabled false":    {map[string]map[string]any{"httpLoadBalancing": {"disabled": false}}, true},
		"disabled true":     {map[string]map[string]any{"httpLoadBalancing": {"disabled": true}}, false},
	} {
		inv := &snapshotv1alpha1.GcpInventory{}
		settings(inv, &gkeCluster{AddonsConfig: tc.config})
		if on := slices.Contains(inv.Addons, "httpLoadBalancing"); on != tc.on {
			t.Errorf("%s: add-ons %v, want httpLoadBalancing on %v", name, inv.Addons, tc.on)
		}
	}
}

// check that an account in another project than the cluster's is read like any other, through projects/-, as export --cloud did before the cloud read
// and that only a policy that was read marks the account read, so RESTORE.md never takes a failed read for "none may act as it"
func TestAccountInOtherProjectRead(t *testing.T) {
	const outside = "billing@my-project.iam.gserviceaccount.com"
	f := fixture()
	f.pages["POST https://iam.googleapis.com/v1/projects/-/serviceAccounts/"+outside+":getIamPolicy"] = `{"bindings":[
		{"role":"roles/iam.workloadIdentityUser","members":["serviceAccount:` + pool + `[shop/billing]"]}]}`
	snap := snapshot()
	snap.Resources = append(snap.Resources, &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "billing",
		ManifestJson: `{"metadata":{"name":"billing","namespace":"shop","annotations":{"iam.gke.io/gcp-service-account":"` + outside + `"}}}`})
	if err := Collect(context.Background(), f, cluster, snap); err != nil {
		t.Fatal(err)
	}
	g := snap.Inventory.Gcp
	if len(g.Errors) != 0 {
		t.Errorf("errors: %v", g.Errors)
	}
	for _, ga := range g.GoogleServiceAccounts {
		if !ga.PolicyRead {
			t.Errorf("%s: policy not marked read", ga.Email)
		}
		if ga.Email == outside && !slices.Equal(ga.WorkloadIdentityUsers, []string{"shop/billing"}) {
			t.Errorf("%s: users %v, want shop/billing", outside, ga.WorkloadIdentityUsers)
		}
	}
	// refusing the outside account's policy, it stays listed and isn't marked read
	f.fails = map[string]error{"POST https://iam.googleapis.com/v1/projects/-/serviceAccounts/" + outside + ":getIamPolicy": &Error{Code: 403, Status: "PERMISSION_DENIED", Message: "no"}}
	snap = snapshot()
	snap.Resources = append(snap.Resources, &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "billing",
		ManifestJson: `{"metadata":{"name":"billing","namespace":"shop","annotations":{"iam.gke.io/gcp-service-account":"` + outside + `"}}}`})
	if err := Collect(context.Background(), f, cluster, snap); err != nil {
		t.Fatal(err)
	}
	for _, ga := range snap.Inventory.Gcp.GoogleServiceAccounts {
		if (ga.Email == outside) == ga.PolicyRead {
			t.Errorf("%s: policy read %v", ga.Email, ga.PolicyRead)
		}
	}
}

// roundTrip answers each request in turn from the statuses given, and counts them
type roundTrip struct {
	statuses []int
	n        int
}

// RoundTrip answers with the next status
func (r *roundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	s := r.statuses[r.n]
	r.n++
	h := http.Header{"Retry-After": {"0"}}
	return &http.Response{StatusCode: s, Header: h, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

// check that a throttled call is sent again, and a refused one isn't
func TestRetryThrottled(t *testing.T) {
	for _, c := range []struct {
		statuses []int
		tries    int
		ok       bool
	}{{[]int{429, 200}, 2, true}, {[]int{503, 503, 200}, 3, true}, {[]int{403, 200}, 1, false}} {
		rt := &roundTrip{statuses: c.statuses}
		api := &httpAPI{ts: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "x"}), client: &http.Client{Transport: rt}}
		err := api.Get(context.Background(), cluster.URL(), &struct{}{})
		if rt.n != c.tries || (err == nil) != c.ok {
			t.Errorf("%v: %d tries, %v", c.statuses, rt.n, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
