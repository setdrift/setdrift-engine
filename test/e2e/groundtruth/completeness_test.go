// the completeness gate, fails when a rule family translate has has no case, no dated waiver and no line in pending.yaml
// it lists the families from pkg/translate's source and pkg/capability's yaml, reading pkg/capability only to know what needs a case, never what the answer is
// its the one file oracle_guard_test.go lets import pkg/capability

package groundtruth_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/test/e2e/groundtruth/compare"
	"sigs.k8s.io/yaml"
)

// writePending writes pending.yaml once, when phase 0 lands, from what has no case or waiver, and refuses when the file exists
// after that adding to it needs the owner, so a new family fails the gate until it has a case or a waiver
var writePending = flag.Bool("groundtruth.write-pending", false, "write pending.yaml once, from every family and id with no case or waiver")

// TestCompleteness is the gate, every family and inventory id has a case, a dated waiver or a pending line, and every normalization row is checked
// GT_STRICT=1 with GT_RELEASE=vX.Y.Z is the release mode, where pending.yaml must be empty or each entry approved for that release
func TestCompleteness(t *testing.T) {
	in := gateInput(t)
	if *writePending {
		writePendingFile(t, in)
		return
	}
	for _, r := range compare.Gate(in) {
		t.Error(r)
	}
}

// gateInput reads everything the gate needs
func gateInput(t *testing.T) compare.GateInput {
	t.Helper()
	now := time.Now()
	cases, err := compare.LoadCases("cases", now)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := compare.ReadInventory("inventory.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := compare.ReadWaivers("waivers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := compare.ReadCatalogChecks(filepath.Join("catalog", "checks.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var pend []compare.PendingEntry
	if _, err := os.Stat("pending.yaml"); err == nil {
		if pend, err = compare.ReadPending("pending.yaml"); err != nil {
			t.Fatal(err)
		}
	}
	return compare.GateInput{
		Families: families(t), IDs: ids, Cases: cases, Catalog: cat, Waivers: ws, Pending: pend, Now: now,
		Strict: os.Getenv("GT_STRICT") == "1", Release: os.Getenv("GT_RELEASE"),
	}
}

// writePendingFile writes pending.yaml with every family and id the gate finds no case or waiver for, each with its phase
func writePendingFile(t *testing.T, in compare.GateInput) {
	t.Helper()
	if _, err := os.Stat("pending.yaml"); err == nil {
		t.Fatal("pending.yaml exists, its a closed list, adding to it needs the owner")
	}
	idPhase := map[string]string{}
	var inv struct {
		IDs []struct {
			ID    string `json:"id"`
			Phase string `json:"phase"`
		} `json:"ids"`
	}
	b, err := os.ReadFile("inventory.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}
	for _, x := range inv.IDs {
		idPhase[x.ID] = x.Phase
	}
	var lines []string
	for _, r := range compare.Gate(in) {
		n, ok := strings.CutSuffix(r, " has no case and no dated waiver")
		if !ok {
			t.Errorf("fix before writing pending.yaml: %s", r)
			continue
		}
		p := idPhase[n]
		if p == "" {
			p = familyPhase(n)
		}
		// a phase range like 1 to 4 takes its last phase, when the last of it is built
		if _, last, ok := strings.Cut(p, " to "); ok {
			p = last
		}
		if strings.Contains(p, ",") {
			p = strings.TrimSpace(p[strings.LastIndex(p, ",")+1:])
		}
		lines = append(lines, fmt.Sprintf("  - {name: %s, phase: %q}", jsonString(n), p))
	}
	if t.Failed() {
		return
	}
	head := "# the families and inventory ids not built yet, with the phase that builds them\n" +
		"# a closed list, written once when phase 0 landed on " + time.Now().Format("2006-01-02") + ", a family leaves it only for a case or a waiver\n" +
		"# adding to it needs the owner, a family that shows up later fails the gate until it has a case or a waiver\n" +
		"# at a release the gate runs strict, each entry must be gone or carry approved: <release> from the owner\n"
	body := head + "pending:\n" + strings.Join(lines, "\n") + "\n\n# Copyright The SetDrift Authors\n# SPDX-License-Identifier: Apache-2.0\n"
	if err := os.WriteFile("pending.yaml", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote pending.yaml with %d entries", len(lines))
}

// jsonString quotes a name for a YAML flow map, since families hold slashes, spaces and colons
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// familyPhase takes a family and gives back the phase of design.md that builds its case, by what the family is about
func familyPhase(f string) string {
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(f, s) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasPrefix(f, "keys/"):
		parts := strings.SplitN(f, "/", 4)
		loc, entry := parts[2], parts[3]
		switch {
		case has("ingress") || loc == "ingress-class" || strings.HasPrefix(loc, "gateway") || loc == "tls-option":
			return "4"
		case loc == "provisioner" || loc == "storage-class" || loc == "storage-parameter" || loc == "snapshot-parameter" || loc == "volume-attribute":
			return "2"
		case strings.HasPrefix(loc, "secret-provider"):
			return "7"
		case loc == "label" || loc == "node-key" || loc == "pod-label" || loc == "device-attribute" || loc == "extended-resource" || loc == "provisioning-strategy":
			return "6"
		case (loc == "annotation" && strings.HasPrefix(entry, "service.")) || loc == "load-balancer-class" || loc == "finalizer" || loc == "api-group":
			return "1"
		}
		return "8"
	case f == "handler//Service" || has("/loadBalancer/", "loadBalancerClasses", "serviceAnnotationPrefixes", "finalizerPrefixes", "apiGroupSuffixes", "decision/exposure", "decision/object", "eks/variants/"):
		return "1"
	case has("/variants/"):
		return "6"
	case has("/storage", "builtinClasses", "defaultClass", "snapshotDriver", "diskCache", "storageProvisioners", "decision/claim-class", "decision/shared-claim", "decision/zone-redundancy", "StorageClass", "VolumeSnapshotClass"):
		return "2"
	case has("/identity", "serviceAccountAnnotations", "podLabels", "podAnnotations", "decision/identity", "ServiceAccount", "oidcIssuerCommand", "permissions/"):
		return "3"
	case has("/ingress", "ingressControllers", "ingressAnnotationPrefixes", "ingressClassAnnotations", "gatewayControllerPrefixes", "Ingress", "decision/ingress"):
		return "4"
	case has("networkPolicy", "policies/", "decision/network-policy-enforcement"):
		return "5"
	case has("/nodes/", "nodeLabelPrefixes", "decision/node-provisioner", "karpenter"):
		return "6"
	case has("secretManager", "secretStoreProviders", "secretProviderClassProviders", "external-secrets", "secrets-store", "decision/secret-store"):
		return "7"
	}
	return "8"
}

// TestWriteCatalogClaims writes the catalog claims for phase 0's catalog checks, every instance type and permission action setdrift's tables hold, and the CLI flags
// it runs only when GT_CATALOG_CLAIMS names the file, catalog/catalog.sh sets it
func TestWriteCatalogClaims(t *testing.T) {
	out := os.Getenv("GT_CATALOG_CLAIMS")
	if out == "" {
		t.Skip("GT_CATALOG_CLAIMS isnt set, catalog/catalog.sh sets it")
	}
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	var c compare.Claims
	for _, p := range m.Platforms {
		cloud := p.Cloud
		for _, s := range p.Translate.Nodes.InstanceTypes {
			for _, n := range s.Names {
				c.Instances = append(c.Instances, compare.InstanceClaim{Cloud: cloud, Name: n, VCPU: s.VCPU, MemoryGi: s.MemoryGi, Arch: s.Arch})
			}
		}
	}
	for _, p := range m.Permissions {
		for _, cloud := range []string{"aws", "azure", "gcp"} {
			for _, a := range p.Actions(cloud) {
				c.Actions = append(c.Actions, compare.ActionClaim{Cloud: cloud, ID: p.ID, Action: a})
			}
		}
	}
	var flags struct {
		Flags []compare.FlagClaim `json:"flags"`
	}
	b, err := os.ReadFile(filepath.Join("catalog", "cli-flags.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.UnmarshalStrict(b, &flags); err != nil {
		t.Fatal(err)
	}
	c.Flags = flags.Flags
	j, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, j, 0o600); err != nil {
		t.Fatal(err)
	}
}

// notFamilies are struct fields reflection finds that are settings, not rules, each with why
var notFamilies = map[string]string{
	"distribution": "names the platform, every family path starts with it",
	"id":           "names the cloud, every cloud family path starts with it",
	"name":         "a title for people, or the key of the item it names",
	"title":        "a title for people",
	"aliases":      "what --to accepts, checked by translate's own tests",
	"cloud":        "the cloud's id, a reference to clouds/, not a rule",
	"code":         "the letter in a translation's directory name",
	"dir":          "where a translation is written in an export",
	"diskName":     "how README.md names the platform's disks",
	"what":         "words for people",
	"effect":       "words for people",
	"check":        "words for people",
	"then":         "words for people",
	"setup":        "words for RESTORE.md",
	"catalog":      "the cloud keys catalog's kind names, read by its generator",
}

// families gives back every rule family, sorted, each a path like aks/translate/loadBalancer/annotation
func families(t *testing.T) []string {
	t.Helper()
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	add := func(s string) { set[s] = true }
	translateFamilies(t, add)
	for _, p := range m.Platforms {
		walk(string(p.Distribution), reflect.ValueOf(p), add)
	}
	for _, c := range m.Clouds {
		walk("clouds/"+c.ID, reflect.ValueOf(c), add)
	}
	for _, f := range m.Features {
		add("features/" + f.Name)
	}
	for _, k := range m.Policies.Kinds {
		add("policies/" + k.Kind + "." + k.Group)
	}
	for _, p := range m.Permissions {
		add("permissions/" + p.ID)
	}
	for d, o := range m.Owned {
		keyFamilies(string(d), o, m.Locations, add)
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// translateFamilies reads pkg/translate's source with go/ast and adds a family for each handler and each decision prefix
// a new handler or decision is a new family without touching production code
func translateFamilies(t *testing.T, add func(string)) {
	t.Helper()
	fset := token.NewFileSet()
	consts := map[string]string{}
	funcs := map[string]*ast.FuncDecl{}
	files := parseSource(t, fset, filepath.Join("..", "..", "..", "pkg", "translate"))
	collect(files, consts, funcs)
	ingressKeys, unread := ingressKeyPrefixes(fset, parseSource(t, fset, filepath.Join("..", "..", "..", "pkg", "capability")))
	for _, u := range unread {
		t.Errorf("an IngressReading Key the gate cant read: %s", u)
	}
	if len(ingressKeys) == 0 {
		t.Error("no IngressReading Key found in pkg/capability, the gate is reading the wrong place")
	}
	found := 0
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			// the handlers map, its keys are the kinds translate rewrites
			if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "handlers" && len(vs.Values) == 1 {
				if cl, ok := vs.Values[0].(*ast.CompositeLit); ok {
					for _, e := range cl.Elts {
						kv := e.(*ast.KeyValueExpr)
						k, ok := literal(kv.Key, consts)
						if !ok {
							t.Errorf("a handlers key the gate cant read: %s", fset.Position(kv.Pos()))
						}
						add("handler/" + k)
						found++
					}
				}
			}
			return true
		})
	}
	// every Decision literal in a function, its Feature's prefix is the family
	for _, fd := range funcs {
		if fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok || !isDecision(cl.Type) {
				return true
			}
			for _, e := range cl.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok || kv.Key.(*ast.Ident).Name != "Feature" {
					continue
				}
				ps := featurePrefixes(fd, kv.Value, consts, funcs, files, ingressKeys)
				if len(ps) == 0 {
					t.Errorf("a decision feature the gate cant read: %s", fset.Position(kv.Pos()))
				}
				for _, p := range ps {
					add("decision/" + p)
				}
			}
			return true
		})
	}
	if found == 0 {
		t.Error("no handlers found in pkg/translate, the gate is reading the wrong place")
	}
}

// parseSource reads the non-test Go files of a directory
func parseSource(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

// collect fills in a package's string constants and functions, so a feature built from one resolves to its prefix
func collect(files []*ast.File, consts map[string]string, funcs map[string]*ast.FuncDecl) {
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if vs, ok := s.(*ast.ValueSpec); ok {
						for i, n := range vs.Names {
							if i < len(vs.Values) {
								if v, ok := literal(vs.Values[i], consts); ok {
									consts[n.Name] = v
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				funcs[d.Name.Name] = d
			}
		}
	}
}

// ingressKeyPrefixes takes pkg/capability's files and gives back the family of every Key an IngressReading is given, sorted, and where one cant be read
// it looks at each IngressReading literal, and at each .Key assignment of a function that names IngressReading or calls one that gives it back
func ingressKeyPrefixes(fset *token.FileSet, files []*ast.File) (prefixes, unread []string) {
	consts := map[string]string{}
	funcs := map[string]*ast.FuncDecl{}
	collect(files, consts, funcs)
	isReading := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "IngressReading"
	}
	mentions := func(n ast.Node, match func(string) bool) bool {
		got := false
		ast.Inspect(n, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && match(id.Name) {
				got = true
			}
			return !got
		})
		return got
	}
	givesReading := func(name string) bool {
		fd := funcs[name]
		return fd != nil && fd.Type.Results != nil && mentions(fd.Type.Results, func(s string) bool { return s == "IngressReading" })
	}
	set := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			var fd *ast.FuncDecl
			if x, ok := d.(*ast.FuncDecl); ok {
				fd = x
			}
			handles := mentions(d, func(s string) bool { return s == "IngressReading" || givesReading(s) })
			add := func(at ast.Node, e ast.Expr) {
				ps := keyPrefixes(fd, e, consts, funcs)
				if len(ps) == 0 {
					unread = append(unread, fset.Position(at.Pos()).String())
				}
				for _, p := range ps {
					set[p] = true
				}
			}
			literalKey := func(cl *ast.CompositeLit) {
				for _, e := range cl.Elts {
					kv, ok := e.(*ast.KeyValueExpr)
					if !ok {
						// a literal by position names no field, so the gate cant tell which is the Key
						unread = append(unread, fset.Position(cl.Pos()).String())
						return
					}
					if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Key" {
						add(kv, kv.Value)
					}
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CompositeLit:
					if isReading(n.Type) {
						literalKey(n)
					}
					// a list or map of them leaves the type out of each element
					var elt ast.Expr
					switch t := n.Type.(type) {
					case *ast.ArrayType:
						elt = t.Elt
					case *ast.MapType:
						elt = t.Value
					}
					if elt != nil && isReading(elt) {
						for _, e := range n.Elts {
							if kv, ok := e.(*ast.KeyValueExpr); ok {
								e = kv.Value
							}
							if cl, ok := e.(*ast.CompositeLit); ok && cl.Type == nil {
								literalKey(cl)
							}
						}
					}
				case *ast.AssignStmt:
					for i, l := range n.Lhs {
						if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "Key" && handles {
							if n.Tok == token.ASSIGN && len(n.Lhs) == len(n.Rhs) {
								add(n, n.Rhs[i])
							} else {
								unread = append(unread, fset.Position(n.Pos()).String())
							}
						}
					}
				}
				return true
			})
		}
	}
	for p := range set {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	return prefixes, unread
}

// keyPrefixes takes a function and the expression a Key is set to and gives back the families it can be, none when one cant be read
// a local is read from every value the function sets it to
func keyPrefixes(fd *ast.FuncDecl, e ast.Expr, consts map[string]string, funcs map[string]*ast.FuncDecl) []string {
	if sum, ok := e.(*ast.BinaryExpr); ok {
		return keyPrefixes(fd, sum.X, consts, funcs)
	}
	id, ok := e.(*ast.Ident)
	if !ok || fd == nil || consts[id.Name] != "" {
		if p, ok := prefix(e, consts, funcs); ok && p != "" {
			return []string{p}
		}
		return nil
	}
	var values []ast.Expr
	readable := true
	// a parameter's value comes from the caller, which isnt read here
	ast.Inspect(fd.Type, func(n ast.Node) bool {
		if f, ok := n.(*ast.Field); ok {
			for _, name := range f.Names {
				readable = readable && name.Name != id.Name
			}
		}
		return true
	})
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if x, ok := l.(*ast.Ident); ok && x.Name == id.Name && n.Tok != token.ADD_ASSIGN {
					if len(n.Lhs) == len(n.Rhs) {
						values = append(values, n.Rhs[i])
					} else {
						readable = false
					}
				}
			}
		case *ast.ValueSpec:
			for i, x := range n.Names {
				if x.Name == id.Name {
					if len(n.Names) == len(n.Values) {
						values = append(values, n.Values[i])
					} else {
						readable = false
					}
				}
			}
		}
		return true
	})
	var out []string
	for _, v := range values {
		p, ok := prefix(v, consts, funcs)
		if !ok || p == "" {
			return nil
		}
		out = append(out, p)
	}
	if !readable {
		return nil
	}
	return out
}

// check that a third IngressReading Key prefix becomes a family, however its set, and that one the gate cant read is reported
func TestIngressKeyPrefixes(t *testing.T) {
	const head = "package x\n\nconst class = \"ingress-class/\"\n\n"
	for name, c := range map[string]struct {
		src    string
		want   []string
		unread int
	}{
		"literal":     {`func f(k string) IngressReading { return IngressReading{Key: class + k} }`, []string{"ingress-class"}, 0},
		"third":       {`func f(k string) IngressReading { return IngressReading{Key: "ingress-host/" + k} }`, []string{"ingress-host"}, 0},
		"local":       {`func f(k string) IngressReading { key := class + k; if k == "" { key = "ingress-host/" }; return IngressReading{Key: key} }`, []string{"ingress-class", "ingress-host"}, 0},
		"assigned":    {`func f(r IngressReading) IngressReading { r.Key = "ingress-host/shop"; return r }`, []string{"ingress-host"}, 0},
		"elided":      {`var all = []IngressReading{{Key: "ingress-host/shop"}}`, []string{"ingress-host"}, 0},
		"parameter":   {`func f(k string) IngressReading { return IngressReading{Key: k} }`, nil, 1},
		"by position": {`var one = IngressReading{"internal", "ingress-host/shop"}`, nil, 1},
		"another Key": {`func f(h Hit) { h.Key = "params." }`, nil, 0},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", head+c.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, unread := ingressKeyPrefixes(fset, []*ast.File{f})
		if !slices.Equal(got, c.want) || len(unread) != c.unread {
			t.Errorf("%s: got %v and unread %v, want %v and %d", name, got, unread, c.want, c.unread)
		}
	}
}

// isDecision says whether a composite literal's type is translate's Decision
func isDecision(e ast.Expr) bool {
	if s, ok := e.(*ast.SelectorExpr); ok {
		return s.Sel.Name == "Decision"
	}
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "Decision"
}

// featurePrefixes takes the function a Decision sits in and its Feature expression and gives back the families it can be
// a feature passed in as a parameter is read at every call of the function, so each caller's prefix counts
func featurePrefixes(fd *ast.FuncDecl, e ast.Expr, consts map[string]string, funcs map[string]*ast.FuncDecl, files []*ast.File, ingressKeys []string) []string {
	if p, ok := prefix(e, consts, funcs); ok {
		return []string{p}
	}
	// the Key of a capability.IngressReading is whatever pkg/capability sets it to, so every prefix it writes is a family
	if sel, ok := e.(*ast.SelectorExpr); ok && sel.Sel.Name == "Key" && paramType(fd, sel.X) == "capability.IngressReading" {
		return ingressKeys
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	// a local the function sets once, like feature := "https-only/" + ..., is read from what its set to
	if v := localValue(fd, id.Name); v != nil {
		return featurePrefixes(fd, v, consts, funcs, files, ingressKeys)
	}
	at := -1
	i := 0
	for _, f := range fd.Type.Params.List {
		for _, n := range f.Names {
			if n.Name == id.Name {
				at = i
			}
			i++
		}
	}
	if at < 0 {
		return nil
	}
	var out []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) <= at {
				return true
			}
			name := ""
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			if name != fd.Name.Name {
				return true
			}
			if p, ok := prefix(c.Args[at], consts, funcs); ok {
				out = append(out, p)
			} else {
				out = append(out, "")
			}
			return true
		})
	}
	for _, p := range out {
		if p == "" {
			return nil
		}
	}
	return out
}

// paramType takes a function and an expression and gives back the type of the parameter the expression names, like capability.IngressReading, empty when it names none
func paramType(fd *ast.FuncDecl, e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	for _, f := range fd.Type.Params.List {
		for _, n := range f.Names {
			if n.Name != id.Name {
				continue
			}
			if st, ok := f.Type.(*ast.SelectorExpr); ok {
				if x, ok := st.X.(*ast.Ident); ok {
					return x.Name + "." + st.Sel.Name
				}
			}
		}
	}
	return ""
}

// localValue takes a function and a name and gives back what the function sets the local of that name to, when it sets it exactly once with :=, nil otherwise
func localValue(fd *ast.FuncDecl, name string) ast.Expr {
	var got ast.Expr
	n := 0
	ast.Inspect(fd.Body, func(node ast.Node) bool {
		as, ok := node.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, l := range as.Lhs {
			if id, ok := l.(*ast.Ident); ok && id.Name == name {
				n++
				if as.Tok == token.DEFINE && len(as.Rhs) == len(as.Lhs) {
					got = as.Rhs[i]
				}
			}
		}
		return true
	})
	if n != 1 {
		return nil
	}
	return got
}

// literal takes an expression and gives back the string it always is, a literal, a constant or a sum of them
func literal(e ast.Expr, consts map[string]string) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, ok1 := literal(e.X, consts)
			r, ok2 := literal(e.Y, consts)
			return l + r, ok1 && ok2
		}
	}
	return "", false
}

// prefix takes a Feature expression and gives back its family, the part before the first slash
// a sum's leftmost string, a constant, or the leftmost string a function of the package returns
func prefix(e ast.Expr, consts map[string]string, funcs map[string]*ast.FuncDecl) (string, bool) {
	cut := func(s string) string {
		p, _, _ := strings.Cut(s, "/")
		return p
	}
	switch v := e.(type) {
	case *ast.BasicLit, *ast.Ident:
		s, ok := literal(v, consts)
		return cut(s), ok && s != ""
	case *ast.BinaryExpr:
		return prefix(v.X, consts, funcs)
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && funcs[id.Name] != nil {
			var got string
			ast.Inspect(funcs[id.Name].Body, func(n ast.Node) bool {
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 && got == "" {
					got, _ = prefix(r.Results[0], consts, funcs)
				}
				return got == ""
			})
			return got, got != ""
		}
	}
	return "", false
}

// walk takes a family path and a value and adds a family for each rule the value sets
// a list of named items is a family per item, by name, a struct is walked into, anything else set is one family
func walk(path string, v reflect.Value, add func(string)) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		ty := v.Type()
		for i := 0; i < ty.NumField(); i++ {
			sf := ty.Field(i)
			if !sf.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			fv := v.Field(i)
			if fv.IsZero() {
				continue
			}
			// checking if the field is embedded with no name of its own, if so its fields belong to this path
			if name == "" && sf.Anonymous {
				walk(path, fv, add)
				continue
			}
			if name == "" {
				name = sf.Name
			}
			if _, skip := notFamilies[name]; skip {
				continue
			}
			walk(path+"/"+name, fv, add)
		}
	case reflect.Slice:
		if v.Len() == 0 {
			return
		}
		e := v.Type().Elem()
		for e.Kind() == reflect.Pointer {
			e = e.Elem()
		}
		if e.Kind() != reflect.Struct {
			add(path)
			return
		}
		for i := 0; i < v.Len(); i++ {
			add(path + "/" + itemKey(v.Index(i), i))
		}
	default:
		add(path)
	}
}

// itemKey gives back the name an item of a list goes by, its name, tier, key or kind, its index when it has none
func itemKey(v reflect.Value, i int) string {
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	for _, f := range []string{"Name", "Tier", "Key", "Annotation", "Kind", "Group", "Family", "Class"} {
		if fv := v.FieldByName(f); fv.IsValid() && fv.Kind() == reflect.String && fv.String() != "" {
			return fv.String()
		}
	}
	return strconv.Itoa(i)
}

// keyFamilies adds a family for each key, value and group a platform owns, at each location that reads that table
// one inertness case per entry and location covers it
func keyFamilies(d string, o capability.Owned, locs capability.Locations, add func(string)) {
	tables := map[string]capability.Table{"keys": o.Keys, "values": o.Values, "groups": o.Groups}
	for _, l := range locs.Locations {
		owners := l.Owners
		if owners == "parent" {
			owners = "keys"
		}
		t, ok := tables[owners]
		if !ok {
			continue
		}
		for _, list := range [][]string{t.Exact, t.Prefixes, t.Suffixes} {
			for _, e := range list {
				add("keys/" + d + "/" + l.Name + "/" + e)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
