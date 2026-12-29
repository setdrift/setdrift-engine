// tests that every component the profile can list is classed as one v0.6.1 listed or one it didnt, so diff leaves out each new one against an older snapshot

package profile

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// v061Components are the 48 names v0.6.1's profile could list, every one from its components list, read from pkg/profile/components.go at the v0.6.1 tag
var v061Components = []string{
	"argo-cd", "aws-ebs-csi-driver", "aws-efs-csi-driver", "aws-load-balancer-controller", "aws-vpc-cni", "azure-cni", "azuredisk-csi-driver",
	"calico", "cert-manager", "cilium", "cluster-autoscaler", "contour", "coredns", "datadog", "envoy-gateway", "external-dns", "external-secrets",
	"flannel", "fluent-bit", "flux", "gatekeeper", "gcp-pd-csi-driver", "gke-dataplane-v2", "gke-netd", "grafana-alloy", "haproxy-ingress",
	"ingress-nginx", "istio", "karpenter", "keda", "kindnet", "kong", "kube-dns", "kube-proxy", "kyverno", "linkerd", "local-path-provisioner",
	"longhorn", "metrics-server", "opentelemetry-collector", "prometheus-operator", "rook-ceph", "secrets-store-csi-driver", "traefik", "vault",
	"velero", "vertical-pod-autoscaler", "weave",
}

// listedNames reads the package's own source and gives back the name of every known it writes, the ones written as known{...} and those in a list or map of known
// every component the profile lists goes through addComponent as a known, so these are all the names it can list
func listedNames(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	fset := token.NewFileSet()
	// going through the package's files, leaving out its tests
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		fileNames(t, fset, f, names)
	}
	return names
}

// fileNames takes a parsed file and adds the name of every known it writes, written as known{...} or in a literal whose type holds known, like []known, []*known or map[string][]known
func fileNames(t *testing.T, fset *token.FileSet, f *ast.File, names map[string]bool) {
	t.Helper()
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		// checking what the literal is, a known, or a list or map holding known with their types left out
		switch typ := lit.Type.(type) {
		case *ast.Ident:
			if typ.Name == "known" {
				addName(t, fset, lit, names)
			}
		case *ast.ArrayType, *ast.MapType:
			addHeld(t, fset, typ, lit, names)
		}
		return true
	})
}

// holdsKnown tells if a type expression is known or holds it, as a pointer, a list's element or a map's value, at any depth
func holdsKnown(e ast.Expr) bool {
	switch typ := e.(type) {
	case *ast.Ident:
		return typ.Name == "known"
	case *ast.StarExpr:
		return holdsKnown(typ.X)
	case *ast.ArrayType:
		return holdsKnown(typ.Elt)
	case *ast.MapType:
		return holdsKnown(typ.Value)
	}
	return false
}

// addHeld takes a type expression and a value of it and adds the name of every known the value holds, going into lists and maps whose elements have their types left out
func addHeld(t *testing.T, fset *token.FileSet, typ, e ast.Expr, names map[string]bool) {
	t.Helper()
	// checking if the type holds no known, if so theres no name in it
	if !holdsKnown(typ) {
		return
	}
	// checking if its written &known{...}, if so the literal is what's read
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	switch typ := typ.(type) {
	case *ast.Ident:
		addName(t, fset, e, names)
	case *ast.StarExpr:
		addHeld(t, fset, typ.X, e, names)
	case *ast.ArrayType, *ast.MapType:
		lit, ok := e.(*ast.CompositeLit)
		if !ok {
			t.Fatalf("%s: a list or map of known that isn't written out, so its names can't be read", fset.Position(e.Pos()))
		}
		for _, el := range lit.Elts {
			// checking if its a map, if so each value is read
			if m, ok := typ.(*ast.MapType); ok {
				addHeld(t, fset, m.Value, el.(*ast.KeyValueExpr).Value, names)
			} else {
				addHeld(t, fset, typ.(*ast.ArrayType).Elt, el, names)
			}
		}
	}
}

// addName takes a known literal and adds its name, by its name field or its second element, an empty known like recognize's has none
func addName(t *testing.T, fset *token.FileSet, e ast.Expr, names map[string]bool) {
	t.Helper()
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		t.Fatalf("%s: a known that isn't written out, so its name can't be read", fset.Position(e.Pos()))
	}
	var name ast.Expr
	for i, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if kv.Key.(*ast.Ident).Name == "name" {
				name = kv.Value
			}
		} else if i == 1 {
			name = el
		}
	}
	if name == nil {
		return
	}
	s, ok := name.(*ast.BasicLit)
	if !ok || s.Kind != token.STRING {
		t.Fatalf("%s: a known whose name isn't a string literal", fset.Position(name.Pos()))
	}
	v, _ := strconv.Unquote(s.Value)
	names[v] = true
}

// check that fileNames reads the name of every known however its written, alone, in a list, through a pointer and in a map of lists
func TestFileNames(t *testing.T) {
	const src = `package profile

var (
	one    = known{role: "cni", name: "one"}
	list   = []known{{"cni", "list", "x"}}
	ptrs   = []*known{{role: "cni", name: "ptr"}, &known{role: "cni", name: "amp"}}
	nested = map[string][]known{"a": {{role: "cni", name: "nested"}}}
	deeper = map[string]map[string][]*known{"a": {"b": {{role: "cni", name: "deeper"}}}}
	other  = map[string][]string{"a": {"not-a-name"}}
)
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	fileNames(t, fset, f, names)
	want := []string{"amp", "deeper", "list", "nested", "one", "ptr"}
	got := make([]string, 0, len(names))
	for n := range names {
		got = append(got, n)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("names %v, want %v", got, want)
	}
}

// check that every name the profile can list is either one v0.6.1 listed or in newComponents, never both, and that both lists name only what it can list
func TestComponentsClassified(t *testing.T) {
	listed := listedNames(t)
	old := map[string]bool{}
	for _, n := range v061Components {
		old[n] = true
	}
	added := NewComponents()
	if len(added) != len(newComponents) {
		t.Errorf("newComponents names %d components, %d of them different", len(newComponents), len(added))
	}
	sorted := make([]string, 0, len(listed))
	for n := range listed {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	for _, n := range sorted {
		switch {
		case old[n] && added[n]:
			t.Errorf("%s is in v0.6.1's components and in newComponents, it's one or the other", n)
		case !old[n] && !added[n]:
			t.Errorf("%s isn't classed, add it to newComponents in since.go, v0.6.1 never listed it", n)
		}
	}
	for n := range old {
		if !listed[n] {
			t.Errorf("v0.6.1's %s isn't a name the profile lists anymore", n)
		}
	}
	for n := range added {
		if !listed[n] {
			t.Errorf("newComponents names %s, which the profile never lists", n)
		}
	}
	// every feature read from a kind came after v0.6.1
	for _, k := range featureKinds {
		if !added[k.name] {
			t.Errorf("feature %s read from a kind isn't in newComponents", k.name)
		}
	}
}

// check that AsCurrent renames only the cloud's own workloads, keeps a name listed twice once renamed once, renames the network plugin with it and leaves the profile it was given as it was
func TestAsCurrent(t *testing.T) {
	p := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: "cilium, gke-dataplane-v2"}, Components: []*snapshotv1alpha1.ProfileComponent{
		{Role: "cni", Name: "cilium", Workload: "apps/DaemonSet kube-system/anetd-xl"},
		{Role: "cni", Name: "gke-dataplane-v2", Workload: "apps/DaemonSet kube-system/anetd"},
		{Role: "observability", Name: "fluent-bit", Workload: "apps/DaemonSet logging/fluent-bit"},
		{Role: "service-mesh", Name: "istio", Workload: "apps/Deployment aks-istio-system/istiod-asm-1-24"},
		{Role: "dns", Name: "coredns", Workload: "the platform classification"},
	}}
	got := AsCurrent(p)
	var names []string
	for _, c := range got.GetComponents() {
		names = append(names, c.GetRole()+": "+c.GetName())
	}
	if want := []string{"cni: gke-dataplane-v2", "observability: fluent-bit", "service-mesh: aks-istio-addon", "dns: coredns"}; !slices.Equal(names, want) {
		t.Errorf("components %v, want %v", names, want)
	}
	if got.GetNetwork().GetCni() != "gke-dataplane-v2" {
		t.Errorf("network plugin %q, want gke-dataplane-v2", got.GetNetwork().GetCni())
	}
	if p.GetComponents()[0].GetName() != "cilium" || p.GetNetwork().GetCni() != "cilium, gke-dataplane-v2" {
		t.Errorf("the profile given changed, %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
