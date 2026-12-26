// tests that the Secrets workloads, Ingresses, Gateways, ServiceAccounts and custom resources name are found without reading a Secret

package inventory

import (
	"encoding/json"
	"testing"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// parse takes a manifest as JSON and gives back the object
func parse(t *testing.T, s string) *resource.Object {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return obj(m)
}

// check every kind of reference, merged by Secret with its keys and who names it
func TestSecretReferences(t *testing.T) {
	objs := []*resource.Object{
		parse(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"namespace":"shop","name":"web"},"spec":{"template":{"spec":{
			"imagePullSecrets":[{"name":"registry"}],
			"containers":[{"name":"web","env":[{"name":"PGPASSWORD","valueFrom":{"secretKeyRef":{"name":"db","key":"password"}}}],
				"envFrom":[{"secretRef":{"name":"app-env"}}]}],
			"volumes":[{"name":"certs","secret":{"secretName":"db","items":[{"key":"ca.crt","path":"ca.crt"}]}},
				{"name":"all","projected":{"sources":[{"secret":{"name":"bundle"}}]}}]}}}}`),
		parse(t, `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"namespace":"shop","name":"web"},"spec":{"tls":[{"hosts":["shop.acme.com"],"secretName":"shop-tls"}]}}`),
		parse(t, `{"apiVersion":"gateway.networking.k8s.io/v1","kind":"Gateway","metadata":{"namespace":"edge","name":"main"},"spec":{"listeners":[{"name":"https","tls":{"certificateRefs":[{"name":"shop-tls","namespace":"shop"},{"kind":"ConfigMap","name":"not-a-secret"}]}}]}}`),
		parse(t, `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"namespace":"shop","name":"web"},"secrets":[{"name":"web-token"}]}`),
		parse(t, `{"apiVersion":"source.toolkit.fluxcd.io/v1","kind":"GitRepository","metadata":{"namespace":"flux-system","name":"shop"},"spec":{"secretRef":{"name":"git-auth"}}}`),
		parse(t, `{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"shop","name":"db"},"data":{"secretName":"ignored"}}`),
		parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"shop","name":"x","annotations":{"secretName":"no"}},"status":{"secretName":"no"}}`),
	}
	got := map[string]string{}
	// writing each reference as one comparable line
	for _, r := range SecretReferences(objs) {
		b, _ := json.Marshal(map[string]any{"keys": r.Keys, "all": r.AllKeys, "by": r.ReferencedBy})
		got[r.Namespace+"/"+r.Name] = string(b)
	}
	want := map[string]string{
		"shop/db":              `{"all":false,"by":["apps/Deployment shop/web"],"keys":["ca.crt","password"]}`,
		"shop/registry":        `{"all":false,"by":["apps/Deployment shop/web"],"keys":[".dockerconfigjson"]}`,
		"shop/app-env":         `{"all":true,"by":["apps/Deployment shop/web"],"keys":null}`,
		"shop/bundle":          `{"all":true,"by":["apps/Deployment shop/web"],"keys":null}`,
		"shop/shop-tls":        `{"all":false,"by":["gateway.networking.k8s.io/Gateway edge/main","networking.k8s.io/Ingress shop/web"],"keys":["tls.crt","tls.key"]}`,
		"shop/web-token":       `{"all":true,"by":["ServiceAccount shop/web"],"keys":null}`,
		"flux-system/git-auth": `{"all":true,"by":["source.toolkit.fluxcd.io/GitRepository flux-system/shop"],"keys":null}`,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %s, want %s", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("found %d Secrets, want %d: %v", len(got), len(want), got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
