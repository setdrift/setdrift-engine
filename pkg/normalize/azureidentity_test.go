// tests removing what the Azure Workload Identity webhook added to bare Pods, in both of its shapes, and that what someone sent stays

package normalize

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the client and tenant IDs of the shop's managed identity, made up for the tests
const (
	shopClientID = "11111111-2222-4333-8444-555555555555"
	shopTenantID = "00000000-0000-0000-0000-000000000000"
)

// azureSA gives back the api ServiceAccount with the client ID given as its annotation, none when its empty
func azureSA(clientID string) string {
	ann := ""
	// checking if a client ID is given, if so the annotation names it
	if clientID != "" {
		ann = `,"annotations":{"azure.workload.identity/client-id":"` + clientID + `"}`
	}
	return `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"api","namespace":"shop"` + ann + `}}`
}

// azureLabels is the managedFields of the Pod's labels as kubectl create sent them, the app's and the one the webhook selects on
const azureLabels = `{"f:labels":{"f:app":{},"f:azure.workload.identity/use":{}}}`

// azureShape is where one version of the webhook puts the token, the volume, its mount, and the token's path in the volume
type azureShape struct{ volume, mount, path string }

// legacyShape is the shape up to v1.5, what AKS runs
var legacyShape = azureShape{"azure-identity-token", "/var/run/secrets/azure/tokens", "azure-identity-token"}

// hashedShape gives back the shape from v1.6 for a Pod of that name
func hashedShape(name string) azureShape {
	h := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:30]
	return azureShape{"azure-workload-identity-reserved-" + h, "/var/run/secrets/azure/wi/" + h, "token/azure-identity-token"}
}

// azurePod gives back the api Pod as the webhook leaves it, with the managedFields json given, the shape, and the token's audience
func azurePod(mf string, s azureShape, audience string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop","labels":{"app":"api","azure.workload.identity/use":"true"}` + mf + `},
	  "spec":{"serviceAccountName":"api",
	    "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0",
	      "env":[{"name":"LOG_LEVEL","value":"info"},{"name":"AZURE_CLIENT_ID","value":"` + shopClientID + `"},
	        {"name":"AZURE_TENANT_ID","value":"` + shopTenantID + `"},
	        {"name":"AZURE_FEDERATED_TOKEN_FILE","value":"` + s.mount + "/" + s.path + `"},
	        {"name":"AZURE_AUTHORITY_HOST","value":"https://login.microsoftonline.com/"}],
	      "volumeMounts":[{"name":"data","mountPath":"/data"},
	        {"name":"` + s.volume + `","mountPath":"` + s.mount + `","readOnly":true}]}],
	    "volumes":[{"name":"data","emptyDir":{}},
	      {"name":"` + s.volume + `","projected":{"defaultMode":420,"sources":[{"serviceAccountToken":{"audience":"` + audience + `","expirationSeconds":3600,"path":"` + s.path + `"}}]}}]}}`
}

// check that what the webhook added is removed in both shapes, and only what kubectl create sent stays, label and all
func TestAzureIdentityRemoved(t *testing.T) {
	for name, s := range map[string]azureShape{"v1.5": legacyShape, "v1.6": hashedShape("api")} {
		o := runAll(t, azurePod(managed(azureLabels), s, azureAudience), azureSA(shopClientID))
		// checking if only what the Pod was sent with is left
		if got := jsonOf(o.Object["spec"]); got != sentSpec {
			t.Errorf("%s: got  %s\nwant %s", name, got, sentSpec)
		}
		// checking if the label the user sent stays
		if l := o.GetLabels(); l[azureUseLabel] != "true" {
			t.Errorf("%s: labels %v", name, l)
		}
		// checking if a finding says what was left out
		if c := codes(o); c != AzureIdentityRemoved || !strings.Contains(o.Findings[0].Message, "(4 env vars, 1 volume and their mounts)") {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}
}

// check that a ServiceAccount without a client ID gets no AZURE_CLIENT_ID from the webhook, so the rest still goes
func TestAzureIdentityNoClientID(t *testing.T) {
	pod := strings.Replace(azurePod(managed(azureLabels), legacyShape, azureAudience), `{"name":"AZURE_CLIENT_ID","value":"`+shopClientID+`"},`, "", 1)
	o := runAll(t, pod, azureSA(""))
	// checking if only what the Pod was sent with is left
	if got := jsonOf(o.Object["spec"]); got != sentSpec {
		t.Errorf("got  %s\nwant %s", got, sentSpec)
	}
}

// check that the injection stays without the evidence
func TestAzureIdentityKept(t *testing.T) {
	pod := azurePod(managed(azureLabels), legacyShape, azureAudience)
	// AZURE_CLIENT_ID set by hand, so the webhook didnt add it and the container keeps its whole set
	byHand := strings.Replace(managed(azureLabels), `"f:env":{`, `"f:env":{"k:{\"name\":\"AZURE_CLIENT_ID\"}":{".":{},"f:name":{},"f:value":{}},`, 1)
	cases := map[string][]string{
		// from files without managedFields theres no telling the user didnt set it all by hand
		"no managedFields": {azurePod("", legacyShape, azureAudience), azureSA(shopClientID)},
		// the ServiceAccount isnt in the export, so the client ID cant be checked
		"no ServiceAccount": {pod},
		// the ServiceAccount names another identity than the env var
		"other client ID": {pod, azureSA("99999999-2222-4333-8444-555555555555")},
		// the Pod isnt labeled, so the webhook didnt run on it
		"no label": {strings.Replace(pod, `,"azure.workload.identity/use":"true"`, "", 1), azureSA(shopClientID)},
		// a custom token endpoint's audience, its other env vars arent handled
		"other audience": {azurePod(managed(azureLabels), legacyShape, "api://AKSIdentityBinding"), azureSA(shopClientID)},
		// a v1.6 volume named after another Pod
		"other hash":  {azurePod(managed(azureLabels), hashedShape("web"), azureAudience), azureSA(shopClientID)},
		"set by hand": {strings.Replace(pod, managed(azureLabels), byHand, 1), azureSA(shopClientID)},
	}
	for name, docs := range cases {
		o := runAll(t, docs...)
		// checking if the env, mounts and volumes are all still there
		if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 5 || len(items(c, "volumeMounts")) != 2 || len(items(o.Object, "spec", "volumes")) != 2 {
			t.Errorf("%s: spec %s", name, jsonOf(o.Object["spec"]))
		}
		// checking if theres no finding
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}
}

// check that the volume stays while a container the user sent still mounts it, and a container the webhook skipped keeps its own env
func TestAzureVolumeKeptWhileMounted(t *testing.T) {
	pod := strings.Replace(azurePod(managed(azureLabels), legacyShape, azureAudience), `"containers":[`, `"initContainers":[{"name":"migrate","image":"ghcr.io/acme/shop-migrate:1.0",`+
		`"volumeMounts":[{"name":"azure-identity-token","mountPath":"/token"}]}],"containers":[`, 1)
	// the init container and its mount are the user's
	mf := strings.Replace(managed(azureLabels), `"f:containers":`, `"f:initContainers":{"k:{\"name\":\"migrate\"}":{".":{},"f:name":{},"f:image":{},"f:volumeMounts":{"k:{\"mountPath\":\"/token\"}":{".":{},"f:name":{},"f:mountPath":{}}}}},"f:containers":`, 1)
	o := runAll(t, strings.Replace(pod, managed(azureLabels), mf, 1), azureSA(shopClientID))
	// checking if the app container lost the injection but the volume stayed for the init container's mount
	if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 1 || len(items(o.Object, "spec", "volumes")) != 2 || len(items(o.Object, "spec", "initContainers")) != 1 {
		t.Errorf("spec %s", jsonOf(o.Object["spec"]))
	}
	// checking if the finding counts the env vars and no volume
	if c := codes(o); c != AzureIdentityRemoved || !strings.Contains(o.Findings[0].Message, "(4 env vars, 0 volumes and their mounts)") {
		t.Errorf("findings %v", o.Findings)
	}
}

// proxyContainers are the proxy init container and the proxy as a native sidecar, as the webhook adds them, the sidecar with the env vars and mount too
const proxyContainers = `"initContainers":[{"name":"azwi-proxy-init","image":"mcr.microsoft.com/oss/azure/workload-identity/proxy-init:v1.5.1","env":[{"name":"PROXY_PORT","value":"8000"}]},
	  {"name":"azwi-proxy","image":"mcr.microsoft.com/oss/azure/workload-identity/proxy:v1.5.1","restartPolicy":"Always","args":["--proxy-port=8000","--log-level=info"],
	    "env":[{"name":"AZURE_CLIENT_ID","value":"` + shopClientID + `"},{"name":"AZURE_TENANT_ID","value":"` + shopTenantID + `"},
	      {"name":"AZURE_FEDERATED_TOKEN_FILE","value":"/var/run/secrets/azure/tokens/azure-identity-token"},{"name":"AZURE_AUTHORITY_HOST","value":"https://login.microsoftonline.com/"}],
	    "volumeMounts":[{"name":"azure-identity-token","mountPath":"/var/run/secrets/azure/tokens","readOnly":true}]}],"containers":[`

// check that the proxy containers go when the Pod asked for them and no one sent them, and stay when their image isnt the proxy's
func TestAzureProxyRemoved(t *testing.T) {
	pod := strings.Replace(azurePod(managed(`{"f:annotations":{"f:azure.workload.identity/inject-proxy-sidecar":{}},"f:labels":{"f:app":{},"f:azure.workload.identity/use":{}}}`), legacyShape, azureAudience),
		`"labels":`, `"annotations":{"azure.workload.identity/inject-proxy-sidecar":"true"},"labels":`, 1)
	pod = strings.Replace(pod, `"containers":[`, proxyContainers, 1)
	o := runAll(t, pod, azureSA(shopClientID))
	// checking if only what the Pod was sent with is left
	if got := jsonOf(o.Object["spec"]); got != sentSpec {
		t.Errorf("got  %s\nwant %s", got, sentSpec)
	}
	// checking if the finding names the proxy containers
	if c := codes(o); c != AzureIdentityRemoved || !strings.Contains(o.Findings[0].Message, "2 proxy containers") {
		t.Errorf("findings %v", o.Findings)
	}

	// the same Pod with the proxy init container running another image
	o = runAll(t, strings.Replace(pod, "workload-identity/proxy-init:", "acme/init:", 1), azureSA(shopClientID))
	// checking if the init container stayed and the proxy went
	if ic := items(o.Object, "spec", "initContainers"); len(ic) != 1 || ic[0]["name"] != azureProxyInit {
		t.Errorf("init containers %s", jsonOf(ic))
	}
}

// check that the repository of an image is found whatever its registry, tag or digest
func TestImageRepo(t *testing.T) {
	cases := map[string]string{
		"mcr.microsoft.com/oss/azure/workload-identity/proxy:v1.5.1": "proxy",
		"registry.acme.example:5000/proxy-init@sha256:0123":          "proxy-init",
		"proxy": "proxy",
		"mcr.microsoft.com/oss/v2/azure/workload-identity/proxy-init": "proxy-init",
	}
	for image, want := range cases {
		// checking if the repository is the one wanted
		if got := imageRepo(image); got != want {
			t.Errorf("%s: got %s, want %s", image, got, want)
		}
	}
}

// shopDeployment gives back the web Deployment with the inject-proxy-sidecar annotation set to v on its Pod template, none when v is empty, and the use label when use is true
func shopDeployment(v string, use bool) string {
	ann, label := "", ""
	// checking if a value is given, if so the template has the annotation
	if v != "" {
		ann = `,"annotations":{"azure.workload.identity/inject-proxy-sidecar":` + v + `}`
	}
	// checking if the use label is wanted, if so the template has it
	if use {
		label = `,"azure.workload.identity/use":"true"`
	}
	return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop"},
	  "spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"` + label + `}` + ann + `},
	    "spec":{"containers":[{"name":"web","image":"ghcr.io/acme/shop-web:1.0"}]}}}}`
}

// proxyFinding gives back the object's AZURE_PROXY_SIDECAR_ON finding, nil when it has none
func proxyFinding(o *resource.Object) *snapshotv1alpha1.Finding {
	i := slices.IndexFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.Code == AzureProxyOn })
	if i < 0 {
		return nil
	}
	return o.Findings[i]
}

// check that an inject-proxy-sidecar value that reads as off gets a warning saying the proxy is on, and one that reads as on, or no key, gets none
func TestAzureProxyOn(t *testing.T) {
	for v, want := range map[string]bool{`"false"`: true, `"False"`: true, `"0"`: true, `"no"`: true, `"OFF"`: true, `"Disabled"`: true, `""`: true,
		`"true"`: false, `"True"`: false, `"on"`: false, `"yes"`: false, `"enabled"`: false, "": false} {
		f := proxyFinding(runAll(t, shopDeployment(v, true)))
		// checking if the warning is there only when the value reads as off
		if (f != nil) != want {
			t.Errorf("%s: finding %v", v, f)
			continue
		}
		// checking if the warning says any value turns the proxy on and to delete the key
		if want && (!strings.Contains(f.Message, "checks only that the key is there, so any value turns on the proxy sidecar.") || !strings.Contains(f.Message, "Delete the key to keep the proxy off.")) {
			t.Errorf("%s: message %q", v, f.Message)
		}
	}
}

// check that a Pod template without the use label gets no warning, the webhook never sees it
func TestAzureProxyOnNoLabel(t *testing.T) {
	if f := proxyFinding(runAll(t, shopDeployment(`"false"`, false))); f != nil {
		t.Errorf("finding %v", f)
	}
}

// check that a CronJob's job template gets the warning too
func TestAzureProxyOnCronJob(t *testing.T) {
	o := runAll(t, `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"report","namespace":"shop"},
	  "spec":{"schedule":"0 * * * *","jobTemplate":{"spec":{"template":{"metadata":{"labels":{"azure.workload.identity/use":"true"},"annotations":{"azure.workload.identity/inject-proxy-sidecar":"false"}},
	    "spec":{"restartPolicy":"Never","containers":[{"name":"report","image":"ghcr.io/acme/shop-report:1.0"}]}}}}}}`)
	if proxyFinding(o) == nil {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that a bare Pod with the annotation set to "false" still has what the webhook added removed, and gets the warning too
func TestAzureProxyOnPod(t *testing.T) {
	o := runAll(t, strings.Replace(azurePod(managed(azureLabels), legacyShape, azureAudience),
		`"labels":`, `"annotations":{"azure.workload.identity/inject-proxy-sidecar":"false"},"labels":`, 1), azureSA(shopClientID))
	// checking if the warning is there, after the removal's finding
	if c := codes(o); c != AzureIdentityRemoved+","+AzureProxyOn {
		t.Errorf("codes %s", c)
	}
}

// runOn takes one object as JSON and the source's distribution, runs Process with the platform classified as it, and gives back the object
func runOn(t *testing.T, d platform.Distribution, doc string) *resource.Object {
	t.Helper()
	o := parse(t, doc)
	plat := &platform.Stage{Result: &platform.Classification{Distribution: d, Confidence: platform.HighConfidence}}
	// invoking Process on the object, its defined in normalize.go
	if _, _, err := (Normalizer{Platform: plat}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	return o
}

// onNodeNetwork takes a Pod template's JSON and gives back the same with hostNetwork set to true
func onNodeNetwork(doc string) string {
	return strings.Replace(doc, `"spec":{"containers":`, `"spec":{"hostNetwork":true,"containers":`, 1)
}

// check that on AKS a Pod template on the node's network asking for the proxy gets the rejected finding, with any value of the key, and no proxy-on warning
func TestAzureProxyRejected(t *testing.T) {
	for _, v := range []string{`"true"`, `"false"`, `""`} {
		o := runOn(t, platform.AKS, onNodeNetwork(shopDeployment(v, true)))
		// checking if the only finding is the rejected one
		if c := codes(o); c != AzureProxyRejected {
			t.Errorf("%s: codes %s", v, c)
			continue
		}
		// checking if the finding says the webhook refuses it and what to change
		if m := o.Findings[0].Message; !strings.Contains(m, "webhook refuses to create it.") || !strings.Contains(m, "Delete the key, or set hostNetwork to false.") {
			t.Errorf("%s: message %q", v, m)
		}
	}
}

// check that the rejected finding needs AKS, the use label, the key and hostNetwork, any one missing and theres none
func TestAzureProxyRejectedNot(t *testing.T) {
	for name, tc := range map[string]struct {
		d   platform.Distribution
		doc string
	}{
		"eks":         {platform.EKS, onNodeNetwork(shopDeployment(`"true"`, true))},
		"no label":    {platform.AKS, onNodeNetwork(shopDeployment(`"true"`, false))},
		"no key":      {platform.AKS, onNodeNetwork(shopDeployment("", true))},
		"pod network": {platform.AKS, shopDeployment(`"true"`, true)},
	} {
		// checking if the object has no rejected finding
		if c := codes(runOn(t, tc.d, tc.doc)); strings.Contains(c, AzureProxyRejected) {
			t.Errorf("%s: codes %s", name, c)
		}
	}
}

// check that on AKS a bare Pod, a CronJob's job template and a ReplicationController's template on the node's network get the rejected finding too
func TestAzureProxyRejectedKinds(t *testing.T) {
	for name, doc := range map[string]string{
		"pod": `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"web","namespace":"shop","labels":{"azure.workload.identity/use":"true"},"annotations":{"azure.workload.identity/inject-proxy-sidecar":"true"}},
		  "spec":{"containers":[{"name":"web","image":"ghcr.io/acme/shop-web:1.0"}]}}`,
		"cronjob": `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"report","namespace":"shop"},
		  "spec":{"schedule":"0 * * * *","jobTemplate":{"spec":{"template":{"metadata":{"labels":{"azure.workload.identity/use":"true"},"annotations":{"azure.workload.identity/inject-proxy-sidecar":"true"}},
		    "spec":{"containers":[{"name":"report","image":"ghcr.io/acme/shop-report:1.0"}],"restartPolicy":"Never"}}}}}}`,
		"replicationcontroller": `{"apiVersion":"v1","kind":"ReplicationController","metadata":{"name":"web","namespace":"shop"},
		  "spec":{"replicas":1,"selector":{"app":"web"},"template":{"metadata":{"labels":{"app":"web","azure.workload.identity/use":"true"},"annotations":{"azure.workload.identity/inject-proxy-sidecar":"true"}},
		    "spec":{"containers":[{"name":"web","image":"ghcr.io/acme/shop-web:1.0"}]}}}}`,
	} {
		// checking if the object has the rejected finding
		if c := codes(runOn(t, platform.AKS, onNodeNetwork(doc))); c != AzureProxyRejected {
			t.Errorf("%s: codes %s", name, c)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
