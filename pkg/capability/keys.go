// reads where cloud keys sit on an object and which platform owns each, from locations.yaml and keys/*.yaml
// the tables are data generated from the cloud keys catalog, so a key in a known place, or under a known domain, needs no code

package capability

import (
	"fmt"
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
}

// Findings gives back every cloud key a platform owns on an object, in every location that applies to it
func (m *Map) Findings(o Object) []Finding {
	var out []Finding
	for i := range m.Locations.Locations {
		l := &m.Locations.Locations[i]
		// invoking found for the keys at one location, its defined below
		out = append(out, m.found(l, o)...)
	}
	return out
}

// found gives back the owned keys of one location on an object
func (m *Map) found(l *Location, o Object) []Finding {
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
		owners := func(k string) []platform.Distribution { return m.tableOwners(l.Owners, k) }
		// a parent's owner owns the keys under it, like a provisioner its parameters
		if l.Owners == "parent" {
			pv, _ := walk(base, l.Parent, gk, "value")
			parent := m.tableOwners("values", first(pv))
			owners = func(string) []platform.Distribution { return parent }
		}
		for _, p := range l.Paths {
			got, ptr := walk(base, p, gk, l.Take)
			for _, k := range got {
				// a taint or a node selector may carry its value, the key is what owns it
				name := k
				if os := owners(name); len(os) > 0 {
					f := Finding{Location: l, Key: name, Owners: os}
					switch {
					case ptr != "" && l.Take == "keys":
						f.Pointer = pointer(root) + ptr + "/" + escapePointer(k)
					case ptr != "":
						f.Pointer = pointer(root) + ptr
					}
					out = append(out, f)
				}
			}
		}
	}
	return out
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
	nodes := []any{content}
	listed := false
	for _, s := range steps {
		var next []any
		each := strings.HasSuffix(s, "[]")
		s = strings.TrimSuffix(s, "[]")
		for _, n := range nodes {
			nm, ok := n.(map[string]any)
			if !ok {
				continue
			}
			v := nm[s]
			if each {
				l, _ := v.([]any)
				next = append(next, l...)
				listed = true
				continue
			}
			if v != nil {
				next = append(next, v)
			}
		}
		nodes = next
	}
	for _, n := range nodes {
		switch take {
		case "keys":
			if nm, ok := n.(map[string]any); ok {
				got = append(got, sortedKeys(nm)...)
			}
			// a list item's key, like a toleration's or a match expression's
			if s, ok := n.(string); ok {
				got = append(got, s)
			}
		case "value":
			if s, ok := n.(string); ok && s != "" {
				got = append(got, s)
			}
		case "items":
			if l, ok := n.([]any); ok {
				for _, v := range l {
					if s, ok := v.(string); ok {
						got = append(got, s)
					}
				}
			}
		}
	}
	if (take == "keys" || take == "value") && !listed && len(steps) > 0 {
		ptr = pointer(strings.Join(steps, "."))
	}
	return got, ptr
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
	// a parameter needs a parent the row's platform owns, like one of its provisioners
	if l.Owners == "parent" {
		setAt(c, l.Parent, parentFor(m, catalogOwners(r, m.Locations.Generate)[0]))
	}
	return &Object{Ref: gk + " web", Group: g, Kind: k, Content: c}, key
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

// BuildKeys turns catalog rows into each platform's key tables
// each name is owned by the broadest rule every catalog name under it agrees on, a domain suffix, a domain, a prefix, or the name itself
// so a new key under a domain one platform owns is that platform's with no change
// skipped gives back the rows no location takes, outside the cluster or of a kind no location names
func BuildKeys(rows []CatalogRow, locs *Locations) (owned map[platform.Distribution]*Owned, skipped []CatalogRow) {
	// names by table, with each one's owners
	names := map[string]map[string]map[platform.Distribution]bool{"keys": {}, "values": {}, "groups": {}}
	notOwned := map[string]bool{}
	for _, n := range locs.Generate.NotOwned {
		notOwned[n] = true
	}
	for _, r := range rows {
		l := locs.LocationOf(r.Kind)
		if l == nil || l.Owners == "parent" || slices.Contains(locs.Generate.OutsideCluster, r.Kind) {
			// a parameter is owned through its parent, which has rows of its own
			if l == nil || slices.Contains(locs.Generate.OutsideCluster, r.Kind) {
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
		if names[table][name] == nil {
			names[table][name] = map[platform.Distribution]bool{}
		}
		for _, d := range catalogOwners(r, locs.Generate) {
			names[table][name][d] = true
		}
	}
	owned = map[platform.Distribution]*Owned{}
	for _, d := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
		owned[d] = &Owned{Distribution: d}
	}
	for table, all := range names {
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

// broadest gives back the broadest rule for a name owned by d that every catalog name it matches agrees on
func broadest(name string, d platform.Distribution, all map[string]map[platform.Distribution]bool, table string, g Generate) (kind, rule string) {
	// agree counts the catalog names matching, and tells if every one is d's
	agree := func(match func(string) bool) (int, bool) {
		n := 0
		for other, ds := range all {
			if match(other) {
				if !ds[d] {
					return n, false
				}
				n++
			}
		}
		return n, n > 0
	}
	qualified := strings.Contains(name, "/") || table == "groups"
	dom := domain(name)
	underShared := slices.ContainsFunc(g.SharedSuffixes, func(s string) bool { return dom == s || strings.HasSuffix(dom, "."+s) })
	if qualified && !slices.Contains(g.SharedDomains, dom) {
		// the registrable domain, like gke.io for networking.gke.io, when two or more of its domains agree
		if labels := strings.Split(dom, "."); len(labels) >= 2 && !underShared {
			reg := strings.Join(labels[len(labels)-2:], ".")
			doms := map[string]bool{}
			_, ok := agree(func(o string) bool {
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
			if _, ok := agree(func(o string) bool { return o == dom || strings.HasSuffix(o, "."+dom) }); ok {
				return "suffix", dom
			}
			return "exact", dom
		}
		if _, ok := agree(func(o string) bool { return domain(o) == dom }); ok {
			return "prefix", dom + "/"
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
	rest, pre := name, ""
	if i := strings.Index(name, "/"); i >= 0 {
		pre, rest = name[:i+1], name[i+1:]
	}
	if j := strings.IndexAny(rest, "-_"); j >= 3 && !slices.Contains(g.CommonWords, rest[:j]) {
		p := pre + rest[:j+1]
		if n, ok := agree(func(o string) bool { return strings.HasPrefix(o, p) }); ok && n >= 2 {
			return "prefix", p
		}
	}
	return "exact", name
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
