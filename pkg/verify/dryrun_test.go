// tests the dry-run verifier against a fake cluster, what gets built and checked, how each kind of difference is reported, retries, credentials and the remote reference guard

package verify

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/pkg/capability"
	sdiff "setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/normalize"
)

// fakeCluster is a Cluster for tests, it serves live objects by name and answers dry-run applies with the result or error set for that name, or the live object unchanged
type fakeCluster struct {
	// the live objects by name
	live map[string]*unstructured.Unstructured
	// the dry-run result by name, for an apply that changes the object
	results map[string]*unstructured.Unstructured
	// the dry-run error by name, for an apply that fails
	errs map[string]error
}

// Get takes a name and gives back a copy of the live object by that name, or not found
func (f fakeCluster) Get(_ context.Context, _ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	// checking if theres a live object by this name
	if o, ok := f.live[name]; ok {
		return o.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{}, name)
}

// DryRunApply takes an object and gives back the error or result set for its name, otherwise a copy of the live object, meaning the apply would leave it as it is
func (f fakeCluster) DryRunApply(_ context.Context, _ schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	// checking if an error is set for this name
	if err := f.errs[obj.GetName()]; err != nil {
		return nil, err
	}
	// checking if a result is set for this name
	if r, ok := f.results[obj.GetName()]; ok {
		return r, nil
	}
	return f.live[obj.GetName()].DeepCopy(), nil
}

// cm takes a name, a value and a resource version and builds a live ConfigMap in shop with that data value and version, owned by kubectl
func cm(name, value, rv string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "shop", "resourceVersion": rv,
			"managedFields": []any{map[string]any{"manager": "kubectl"}}},
		"data": map[string]any{"k": value},
	}}
	return u
}

// mapper builds a RESTMapper serving ConfigMaps and Pods
func mapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, meta.RESTScopeNamespace)
	return m
}

// writeRepo takes files by path and writes them into a temporary directory, giving back its path
func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	// writing each file, with its directory
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// manifest takes a kind and a name and gives back the yaml of a core object of that kind and name in shop, with one data value
func manifest(kind, name string) string {
	return "apiVersion: v1\nkind: " + kind + "\nmetadata: {name: " + name + ", namespace: shop}\ndata: {k: v}\n"
}

// check that a clean, a drifted, a missing, an emptied and a rejected resource are each reported right, and that unlisted, external-secrets and other clusters' files are left out
func TestDryRunVerifier(t *testing.T) {
	// a cluster's directory listing four ConfigMaps and a Pod, beside a file it doesnt list, a redacted Secret, external-secrets and another cluster's redacted file
	repo := writeRepo(t, map[string]string{
		"clusters/c/kustomization.yaml":                               kustomization("namespaces/shop"),
		"clusters/c/namespaces/shop/kustomization.yaml":               kustomization("configmap/clean.yaml", "configmap/drifted.yaml", "configmap/gone.yaml", "configmap/shell.yaml", "pod/debug.yaml"),
		"clusters/c/namespaces/shop/configmap/clean.yaml":             manifest("ConfigMap", "clean"),
		"clusters/c/namespaces/shop/configmap/drifted.yaml":           manifest("ConfigMap", "drifted"),
		"clusters/c/namespaces/shop/configmap/gone.yaml":              manifest("ConfigMap", "gone"),
		"clusters/c/namespaces/shop/configmap/shell.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shell, namespace: shop}\n",
		"clusters/c/namespaces/shop/configmap/unlisted.yaml":          manifest("ConfigMap", "unlisted"),
		"clusters/c/namespaces/shop/pod/debug.yaml":                   "apiVersion: v1\nkind: Pod\nmetadata: {name: debug, namespace: shop}\nspec: {containers: [{name: a, image: b}]}\n",
		"clusters/c/redacted/namespaces/shop/secret/db.yaml.redacted": "apiVersion: v1\nkind: Secret\n",
		// not applied, so not checked
		"clusters/c/external-secrets/kustomization.yaml":                                         kustomization("namespaces/shop/externalsecret.external-secrets.io/db.yaml"),
		"clusters/c/external-secrets/namespaces/shop/externalsecret.external-secrets.io/db.yaml": "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata: {name: db, namespace: shop}\n",
		// another cluster's redacted file isnt counted
		"clusters/d/redacted/namespaces/shop/secret/x.yaml.redacted": "apiVersion: v1\nkind: Secret\n",
	})
	drifted := cm("drifted", "v", "1")
	debug := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "debug", "namespace": "shop"}, "spec": map[string]any{"containers": []any{}}}}
	// the live objects, the dry-run results that change them, and the rejection of the Pod
	cluster := fakeCluster{
		live: map[string]*unstructured.Unstructured{
			"clean":   cm("clean", "v", "1"),
			"drifted": drifted,
			"shell":   cm("shell", "v", "1"),
			"debug":   debug,
		},
		results: map[string]*unstructured.Unstructured{
			// a manager and resource version change in every apply, the data changed here
			"clean":   cm("clean", "v", "2"),
			"drifted": cm("drifted", "changed", "2"),
		},
		errs: map[string]error{"debug": podUpdateRejected()},
	}

	// invoking Verify on the cluster's directory, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: cluster, Mapper: mapper()}.Verify(context.Background(), filepath.Join(repo, "clusters", "c"))
	if err != nil {
		t.Fatal(err)
	}
	// checking if five resources were checked and only one is clean
	if report.Total != 5 || report.Clean != 1 {
		t.Errorf("total %d clean %d, want 5 and 1 (unlisted and external-secrets files are not checked)", report.Total, report.Clean)
	}
	got := map[string]Diff{}
	// indexing the diffs by ref
	for _, d := range report.Diffs {
		got[d.Ref] = d
	}
	// checking if the drifted ConfigMap shows its one changed field with both values, unexplained
	if d := got["ConfigMap shop/drifted"]; len(d.Paths) != 1 || d.Paths[0] != "data.k" || d.Explanation != "" || d.Kind != KindChanged ||
		len(d.Fields) != 1 || d.Fields[0].Cluster != "v" || d.Fields[0].Export != "changed" {
		t.Errorf("drifted: %+v", d)
	}
	// checking if the missing ConfigMap is not in the cluster
	if d := got["ConfigMap shop/gone"]; len(d.Paths) != 1 || !strings.Contains(d.Paths[0], "not in the cluster") {
		t.Errorf("gone: %+v", d)
	}
	// checking if the Pod's rejection is explained
	if d := got["Pod shop/debug"]; !strings.Contains(d.Explanation, "Pods can't be updated") {
		t.Errorf("debug: %+v", d)
	}
	// the apply would leave it as it is, but the export lost the data
	if d := got["ConfigMap shop/shell"]; len(d.Paths) != 1 || !strings.HasPrefix(d.Paths[0], ".data: in the cluster but missing") {
		t.Errorf("shell: %+v", d)
	}
	// checking if only this cluster's redacted Secret is counted as skipped
	if len(report.Skipped) != 1 || report.Skipped["redacted (Secret values were replaced; not applied on purpose)"] != 1 {
		t.Errorf("skipped %v, want this cluster's one redacted Secret", report.Skipped)
	}
	// checking if the run passed with unexplained diffs
	if report.Passed() {
		t.Error("passed with unexplained diffs")
	}
}

// check that an expired credential stops the run with one error, not one per resource
func TestDryRunVerifierAbortsOnCredentials(t *testing.T) {
	// fifty ConfigMaps whose dry-runs each fail with an expired credential
	files := map[string]string{}
	live := map[string]*unstructured.Unstructured{}
	errs := map[string]error{}
	var names []string
	// adding each ConfigMap to the export, the cluster and the errors
	for i := range 50 {
		name := fmt.Sprintf("cm%d", i)
		names = append(names, name+".yaml")
		files[name+".yaml"] = manifest("ConfigMap", name)
		live[name] = cm(name, "v", "1")
		errs[name] = apierrors.NewUnauthorized("expired")
	}
	files["kustomization.yaml"] = kustomization(names...)
	repo := writeRepo(t, files)
	// invoking Verify, its defined in dryrun.go
	_, err := (DryRunVerifier{Cluster: fakeCluster{live: live, errs: errs}, Mapper: mapper()}).Verify(context.Background(), repo)
	// checking if the run went on without an error
	if err == nil {
		t.Fatal("no error on an expired credential")
	}
	// the first one stops the run, one error and not fifty, in its class and status, never the API server's text
	if n := strings.Count(err.Error(), "unauthorized (HTTP 401 Unauthorized)"); n != 1 || strings.Contains(err.Error(), "expired") {
		t.Errorf("%d errors reported:\n%v", n, err)
	}
}

// check that ClusterRoot finds the one cluster in an export or takes a cluster's directory as is, and refuses two clusters or none
func TestClusterRoot(t *testing.T) {
	// an export holding one cluster
	one := writeRepo(t, map[string]string{"clusters/prod/kustomization.yaml": kustomization()})
	// invoking ClusterRoot and checking if it finds the one cluster, its defined in dryrun.go
	if got, err := ClusterRoot(one); err != nil || got != filepath.Join(one, "clusters", "prod") {
		t.Errorf("one cluster: %s %v", got, err)
	}
	// checking if a cluster's own directory is taken as is
	if got, err := ClusterRoot(filepath.Join(one, "clusters", "prod")); err != nil || got != filepath.Join(one, "clusters", "prod") {
		t.Errorf("cluster dir: %s %v", got, err)
	}
	// an export holding two clusters
	two := writeRepo(t, map[string]string{"clusters/a/kustomization.yaml": kustomization(), "clusters/b/kustomization.yaml": kustomization()})
	// checking if two clusters are refused, saying how many
	if _, err := ClusterRoot(two); err == nil || !strings.Contains(err.Error(), "2 clusters") {
		t.Errorf("two clusters: %v", err)
	}
	// checking if a directory with no cluster is taken
	if _, err := ClusterRoot(t.TempDir()); err == nil {
		t.Error("empty directory accepted")
	}
}

// check that Ref puts the group before the kind of a non-core object
func TestRefHasGroup(t *testing.T) {
	// a namespaced object of a non-core group
	o := &unstructured.Unstructured{}
	o.SetAPIVersion("example.com/v1")
	o.SetKind("Widget")
	o.SetNamespace("shop")
	o.SetName("blue")
	// invoking Ref and checking if the group comes before the kind, its defined in dryrun.go
	if got := Ref(o); got != "example.com/Widget shop/blue" {
		t.Errorf("got %s", got)
	}
}

// check that a difference on a Pod Istio injected is explained, and one on any other Pod isnt
func TestIstioRewrote(t *testing.T) {
	pod := func(ann map[string]string) *unstructured.Unstructured {
		o := &unstructured.Unstructured{}
		o.SetAPIVersion("v1")
		o.SetKind("Pod")
		o.SetNamespace("shop")
		o.SetName("api")
		o.SetAnnotations(ann)
		return o
	}
	injected := pod(map[string]string{"sidecar.istio.io/status": `{"containers":["istio-proxy"]}`})
	field := func(keys ...string) sdiff.Field { return sdiff.Field{Keys: keys} }
	rewritten := []sdiff.Field{
		field("f:spec", "f:containers", "n:api", "f:livenessProbe", "f:httpGet", "f:port"),
		field("f:spec", "f:initContainers", "n:proxy", "f:startupProbe", "f:httpGet", "f:path"),
		field("f:metadata", "f:annotations", "f:prometheus.io/port"),
		field("f:metadata", "f:generation"),
	}
	// invoking istioRewrote on an injected Pod whose probes and scrape annotations differ and checking if its explained, its defined in dryrun.go
	if istioRewrote(injected, rewritten) == "" {
		t.Error("injected Pod not explained")
	}
	// checking if a Pod Istio never injected isnt explained
	if got := istioRewrote(pod(nil), rewritten); got != "" {
		t.Errorf("plain Pod explained: %s", got)
	}
	// checking if generation alone isnt explained, it counts only alongside a probe or scrape annotation
	if got := istioRewrote(injected, []sdiff.Field{field("f:metadata", "f:generation")}); got != "" {
		t.Errorf("generation alone explained: %s", got)
	}
	// checking if an injected Pod whose image or another annotation differs isnt explained, Istio doesnt rewrite those
	for _, f := range []sdiff.Field{field("f:spec", "f:containers", "n:api", "f:image"), field("f:metadata", "f:annotations", "f:team")} {
		if got := istioRewrote(injected, append([]sdiff.Field{rewritten[0]}, f)); got != "" {
			t.Errorf("%v explained: %s", f.Keys, got)
		}
	}
}

// check that aws-auth differing only by the node role mappings the export recorded leaving out is explained, and one differing by anything else isnt
func TestNodeRolesLeftOut(t *testing.T) {
	const nodes = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const nodes2 = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes2\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const nodesMasters = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n    - system:masters\n"
	const fargate = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-fargate\n  username: system:node:{{SessionName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n    - system:node-proxier\n"
	const admin = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-admin\n  username: acme-admin\n  groups:\n    - system:masters\n"
	const ops = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-ops\n  username: acme-ops\n  groups:\n    - system:masters\n"
	cm := func(ns, name string, data map[string]any) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"data": data}}
		o.SetAPIVersion("v1")
		o.SetKind("ConfigMap")
		o.SetNamespace(ns)
		o.SetName(name)
		return o
	}
	// the same node role's name in another account, as a staging cluster built by the same Terraform as prod has, under another path, in another case, with no rolearn and with an STS session's
	const otherAccount = "- rolearn: arn:aws:iam::210987654321:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const otherPath = "- rolearn: arn:aws:iam::111122223333:role/eks/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const otherCase = "- rolearn: arn:aws:iam::111122223333:role/ACME-SHOP-NODES\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const noARN = "- username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	const session = "- rolearn: arn:aws:sts::111122223333:assumed-role/acme-shop-nodes/i-0abc\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:nodes\n"
	// export takes the source's data and gives back the export's copy and the role ARNs it recorded leaving out, invoking normalize.AWSAuthNodeRoles as export does, its defined in pkg/normalize/awsauth.go
	export := func(src map[string]any) (*unstructured.Unstructured, []string) {
		o := cm("kube-system", "aws-auth", maps.Clone(src))
		_, arns := normalize.AWSAuthNodeRoles(o.Object)
		return o, arns
	}
	// dryRun takes the live data and the export's copy, and gives back what a dry-run apply leaves, the export's keys over the live object's
	dryRun := func(live map[string]any, exp *unstructured.Unstructured) *unstructured.Unstructured {
		data := maps.Clone(live)
		e, _ := exp.Object["data"].(map[string]any)
		maps.Copy(data, e)
		return cm("kube-system", "aws-auth", data)
	}
	// unread is a mapRoles whose aliases add more than export reads, so it keeps it as written
	var unread strings.Builder
	unread.WriteString(nodes + admin + "  pad: &a [")
	for i := range 200 {
		if i > 0 {
			unread.WriteString(", ")
		}
		unread.WriteString("v")
	}
	unread.WriteString("]\n  padmore: [" + strings.TrimSuffix(strings.Repeat("*a, ", 60), ", ") + "]\n")
	for _, c := range []struct {
		name      string
		src, live map[string]any
		want      bool
	}{
		{"same as source", map[string]any{"mapRoles": nodes + fargate + admin}, map[string]any{"mapRoles": nodes + fargate + admin}, true},
		{"reindented", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": strings.ReplaceAll(nodes+admin, "    - ", "  - ")}, true},
		{"kept mapping changed", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": nodes + ops}, false},
		{"kept mapping removed", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": nodes}, false},
		{"mapUsers changed", map[string]any{"mapRoles": nodes + admin, "mapUsers": "- userarn: arn:aws:iam::111122223333:user/acme-a\n"}, map[string]any{"mapRoles": nodes + admin, "mapUsers": "- userarn: arn:aws:iam::111122223333:user/acme-b\n"}, false},
		{"mapAccounts changed", map[string]any{"mapRoles": nodes + admin, "mapAccounts": "- \"111122223333\"\n"}, map[string]any{"mapRoles": nodes + admin, "mapAccounts": "- \"444455556666\"\n"}, false},
		{"node mapping gained system:masters", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": nodesMasters + admin}, false},
		{"node mapping lost system:masters", map[string]any{"mapRoles": nodesMasters + admin}, map[string]any{"mapRoles": nodes + admin}, false},
		{"unread aliases", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": unread.String()}, false},
		{"key repeated in another case", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  RoleARN: arn:aws:iam::111122223333:role/acme-shop-ops\n  username: system:node:{{EC2PrivateDNSName}}\n  groups: [system:nodes]\n" + admin}, false},
		{"another cluster's node role", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": nodes2 + admin}, false},
		{"node role added after the export", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": nodes + nodes2 + admin}, false},
		{"source had no node mapping", map[string]any{"mapRoles": admin}, map[string]any{"mapRoles": nodes + admin}, false},
		{"same role name in another account", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": otherAccount + admin}, false},
		{"same role name under another path", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": otherPath + admin}, false},
		{"role ARN in another case", map[string]any{"mapRoles": nodes + admin}, map[string]any{"mapRoles": otherCase + admin}, false},
		{"node mapping with no rolearn", map[string]any{"mapRoles": nodes + noARN + admin}, map[string]any{"mapRoles": nodes + noARN + admin}, false},
		{"node mapping with an STS session's rolearn", map[string]any{"mapRoles": nodes + session + admin}, map[string]any{"mapRoles": nodes + session + admin}, false},
	} {
		exp, recorded := export(c.src)
		live := cm("kube-system", "aws-auth", c.live)
		// invoking nodeRolesLeftOut with the export's copy and the roles it recorded, its defined in dryrun.go
		if got := nodeRolesLeftOut(live, dryRun(c.live, exp), recorded); (got != "") != c.want {
			t.Errorf("%s: explained %q, want explained %v", c.name, got, c.want)
		}
	}
	live := cm("kube-system", "aws-auth", map[string]any{"mapRoles": nodes + fargate + admin})
	exp, recorded := export(live.Object["data"].(map[string]any))
	// checking if its explained naming both roles
	got := nodeRolesLeftOut(live, dryRun(live.Object["data"].(map[string]any), exp), recorded)
	if !strings.Contains(got, "acme-shop-fargate, acme-shop-nodes") {
		t.Errorf("node roles left out not explained: %q", got)
	}
	// checking if a role's name with a bidi override is named without it, the explanation reaches the terminal
	crafted := cm("kube-system", "aws-auth", map[string]any{"mapRoles": strings.Replace(nodes, "acme-shop-nodes", "acme\u202eshop-nodes", 1) + admin})
	cexp, crecorded := export(crafted.Object["data"].(map[string]any))
	if got := nodeRolesLeftOut(crafted, dryRun(crafted.Object["data"].(map[string]any), cexp), crecorded); got == "" || strings.ContainsRune(got, '\u202e') {
		t.Errorf("crafted role name: %q", got)
	}
	// checking if the live object wasnt changed on the way
	if live.Object["data"].(map[string]any)["mapRoles"] != nodes+fargate+admin {
		t.Error("live aws-auth changed")
	}
	// checking if an export recording role names, not ARNs, isnt explained
	if got := nodeRolesLeftOut(live, dryRun(live.Object["data"].(map[string]any), exp), []string{"acme-shop-fargate", "acme-shop-nodes"}); got != "" {
		t.Errorf("export recording role names explained: %s", got)
	}
	// checking if the explanation names the roles without their account
	if strings.Contains(got, "111122223333") {
		t.Errorf("explanation names the account: %s", got)
	}
	// checking if an export from an earlier version, which recorded no roles, isnt explained
	if got := nodeRolesLeftOut(live, dryRun(live.Object["data"].(map[string]any), exp), nil); got != "" {
		t.Errorf("export without recorded roles explained: %s", got)
	}
	// checking if a translation's annotation on the result alone doesnt stop it being explained
	marked := dryRun(live.Object["data"].(map[string]any), exp)
	marked.SetAnnotations(map[string]string{capability.TranslationAnnotation: "te2g"})
	if got := nodeRolesLeftOut(live, marked, recorded); got == "" {
		t.Error("translated aws-auth not explained")
	}
	// checking if a label difference isnt explained
	labeled := dryRun(live.Object["data"].(map[string]any), exp)
	labeled.SetLabels(map[string]string{"app": "shop"})
	if got := nodeRolesLeftOut(live, labeled, recorded); got != "" {
		t.Errorf("label difference explained: %s", got)
	}
	// checking if another ConfigMap with the same data isnt explained
	shopLive := cm("shop", "aws-auth", map[string]any{"mapRoles": nodes + admin})
	if got := nodeRolesLeftOut(shopLive, cm("shop", "aws-auth", map[string]any{"mapRoles": admin}), []string{"arn:aws:iam::111122223333:role/acme-shop-nodes"}); got != "" {
		t.Errorf("shop/aws-auth explained: %s", got)
	}
}

// kustomization takes resource paths and gives back the yaml of a kustomization listing them
func kustomization(resources ...string) string {
	return "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [" + strings.Join(resources, ", ") + "]\n"
}

// podUpdateRejected builds the API server's answer to changing a Pod's spec, an Invalid error with its message
func podUpdateRejected() error {
	err := apierrors.NewInvalid(schema.GroupKind{Kind: "Pod"}, "debug", nil)
	err.ErrStatus.Message = `Pod "debug" is invalid: spec: Forbidden: pod updates may not change fields other than ...`
	return err
}

// check that every golden export builds, and what verify checks never includes the ExternalSecrets, which arent applied
func TestBuildCorpus(t *testing.T) {
	// finding each golden export of the corpus
	roots, err := filepath.Glob("../../testdata/corpus/*/expected/repo")
	// checking if theres no corpus
	if err != nil || len(roots) == 0 {
		t.Fatalf("no corpus: %v", err)
	}
	// building each export
	for _, repo := range roots {
		// invoking ClusterRoot to find its cluster's directory, its defined in dryrun.go
		root, err := ClusterRoot(repo)
		if err != nil {
			t.Fatal(err)
		}
		// invoking buildSealed to build it as verify does, its defined in dryrun.go
		objs, err := buildSealed(root, root)
		if err != nil {
			t.Errorf("%s: %v", repo, err)
			continue
		}
		// checking that no ExternalSecret is in what was built
		for _, o := range objs {
			// checking if this object is an ExternalSecret
			if o.GetKind() == "ExternalSecret" {
				t.Errorf("%s: %s would be verified", repo, Ref(o))
			}
		}
	}
}

// check that a CRD in the export that the cluster lacks is reported, and its custom resources say why their type isnt served
func TestMissingCRDs(t *testing.T) {
	// an export with a Widget CRD and a Widget
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml":      kustomization("crds", "namespaces/shop"),
		"crds/kustomization.yaml": kustomization("widgets.example.com.yaml"),
		"crds/widgets.example.com.yaml": "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: widgets.example.com}\n" +
			"spec: {group: example.com, names: {kind: Widget, plural: widgets}, scope: Namespaced}\n",
		"namespaces/shop/kustomization.yaml": kustomization("widget.yaml"),
		"namespaces/shop/widget.yaml":        "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w, namespace: shop}\n",
	})
	// a mapper that serves CRDs but not Widgets
	m := mapper().(*meta.DefaultRESTMapper)
	m.Add(crdGVK, meta.RESTScopeRoot)
	// invoking Verify against a cluster with no CRD, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: fakeCluster{}, Mapper: m}.Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the Widget CRD is reported missing
	if len(report.MissingCRDs) != 1 || report.MissingCRDs[0] != "widgets.example.com" {
		t.Errorf("missing CRDs %v", report.MissingCRDs)
	}
	var widget *Diff
	// finding the Widget's diff
	for i, d := range report.Diffs {
		// checking if this diff is the Widget's
		if d.Ref == "example.com/Widget shop/w" {
			widget = &report.Diffs[i]
		}
	}
	// checking if the Widget's diff names its missing CRD
	if widget == nil || !strings.Contains(widget.Paths[0], "its CustomResourceDefinition widgets.example.com is in crds/ but not in the cluster yet") {
		t.Errorf("widget diff %+v (all: %+v)", widget, report.Diffs)
	}
}

// check that status a controller changes between the read and the dry-run, like a Pod starting, isnt a difference, an apply never changes it
func TestStatusIgnored(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("cm.yaml"),
		"cm.yaml":            manifest("ConfigMap", "c"),
	})
	// a live object whose status a controller changes before the dry-run comes back
	live, after := cm("c", "v", "1"), cm("c", "v", "2")
	live.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}}
	after.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	report, err := DryRunVerifier{Cluster: fakeCluster{live: map[string]*unstructured.Unstructured{"c": live},
		results: map[string]*unstructured.Unstructured{"c": after}}, Mapper: mapper()}.Verify(context.Background(), repo)
	// checking if the run failed or the object isnt clean
	if err != nil || report.Clean != 1 {
		t.Errorf("%v %+v", err, report)
	}
}

// check that a broken connection is retried and an answer from the API server isnt
func TestRetry(t *testing.T) {
	calls := 0
	// reset fails with a connection reset twice, then succeeds
	reset := func() (*unstructured.Unstructured, error) {
		calls++
		// checking if its one of the first two calls
		if calls < 3 {
			return nil, fmt.Errorf("read tcp: %w", syscall.ECONNRESET)
		}
		return &unstructured.Unstructured{}, nil
	}
	// invoking retry and checking if it succeeded on the third call, its defined in dryrun.go
	if _, err := retry(context.Background(), reset); err != nil || calls != 3 {
		t.Errorf("connection reset: %v after %d calls", err, calls)
	}
	calls = 0
	// notFound answers not found every time
	notFound := func() (*unstructured.Unstructured, error) {
		calls++
		return nil, apierrors.NewNotFound(schema.GroupResource{}, "x")
	}
	// checking if not found came back after one call
	if _, err := retry(context.Background(), notFound); !apierrors.IsNotFound(err) || calls != 1 {
		t.Errorf("not found: %v after %d calls", err, calls)
	}
}

// check that a resource the credentials may not patch is not checked, out of the count and failing the run, and that with -n only that namespace is checked
func TestNotCheckedAndNamespaces(t *testing.T) {
	// a ConfigMap in another namespace, for -n
	other := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: elsewhere, namespace: prod}\ndata: {k: v}\n"
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("a.yaml", "b.yaml", "elsewhere.yaml"),
		"a.yaml":             manifest("ConfigMap", "a"),
		"b.yaml":             manifest("ConfigMap", "b"),
		"elsewhere.yaml":     other,
	})
	// the dry-run of b is forbidden
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "b", errors.New("cannot patch"))
	cluster := fakeCluster{
		live:    map[string]*unstructured.Unstructured{"a": cm("a", "k", "v"), "b": cm("b", "k", "v"), "elsewhere": cm("elsewhere", "k", "v")},
		results: map[string]*unstructured.Unstructured{"a": cm("a", "k", "v"), "elsewhere": cm("elsewhere", "k", "v")},
		errs:    map[string]error{"b": forbidden},
	}
	// invoking Verify on every namespace of the export, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: cluster, Mapper: mapper()}.Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	// checking if b is out of the count and listed as not checked for patch
	if report.Total != 2 || report.Clean != 2 || len(report.NotChecked) != 1 || report.NotChecked[0].Kind != KindNotChecked ||
		!strings.Contains(report.NotChecked[0].Paths[0], "may not patch") {
		t.Errorf("report = %+v", report)
	}
	// checking if the run passed with a resource not checked
	if report.Passed() {
		t.Error("a run with a resource not checked passed")
	}
	// verifying again with -n prod
	report, err = DryRunVerifier{Cluster: cluster, Mapper: mapper(), Namespaces: []string{"prod"}}.Verify(context.Background(), repo)
	// checking if only the prod ConfigMap was checked and the run passed
	if err != nil || report.Total != 1 || report.Clean != 1 || len(report.NotChecked) != 0 || !report.Passed() {
		t.Errorf("-n prod: %v %+v", err, report)
	}
	// verifying again with an empty namespace, which is refused rather than checking the wrong resources
	report, err = DryRunVerifier{Cluster: cluster, Mapper: mapper(), Namespaces: []string{"prod", ""}}.Verify(context.Background(), repo)
	if err == nil || report != nil || err.Error() != "namespaces has an empty value" {
		t.Errorf("empty namespace: %v %+v", err, report)
	}
}

// check that RBAC's escalation check on the dry-run is told apart from a refused patch, as the API server words it
func TestNotCheckedEscalation(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("a.yaml", "b.yaml"),
		"a.yaml":             manifest("ConfigMap", "a"),
		"b.yaml":             manifest("ConfigMap", "b"),
	})
	// the dry-run of a is refused by the escalation check, b's by a plain refused patch
	escalation := apierrors.NewForbidden(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "roles"}, "a",
		errors.New(`user "acme" (groups=["system:authenticated"]) is attempting to grant RBAC permissions not currently held`))
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "b", errors.New("cannot patch"))
	cluster := fakeCluster{
		live: map[string]*unstructured.Unstructured{"a": cm("a", "k", "v"), "b": cm("b", "k", "v")},
		errs: map[string]error{"a": escalation, "b": forbidden},
	}
	// invoking Verify, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: cluster, Mapper: mapper()}.Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{}
	// going through what wasnt checked, keeping what each was refused
	for _, d := range report.NotChecked {
		refused[d.Ref] = d.Refused
		// checking if the escalation one names escalate and bind
		if d.Refused == RefusedEscalate && (!strings.Contains(d.Paths[0], "escalate") || !strings.Contains(d.Paths[0], "bind")) {
			t.Errorf("escalation paths = %v", d.Paths)
		}
	}
	// checking if a counts as the escalation check and b as a refused patch
	if len(refused) != 2 || refused[report.NotChecked[0].Ref] == refused[report.NotChecked[1].Ref] {
		t.Errorf("refused = %v", refused)
	}
	escalates := 0
	for _, r := range refused {
		if r == RefusedEscalate {
			escalates++
		}
	}
	if escalates != 1 {
		t.Errorf("refused = %v, want one escalate", refused)
	}
}

// check that an export listing remote resources is refused before kustomize would clone them
func TestLocalOnly(t *testing.T) {
	// each kustomization body, and whether verify must refuse it, remote references in every field that names files, and URLs in fields that never name files
	for body, remote := range map[string]bool{
		"resources:\n- configmap/a.yaml\n- ../base\n- deployment.apps/web.yaml\n":  false,
		"resources:\n- https://github.com/acme/x//deploy?ref=v1\n":                 true,
		"resources:\n- github.com/acme/x/deploy\n":                                 true,
		"resources:\n- git@github.com:acme/x.git\n":                                true,
		"resources:\n- ssh://git@host/x\n":                                         true,
		"resources:\n- git::https://example.com/x.git\n":                           true,
		"resources:\n- deploy@example.com:org/repo\n":                              true,
		"resources:\n- HTTPS://example.com/x.yaml\n":                               true,
		"components:\n- https://example.com/c\n":                                   true,
		"patches:\n- path: https://example.com/p.yaml\n":                           true,
		"configMapGenerator:\n- name: c\n  files:\n  - https://example.com/f\n":    true,
		"transformers:\n- github.com/acme/t\n":                                     true,
		"openapi:\n  path: http://example.com/schema.json\n":                       true,
		"crds:\n- file:///etc/crd.yaml\n":                                          true,
		"commonAnnotations:\n  source: https://github.com/acme/x\n":                false,
		"patches:\n- patch: |-\n    - op: add\n      value: https://example.com\n": false,
	} {
		// writing each body as the export's kustomization
		root := t.TempDir()
		k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n" + body
		if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte(k), 0o600); err != nil {
			t.Fatal(err)
		}
		// invoking localOnly and checking if it refused exactly the remote ones, its defined in dryrun.go
		if err := localOnly(root); (err != nil) != remote {
			t.Errorf("%q: err = %v, want refused %v", body, err, remote)
		}
	}
}

// check that localOnly names a remote ref without the credential in it
func TestLocalOnlyHidesCredentials(t *testing.T) {
	root := t.TempDir()
	k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n- https://deploy:tok3n-value@github.com/acme/shop//base?sig=q-tok3n-value\n"
	if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte(k), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking localOnly, its defined in dryrun.go
	err := localOnly(root)
	if err == nil || !strings.Contains(err.Error(), "names https://github.com/acme/shop//base,") ||
		strings.Contains(err.Error(), "tok3n-value") {
		t.Errorf("got %v, want the ref named without its credential", err)
	}
}

// check that a symlink anywhere in the export is refused, a file or a directory, since it could lead kustomize out of the export
func TestLocalOnlyRefusesSymlinks(t *testing.T) {
	// checking if its Windows, where symlinks need privileges
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	outside := t.TempDir()
	// trying a symlink named as a directory and one named as a file
	for _, link := range []string{"linked-dir", "linked.yaml"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte("resources: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// linking to a directory outside the export
		if err := os.Symlink(outside, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
		// checking if the symlink was refused
		if err := localOnly(root); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("%s: err = %v, want a symlink refusal", link, err)
		}
	}
}

// check that kustomize builds from a sealed copy, so a kustomization reaching outside the export cant build what it finds there
func TestBuildIsSealed(t *testing.T) {
	// an export whose kustomization lists a directory beside it, outside the export, holding a ConfigMap
	parent := t.TempDir()
	root, outside := filepath.Join(parent, "export"), filepath.Join(parent, "outside")
	// writing both kustomizations
	for dir, k := range map[string]string{root: "resources:\n- ../outside\n", outside: "resources:\n- cm.yaml\n"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(k), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// writing the ConfigMap outside the export
	if err := os.WriteFile(filepath.Join(outside, "cm.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: stolen\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking buildSealed on the export, its defined in dryrun.go
	objs, err := buildSealed(root, root)
	// checking if the build reached outside the export
	if err == nil {
		t.Fatalf("built %d objects from outside the export", len(objs))
	}
	// checking if the error names the real directory, not the sealed copy's
	if !strings.Contains(err.Error(), root) {
		t.Errorf("the error does not name the real directory: %v", err)
	}
}

// accessCluster is a fakeCluster that also answers whether patch is allowed, per namespace
type accessCluster struct {
	// fakeCluster for the live objects and the dry-runs
	fakeCluster
	// the namespaces where patch is allowed
	allowed map[string]bool
	// counts each question, shared between clusters
	asked *int
}

// CanPatch takes a namespace and answers from allowed, counting the question, for AccessChecker
func (a accessCluster) CanPatch(_ context.Context, _ schema.GroupVersionResource, namespace string) (bool, error) {
	*a.asked++
	return a.allowed[namespace], nil
}

// check that verify stops at once with errNoPatch when the credentials may patch no type in the export, goes on when they may patch something, and asks about each type and namespace once
func TestPatchPreflight(t *testing.T) {
	// an export of two ConfigMaps in shop
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("a.yaml", "b.yaml"),
		"a.yaml":             manifest("ConfigMap", "a"),
		"b.yaml":             manifest("ConfigMap", "b"),
	})
	live := map[string]*unstructured.Unstructured{"a": cm("a", "k", "v"), "b": cm("b", "k", "v")}
	asked := 0
	// a cluster that allows patch nowhere
	none := accessCluster{fakeCluster: fakeCluster{live: live, results: live}, asked: &asked}
	// invoking Verify and checking if it stops with errNoPatch, its defined in dryrun.go
	if _, err := (DryRunVerifier{Cluster: none, Mapper: mapper()}).Verify(context.Background(), repo); !errors.Is(err, errNoPatch) {
		t.Errorf("no patch anywhere: err %v, want errNoPatch", err)
	}
	// checking if it asked once, about the one type in the one namespace
	if asked != 1 {
		t.Errorf("asked %d times about one type in one namespace, want 1", asked)
	}
	// a cluster that allows patch in shop
	some := accessCluster{fakeCluster: fakeCluster{live: live, results: live}, allowed: map[string]bool{"shop": true}, asked: &asked}
	// checking if verify goes on and both are clean
	if report, err := (DryRunVerifier{Cluster: some, Mapper: mapper()}).Verify(context.Background(), repo); err != nil || report.Clean != 2 {
		t.Errorf("patch allowed: %v %+v", err, report)
	}
}

// check that an object a GitOps tool rewrote after the translation was applied, differing only in the translation's annotation, is explained, and that any other difference isnt
func TestMarkOnlyAfterGitOps(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("cm.yaml"),
		"cm.yaml":            manifest("ConfigMap", "c"),
	})
	exported := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	// building a live object kustomize-controller wrote after the export, and the dry-run's result, which adds the translation's annotation and the value v2
	run := func(value string) Diff {
		live := cm("c", "v", "1")
		live.Object["metadata"].(map[string]any)["managedFields"] = []any{map[string]any{"manager": "kustomize-controller", "operation": "Apply", "time": "2026-12-10T21:03:00Z"}}
		after := cm("c", value, "1")
		after.SetAnnotations(map[string]string{capability.TranslationAnnotation: "ta2g-14a80ac1"})
		report, err := DryRunVerifier{Cluster: fakeCluster{live: map[string]*unstructured.Unstructured{"c": live},
			results: map[string]*unstructured.Unstructured{"c": after}}, Mapper: mapper(), ExportedAt: exported}.Verify(context.Background(), repo)
		// checking if the run failed or found other than one difference
		if err != nil || len(report.Diffs) != 1 {
			t.Fatalf("%v %+v", err, report)
		}
		return report.Diffs[0]
	}
	// checking if the annotation alone is explained, naming who rewrote it
	if d := run("v"); !strings.Contains(d.Explanation, "kustomize-controller") {
		t.Errorf("annotation only: explanation %q", d.Explanation)
	}
	// checking if a value that differs too stays unexplained
	if d := run("v2"); d.Explanation != "" {
		t.Errorf("value differs too: explanation %q", d.Explanation)
	}
}

// check that an Argo CD Application whose operation the application controller wrote during the check is explained, and one a person wrote with kubectl isnt
func TestArgoOperationExplained(t *testing.T) {
	app := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: guestbook, namespace: argocd}\nspec: {project: default}\n"
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"}, meta.RESTScopeNamespace)
	// building a live Application with an operation the manager wrote, and the dry-run's result after the sync ended and the operation went, verifying the export object given
	runExport := func(exported, manager string) Diff {
		repo := writeRepo(t, map[string]string{
			"kustomization.yaml": kustomization("app.yaml"),
			"app.yaml":           exported,
		})
		live := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata":  map[string]any{"name": "guestbook", "namespace": "argocd"},
			"spec":      map[string]any{"project": "default"},
			"operation": map[string]any{"initiatedBy": map[string]any{"automated": true}, "sync": map[string]any{"prune": true}},
		}}
		after := live.DeepCopy()
		delete(after.Object, "operation")
		live.SetManagedFields([]metav1.ManagedFieldsEntry{
			{Manager: "kubectl-client-side-apply", Operation: metav1.ManagedFieldsOperationUpdate, FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:project":{}}}`)},
			{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, FieldsV1: metav1.NewFieldsV1(`{"f:operation":{".":{},"f:initiatedBy":{},"f:sync":{}}}`)},
		})
		report, err := DryRunVerifier{Cluster: fakeCluster{live: map[string]*unstructured.Unstructured{"guestbook": live},
			results: map[string]*unstructured.Unstructured{"guestbook": after}}, Mapper: m}.Verify(context.Background(), repo)
		// checking if the run failed or found other than one difference
		if err != nil || len(report.Diffs) != 1 {
			t.Fatalf("%v %+v", err, report)
		}
		return report.Diffs[0]
	}
	run := func(manager string) Diff { return runExport(app, manager) }
	// checking if the controller's operation is explained, naming the controller
	if d := run("argocd-application-controller"); !strings.Contains(d.Explanation, "argocd-application-controller") {
		t.Errorf("controller's operation: explanation %q", d.Explanation)
	}
	// checking if an operation a person wrote stays unexplained
	if d := run("kubectl-edit"); d.Explanation != "" {
		t.Errorf("person's operation: explanation %q", d.Explanation)
	}
	// checking if an export object that sets operation itself stays unexplained, the export drops it, so it was written by hand
	if d := runExport(app+"operation: {sync: {prune: true}}\n", "argocd-application-controller"); d.Explanation != "" {
		t.Errorf("hand-written operation: explanation %q", d.Explanation)
	}
}

// check that a bare labels entry isnt named as the owner of a label, owns would take its empty map as owning every key in it
func TestOwnersSkipEmptyEntry(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "settings", "labels": map[string]any{"team": "shop"}}}}
	live.SetManagedFields([]metav1.ManagedFieldsEntry{
		{Manager: "acme-ci", Operation: metav1.ManagedFieldsOperationApply, FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":{"f:team":{}}}}`)},
		{Manager: "kubectl-label", Operation: metav1.ManagedFieldsOperationUpdate, FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":{}}}`)},
	})
	// invoking ownership and owners, theyre defined in dryrun.go
	got := ownership(live).owners([]string{"f:metadata", "f:labels", "f:team"})
	if len(got) != 1 || got[0].Manager != "acme-ci" {
		t.Errorf("owners %v, want only acme-ci", got)
	}
}

// check that a kustomization that doesnt parse is refused without any of its content, since yaml's own message can quote a value
func TestLocalOnlyParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	cases := map[string]string{
		"a scalar":         v + "\n",
		"a list":           "- " + v + "\n",
		"a complex key":    "? {" + v + ": x}\n: y\n",
		"a bad indent":     "resources:\n- a\n  " + v + ": b\n",
		"a tab":            "resources:\n\t- " + v + "\n",
		"an unclosed flow": "resources: [" + v + "\n",
	}
	for name, k := range cases {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte(k), 0o600); err != nil {
			t.Fatal(err)
		}
		// invoking localOnly, its defined in dryrun.go
		err := localOnly(root)
		if err == nil || strings.Contains(err.Error(), v) || strings.Contains(err.Error(), v[4:12]) ||
			!strings.Contains(err.Error(), filepath.Join(root, "kustomization.yaml")) {
			t.Errorf("%s: got %v, want the path without the content", name, err)
		}
	}
}

// check that a kustomization kustomize cant build is refused without kustomize's own message, which can echo a generator literal, a patch or a value
func TestBuildErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	secret := "apiVersion: v1\nkind: Secret\nmetadata: {name: s}\n"
	cases := map[string]map[string]string{
		"a literal without =":         {"kustomization.yaml": "secretGenerator:\n- name: s\n  literals: [" + v + "]\n"},
		"a patch that doesnt parse":   {"kustomization.yaml": "resources: [s.yaml]\npatches:\n- patch: |\n    " + secret[:len(secret)-1] + "\n    stringData: [" + v + "\n"},
		"a complex key in a resource": {"kustomization.yaml": "resources: [s.yaml]\n", "s.yaml": secret + "stringData:\n  ? {t: " + v + "}\n  : y\n"},
		"an unknown key":              {"kustomization.yaml": v + ": x\n"},
	}
	for name, files := range cases {
		root := t.TempDir()
		// writing each file of the export
		for f, body := range files {
			if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// invoking buildSealed to build it as verify does, its defined in dryrun.go
		_, err := buildSealed(root, root)
		if err == nil || strings.Contains(err.Error(), v[4:12]) ||
			!strings.Contains(err.Error(), "kustomize can't build it") && !strings.Contains(err.Error(), "content left out") {
			t.Errorf("%s: got %v, want the directory without kustomize's message", name, err)
		}
	}
}

// check that a kustomization kustomize panics on is refused with a fixed reason, not a crash or the panic's text, which can quote a value
func TestBuildPanicHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	cases := map[string]map[string]string{
		"annotations as a list": {
			"kustomization.yaml": "resources: [c.yaml]\n",
			"c.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n  annotations:\n  - " + v + "\n",
		},
	}
	for name, files := range cases {
		root := t.TempDir()
		// writing each file of the export
		for f, body := range files {
			if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// invoking Build to build it as verify does, its defined in dryrun.go
		_, err := Build(root, root)
		if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), root) {
			t.Errorf("%s: got %v, want the directory without the content", name, err)
		}
	}
}

// check that an export naming an openapi schema is refused, since kustomize panics on a bad one and keeps it for every later build
func TestLocalOnlyRefusesOpenAPI(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte("openapi:\n  path: o.yaml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking localOnly, its defined in dryrun.go
	if err := localOnly(root); err == nil || !strings.Contains(err.Error(), "openapi") {
		t.Errorf("got %v, want openapi refused", err)
	}
}

// check that a Service the export leaves without a type, so ClusterIP, fails against a live ExternalName Service, though the dry-run keeps the live type, the chaos hunt's CH-6
// and that a live type of ClusterIP, the default, and replicas a scaler set, stay clean
func TestOmittedDefaultDiffers(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("web.yaml", "api.yaml"),
		"web.yaml":           "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {ports: [{port: 80}], selector: {app: web}}\n",
		"api.yaml":           "apiVersion: v1\nkind: Service\nmetadata: {name: api, namespace: shop}\nspec: {ports: [{port: 80}], selector: {app: api}}\n",
	})
	svc := func(name, typ string) *unstructured.Unstructured {
		spec := map[string]any{"ports": []any{map[string]any{"port": int64(80)}}, "selector": map[string]any{"app": name}, "type": typ}
		// checking if its ExternalName, if so it points outside the cluster, as kubectl create service externalname makes it
		if typ == "ExternalName" {
			spec["externalName"] = "example.com"
		}
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{"name": name, "namespace": "shop", "managedFields": []any{map[string]any{"manager": "kubectl-create"}}}, "spec": spec}}
	}
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Service"}, meta.RESTScopeNamespace)
	// the dry-run gives back the live object, a server-side apply keeps a type it isnt sent
	cluster := fakeCluster{live: map[string]*unstructured.Unstructured{"web": svc("web", "ExternalName"), "api": svc("api", "ClusterIP")}}
	report, err := DryRunVerifier{Cluster: cluster, Mapper: m}.Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	// checking the ExternalName Service is the only difference, on its type, with the live value and the default
	if len(report.Diffs) != 1 {
		t.Fatalf("diffs %+v, want web's type only", report.Diffs)
	}
	d := report.Diffs[0]
	if d.Ref != "Service shop/web" || d.Kind != KindChanged || len(d.Fields) != 1 || d.Fields[0].Path != "spec.type" ||
		d.Fields[0].Cluster != "ExternalName" || d.Fields[0].Export != "ClusterIP" || d.Explanation != "" {
		t.Errorf("web: %+v", d)
	}
	// checking the run fails, it passed before
	if report.Passed() {
		t.Error("passed with a Service whose type the export would change")
	}
	// checking replicas a scaler set arent counted, the export leaves them out for it
	dep := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"selector": map[string]any{}}}}
	live := dep.DeepCopy()
	live.Object["spec"].(map[string]any)["replicas"] = int64(5)
	if got := defaultsDiffer(dep, live); len(got) != 0 {
		t.Errorf("replicas a scaler set: %+v", got)
	}
}

// TestStatefulSetStrategyForms checks a StatefulSet whose update strategy is in any form a Kubernetes version defaults it to passes, as the CI round trip on 1.37 failed
// and one with another strategy differs once
func TestStatefulSetStrategyForms(t *testing.T) {
	sts := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "db", "namespace": "shop"}, "spec": map[string]any{"serviceName": "db", "selector": map[string]any{}}}}
	withStrategy := func(s map[string]any) *unstructured.Unstructured {
		live := sts.DeepCopy()
		live.Object["spec"].(map[string]any)["updateStrategy"] = s
		return live
	}
	// going through each form the default takes, 1.37's first
	for _, s := range []map[string]any{
		{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(0), "maxUnavailable": int64(1)}},
		{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(0)}},
		{"type": "RollingUpdate"},
	} {
		if got := defaultsDiffer(sts, withStrategy(s)); len(got) != 0 {
			t.Errorf("default strategy %v: %+v", s, got)
		}
	}
	// checking OnDelete differs, on one field
	got := defaultsDiffer(sts, withStrategy(map[string]any{"type": "OnDelete"}))
	if len(got) != 1 || got[0].Path != "spec.updateStrategy" {
		t.Errorf("OnDelete: %+v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
