// reads where cloud keys sit on an object and which platform owns each, from locations.yaml and keys/*.yaml
// the tables are data generated from the cloud keys catalog, so a key in a known place, or under a known domain, needs no code

package capability

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
	"sigs.k8s.io/yaml"
)

// Locations is locations.yaml, every place a cloud key can sit and how its owner is found
type Locations struct {
	// PodTemplates are where a Pod sits in each workload, a pod location is read at each
	PodTemplates []PodTemplate `json:"podTemplates"`
	Locations    []Location    `json:"locations"`
	// TranslateLeaves are key prefixes translate leaves to a mapping of its own, like workload identity
	TranslateLeaves []string `json:"translateLeaves"`
	// Generate is what the generator needs that a catalog cant tell it
	Generate Generate `json:"generate"`
}

// PodTemplate is where the Pod sits in some kinds of object
type PodTemplate struct {
	Objects []string `json:"objects"`
	Path    string   `json:"path"`
}

// Location is one place a cloud key can sit
type Location struct {
	// Name names the location in the key tables and in tests
	Name string `json:"name"`
	// What and Effect say what was found and what happens on a platform without it, for Misfits
	What   string `json:"what"`
	Effect string `json:"effect"`
	// Objects limits the location to some kinds, as group/Kind, none is every object
	Objects []string `json:"objects,omitempty"`
	// Pod says the paths start at a Pod, read in a Pod and in each workload's template
	Pod bool `json:"pod,omitempty"`
	// Paths lead to the keys, dot separated, [] for every item of a list, @group/Kind limits one path to one kind
	Paths []string `json:"paths,omitempty"`
	// Take is keys, value, items or group, what the paths give
	Take string `json:"take"`
	// Owners is the table that owns what is taken, keys, values or groups, or parent for whoever owns the value at Parent
	Owners string `json:"owners"`
	// Parent is the path of the value whose owner owns these keys, like a StorageClass's provisioner for its parameters
	Parent string `json:"parent,omitempty"`
	// Catalog lists the catalog's kinds that land here
	Catalog []string `json:"catalog,omitempty"`
	// Defines is the kind, as group/Kind, whose name the value is, like a StorageClass for spec.storageClassName
	// a value naming an object of that kind in the export is judged on that object, never by its name
	Defines string `json:"defines,omitempty"`
	// Confirm is a path on the object of the Defines kind whose value the same platform must own, like a StorageClass's provisioner
	// translate moves a class to the target's provisioner and keeps its name, so the name alone never makes it another platform's
	Confirm string `json:"confirm,omitempty"`
	// BareKeys says a key without a domain counts here, elsewhere one is the user's own, like an agentpool label on a Deployment
	BareKeys bool `json:"bareKeys,omitempty"`
	// Tolerations is the path of a Pod's tolerations, a toleration of a platform's GPU taint, value included, is that platform's
	Tolerations string `json:"tolerations,omitempty"`
}

// Generate is the generator's settings
type Generate struct {
	// SharedSuffixes are registrable domains never owned whole, like kubernetes.io
	SharedSuffixes []string `json:"sharedSuffixes"`
	// SharedDomains are domains never owned whole, a key under one is owned by a longer prefix or exactly
	SharedDomains []string `json:"sharedDomains"`
	// CommonWords never make a name prefix, like standard-
	CommonWords []string `json:"commonWords"`
	// NotOwned are keys no one platform owns, though a catalog row names one
	NotOwned []string `json:"notOwned"`
	// Platforms narrow a catalog platform that stands for more than one
	Platforms []CatalogPlatform `json:"platforms"`
	// OutsideCluster are catalog kinds with no place in a cluster, left out
	OutsideCluster []string `json:"outsideCluster"`
}

// CatalogPlatform is a catalog platform standing for more than one, like Karpenter on EKS and AKS
type CatalogPlatform struct {
	Catalog string                             `json:"catalog"`
	Default []platform.Distribution            `json:"default"`
	Domains map[string][]platform.Distribution `json:"domains"`
}

// Owned is one platform's file under keys/, the keys, values and groups only it acts on
type Owned struct {
	Distribution platform.Distribution `json:"distribution"`
	Keys         Table                 `json:"keys"`
	Values       Table                 `json:"values"`
	Groups       Table                 `json:"groups"`
}

// Table holds names matched three ways, a name matches a suffix when its domain is the suffix or ends in . and the suffix
type Table struct {
	Suffixes []string `json:"suffixes,omitempty"`
	Prefixes []string `json:"prefixes,omitempty"`
	Exact    []string `json:"exact,omitempty"`
}

// has tells if a name is in the table
func (t Table) has(name string) bool {
	if slices.Contains(t.Exact, name) {
		return true
	}
	for _, p := range t.Prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	d := domain(name)
	for _, s := range t.Suffixes {
		if d == s || strings.HasSuffix(d, "."+s) {
			return true
		}
	}
	return false
}

// domain gives back the part of a name before its first slash, or the whole name for an API group
func domain(name string) string {
	if i := strings.Index(name, "/"); i >= 0 {
		return name[:i]
	}
	return name
}

// readKeys reads locations.yaml and every keys/*.yaml into the map
func (m *Map) readKeys() error {
	b, err := files.ReadFile("locations.yaml")
	if err != nil {
		return err
	}
	if err := yaml.UnmarshalStrict(b, &m.Locations); err != nil {
		return fmt.Errorf("capability map locations.yaml: %w", err)
	}
	m.Owned = map[platform.Distribution]Owned{}
	// invoking read for each platform's key table, its defined in capability.go
	return read("keys", func(b []byte) error {
		var o Owned
		err := yaml.UnmarshalStrict(b, &o)
		m.Owned[o.Distribution] = o
		return err
	})
}

// checkKeys says what is wrong with the locations, a test catches it before a release
func (m *Map) checkKeys() error {
	for _, l := range m.Locations.Locations {
		if !slices.Contains([]string{"keys", "value", "items", "group"}, l.Take) {
			return fmt.Errorf("location %s: take %q isnt keys, value, items or group", l.Name, l.Take)
		}
		if !slices.Contains([]string{"keys", "values", "groups", "parent"}, l.Owners) {
			return fmt.Errorf("location %s: owners %q isnt keys, values, groups or parent", l.Name, l.Owners)
		}
		if (l.Owners == "parent") != (l.Parent != "") {
			return fmt.Errorf("location %s: a parent is needed with owners parent, and only then", l.Name)
		}
	}
	return nil
}

// tableOwners gives back the platforms whose table of this kind holds a name, with the markers of the same kind
func (m *Map) tableOwners(table, name string) []platform.Distribution {
	if name == "" {
		return nil
	}
	set := map[platform.Distribution]bool{}
	for d, o := range m.Owned {
		var t Table
		switch table {
		case "keys":
			t = o.Keys
		case "values":
			t = o.Values
		case "groups":
			t = o.Groups
		}
		if t.has(name) {
			set[d] = true
		}
	}
	// the markers say the same of their own names, a name in either is the platform's
	var marked []platform.Distribution
	switch table {
	case "keys":
		marked = m.markedKey(name)
	case "values":
		marked = m.markedValue(name)
	case "groups":
		marked = m.ownersOfGroup(name)
	}
	for _, d := range marked {
		set[d] = true
	}
	return m.ordered(set)
}

// markedKey gives back the platforms whose markers hold a domain-qualified key, like a finalizer or an annotation
func (m *Map) markedKey(k string) []platform.Distribution {
	set := map[platform.Distribution]bool{}
	for _, pick := range []func(Markers) []string{
		func(k Markers) []string { return k.FinalizerPrefixes },
		func(k Markers) []string { return k.ServiceAnnotationPrefixes },
		func(k Markers) []string { return k.IngressAnnotationPrefixes },
		func(k Markers) []string { return k.NodeLabelPrefixes },
	} {
		for _, d := range m.owners(k, pick, true) {
			set[d] = true
		}
	}
	for _, pick := range []func(Markers) []string{
		func(k Markers) []string { return k.ServiceAccountAnnotations },
		func(k Markers) []string { return k.PodLabels },
		func(k Markers) []string { return k.PodAnnotations },
	} {
		for _, d := range m.owners(k, pick, false) {
			set[d] = true
		}
	}
	return m.ordered(set)
}

// markedValue gives back the platforms whose markers hold a name, like a class, a controller or a provisioner
func (m *Map) markedValue(v string) []platform.Distribution {
	set := map[platform.Distribution]bool{}
	for _, pick := range []func(Markers) []string{
		func(k Markers) []string { return k.LoadBalancerClasses },
		func(k Markers) []string { return k.IngressControllers },
		func(k Markers) []string { return k.IngressClassAnnotations },
		func(k Markers) []string { return k.StorageProvisioners },
		func(k Markers) []string { return k.SecretStoreProviders },
		func(k Markers) []string { return k.SecretProviderClassProviders },
	} {
		for _, d := range m.owners(v, pick, false) {
			set[d] = true
		}
	}
	for _, d := range m.owners(v, func(k Markers) []string { return k.GatewayControllerPrefixes }, true) {
		set[d] = true
	}
	return m.ordered(set)
}

// ordered gives back a set of platforms in the map's order, so reasons read the same every run
func (m *Map) ordered(set map[platform.Distribution]bool) []platform.Distribution {
	var out []platform.Distribution
	for _, p := range m.Platforms {
		if set[p.Distribution] {
			out = append(out, p.Distribution)
		}
	}
	return out
}

// Finding is one cloud key found on an object, with the platforms that own it
type Finding struct {
	// Location is where it was found, its name in locations.yaml
	Location *Location
	// Key is the key or value found
	Key string
	// Pointer is the JSON pointer to it, like /metadata/annotations/a~1b or /spec/storageClassName, empty inside a list
	Pointer string
	Owners  []platform.Distribution
	// Confirmed is the JSON pointer of the value that confirmed the owners, like a StorageClass's provisioner, empty for none
	Confirmed string
}

// Defined holds the names of the objects in an export, by group/Kind, so a value naming one is judged on that object
type Defined map[string]map[string]bool

// DefinedIn gives back the names of the objects in an export, by group/Kind
func DefinedIn(objs []Object) Defined {
	d := Defined{}
	for _, o := range objs {
		gk := o.Group + "/" + o.Kind
		md, _ := o.Content["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		if name == "" {
			continue
		}
		if d[gk] == nil {
			d[gk] = map[string]bool{}
		}
		d[gk][name] = true
	}
	return d
}

// Findings gives back every cloud key a platform owns on an object, in every location that applies to it
// defined are the names of the export's objects, a value naming one of them is judged on it, nil for none
func (m *Map) Findings(o Object, defined Defined) []Finding {
	var out []Finding
	for i := range m.Locations.Locations {
		l := &m.Locations.Locations[i]
		// invoking found for the keys at one location, its defined below
		out = append(out, m.found(l, o, defined)...)
	}
	return out
}

// found gives back the owned keys of one location on an object
func (m *Map) found(l *Location, o Object, defined Defined) []Finding {
	gk := o.Group + "/" + o.Kind
	if len(l.Objects) > 0 && !slices.Contains(l.Objects, gk) {
		return nil
	}
	if l.Take == "group" {
		if owners := m.tableOwners("groups", o.Group); len(owners) > 0 {
			return []Finding{{Location: l, Key: o.Group + "/" + o.Kind, Owners: owners}}
		}
		return nil
	}
	// the roots the paths start at, the object itself, or each Pod it holds
	roots := []string{""}
	if l.Pod {
		roots = m.podRoots(gk)
	}
	var out []Finding
	for _, root := range roots {
		base := o.Content
		if root != "" {
			base = mapAt(o.Content, strings.Split(root, ".")...)
		}
		if base == nil {
			continue
		}
		// invoking foundAt for the keys under one root, its defined below
		out = append(out, m.foundAt(l, base, gk, root, defined)...)
	}
	return out
}

// foundAt gives back the owned keys of one location under one root of an object, the object itself or one of its Pods
func (m *Map) foundAt(l *Location, base map[string]any, gk, root string, defined Defined) []Finding {
	// invoking ownersAt for who owns a key here, and what confirmed it, its defined below
	owners, confirmed := m.ownersAt(l, base, gk)
	var out []Finding
	for _, p := range l.Paths {
		got, ptr := walk(base, p, gk, l.Take)
		for _, k := range got {
			// checking if the key is one this location doesnt own, a bare key a user may name, or a name of an object the export holds, which is judged on that object
			if (!l.BareKeys && l.Owners == "keys" && !strings.ContainsAny(k, "/.")) || (l.Defines != "" && gk != l.Defines && defined[l.Defines][k]) {
				continue
			}
			os := owners(k)
			if len(os) == 0 {
				continue
			}
			f := Finding{Location: l, Key: k, Owners: os, Confirmed: confirmed}
			switch {
			case ptr != "" && l.Take == "keys":
				f.Pointer = pointer(root) + ptr + "/" + escapePointer(k)
			case ptr != "":
				f.Pointer = pointer(root) + ptr
			}
			out = append(out, f)
		}
	}
	// invoking gpuTolerations for the tolerations of a platform's own GPU taint, its defined below
	if l.Tolerations != "" {
		out = append(out, m.gpuTolerations(l, base, root, out)...)
	}
	return out
}

// gpuTolerations gives back a finding for each toleration of a platform's GPU taint, like GKE's nvidia.com/gpu=present:NoSchedule
// only a taint with a value counts, a bare nvidia.com/gpu isn't any one platform's
func (m *Map) gpuTolerations(l *Location, base map[string]any, root string, have []Finding) []Finding {
	var out []Finding
	lists, _ := follow(base, split(l.Tolerations))
	if len(lists) == 0 {
		return nil
	}
	nodes, _ := lists[0].([]any)
	for i, n := range nodes {
		tol, _ := n.(map[string]any)
		key, _ := tol["key"].(string)
		// checking if a finding already names the key, if so its not given twice
		if key == "" || slices.ContainsFunc(have, func(f Finding) bool { return f.Key == key }) {
			continue
		}
		set := map[platform.Distribution]bool{}
		for _, p := range m.Platforms {
			for _, g := range p.Translate.Nodes.GPUTaints {
				if gpuToleration(tol, g) {
					set[p.Distribution] = true
				}
			}
		}
		if owners := m.ordered(set); len(owners) > 0 {
			out = append(out, Finding{Location: l, Key: key, Owners: owners, Pointer: fmt.Sprintf("%s%s/%d/key", pointer(root), pointer(l.Tolerations), i)})
			have = append(have, out[len(out)-1])
		}
	}
	return out
}

// gpuToleration tells if a toleration names a GPU taint, written key=value:Effect, by its key and value
func gpuToleration(tol map[string]any, taint string) bool {
	kv, effect, _ := strings.Cut(taint, ":")
	k, v, _ := strings.Cut(kv, "=")
	tk, _ := tol["key"].(string)
	op, _ := tol["operator"].(string)
	tv, _ := tol["value"].(string)
	te, _ := tol["effect"].(string)
	return v != "" && tk == k && tv == v && (op == "" || op == "Equal") && (te == "" || te == effect)
}

// ownersAt gives back how a location finds the owners of a key on an object, and the pointer of the value that confirms them
// a parent's owner owns the keys under it, like a provisioner its parameters
// a name on the object it names is owned only by the platforms that own the confirming value too, like a StorageClass's provisioner
func (m *Map) ownersAt(l *Location, base map[string]any, gk string) (func(string) []platform.Distribution, string) {
	switch {
	case l.Owners == "parent":
		pv, _ := walk(base, l.Parent, gk, "value")
		parent := m.tableOwners("values", first(pv))
		return func(string) []platform.Distribution { return parent }, ""
	case l.Confirm != "" && gk == l.Defines:
		cv, _ := walk(base, l.Confirm, gk, "value")
		agree := m.tableOwners("values", first(cv))
		return func(k string) []platform.Distribution {
			owned := m.tableOwners(l.Owners, k)
			// a platform's built-in class, like AKS's default, is its own when its provisioner is too
			for _, d := range agree {
				if !slices.Contains(owned, d) && m.builtin(d, k) {
					owned = append(owned, d)
				}
			}
			return slices.DeleteFunc(owned, func(d platform.Distribution) bool { return !slices.Contains(agree, d) })
		}, pointer(l.Confirm)
	}
	return func(k string) []platform.Distribution { return m.tableOwners(l.Owners, k) }, ""
}

// builtin tells if a platform comes with a StorageClass of this name
func (m *Map) builtin(d platform.Distribution, name string) bool {
	p := m.For(d)
	return p != nil && slices.ContainsFunc(p.Translate.BuiltinClasses, func(b BuiltinClass) bool { return b.Name == name })
}

// podRoots gives back where a Pod sits in an object of a kind, nothing for a kind without one
func (m *Map) podRoots(gk string) []string {
	var out []string
	for _, t := range m.Locations.PodTemplates {
		if slices.Contains(t.Objects, gk) {
			out = append(out, t.Path)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// walk follows a path into content and gives back what it takes there
// ptr is the JSON pointer of the map whose keys were taken, when the path has no list in it, so a key there can be removed
func walk(content map[string]any, path, gk, take string) (got []string, ptr string) {
	// a path for one kind only, like metadata.name@storage.k8s.io/StorageClass
	if i := strings.LastIndex(path, "@"); i >= 0 {
		if path[i+1:] != gk {
			return nil, ""
		}
		path = path[:i]
	}
	steps := split(path)
	// invoking follow for the nodes at the end of the path, its defined below
	nodes, listed := follow(content, steps)
	for _, n := range nodes {
		// invoking taken for what one node gives, its defined below
		got = append(got, taken(n, take)...)
	}
	if (take == "keys" || take == "value") && !listed && len(steps) > 0 {
		ptr = pointer(strings.Join(steps, "."))
	}
	return got, ptr
}

// follow takes content and a path's steps, and gives back the nodes at the end, and if a list was stepped into on the way
func follow(content map[string]any, steps []string) (nodes []any, listed bool) {
	nodes = []any{content}
	for _, s := range steps {
		var next []any
		each := strings.HasSuffix(s, "[]")
		s = strings.TrimSuffix(s, "[]")
		for _, n := range nodes {
			nm, _ := n.(map[string]any)
			v := nm[s]
			switch {
			case each:
				l, _ := v.([]any)
				next = append(next, l...)
				listed = true
			case v != nil:
				next = append(next, v)
			}
		}
		nodes = next
	}
	return nodes, listed
}

// taken gives back what one node at the end of a path gives, a map's keys, a list item's key, a string or a list's strings
func taken(n any, take string) []string {
	switch x := n.(type) {
	case map[string]any:
		if take == "keys" {
			return slices.Sorted(maps.Keys(x))
		}
	case string:
		// a list item's key, like a toleration's or a match expression's, or a value
		if (take == "keys" || take == "value") && x != "" {
			return []string{x}
		}
	case []any:
		if take != "items" {
			return nil
		}
		var out []string
		for _, v := range x {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// split cuts a path at its dots, a dot after a backslash is part of the step, like kubernetes\.io/ingress\.class
func split(path string) []string {
	if path == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	for i := 0; i < len(path); i++ {
		switch {
		case path[i] == '\\' && i+1 < len(path) && path[i+1] == '.':
			cur.WriteByte('.')
			i++
		case path[i] == '.':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(path[i])
		}
	}
	return append(out, cur.String())
}

// pointer turns a dot path into a JSON pointer
func pointer(path string) string {
	if path == "" {
		return ""
	}
	var b strings.Builder
	for _, s := range split(path) {
		b.WriteString("/" + escapePointer(s))
	}
	return b.String()
}

// escapePointer escapes one JSON pointer step
func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// first gives back a list's first string, empty for none
func first(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// CatalogOwners gives back the platforms a catalog row belongs to, as the generator reads it
func (m *Map) CatalogOwners(r CatalogRow) []platform.Distribution {
	return catalogOwners(r, m.Locations.Generate)
}

// placeholder matches a template's placeholder, like {n}
var placeholder = regexp.MustCompile(`\{[^}]*\}`)

// concrete turns a catalog name into a key as it would be written on an object
// a template's placeholder gets a value, a taint loses its value and effect, a prefix gets an ending
func concrete(name string) string {
	name = placeholder.ReplaceAllString(name, "1")
	if i := strings.IndexAny(name, "=:"); i > 0 && strings.Contains(name, "/") {
		name = name[:i]
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, "-") {
		name += "web"
	}
	return name
}

// set writes a value at a dot path, making maps on the way and one item for each list
func setAt(obj map[string]any, path string, last any) {
	steps := split(path)
	cur := obj
	for i, s := range steps {
		end := i == len(steps)-1
		if strings.HasSuffix(s, "[]") {
			item := map[string]any{}
			cur[strings.TrimSuffix(s, "[]")] = []any{item}
			cur = item
			if end {
				return
			}
			continue
		}
		if end {
			cur[s] = last
			return
		}
		next, ok := cur[s].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[s] = next
		}
		cur = next
	}
}

// Sample builds an example object carrying a catalog key where its location reads it, and the key as written there
// coverage tests and reports use it, nil when no location takes the row
func (m *Map) Sample(r CatalogRow) (*Object, string) {
	l := m.Locations.LocationOf(r.Kind)
	if l == nil {
		return nil, ""
	}
	key := concrete(r.Name)
	if l.Take == "group" {
		g, k, _ := strings.Cut(r.Name, "/")
		return &Object{Ref: r.Name, Group: g, Kind: k, Content: map[string]any{}}, g + "/" + k
	}
	path := l.Paths[0]
	gk := "/ConfigMap"
	if l.Pod {
		gk = "/Pod"
	} else if len(l.Objects) > 0 {
		gk = l.Objects[0]
	}
	if i := strings.LastIndex(path, "@"); i >= 0 {
		gk, path = path[i+1:], path[:i]
	}
	g, k, _ := strings.Cut(gk, "/")
	c := map[string]any{"metadata": map[string]any{"name": "web"}}
	switch l.Take {
	case "keys":
		setAt(c, path, map[string]any{key: "x"})
	case "value":
		setAt(c, path, key)
	case "items":
		setAt(c, path, []any{key})
	}
	// a parameter needs a parent the row's platform owns, like one of its provisioners, and a class a provisioner to confirm it
	if l.Owners == "parent" {
		setAt(c, l.Parent, parentFor(m, catalogOwners(r, m.Locations.Generate)[0]))
	}
	if l.Confirm != "" && gk == l.Defines {
		setAt(c, l.Confirm, parentFor(m, catalogOwners(r, m.Locations.Generate)[0]))
	}
	// a taint, written key=value:Effect, sits in a manifest only as a Pod's toleration of it, so the example tolerates it where the location reads tolerations
	if tol := toleration(r.Name); tol != nil && slices.Contains(l.Paths, "spec.tolerations[].key") {
		c = map[string]any{"metadata": map[string]any{"name": "web"}, "spec": map[string]any{"tolerations": []any{tol}}}
	}
	return &Object{Ref: gk + " web", Group: g, Kind: k, Content: c}, key
}

// toleration takes a catalog name and, when its a taint with an effect, like nvidia.com/gpu=present:NoSchedule, gives back the toleration of it, else nil
func toleration(name string) map[string]any {
	kv, effect, ok := strings.Cut(name, ":")
	if !ok || !strings.Contains(kv, "/") || !slices.Contains([]string{"NoSchedule", "PreferNoSchedule", "NoExecute"}, effect) {
		return nil
	}
	k, v, _ := strings.Cut(kv, "=")
	// checking if the taint has no value, if so the toleration matches the key alone
	if v == "" {
		return map[string]any{"key": k, "operator": "Exists", "effect": effect}
	}
	return map[string]any{"key": k, "operator": "Equal", "value": v, "effect": effect}
}

// parentFor gives back a driver, provisioner or provider a platform owns, for its parameters
func parentFor(m *Map, d platform.Distribution) string {
	p := m.For(d)
	for _, c := range slices.Concat(p.Markers.StorageProvisioners, p.Markers.SecretProviderClassProviders, m.Owned[d].Values.Exact) {
		if slices.Contains(m.tableOwners("values", c), d) {
			return c
		}
	}
	return ""
}

// CatalogRow is one row of the cloud keys catalog, the fields the generator reads
type CatalogRow struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Kind     string `json:"kind"`
}

// catalogOwners gives back the platforms a catalog row stands for, narrowed by the generator's settings
func catalogOwners(r CatalogRow, g Generate) []platform.Distribution {
	for _, cp := range g.Platforms {
		if cp.Catalog != r.Platform {
			continue
		}
		d := domain(r.Name)
		for suffix, ds := range cp.Domains {
			if d == suffix || strings.HasSuffix(d, "."+suffix) {
				return ds
			}
		}
		return cp.Default
	}
	switch strings.ToLower(r.Platform) {
	case "eks":
		return []platform.Distribution{platform.EKS}
	case "aks":
		return []platform.Distribution{platform.AKS}
	case "gke":
		return []platform.Distribution{platform.GKE}
	case "karpenter":
		return []platform.Distribution{platform.EKS, platform.AKS}
	}
	return nil
}

// LocationOf gives back the location a catalog kind lands in, nil when none does
func (l *Locations) LocationOf(kind string) *Location {
	for i := range l.Locations {
		if slices.Contains(l.Locations[i].Catalog, kind) {
			return &l.Locations[i]
		}
	}
	return nil
}

// OutsideCluster tells if a catalog kind has no place in a cluster, like a tag on a cloud resource
func (l *Locations) OutsideCluster(kind string) bool {
	return slices.Contains(l.Generate.OutsideCluster, kind)
}

// BuildKeys turns catalog rows into each platform's key tables
// each name is owned by the broadest rule every catalog name under it agrees on, a domain suffix, a domain, a prefix, or the name itself
// so a new key under a domain one platform owns is that platform's with no change
// skipped gives back the rows no location takes, outside the cluster or of a kind no location names
func BuildKeys(rows []CatalogRow, locs *Locations) (owned map[platform.Distribution]*Owned, skipped []CatalogRow) {
	// names by table, with each one's owners
	byTable := map[string]names{"keys": {}, "values": {}, "groups": {}}
	notOwned := map[string]bool{}
	for _, n := range locs.Generate.NotOwned {
		notOwned[n] = true
	}
	for _, r := range rows {
		l := locs.LocationOf(r.Kind)
		if l == nil || l.Owners == "parent" || locs.OutsideCluster(r.Kind) {
			// a parameter is owned through its parent, which has rows of its own
			if l == nil || locs.OutsideCluster(r.Kind) {
				skipped = append(skipped, r)
			}
			continue
		}
		table := l.Owners
		name := r.Name
		if l.Take == "group" {
			table, name = "groups", domain(r.Name)
		}
		if notOwned[r.Name] || notOwned[name] {
			continue
		}
		// a taint or a label written with its value is owned by its key
		if i := strings.IndexAny(name, "=:"); i > 0 && strings.Contains(name, "/") {
			name = name[:i]
		}
		if byTable[table][name] == nil {
			byTable[table][name] = map[platform.Distribution]bool{}
		}
		for _, d := range catalogOwners(r, locs.Generate) {
			byTable[table][name][d] = true
		}
	}
	owned = map[platform.Distribution]*Owned{}
	for _, d := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
		owned[d] = &Owned{Distribution: d}
	}
	for table, all := range byTable {
		for name, ds := range all {
			for d := range ds {
				// invoking broadest to pick the rule, its defined below
				kind, rule := broadest(name, d, all, table, locs.Generate)
				t := pick(owned[d], table)
				switch kind {
				case "suffix":
					t.Suffixes = append(t.Suffixes, rule)
				case "prefix":
					t.Prefixes = append(t.Prefixes, rule)
				default:
					t.Exact = append(t.Exact, rule)
				}
			}
		}
	}
	for _, o := range owned {
		for _, t := range []*Table{&o.Keys, &o.Values, &o.Groups} {
			t.Suffixes = tidy(t.Suffixes)
			t.Prefixes = tidy(t.Prefixes)
			t.Exact = tidy(t.Exact)
			// a prefix or exact name a suffix or prefix already covers is left out
			t.Prefixes = slices.DeleteFunc(t.Prefixes, func(p string) bool { return (Table{Suffixes: t.Suffixes}).has(p) })
			t.Exact = slices.DeleteFunc(t.Exact, func(e string) bool { return (Table{Suffixes: t.Suffixes, Prefixes: t.Prefixes}).has(e) })
		}
	}
	return owned, skipped
}

// pick gives back one of a platform's tables by name
func pick(o *Owned, table string) *Table {
	switch table {
	case "values":
		return &o.Values
	case "groups":
		return &o.Groups
	}
	return &o.Keys
}

// tidy sorts and dedupes
func tidy(l []string) []string {
	sort.Strings(l)
	return slices.Compact(l)
}

// names are the catalog's names of one table, with each one's owners
type names map[string]map[platform.Distribution]bool

// agree counts the names a match takes, and tells if there are some and every one is d's
func (all names) agree(d platform.Distribution, match func(string) bool) (int, bool) {
	n := 0
	for other, ds := range all {
		if !match(other) {
			continue
		}
		if !ds[d] {
			return n, false
		}
		n++
	}
	return n, n > 0
}

// broadest gives back the broadest rule for a name owned by d that every catalog name it matches agrees on
func broadest(name string, d platform.Distribution, all names, table string, g Generate) (kind, rule string) {
	// checking if the name has a domain of its own, if so invoking domainRule for a rule on the domain, its defined below
	if dom := domain(name); (strings.Contains(name, "/") || table == "groups") && !slices.Contains(g.SharedDomains, dom) {
		if kind, rule := domainRule(dom, d, all, table, g); kind != "" {
			return kind, rule
		}
	}
	// a template, like rule-{n}-priority, or a name the catalog writes as a prefix, like actions., is owned by its start
	if i := strings.Index(name, "{"); i > 0 {
		return "prefix", name[:i]
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, "-") || strings.HasSuffix(name, "_") {
		return "prefix", name
	}
	// the name up to its first dash after the domain, like service.beta.kubernetes.io/aws-, when two or more names share it
	// a name with no domain, like a class, is matched exactly, users name their own classes gce-fast or azure-standard
	pre, rest, ok := strings.Cut(name, "/")
	if !ok {
		return "exact", name
	}
	if j := strings.IndexAny(rest, "-_"); j >= 3 && !slices.Contains(g.CommonWords, rest[:j]) {
		p := pre + "/" + rest[:j+1]
		if n, ok := all.agree(d, func(o string) bool { return strings.HasPrefix(o, p) }); ok && n >= 2 {
			return "prefix", p
		}
	}
	return "exact", name
}

// domainRule gives back the broadest rule on a name's domain that every catalog name under it agrees on, empty for none
// the registrable domain, like gke.io for networking.gke.io, when two or more of its domains agree, else the domain itself
func domainRule(dom string, d platform.Distribution, all names, table string, g Generate) (kind, rule string) {
	underShared := slices.ContainsFunc(g.SharedSuffixes, func(s string) bool { return dom == s || strings.HasSuffix(dom, "."+s) })
	if labels := strings.Split(dom, "."); len(labels) >= 2 && !underShared {
		reg := strings.Join(labels[len(labels)-2:], ".")
		doms := map[string]bool{}
		_, ok := all.agree(d, func(o string) bool {
			od := domain(o)
			in := od == reg || strings.HasSuffix(od, "."+reg)
			if in {
				doms[od] = true
			}
			return in
		})
		if ok && len(doms) >= 2 {
			return "suffix", reg
		}
	}
	if table == "groups" {
		if _, ok := all.agree(d, func(o string) bool { return o == dom || strings.HasSuffix(o, "."+dom) }); ok {
			return "suffix", dom
		}
		return "exact", dom
	}
	if _, ok := all.agree(d, func(o string) bool { return domain(o) == dom }); ok {
		return "prefix", dom + "/"
	}
	return "", ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
