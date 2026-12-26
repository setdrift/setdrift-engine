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
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			// checking what the literal is, a known, or a list or map whose elements are known with their type left out
			switch typ := lit.Type.(type) {
			case *ast.Ident:
				if typ.Name == "known" {
					addName(t, fset, lit, names)
				}
			case *ast.ArrayType:
				if isKnown(typ.Elt) {
					for _, e := range lit.Elts {
						addName(t, fset, e, names)
					}
				}
			case *ast.MapType:
				if isKnown(typ.Value) {
					for _, e := range lit.Elts {
						addName(t, fset, e.(*ast.KeyValueExpr).Value, names)
					}
				}
			}
			return true
		})
	}
	return names
}

// isKnown tells if a type expression is known
func isKnown(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "known"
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
