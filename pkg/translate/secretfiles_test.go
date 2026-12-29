// tests that a SecretProviderClass moved to another cloud mounts the same files, by each provider's own naming rules taken from its source

package translate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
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

// awsRefused takes the AWS provider's objects and gives back why the provider refuses the class, empty when it takes it
// aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:435-505: a name seen before is refused with the same alias and no labels (case 1),
// no aliases and the same label (case 2), the same alias and label (case 3), or no aliases and no labels (case 4), and an alias, an object's or a jmesPath entry's, used twice
func awsRefused(t *testing.T, objects string) string {
	t.Helper()
	var objs []struct {
		ObjectName         string `json:"objectName"`
		ObjectAlias        string `json:"objectAlias"`
		ObjectVersionLabel string `json:"objectVersionLabel"`
		JMESPath           []struct {
			ObjectAlias string `json:"objectAlias"`
		} `json:"jmesPath"`
	}
	if err := yaml.Unmarshal([]byte(objects), &objs); err != nil {
		t.Fatal(err)
	}
	type seen struct{ alias, label string }
	names, aliases := map[string]seen{}, map[string]bool{}
	for _, d := range objs {
		if f, ok := names[d.ObjectName]; ok {
			da, fa, dl, fl := d.ObjectAlias != "", f.alias != "", d.ObjectVersionLabel != "", f.label != ""
			switch {
			case da && fa && !dl && !fl && d.ObjectAlias == f.alias:
				return "case 1, " + d.ObjectName
			case !da && !fa && dl && fl && d.ObjectVersionLabel == f.label:
				return "case 2, " + d.ObjectName
			case da && fa && dl && fl && d.ObjectAlias == f.alias && d.ObjectVersionLabel == f.label:
				return "case 3, " + d.ObjectName
			case !da && !fa && !dl && !fl:
				return "case 4, " + d.ObjectName
			}
		}
		names[d.ObjectName] = seen{d.ObjectAlias, d.ObjectVersionLabel}
		if aliases[d.ObjectAlias] {
			return "alias " + d.ObjectAlias
		}
		if d.ObjectAlias != "" {
			aliases[d.ObjectAlias] = true
		}
		for _, j := range d.JMESPath {
			if aliases[j.ObjectAlias] {
				return "jmesPath alias " + j.ObjectAlias
			}
			aliases[j.ObjectAlias] = true
		}
	}
	return ""
}

// gcpSplit lists one GKE secret four ways, the whole value at two paths and two keys, and another secret by key only, each an entry of its own as the Google Cloud provider takes them
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 config/config.go:41-58, each entry is one file
const gcpSplit = `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    secrets: |
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: db.json
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: copy/db.json
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: db-user
        extractJSONKey: user
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: db-pass
        extractJSONKey: pass
      - resourceName: "projects/acme/secrets/orders-api/versions/latest"
        path: api-key
        extractJSONKey: key
      - resourceName: "projects/acme/secrets/orders-api/versions/latest"
        path: api-key
        extractJSONKey: key`

// check that a secret GKE lists more than once is one AWS object per whole file, its keys on one of them, so the AWS provider takes the class, and every source file is mounted
func TestSecretMergedForAWS(t *testing.T) {
	want := sourceFiles(t, gcpSplit)
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, gcpSplit)
	prov, params := writtenParams(t, r)
	objects := params["objects"].(string)
	if why := awsRefused(t, objects); why != "" {
		t.Fatalf("the AWS provider refuses it, %s:\n%s", why, objects)
	}
	got := mountedFiles(t, prov, params)
	for _, f := range want {
		if !slices.Contains(got, f) {
			t.Errorf("EKS lacks %q: %q", f, got)
		}
	}
	// the earlier GKE case too
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, strings.Replace(gcpSplit, "copy/db.json", "db-copy", 1))
	if _, params := writtenParams(t, r); awsRefused(t, params["objects"].(string)) != "" {
		t.Errorf("refused:\n%s", params["objects"])
	}
}

// check that the same Azure object listed twice, as a GKE class's keys become on AKS kept as-is, is written once, the second would be the same file
func TestSecretDedupedForAzure(t *testing.T) {
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{}, gcpSplit)
	d := decisionFor(r, "secret-files/shop/orders")
	if d == nil {
		t.Fatalf("not asked: %+v", r.Decisions)
	}
	d.Choose = AsIs
	r = translateObjs(t, platform.GKE, platform.AKS, []Decision{*d}, Source{}, gcpSplit)
	prov, params := writtenParams(t, r)
	got := mountedFiles(t, prov, params)
	if !slices.Equal(got, slices.Compact(slices.Clone(got))) {
		t.Errorf("AKS writes a file twice: %q", got)
	}
	for _, f := range []string{"db.json", "copy/db.json"} {
		if !slices.Contains(got, f) {
			t.Errorf("AKS lacks %q: %q", f, got)
		}
	}
}

// fileModes gives back each file's permission as four octal digits, by each provider's own reading, empty for its default
// aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:189-193, 233-238, a jmesPath entry's own or else the object's
// Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/parameters.go:133-144, octal
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 config/config.go:55-57, a number
func fileModes(t *testing.T, provider string, params map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	octal := func(v string) string {
		if v == "" {
			return ""
		}
		n, err := strconv.ParseInt(v, 8, 32)
		if err != nil {
			t.Fatalf("mode %q", v)
		}
		return fmt.Sprintf("%04o", n)
	}
	switch provider {
	case "aws":
		var objs []struct {
			ObjectName, ObjectAlias, FilePermission string
			JMESPath                                []struct{ ObjectAlias, FilePermission string } `json:"jmesPath"`
		}
		if err := yaml.Unmarshal([]byte(params["objects"].(string)), &objs); err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			out[cmpOr(o.ObjectAlias, o.ObjectName)] = octal(o.FilePermission)
			for _, j := range o.JMESPath {
				out[j.ObjectAlias] = octal(cmpOr(j.FilePermission, o.FilePermission))
			}
		}
	case "azure":
		var arr struct{ Array []string }
		if err := yaml.Unmarshal([]byte(params["objects"].(string)), &arr); err != nil {
			t.Fatal(err)
		}
		for _, it := range arr.Array {
			var o struct{ ObjectName, ObjectAlias, FilePermission string }
			if err := yaml.Unmarshal([]byte(it), &o); err != nil {
				t.Fatal(err)
			}
			out[cmpOr(o.ObjectAlias, o.ObjectName)] = octal(o.FilePermission)
		}
	case "gcp":
		var secs []struct {
			Path string
			Mode *int32
		}
		if err := yaml.Unmarshal([]byte(params["secrets"].(string)), &secs); err != nil {
			t.Fatal(err)
		}
		for _, s := range secs {
			out[s.Path] = ""
			if s.Mode != nil {
				out[s.Path] = fmt.Sprintf("%04o", *s.Mode)
			}
		}
	}
	return out
}

// check that each file's permission is the source's on every target, each provider taking one
func TestSecretFileModes(t *testing.T) {
	aws := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  parameters:
    objects: |
      - objectName: orders-db
        objectAlias: db.json
        filePermission: "0400"
        jmesPath:
          - {path: user, objectAlias: db-user}
          - {path: pass, objectAlias: db-pass, filePermission: "0440"}`
	want := map[string]string{"db.json": "0400", "db-user": "0400", "db-pass": "0440"}
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, aws)
	prov, params := writtenParams(t, r)
	got := fileModes(t, prov, params)
	for f, m := range want {
		if got[f] != m {
			t.Errorf("GKE %s is %q, the source %q: %v", f, got[f], m, got)
		}
	}
	// back to AWS from GKE, whose mode is a number
	gcp := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    secrets: |
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db.json, mode: 0400}
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db-user, extractJSONKey: user, mode: 288}`
	for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
		var ds []Decision
		if to == platform.AKS {
			d := decisionFor(translateObjs(t, platform.GKE, to, nil, Source{}, gcp), "secret-files/shop/orders")
			d.Choose = AsIs
			ds = []Decision{*d}
		}
		r = translateObjs(t, platform.GKE, to, ds, Source{}, gcp)
		prov, params = writtenParams(t, r)
		got = fileModes(t, prov, params)
		if got["db.json"] != "0400" || (to == platform.EKS && got["db-user"] != "0440") {
			t.Errorf("%s modes %v", to, got)
		}
	}
}

// check that a GKE class's regional secret and Parameter Manager parameter are named by their own name, and their location and kind said, not dropped
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 util/constants.go:18-29 reads both
func TestSecretGCPPaths(t *testing.T) {
	gcp := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    secrets: |
      - {resourceName: "projects/acme/locations/us-east1/secrets/orders-db/versions/latest", path: db}
      - {resourceName: "projects/acme/locations/global/parameters/orders-flags/versions/v1", path: flags}`
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{}, gcp)
	prov, params := writtenParams(t, r)
	names := writtenNames(t, prov, params)
	if !slices.Contains(names, "orders-db") || !slices.Contains(names, "orders-flags") {
		t.Errorf("names %q", names)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, w := range []string{"us-east1", "Parameter Manager"} {
		if !strings.Contains(notes, w) {
			t.Errorf("notes lack %q:\n%s", w, notes)
		}
	}
}

// check that as-is keeps every file the target's provider can split and leaves out only those it can't, each named in the note, onto GKE and onto EKS
func TestSecretAsIsKeepsSplittable(t *testing.T) {
	aws := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  parameters:
    objects: |
      - objectName: orders-db
        jmesPath:
          - {path: user, objectAlias: db-user}
          - {path: creds.pass, objectAlias: db-pass}`
	gcp := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    secrets: |
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db.json}
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db-user, extractJSONKey: user}
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db-pass, extractYAMLKey: pass}`
	for _, c := range []struct {
		from, to   platform.Distribution
		doc        string
		kept, gone []string
	}{
		{platform.EKS, platform.GKE, aws, []string{"orders-db", "db-user"}, []string{"db-pass"}},
		{platform.GKE, platform.EKS, gcp, []string{"db.json", "db-user"}, []string{"db-pass"}},
	} {
		d := decisionFor(translateObjs(t, c.from, c.to, nil, Source{}, c.doc), "secret-files/shop/orders")
		if d == nil {
			t.Fatalf("%s: not asked", c.to)
		}
		d.Choose = AsIs
		r := translateObjs(t, c.from, c.to, []Decision{*d}, Source{}, c.doc)
		prov, params := writtenParams(t, r)
		got := mountedFiles(t, prov, params)
		for _, f := range c.kept {
			if !slices.Contains(got, f) {
				t.Errorf("%s as-is lacks %q: %q", c.to, f, got)
			}
		}
		var note string
		for _, n := range r.Notes {
			if strings.Contains(n, "aren't mounted on") {
				note = n
			}
		}
		for _, f := range c.gone {
			if slices.Contains(got, f) {
				t.Errorf("%s as-is mounts %q: %q", c.to, f, got)
			}
			if !strings.Contains(note, f) {
				t.Errorf("%s: the note lacks %q: %q", c.to, f, note)
			}
		}
		// the note names only the files that are gone
		for _, f := range c.kept {
			if strings.Contains(note, f+" (") {
				t.Errorf("%s: the note names %q, which is mounted: %q", c.to, f, note)
			}
		}
	}
}

// check that each file's permission is read by its source provider's rule and written only where the target's provider takes it, the rest said
// aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:16 and 244-251 takes four octal digits, so 1755 and not 400
// Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/parameters.go:133-144 takes any octal number
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 config/config.go:55-57 takes 0 to 0777
func TestSecretModeRules(t *testing.T) {
	aws := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  parameters:
    objects: |
      - {objectName: orders-db, objectAlias: db.json, filePermission: "1755"}
      - {objectName: orders-api, objectAlias: api.json, filePermission: "400"}`
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, aws)
	prov, params := writtenParams(t, r)
	if got := fileModes(t, prov, params); got["db.json"] != "1755" || got["api.json"] != "" {
		t.Errorf("AKS modes %v", got)
	}
	notes := strings.Join(r.Notes, "\n")
	if strings.Contains(notes, "1755 isn't") || !strings.Contains(notes, "filePermission 400 isn't four octal digits") {
		t.Errorf("AKS notes:\n%s", notes)
	}
	// GKE's provider takes 0 to 0777, so 1755 gets its default, and the note says so
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, aws)
	prov, params = writtenParams(t, r)
	if got := fileModes(t, prov, params); got["db.json"] != "" {
		t.Errorf("GKE modes %v", got)
	}
	if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, "db.json (1755)") {
		t.Errorf("GKE notes:\n%s", notes)
	}
	// Azure's octal numbers beyond four digits aren't the AWS provider's, and a short one is written as four
	az := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: azure
  parameters:
    keyvaultName: acme
    tenantId: "00000000-0000-0000-0000-000000000000"
    objects: |
      array:
        - |
          {objectName: orders-db, objectAlias: db.json, filePermission: "400"}
        - |
          {objectName: orders-api, objectAlias: api.json, filePermission: "10000"}`
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, az)
	prov, params = writtenParams(t, r)
	got := fileModes(t, prov, params)
	if got["db.json"] != "0400" || got["api.json"] != "" {
		t.Errorf("EKS modes %v", got)
	}
	if !strings.Contains(params["objects"].(string), `filePermission: "0400"`) {
		t.Errorf("EKS objects:\n%s", params["objects"])
	}
	if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, "api.json (10000)") {
		t.Errorf("EKS notes:\n%s", notes)
	}
}

// check that a key with a quote or a backslash is written as a JMESPath that reads the same key, and read back as that key
// jmespath/go-jmespath@v0.4.0 lexer.go:364-381 decodes a quoted identifier as a JSON string
func TestJMESPathEscaped(t *testing.T) {
	for _, k := range []string{"user", "user-name", `pa"ss`, `back\slash`, "a<b>&c"} {
		p := jmesPathOf(k)
		var back string
		if jmesIdentifier.MatchString(p) {
			back = p
		} else if err := json.Unmarshal([]byte(p), &back); err != nil {
			t.Errorf("%q writes %s, not a JSON string: %v", k, p, err)
		}
		if back != k {
			t.Errorf("%q writes %s, which reads %q", k, p, back)
		}
		if got, ok := jmesKey(p); !ok || got != k {
			t.Errorf("%s reads %q, %v", p, got, ok)
		}
	}
	// two quoted identifiers are a nested path, not one key
	if k, ok := jmesKey(`"a"."b"`); ok {
		t.Errorf("a nested path reads %q", k)
	}
}

// check that a class written for EKS or AKS says where the target's provider reads its identity, with usePodIdentity or clientID a placeholder, and that every target says to fill in angle brackets only when its class has them
// aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176 and 252-280
func TestSecretTargetNotes(t *testing.T) {
	gcp := `apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gcp
  parameters:
    auth: pod-adc
    secrets: |
      - {resourceName: "projects/acme/secrets/orders-db/versions/latest", path: db.json}`
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, gcp)
	_, params := writtenParams(t, r)
	if v, _ := params["usePodIdentity"].(string); !placeholder.MatchString(v) {
		t.Errorf("usePodIdentity %q", v)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, w := range []string{"eks.amazonaws.com/role-arn", "usePodIdentity", "auth=pod-adc"} {
		if !strings.Contains(notes, w) {
			t.Errorf("EKS notes lack %q:\n%s", w, notes)
		}
	}
	// Azure's provider reads workload identity's client ID from the class alone, Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/provider.go:212 and pkg/auth/auth.go:180 and 205-207
	r = translateObjs(t, platform.GKE, platform.AKS, nil, Source{}, gcp)
	_, params = writtenParams(t, r)
	if v, _ := params["clientID"].(string); !placeholder.MatchString(v) {
		t.Errorf("clientID %q", v)
	}
	notes = strings.Join(r.Notes, "\n")
	for _, w := range []string{"managed identity", "clientID", "azure.workload.identity/client-id"} {
		if !strings.Contains(notes, w) {
			t.Errorf("AKS notes lack %q:\n%s", w, notes)
		}
	}
	// a cloud whose class has no value in angle brackets isn't told to fill any in, and is told where to set what the dropped settings did
	m := load(t)
	m.Cloud(capability.AWS).SecretManager.Parameters = nil
	objs := []*unstructured.Unstructured{u(t, gcp)}
	r, err := Translate(objs, platform.GKE, platform.EKS, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes = strings.Join(r.Notes, "\n")
	if strings.Contains(notes, "angle brackets") || !strings.Contains(notes, "auth=pod-adc don't carry over to AWS's provider, set on the class what the target's provider needs in their place") {
		t.Errorf("no placeholders, notes:\n%s", notes)
	}
	for _, c := range []struct {
		from, to platform.Distribution
		doc      string
	}{{platform.GKE, platform.EKS, gcp}, {platform.GKE, platform.AKS, gcp}, {platform.EKS, platform.GKE, awsClass}, {platform.EKS, platform.AKS, awsClass}} {
		r := translateObjs(t, c.from, c.to, nil, Source{}, c.doc)
		_, params := writtenParams(t, r)
		has := false
		for _, v := range params {
			if s, ok := v.(string); ok && placeholder.MatchString(s) {
				has = true
			}
		}
		if says := strings.Contains(strings.Join(r.Notes, "\n"), "angle brackets"); says != has {
			t.Errorf("%s: says angle brackets %v, the class has them %v", c.to, says, has)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
