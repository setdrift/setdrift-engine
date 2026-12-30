// tests that the Secrets workloads, Ingresses, Gateways, ServiceAccounts and custom resources name are found without reading a Secret

package inventory

import (
	"encoding/json"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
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

// check the Secrets a controller writes say which one, with the keys it writes, and arent also listed as Secrets a person makes
// a cert-manager Certificate's secretName, an ExternalSecret's target, its own name without one, and a SecretProviderClass's secretObjects
func TestSecretReferencesFilledBy(t *testing.T) {
	objs := []*resource.Object{
		parse(t, `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"namespace":"shop","name":"web"},"spec":{"secretName":"web-tls","keystores":{"jks":{"passwordSecretRef":{"name":"jks-pass","key":"password"}}}}}`),
		parse(t, `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"namespace":"shop","name":"db"},"spec":{"target":{"name":"db-creds"},"data":[{"secretKey":"password","remoteRef":{"key":"shop/db"}}]}}`),
		parse(t, `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"namespace":"shop","name":"api"},"spec":{"dataFrom":[{"extract":{"key":"shop/api"}}]}}`),
		parse(t, `{"apiVersion":"secrets-store.csi.x-k8s.io/v1","kind":"SecretProviderClass","metadata":{"namespace":"shop","name":"vault"},"spec":{"secretObjects":[{"secretName":"synced","type":"Opaque","data":[{"objectName":"pw","key":"pw"}]}]}}`),
	}
	got := map[string]string{}
	for _, r := range SecretReferences(objs) {
		b, _ := json.Marshal(map[string]any{"keys": r.Keys, "all": r.AllKeys, "by": r.FilledBy})
		got[r.Namespace+"/"+r.Name] = string(b)
	}
	want := map[string]string{
		"shop/web-tls":  `{"all":false,"by":"cert-manager","keys":["ca.crt","tls.crt","tls.key"]}`,
		"shop/jks-pass": `{"all":false,"by":"","keys":["password"]}`,
		"shop/db-creds": `{"all":false,"by":"External Secrets Operator","keys":["password"]}`,
		"shop/api":      `{"all":true,"by":"External Secrets Operator","keys":null}`,
		"shop/synced":   `{"all":false,"by":"Secrets Store CSI Driver","keys":["pw"]}`,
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

// check a StorageClass's CSI parameters and ingress-nginx's auth annotations name their Secrets, a templated one is skipped
func TestSecretReferencesParametersAndAnnotations(t *testing.T) {
	objs := []*resource.Object{
		parse(t, `{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"name":"fast"},"provisioner":"csi.acme.io","parameters":{
			"csi.storage.k8s.io/provisioner-secret-name":"csi-prov","csi.storage.k8s.io/provisioner-secret-namespace":"storage",
			"csi.storage.k8s.io/node-stage-secret-name":"${pvc.name}","csi.storage.k8s.io/node-stage-secret-namespace":"storage",
			"csi.storage.k8s.io/controller-expand-secret-name":"no-namespace","type":"ssd"}}`),
		parse(t, `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"namespace":"shop","name":"admin","annotations":{
			"nginx.ingress.kubernetes.io/auth-secret":"basic-auth","nginx.ingress.kubernetes.io/auth-tls-secret":"edge/client-ca"}},"spec":{}}`),
		parse(t, `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"namespace":"shop","name":"ops","annotations":{
			"nginx.ingress.kubernetes.io/auth-secret":"ops/users","nginx.ingress.kubernetes.io/auth-secret-type":"auth-map"}},"spec":{}}`),
	}
	got := map[string]string{}
	for _, r := range SecretReferences(objs) {
		b, _ := json.Marshal(map[string]any{"keys": r.Keys, "all": r.AllKeys, "by": r.ReferencedBy})
		got[r.Namespace+"/"+r.Name] = string(b)
	}
	want := map[string]string{
		"storage/csi-prov": `{"all":true,"by":["storage.k8s.io/StorageClass fast"],"keys":null}`,
		"shop/basic-auth":  `{"all":false,"by":["networking.k8s.io/Ingress shop/admin"],"keys":["auth"]}`,
		"edge/client-ca":   `{"all":false,"by":["networking.k8s.io/Ingress shop/admin"],"keys":["ca.crt"]}`,
		"ops/users":        `{"all":true,"by":["networking.k8s.io/Ingress shop/ops"],"keys":null}`,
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

// check two references whose names the redactor took stay two entries, not one merged SETDRIFT_REDACTED Secret
func TestSecretReferencesRedactedNames(t *testing.T) {
	objs := []*resource.Object{
		parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"shop","name":"a"},"spec":{"containers":[{"name":"a","envFrom":[{"secretRef":{"name":"`+redact.Placeholder+`"}}]}]}}`),
		parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"shop","name":"b"},"spec":{"containers":[{"name":"b","env":[{"name":"X","valueFrom":{"secretKeyRef":{"name":"`+redact.Placeholder+`","key":"x"}}}]}]}}`),
	}
	refs := SecretReferences(objs)
	if len(refs) != 2 || refs[0].ReferencedBy[0] != "Pod shop/a" || refs[1].ReferencedBy[0] != "Pod shop/b" {
		t.Errorf("references %v, want one per Pod", refs)
	}
}

// check an ExternalSecret with creationPolicy Merge or None isnt filled by the operator, a person makes that Secret, while Owner, the default, and Orphan are
// and a Certificate's Secret another object names a key of beyond cert-manager's keeps that key as one a person supplies, with cert-manager's keys apart
func TestSecretReferencesFilledByPolicy(t *testing.T) {
	es := func(name, policy string) *resource.Object {
		target := `"name":"` + name + `"`
		if policy != "" {
			target += `,"creationPolicy":"` + policy + `"`
		}
		return parse(t, `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"namespace":"shop","name":"`+name+`"},"spec":{"target":{`+target+`},"data":[{"secretKey":"password","remoteRef":{"key":"shop/db"}}]}}`)
	}
	objs := []*resource.Object{
		es("merged", "Merge"), es("none", "None"), es("owned", "Owner"), es("orphaned", "Orphan"), es("default", ""),
		parse(t, `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"namespace":"shop","name":"templated"},"spec":{"target":{"template":{"data":{"url":"x"}}},"data":[{"secretKey":"password","remoteRef":{"key":"shop/db"}}]}}`),
		parse(t, `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"namespace":"shop","name":"edge"},"spec":{"secretName":"edge-tls","keystores":{"pkcs12":{"create":true}}}}`),
		parse(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"namespace":"shop","name":"web"},"spec":{"template":{"spec":{"containers":[{"name":"web","env":[
			{"name":"API_PASSWORD","valueFrom":{"secretKeyRef":{"name":"edge-tls","key":"api-password"}}},
			{"name":"KEY","valueFrom":{"secretKeyRef":{"name":"edge-tls","key":"tls.key"}}}]}]}}}}`),
	}
	got := map[string]string{}
	for _, r := range SecretReferences(objs) {
		b, _ := json.Marshal(map[string]any{"keys": r.Keys, "by": r.FilledBy, "filled": r.FilledKeys})
		got[r.Namespace+"/"+r.Name] = string(b)
		// checking only the Merge one has a merger, External Secrets Operator, M-3
		if (r.Name == "merged") != (r.MergedBy == "External Secrets Operator") {
			t.Errorf("%s: merged_by %q", r.Name, r.MergedBy)
		}
	}
	want := map[string]string{
		"shop/merged":    `{"by":"","filled":["password"],"keys":["password"]}`,
		"shop/none":      `{"by":"","filled":null,"keys":["password"]}`,
		"shop/owned":     `{"by":"External Secrets Operator","filled":["password"],"keys":["password"]}`,
		"shop/orphaned":  `{"by":"External Secrets Operator","filled":["password"],"keys":["password"]}`,
		"shop/default":   `{"by":"External Secrets Operator","filled":["password"],"keys":["password"]}`,
		"shop/templated": `{"by":"External Secrets Operator","filled":["password","url"],"keys":["password"]}`,
		"shop/edge-tls":  `{"by":"cert-manager","filled":["ca.crt","keystore.p12","tls.crt","tls.key","truststore.p12"],"keys":["api-password","ca.crt","keystore.p12","tls.crt","tls.key","truststore.p12"]}`,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %s, want %s", k, got[k], w)
		}
	}
}

// check the keys a controller writes, each form the mutants showed untested: cert-manager's JKS keystore and DER and combined PEM outputs,
// an ExternalSecret's dataFrom beside data and templateFrom into data each writing every key, templateFrom into annotations or labels writing none,
// two ExternalSecrets on one Secret, one with dataFrom, filling every key, the filled keys sorted, and a SecretProviderClass's synced keys
// and a keystore's passwordSecretRef with a key, L-1, naming the Certificate's own Secret as a key a person supplies, or another Secret's key alone
func TestSecretReferencesFilledKeys(t *testing.T) {
	es := func(name, spec string) *resource.Object {
		return parse(t, `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"namespace":"shop","name":"`+name+`"},"spec":`+spec+`}`)
	}
	objs := []*resource.Object{
		parse(t, `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"namespace":"shop","name":"edge"},"spec":{"secretName":"edge-tls",
			"keystores":{"jks":{"create":true,"passwordSecretRef":{"name":"edge-tls","key":"keystore-pass"}},"pkcs12":{"create":false,"passwordSecretRef":{"name":"p12-pass","key":"pw"}}},
			"additionalOutputFormats":[{"type":"DER"},{"type":"CombinedPEM"}]}}`),
		es("both", `{"data":[{"secretKey":"password","remoteRef":{"key":"x"}}],"dataFrom":[{"extract":{"key":"x"}}]}`),
		es("into-data", `{"data":[{"secretKey":"password","remoteRef":{"key":"x"}}],"target":{"template":{"templateFrom":[{"configMap":{"name":"t"}}]}}}`),
		es("into-labels", `{"data":[{"secretKey":"password","remoteRef":{"key":"x"}}],"target":{"template":{"templateFrom":[{"target":"Annotations","configMap":{"name":"t"}},{"target":"Labels","literal":"x"}]}}}`),
		es("shared-a", `{"target":{"name":"shared"},"data":[{"secretKey":"zeta","remoteRef":{"key":"x"}},{"secretKey":"alpha","remoteRef":{"key":"x"}}]}`),
		es("shared-b", `{"target":{"name":"shared"},"dataFrom":[{"extract":{"key":"x"}}]}`),
		es("sorted", `{"data":[{"secretKey":"zeta","remoteRef":{"key":"x"}}],"target":{"template":{"data":{"beta":"x","alpha":"y"}}}}`),
		parse(t, `{"apiVersion":"secrets-store.csi.x-k8s.io/v1","kind":"SecretProviderClass","metadata":{"namespace":"shop","name":"vault"},"spec":{"secretObjects":[{"secretName":"synced","data":[{"objectName":"pw","key":"pw"}]}]}}`),
		// M-3, a Merge ExternalSecret writes password into db, which a Deployment also reads user-supplied from, the key a person supplies
		es("merge", `{"target":{"name":"db","creationPolicy":"Merge"},"data":[{"secretKey":"password","remoteRef":{"key":"x"}}]}`),
		parse(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"namespace":"shop","name":"web"},"spec":{"template":{"spec":{"containers":[{"name":"web","env":[
			{"name":"X","valueFrom":{"secretKeyRef":{"name":"db","key":"user-supplied"}}}]}]}}}}`),
	}
	got := map[string]string{}
	for _, r := range SecretReferences(objs) {
		b, _ := json.Marshal(map[string]any{"keys": r.Keys, "all": r.AllKeys, "by": r.FilledBy + r.MergedBy, "filled": r.FilledKeys})
		got[r.Name] = string(b)
	}
	want := map[string]string{
		"edge-tls":    `{"all":false,"by":"cert-manager","filled":["ca.crt","key.der","keystore.jks","tls-combined.pem","tls.crt","tls.key","truststore.jks"],"keys":["ca.crt","key.der","keystore-pass","keystore.jks","tls-combined.pem","tls.crt","tls.key","truststore.jks"]}`,
		"p12-pass":    `{"all":false,"by":"","filled":null,"keys":["pw"]}`,
		"both":        `{"all":true,"by":"External Secrets Operator","filled":null,"keys":["password"]}`,
		"into-data":   `{"all":false,"by":"External Secrets Operator","filled":null,"keys":["password"]}`,
		"into-labels": `{"all":false,"by":"External Secrets Operator","filled":["password"],"keys":["password"]}`,
		"shared":      `{"all":true,"by":"External Secrets Operator","filled":null,"keys":["alpha","zeta"]}`,
		"sorted":      `{"all":false,"by":"External Secrets Operator","filled":["alpha","beta","zeta"],"keys":["zeta"]}`,
		"synced":      `{"all":false,"by":"Secrets Store CSI Driver","filled":["pw"],"keys":["pw"]}`,
		"db":          `{"all":false,"by":"External Secrets Operator","filled":["password"],"keys":["password","user-supplied"]}`,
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
