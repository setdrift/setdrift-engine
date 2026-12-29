// tests that a SecretProviderClass moved to another cloud mounts the same files, by each provider's own naming rules taken from its source

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// mountedFiles takes a provider and a class's parameters and gives back the files that provider writes in the mount, sorted, each rule from the provider's source
func mountedFiles(t *testing.T, provider string, params map[string]any) []string {
	t.Helper()
	var files []string
	switch provider {
	case "aws":
		// aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:115-129, the alias or else the name, slashes become pathTranslation (default _, lines 399-403) or a leading one is cut when it's False
		tr := "_"
		if v, ok := params["pathTranslation"].(string); ok && strings.EqualFold(v, "false") {
			tr = ""
		}
		name := func(n string) string {
			if tr != "" {
				return strings.ReplaceAll(n, "/", tr)
			}
			return strings.TrimLeft(n, "/")
		}
		var objs []struct {
			ObjectName  string `json:"objectName"`
			ObjectAlias string `json:"objectAlias"`
			JMESPath    []struct {
				ObjectAlias string `json:"objectAlias"`
			} `json:"jmesPath"`
		}
		if err := yaml.Unmarshal([]byte(params["objects"].(string)), &objs); err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			files = append(files, name(cmpOr(o.ObjectAlias, o.ObjectName)))
			// each jmesPath entry is a file of its own named by its alias, lines 188-200
			for _, j := range o.JMESPath {
				files = append(files, name(j.ObjectAlias))
			}
		}
	case "azure":
		// Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/parameters.go:123-131, the alias or else the name
		var arr struct {
			Array []string `json:"array"`
		}
		if err := yaml.Unmarshal([]byte(params["objects"].(string)), &arr); err != nil {
			t.Fatal(err)
		}
		for _, it := range arr.Array {
			var o struct {
				ObjectName  string `json:"objectName"`
				ObjectAlias string `json:"objectAlias"`
			}
			if err := yaml.Unmarshal([]byte(it), &o); err != nil {
				t.Fatal(err)
			}
			files = append(files, cmpOr(o.ObjectAlias, o.ObjectName))
		}
	case "gcp":
		// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 config/config.go:100-106, path or else fileName
		var secs []struct {
			Path     string `json:"path"`
			FileName string `json:"fileName"`
		}
		if err := yaml.Unmarshal([]byte(params["secrets"].(string)), &secs); err != nil {
			t.Fatal(err)
		}
		for _, s := range secs {
			files = append(files, cmpOr(s.Path, s.FileName))
		}
	}
	slices.Sort(files)
	return files
}

// writtenNames gives back the secret names an Azure or GCP class's parameters name, the Key Vault object or the Secret Manager secret
func writtenNames(t *testing.T, provider string, params map[string]any) []string {
	t.Helper()
	var names []string
	switch provider {
	case "azure":
		var arr struct {
			Array []string `json:"array"`
		}
		if err := yaml.Unmarshal([]byte(params["objects"].(string)), &arr); err != nil {
			t.Fatal(err)
		}
		for _, it := range arr.Array {
			var o struct {
				ObjectName string `json:"objectName"`
			}
			if err := yaml.Unmarshal([]byte(it), &o); err != nil {
				t.Fatal(err)
			}
			names = append(names, o.ObjectName)
		}
	case "gcp":
		var secs []struct {
			ResourceName string `json:"resourceName"`
		}
		if err := yaml.Unmarshal([]byte(params["secrets"].(string)), &secs); err != nil {
			t.Fatal(err)
		}
		for _, s := range secs {
			// projects/<project>/secrets/<name>/versions/<version>
			parts := strings.Split(s.ResourceName, "/")
			if len(parts) >= 4 {
				names = append(names, parts[3])
			}
		}
	}
	return names
}

// cmpOr gives back a, or b when a is empty
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// writtenParams gives back the parameters a class's patch writes
func writtenParams(t *testing.T, r *Result) (string, map[string]any) {
	t.Helper()
	p := patchFor(r, "SecretProviderClass", "orders")
	if p == nil || opAt(p, "/spec/provider") == nil || opAt(p, "/spec/parameters") == nil {
		t.Fatalf("no conversion: %+v", p)
	}
	// the synced Secrets name the files, so the class's secretObjects stay as they are
	if opAt(p, "/spec/secretObjects") != nil {
		t.Errorf("secretObjects touched: %+v", p.Ops)
	}
	return opAt(p, "/spec/provider").Value.(string), opAt(p, "/spec/parameters").Value.(map[string]any)
}

// sourceFiles gives back the files a class mounts on its source, by the same rules
func sourceFiles(t *testing.T, doc string) []string {
	t.Helper()
	o := u(t, doc)
	prov, _, _ := unstructured.NestedString(o.Object, "spec", "provider")
	params, _, _ := unstructured.NestedMap(o.Object, "spec", "parameters")
	return mountedFiles(t, prov, params)
}

// awsClass names its secrets three ways, an alias, a full ARN with the six characters Secrets Manager adds, and an SSM parameter
// a synced Secret reads the aliased file, kubernetes-sigs/secrets-store-csi-driver@v1.6.2 pkg/util/secretutil/secret.go:199-201 finds secretObjects' objectName among the mounted files
const awsClass = `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  secretObjects:
  - secretName: orders-db
    type: Opaque
    data:
    - {objectName: db-creds, key: creds}
  parameters:
    region: us-east-1
    objects: |
      - objectName: "prod/orders/db"
        objectType: secretsmanager
        objectAlias: db-creds
      - objectName: "arn:aws:secretsmanager:us-east-1:111122223333:secret:shop/api-AbCdEf"
      - objectName: "/shop/flags"
        objectType: ssmparameter`

// check that each file the source mounts is mounted under the same name on every target, so the app and the synced Secret find it
func TestSecretFilesKept(t *testing.T) {
	want := sourceFiles(t, awsClass)
	for _, to := range []platform.Distribution{platform.AKS, platform.GKE} {
		r := translateObjs(t, platform.EKS, to, nil, Source{}, awsClass)
		prov, params := writtenParams(t, r)
		if got := mountedFiles(t, prov, params); !slices.Equal(got, want) {
			t.Errorf("%s mounts %q, the source %q", to, got, want)
		}
		// the secret named by ARN is named without the suffix, which Secrets Manager adds to the ARN and not the name
		// https://docs.aws.amazon.com/secretsmanager/latest/userguide/troubleshoot.html read 2026-12-29: the ARN is the secret name, "and then a hyphen and six more characters"
		if !slices.Contains(writtenNames(t, prov, params), "shop-api") {
			t.Errorf("%s names %q", to, writtenNames(t, prov, params))
		}
		notes := strings.Join(r.Notes, "\n")
		// the ARN's suffix isn't part of the secret's name, the SSM parameter is said, and so is the region that doesn't carry
		for _, w := range []string{"shop/api", "-AbCdEf", "/shop/flags", "SSM parameter", "region"} {
			if !strings.Contains(notes, w) {
				t.Errorf("%s: notes lack %q:\n%s", to, w, notes)
			}
		}
	}
}

// jsonClass splits a JSON secret into a file per key with jmesPath, aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:43-73
const jsonClass = `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  parameters:
    objects: |
      - objectName: "prod/orders/db"
        objectType: secretsmanager
        jmesPath:
          - {path: username, objectAlias: db-user}
          - {path: password, objectAlias: db-pass}`

// check that a secret split by top-level JSON key keeps its files on GKE, whose provider extracts a top-level key, and is a decision on AKS, whose provider can't split
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 util/key_extractor.go:26-37 reads one top-level key of a JSON secret, config/config.go:52 names it extractJSONKey
// the Azure provider's objects have no such field, Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/types.go:59-78
func TestSecretJSONKeys(t *testing.T) {
	want := sourceFiles(t, jsonClass)
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, jsonClass)
	if d := decisionFor(r, "secret-files/shop/orders"); d != nil {
		t.Errorf("GKE asked: %+v", d)
	}
	prov, params := writtenParams(t, r)
	if got := mountedFiles(t, prov, params); !slices.Equal(got, want) {
		t.Errorf("GKE mounts %q, the source %q", got, want)
	}
	if s := params["secrets"].(string); !strings.Contains(s, "extractJSONKey: username") || !strings.Contains(s, "extractJSONKey: password") {
		t.Errorf("GKE secrets:\n%s", s)
	}
	// AKS can't split, so the user decides, as-is mounts the whole secret and says the files that are gone
	r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, jsonClass)
	d := decisionFor(r, "secret-files/shop/orders")
	if d == nil || !slices.Equal(d.Options, []string{AsIs, LeaveOut}) || d.Default != "" || !strings.Contains(d.What, "db-user") {
		t.Fatalf("AKS: %+v", r.Decisions)
	}
	d.Choose = AsIs
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, Source{}, jsonClass)
	prov, params = writtenParams(t, r)
	if got := mountedFiles(t, prov, params); !slices.Equal(got, []string{"prod_orders_db"}) {
		t.Errorf("AKS as-is mounts %q", got)
	}
	d.Choose = LeaveOut
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, Source{}, jsonClass)
	if p := patchFor(r, "SecretProviderClass", "orders"); p == nil || !p.Delete {
		t.Errorf("AKS leave-out: %+v", p)
	}
	// a path that isn't a top-level key, which GKE's provider can't read either
	nested := strings.Replace(jsonClass, "path: username", "path: creds.user", 1)
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, nested)
	if d := decisionFor(r, "secret-files/shop/orders"); d == nil || !strings.Contains(d.What, "creds.user") {
		t.Errorf("GKE nested: %+v", r.Decisions)
	}
}

// check that a GKE class reading one JSON key becomes an AWS jmesPath on the same file
func TestSecretJSONKeyToAWS(t *testing.T) {
	gcp := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    secrets: |
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: db.json
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: db-user
        extractJSONKey: user-name`
	want := sourceFiles(t, gcp)
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, gcp)
	prov, params := writtenParams(t, r)
	got := mountedFiles(t, prov, params)
	// the AWS provider always writes the whole secret too, so the source's files are all there, with at most that one more
	for _, f := range want {
		if !slices.Contains(got, f) {
			t.Errorf("EKS lacks %q: %q", f, got)
		}
	}
	// a key that isn't a JMESPath identifier is quoted, so it reads the same top-level key
	if s := params["objects"].(string); !strings.Contains(s, `path: '"user-name"'`) {
		t.Errorf("objects:\n%s", s)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
