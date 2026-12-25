// tests removing what Linkerd's proxy injection added to bare Pods, and that what someone sent stays

package normalize

import (
	"testing"
)

// linkerdPod gives back a Pod as Linkerd's proxy injector leaves it, with the given created-by value and managedFields json, empty for none
func linkerdPod(createdBy, managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop"` + managed + `,
	  "labels":{"app":"api","linkerd.io/control-plane-ns":"linkerd","linkerd.io/workload-ns":"shop","linkerd.io/proxy-deployment":"api"},
	  "annotations":{"linkerd.io/inject":"enabled","linkerd.io/created-by":"` + createdBy + `","linkerd.io/proxy-version":"edge-26.12.1",
	    "linkerd.io/trust-root-sha256":"0f2a","linkerd.io/identity-mode":"default"}},
	  "spec":{
	    "initContainers":[{"name":"linkerd-init","image":"cr.l5d.io/linkerd/proxy-init:v2.4.3"}],
	    "containers":[
	      {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1"},
	      {"name":"api","image":"ghcr.io/acme/shop-api:1.0"}],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"linkerd-proxy-init-xtables-lock","emptyDir":{}},
	      {"name":"linkerd-identity-end-entity","emptyDir":{"medium":"Memory"}},{"name":"linkerd-identity-token","projected":{}}]}}`
}

// check that what Linkerd's injector added to a bare Pod is removed, from files without managedFields, and the user's inject annotation stays
func TestLinkerdProxyRemoved(t *testing.T) {
	o := parse(t, linkerdPod("linkerd/proxy-injector edge-26.12.1", ""))
	got := run(t, o)
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"annotations":{"linkerd.io/inject":"enabled"},"labels":{"app":"api"},"name":"api","namespace":"shop"},` +
		`"spec":{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"api"}],"volumes":[{"emptyDir":{},"name":"data"}]}}`
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if a finding says what was left out
	if len(o.Findings) != 1 || o.Findings[0].Code != LinkerdProxyRemoved {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that the proxy as a native sidecar, among the init containers, is removed too
func TestLinkerdNativeSidecarRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"linkerd.io/created-by":"linkerd/proxy-injector edge-26.12.1"}},
	  "spec":{"initContainers":[{"name":"linkerd-network-validator","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1"},
	    {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1","restartPolicy":"Always"}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"}]}}`)
	got := run(t, o)
	// checking if both init containers went and the app stayed
	if len(items(got, "spec", "initContainers")) != 0 || len(items(got, "spec", "containers")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
}

// check that what a field manager owns stays, and that without the injector's own created-by annotation nothing is removed
func TestLinkerdProxyOwnedKept(t *testing.T) {
	// the user sent linkerd-proxy and the owner label, the injector added the rest
	owned := parse(t, linkerdPod("linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:linkerd.io/inject":{}},"f:labels":{"f:app":{},"f:linkerd.io/proxy-deployment":{}}},
	  "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{}},"k:{\"name\":\"linkerd-proxy\"}":{".":{},"f:name":{},"f:image":{}}}}}}]`))
	got := run(t, owned)
	// checking if the container the user sent stayed, while the injector's init container and volumes went
	if len(items(got, "spec", "containers")) != 2 || len(items(got, "spec", "initContainers")) != 0 || len(items(got, "spec", "volumes")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	// checking if the label the user sent stayed
	if l := owned.GetLabels(); len(l) != 2 || l["linkerd.io/proxy-deployment"] != "api" {
		t.Errorf("labels %v", l)
	}

	cases := map[string]*struct{ createdBy, managed string }{
		// someone applied the Pod with the created-by annotation already set, so its theirs
		"created-by owned": {"linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{"f:linkerd.io/created-by":{}}}}}]`},
		// linkerd inject from the CLI writes the proxy into the manifest the user then applies
		"injected by the CLI": {"linkerd/cli edge-26.12.1", ""},
		// an unreadable entry might own anything
		"unreadable entry": {"linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"x","operation":"Update","fieldsType":"FieldsV1","fieldsV1":{"not a path":{}}}]`},
	}
	for name, c := range cases {
		o := parse(t, linkerdPod(c.createdBy, c.managed))
		run(t, o)
		// checking if the containers stayed
		if n := len(items(o.Object, "spec", "containers")); n != 2 {
			t.Errorf("%s: %d containers left", name, n)
		}
	}

	// a container named linkerd-proxy in a Pod Linkerd never injected
	plain := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"proxy","namespace":"shop"},
	  "spec":{"containers":[{"name":"linkerd-proxy","image":"ghcr.io/acme/shop-proxy:1.0"}]}}`)
	run(t, plain)
	// checking if it stayed
	if c := items(plain.Object, "spec", "containers"); len(c) != 1 || c[0]["name"] != "linkerd-proxy" {
		t.Errorf("containers %v", c)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
