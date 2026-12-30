// Command score is the drift harness's scorer and, for the seed mode, its planner.
//
//	score score --key answer-key.yaml --diff diff.json [--findings findings.json]
//	score prep --dir SET_DIR --namespace NS --out FILE [--argocd APP | --flux NAME] [--served FILE] [--exists FILE] [--crds FILE]
//	score plan --seed N --objects objects.json --before before.pb --changes M --key KEY --script SCRIPT [--min-held F]

// score compares setdrift diff --format json of the before and after
// snapshots with the answer key, and prints what was caught, missed and
// flagged without cause, with precision and recall. findings, when given, is
// a list of objects some findings logic judged changed outside your tools,
// scored the same way by object.
//
// prep writes a corpus set's manifests as one file with every namespaced
// object moved into NS, and prints the objects as JSON for plan. --argocd
// stamps Argo CD's tracking annotation for an app of that name, --flux the
// labels of a Flux Kustomization, as those tools would when they apply.
// --served and --exists leave out objects that can't apply here, --crds
// writes the set's CRDs apart, and the set's webhooks are made to fail open.
// Helm tests and hook Jobs and Pods are left out, other hook objects lose
// their hook annotations, and each object left out is logged with why.
//
// plan picks M changes at random from the objects with the seed, one change
// per object from the templates below, among the objects the before snapshot
// holds (a set's object that failed to apply gets no change), and writes the shell script that makes
// them and the answer key that scores them. It logs how many of prep's
// objects the before snapshot holds, and which are missing, in the key's
// header too, with a WARNING below --min-held (0.8).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: score score|prep|plan [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "score":
		err = runScore(os.Args[2:], os.Stdout)
	case "prep":
		err = runPrep(os.Args[2:], os.Stdout)
	case "plan":
		err = runPlan(os.Args[2:])

	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "score:", redact.Scrub(err))
		os.Exit(1)
	}
}

// Ref names an object as setdrift diff keys it
type Ref struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r Ref) String() string {
	k := r.Kind
	if r.Group != "" {
		k += "." + r.Group
	}
	if r.Namespace != "" {
		return k + " " + r.Namespace + "/" + r.Name
	}
	return k + " " + r.Name
}

// Entry is one change of the answer key
type Entry struct {
	ID     string `json:"id"`
	Object Ref    `json:"object"`
	// Field is the diff path, "" for any field, (added) or (removed) for the object itself
	Field  string `json:"field"`
	Actor  string `json:"actor"`
	Expect string `json:"expect"`
	Why    string `json:"why,omitempty"`
}

// Key is the answer key file
type Key struct {
	Changes []Entry `json:"changes"`
}

// Finding is one object findings logic judged changed outside your tools
type Finding struct {
	Ref
	Change  string `json:"change"`
	Outside bool   `json:"outside"`
	Owner   string `json:"owner"`
	Manager string `json:"manager"`
	Held    string `json:"held,omitempty"`
}

func readKey(path string) (Key, error) {
	var k Key
	b, err := os.ReadFile(path)
	if err != nil {
		return k, err
	}
	if err := yaml.UnmarshalStrict(b, &k); err != nil {
		return k, fmt.Errorf("%s: %w", path, err)
	}
	for _, e := range k.Changes {
		if e.Expect != "finding" && e.Expect != "none" {
			return k, fmt.Errorf("%s: %s: expect is %q, not finding or none", path, e.ID, e.Expect)
		}
	}
	return k, nil
}

func refOf(o diff.Object) Ref {
	return Ref{Group: o.Key.Group, Kind: o.Key.Kind, Namespace: o.Key.Namespace, Name: o.Key.Name}
}

// hit is one thing the diff reported: an object and a field path, or the
// object itself when it is only on one side
type hit struct {
	ref     Ref
	field   string
	manager string
}

func diffHits(r diff.Result) []hit {
	var out []hit
	for _, c := range r.Changed {
		for _, f := range c.Fields {
			out = append(out, hit{refOf(c.A), f.Path, c.B.Manager})
		}
	}
	for _, o := range r.OnlyA {
		out = append(out, hit{refOf(o), "(removed)", o.Manager})
	}
	for _, o := range r.OnlyB {
		out = append(out, hit{refOf(o), "(added)", o.Manager})
	}
	return out
}

// matches says whether a diff field is the entry's: the same object and the
// field the same path or under it, any field when the entry names none
func (e Entry) matches(h hit) bool {
	if e.Object != h.ref {
		return false
	}
	switch {
	case e.Field == "":
		return h.field != "(added)" && h.field != "(removed)"
	case e.Field == "(added)" || e.Field == "(removed)":
		return h.field == e.Field
	}
	return pathUnder(h.field, e.Field)
}

// pathUnder is p equal to want, or under it, or above it (a diff can report
// a whole list where the key names one item)
func pathUnder(p, want string) bool {
	norm := func(s string) string { return strings.NewReplacer("[", ".", "]", "", `"`, "").Replace(s) }
	p, want = norm(p), norm(want)
	return p == want || strings.HasPrefix(p, want+".") || strings.HasPrefix(want, p+".")
}

// tally is a score of one source, the diff or the findings
type tally struct {
	caught, missed, decoyHit, decoyQuiet []string
	unexplained                          []string
	actorWrong                           []string
}

func (t tally) precisionRecall() (float64, float64) {
	tp := float64(len(t.caught))
	fp := float64(len(t.decoyHit) + len(t.unexplained))
	fn := float64(len(t.missed))
	p, r := 1.0, 1.0
	if tp+fp > 0 {
		p = tp / (tp + fp)
	}
	if tp+fn > 0 {
		r = tp / (tp + fn)
	}
	return p, r
}

func scoreDiff(k Key, r diff.Result) tally {
	var t tally
	hits := diffHits(r)
	for _, e := range k.Changes {
		var got []hit
		for _, h := range hits {
			if e.matches(h) {
				got = append(got, h)
			}
		}
		switch {
		case e.Expect == "finding" && len(got) > 0:
			// setdrift diff names the object's owner, not who wrote the change, so the actor isn't scored here
			t.caught = append(t.caught, e.ID)
		case e.Expect == "finding":
			t.missed = append(t.missed, e.ID)
		case len(got) > 0:
			t.decoyHit = append(t.decoyHit, fmt.Sprintf("%s (%s)", e.ID, got[0].field))
		default:
			t.decoyQuiet = append(t.decoyQuiet, e.ID)
		}
	}
	// a field no entry explains is a false alarm, counted once per object
	seen := map[string]bool{}
	for _, h := range hits {
		if slices.ContainsFunc(k.Changes, func(e Entry) bool { return e.matches(h) || (e.Field == "" && e.Object == h.ref) }) {
			continue
		}
		s := h.ref.String()
		if !seen[s] {
			seen[s] = true
			t.unexplained = append(t.unexplained, fmt.Sprintf("%s %s (%s)", s, h.field, h.manager))
		}
	}
	return t
}

func scoreFindings(k Key, fs []Finding) tally {
	var t tally
	outside := map[Ref]Finding{}
	for _, f := range fs {
		if f.Outside {
			outside[f.Ref] = f
		}
	}
	expected := map[Ref]bool{}
	for _, e := range k.Changes {
		if e.Expect == "finding" {
			expected[e.Object] = true
		}
	}
	for _, e := range k.Changes {
		f, ok := outside[e.Object]
		switch {
		case e.Expect == "finding" && ok:
			t.caught = append(t.caught, e.ID)
			named := f.Manager
			if f.Held != "" {
				named = f.Held
			}
			if e.Actor != "" && named != e.Actor {
				t.actorWrong = append(t.actorWrong, fmt.Sprintf("%s (named %s, the key says %s)", e.ID, named, e.Actor))
			}
		case e.Expect == "finding":
			t.missed = append(t.missed, e.ID)
		// a decoy on an object with a real change too can't be judged by object
		case expected[e.Object]:
		case ok:
			t.decoyHit = append(t.decoyHit, e.ID)
		default:
			t.decoyQuiet = append(t.decoyQuiet, e.ID)
		}
	}
	keyed := map[Ref]bool{}
	for _, e := range k.Changes {
		keyed[e.Object] = true
	}
	for _, f := range fs {
		if f.Outside && !keyed[f.Ref] {
			t.unexplained = append(t.unexplained, fmt.Sprintf("%s %s (%s)", f.Ref, f.Change, f.Manager))
		}
	}
	return t
}

func printTally(w io.Writer, title string, t tally) {
	p, r := t.precisionRecall()
	fmt.Fprintf(w, "%s\n", title)
	fmt.Fprintf(w, "  caught %d, missed %d, decoys flagged %d, decoys quiet %d, unexplained %d\n",
		len(t.caught), len(t.missed), len(t.decoyHit), len(t.decoyQuiet), len(t.unexplained))
	fmt.Fprintf(w, "  precision %.2f, recall %.2f\n", p, r)
	list := func(name string, xs []string) {
		for _, x := range xs {
			fmt.Fprintf(w, "  %s: %s\n", name, x)
		}
	}
	list("missed", t.missed)
	list("decoy flagged", t.decoyHit)
	list("unexplained", t.unexplained)
	list("wrong actor", t.actorWrong)
}

func runScore(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("score", flag.ContinueOnError)
	keyPath := fs.String("key", "", "the answer key")
	diffPath := fs.String("diff", "", "setdrift diff --format json of the two snapshots")
	findingsPath := fs.String("findings", "", "findings as JSON, optional")
	skipPath := fs.String("skip", "", "a file of change ids that failed to apply, left out of the score")
	if err := fs.Parse(args); err != nil {
		return err
	}
	k, err := readKey(*keyPath)
	if err != nil {
		return err
	}
	if *skipPath != "" {
		if b, err := os.ReadFile(*skipPath); err == nil {
			skip := strings.Fields(string(b))
			k.Changes = slices.DeleteFunc(k.Changes, func(e Entry) bool { return slices.Contains(skip, e.ID) })
			if len(skip) > 0 {
				fmt.Fprintf(w, "left out, failed to apply: %s\n", strings.Join(skip, ", "))
			}
		}
	}
	b, err := os.ReadFile(*diffPath)
	if err != nil {
		return err
	}
	var r diff.Result
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("%s: %w", *diffPath, err)
	}
	printTally(w, "setdrift diff, by object and field", scoreDiff(k, r))
	if *findingsPath != "" {
		b, err := os.ReadFile(*findingsPath)
		if err != nil {
			return err
		}
		var f []Finding
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf("%s: %w", *findingsPath, err)
		}
		printTally(w, "findings, by object", scoreFindings(k, f))
	}
	return nil
}

// clusterScoped are the kinds prep leaves where they are, every other kind
// moves into the set's namespace
var clusterScoped = map[string]bool{
	"Namespace": true, "ClusterRole": true, "ClusterRoleBinding": true, "CustomResourceDefinition": true,
	"StorageClass": true, "PriorityClass": true, "PersistentVolume": true, "IngressClass": true,
	"ValidatingWebhookConfiguration": true, "MutatingWebhookConfiguration": true, "APIService": true,
	"RuntimeClass": true, "ValidatingAdmissionPolicy": true, "ValidatingAdmissionPolicyBinding": true,
}

// Object is one object prep wrote, as plan reads it
type Object struct {
	Ref
	APIVersion string `json:"apiVersion"`
	// Keys are a ConfigMap's or Secret's data keys, Containers a workload's container names
	Keys       []string `json:"keys,omitempty"`
	Containers []string `json:"containers,omitempty"`
	Replicas   bool     `json:"replicas,omitempty"`
	Service    string   `json:"serviceType,omitempty"`
}

func runPrep(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("prep", flag.ContinueOnError)
	dir := fs.String("dir", "", "the set's directory of manifests")
	ns := fs.String("namespace", "", "the namespace the set's objects move into")
	out := fs.String("out", "", "the file to write")
	argoApp := fs.String("argocd", "", "stamp Argo CD's tracking annotation for this app")
	fluxName := fs.String("flux", "", "stamp the labels of this Flux Kustomization")
	servedPath := fs.String("served", "", "a file of the kinds the cluster serves, Kind.group a line, to leave out objects of any other kind")
	existsPath := fs.String("exists", "", "a file of the cluster-scoped objects already on the cluster, Kind/name a line, to leave out")
	crdsOut := fs.String("crds", "", "the file to write the set's CRDs to, apart from its other objects, so they're created first")
	if err := fs.Parse(args); err != nil {
		return err
	}
	served, err := readLines(*servedPath)
	if err != nil {
		return err
	}
	exists, err := readLines(*existsPath)
	if err != nil {
		return err
	}
	var files []string
	err = filepath.WalkDir(*dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")) && filepath.Base(p) != "kustomization.yaml" {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(files)
	var docs []map[string]any
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for _, doc := range splitDocs(b) {
			var m map[string]any
			if err := yaml.Unmarshal(doc, &m); err != nil || m == nil || m["kind"] == nil {
				continue
			}
			docs = append(docs, m)
		}
	}
	if *servedPath != "" && len(served) == 0 {
		fmt.Fprintf(os.Stderr, "WARNING: prep: %s lists no served kinds, so every object of %s is left out\n", *servedPath, *ns)
	}
	addCRDVersions(docs, served, exists)
	// the set's ServiceAccounts move into ns with it
	sas := map[string]bool{}
	for _, m := range docs {
		if meta, _ := m["metadata"].(map[string]any); m["kind"] == "ServiceAccount" && meta != nil {
			if n, _ := meta["name"].(string); n != "" {
				sas[n] = true
			}
		}
	}
	var buf, crds bytes.Buffer
	var objs []Object
	for _, m := range docs {
		o, why := prepObject(m, *ns, sas)
		if why == "" {
			why = leaveOut(o, m, served, exists, *servedPath != "")
		}
		if why != "" {
			fmt.Fprintf(os.Stderr, "prep: left out %s %s: %s\n", o.APIVersion, refName(o), why)
			continue
		}
		unhook(m)
		soften(m, *ns)
		stamp(m, o, *argoApp, *fluxName)
		y, err := yaml.Marshal(m)
		if err != nil {
			return err
		}
		to := &buf
		if *crdsOut != "" && o.Kind == "CustomResourceDefinition" {
			to = &crds
		}
		to.WriteString("---\n")
		to.Write(y)
		objs = append(objs, o)
	}
	fmt.Fprintf(os.Stderr, "prep: %s kept %d of %d objects, left out %d\n", *ns, len(objs), len(docs), len(docs)-len(objs))
	if len(objs) == 0 {
		fmt.Fprintf(os.Stderr, "WARNING: prep kept no objects of the set for %s, it tests nothing\n", *ns)
	}
	if err := os.WriteFile(*out, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if *crdsOut != "" {
		if err := os.WriteFile(*crdsOut, crds.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return json.NewEncoder(w).Encode(objs)
}

// readLines reads a file of one value a line into a set, no file gives an empty set
func readLines(path string) (map[string]bool, error) {
	set := map[string]bool{}
	if path == "" {
		return set, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			set[l] = true
		}
	}
	return set, nil
}

// servedKey names a served version of a kind as apiVersion and Kind, the way the harness lists what the cluster serves
func servedKey(apiVersion, kind string) string { return apiVersion + " " + kind }

// refName names an object for a log line, Kind namespace/name
func refName(o Object) string {
	if o.Namespace == "" {
		return o.Kind + " " + o.Name
	}
	return o.Kind + " " + o.Namespace + "/" + o.Name
}

// crdVersions gives the served versions a CRD defines, as servedKey names them, or none for any other object
func crdVersions(m map[string]any) []string {
	if m["kind"] != "CustomResourceDefinition" {
		return nil
	}
	spec, _ := m["spec"].(map[string]any)
	names, _ := spec["names"].(map[string]any)
	group, _ := spec["group"].(string)
	kind, _ := names["kind"].(string)
	if kind == "" || group == "" {
		return nil
	}
	var out []string
	vs, _ := spec["versions"].([]any)
	for _, v := range vs {
		vm, _ := v.(map[string]any)
		name, _ := vm["name"].(string)
		if served, ok := vm["served"].(bool); name != "" && (!ok || served) {
			out = append(out, servedKey(group+"/"+name, kind))
		}
	}
	// a v1beta1 CRD names one version in spec.version
	if v, _ := spec["version"].(string); v != "" {
		out = append(out, servedKey(group+"/"+v, kind))
	}
	return out
}

// addCRDVersions adds to served the versions the set's CRDs serve, since they're served once those CRDs are created
// a CRD already on the cluster is left out as a collision and never written, so the cluster's own versions stand and its versions aren't added
func addCRDVersions(docs []map[string]any, served, exists map[string]bool) {
	for _, m := range docs {
		meta, _ := m["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if exists["CustomResourceDefinition/"+name] {
			continue
		}
		for _, k := range crdVersions(m) {
			served[k] = true
		}
	}
}

// hookAnnotation is the annotation Helm reads an object's hook from, its weight and delete policy share the prefix
const hookAnnotation = "helm.sh/hook"

// leaveOut tells why prep leaves o out, or "" to write it: a version the cluster doesn't serve would fail, and fail a whole helm release with it,
// and a cluster-scoped object already there, like the CRDs of the harness's own Argo CD, would take it over or fail the release
// an APIService is left out, since its service doesn't run here and an unavailable APIService breaks discovery for every client
// a Helm test, and a hook Job or Pod, is left out, since it runs once and is gone, and one that can't finish on kind would hold the release
func leaveOut(o Object, m map[string]any, served, exists map[string]bool, checkServed bool) string {
	meta, _ := m["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	hook, _ := ann[hookAnnotation].(string)
	switch {
	case o.Kind == "APIService":
		return "an APIService, its service doesn't run here"
	case strings.Contains(hook, "test"):
		return "a Helm test (" + hook + ")"
	case hook != "" && (o.Kind == "Job" || o.Kind == "Pod"):
		return "a Helm hook " + o.Kind + " (" + hook + ")"
	case checkServed && !served[servedKey(o.APIVersion, o.Kind)]:
		return "the cluster doesn't serve " + o.APIVersion + " " + o.Kind + " and the set's CRDs don't define it"
	case o.Namespace == "" && exists[o.Kind+"/"+o.Name] && o.Kind == "CustomResourceDefinition":
		return "CRD collision, the cluster already has this CRD"
	case o.Namespace == "" && exists[o.Kind+"/"+o.Name]:
		return "already on the cluster"
	}
	return ""
}

// unhook takes the Helm hook annotations off an object prep keeps, so a helm set installs it as a plain template and the before snapshot holds it
func unhook(m map[string]any) {
	meta, _ := m["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	for k := range ann {
		if strings.HasPrefix(k, hookAnnotation) {
			delete(ann, k)
		}
	}
	if ann != nil && len(ann) == 0 {
		delete(meta, "annotations")
	}
}

// soften points a set's admission webhooks at the set's namespace and makes them fail open,
// since the webhook's server doesn't run here, and a webhook that fails closed refuses every later write it matches, the harness's own changes too
func soften(m map[string]any, ns string) {
	if m["kind"] != "ValidatingWebhookConfiguration" && m["kind"] != "MutatingWebhookConfiguration" {
		return
	}
	hooks, _ := m["webhooks"].([]any)
	for _, h := range hooks {
		hm, ok := h.(map[string]any)
		if !ok {
			continue
		}
		hm["failurePolicy"] = "Ignore"
		hm["timeoutSeconds"] = 2
		cc, _ := hm["clientConfig"].(map[string]any)
		if svc, ok := cc["service"].(map[string]any); ok {
			svc["namespace"] = ns
		}
	}
}

func splitDocs(b []byte) [][]byte {
	var out [][]byte
	for _, d := range bytes.Split(append([]byte("\n"), b...), []byte("\n---")) {
		if len(bytes.TrimSpace(d)) > 0 {
			out = append(out, d)
		}
	}
	return out
}

// prepObject moves a namespaced object into ns and reads what plan needs, or tells why it's left out;
// a Namespace or a List is left out, since the set gets its own namespace
// sas are the names of the set's ServiceAccounts, which move into ns with it
func prepObject(m map[string]any, ns string, sas map[string]bool) (Object, string) {
	kind, _ := m["kind"].(string)
	api, _ := m["apiVersion"].(string)
	meta, _ := m["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	o := Object{Ref: Ref{Kind: kind, Name: name}, APIVersion: api}
	switch {
	case meta == nil || name == "":
		return o, "no name"
	case kind == "Namespace":
		return o, "a Namespace, the set gets its own"
	case strings.HasSuffix(kind, "List"):
		return o, "a List"
	}
	if i := strings.LastIndexByte(api, '/'); i >= 0 {
		o.Group = api[:i]
	}
	if !clusterScoped[kind] {
		meta["namespace"] = ns
		o.Namespace = ns
	}
	// the set's ServiceAccounts moved into ns with it, so a binding's subjects naming them follow, and any other subject stays as written
	if kind == "RoleBinding" || kind == "ClusterRoleBinding" {
		subjects, _ := m["subjects"].([]any)
		for _, sub := range subjects {
			if sm, ok := sub.(map[string]any); ok && sm["kind"] == "ServiceAccount" {
				if n, _ := sm["name"].(string); sas[n] {
					sm["namespace"] = ns
				}
			}
		}
	}
	switch kind {
	case "ConfigMap", "Secret":
		for _, f := range []string{"data", "stringData"} {
			if d, ok := m[f].(map[string]any); ok {
				for k := range d {
					o.Keys = append(o.Keys, k)
				}
			}
		}
		slices.Sort(o.Keys)
	case "Deployment", "StatefulSet", "DaemonSet":
		o.Replicas = kind != "DaemonSet"
		spec, _ := m["spec"].(map[string]any)
		tmpl, _ := spec["template"].(map[string]any)
		pspec, _ := tmpl["spec"].(map[string]any)
		cs, _ := pspec["containers"].([]any)
		for _, c := range cs {
			if cm, ok := c.(map[string]any); ok {
				if n, ok := cm["name"].(string); ok {
					o.Containers = append(o.Containers, n)
				}
			}
		}
	case "Service":
		spec, _ := m["spec"].(map[string]any)
		o.Service, _ = spec["type"].(string)
		if o.Service == "" {
			o.Service = "ClusterIP"
		}
	}
	return o, ""
}

// stamp writes the marker Argo CD or Flux puts on what it applies, so the
// object's owner reads as it would on a cluster that tool synced
func stamp(m map[string]any, o Object, argoApp, fluxName string) {
	meta := m["metadata"].(map[string]any)
	put := func(field, k, v string) {
		mm, _ := meta[field].(map[string]any)
		if mm == nil {
			mm = map[string]any{}
		}
		mm[k] = v
		meta[field] = mm
	}
	if argoApp != "" {
		put("annotations", "argocd.argoproj.io/tracking-id", fmt.Sprintf("%s:%s/%s:%s/%s", argoApp, o.Group, o.Kind, o.Namespace, o.Name))
	}
	if fluxName != "" {
		put("labels", "kustomize.toolkit.fluxcd.io/name", fluxName)
		put("labels", "kustomize.toolkit.fluxcd.io/namespace", "flux-system")
	}
}

// template is one kind of change plan can make on an object
type template struct {
	name  string
	ok    func(Object) bool
	apply func(Object, *rand.Rand) (cmd string, e Entry)
}

func kubectlNS(o Object) string {
	if o.Namespace == "" {
		return "kc"
	}
	return "kc -n " + o.Namespace
}

func resource(o Object) string {
	if o.Group == "" {
		return strings.ToLower(o.Kind) + "/" + o.Name
	}
	return strings.ToLower(o.Kind) + "." + o.Group + "/" + o.Name
}

func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

var templates = []template{
	{"label", func(Object) bool { return true }, func(o Object, _ *rand.Rand) (string, Entry) {
		return fmt.Sprintf("%s label %s drift-harness=hand --overwrite", kubectlNS(o), resource(o)),
			Entry{Field: "metadata.labels.drift-harness", Actor: "kubectl-label", Expect: "finding", Why: "kubectl label"}
	}},
	{"annotate", func(Object) bool { return true }, func(o Object, _ *rand.Rand) (string, Entry) {
		return fmt.Sprintf("%s annotate %s drift-harness/owner=hand --overwrite", kubectlNS(o), resource(o)),
			Entry{Field: "metadata.annotations.drift-harness/owner", Actor: "kubectl-annotate", Expect: "finding", Why: "kubectl annotate"}
	}},
	{"scale", func(o Object) bool { return o.Replicas }, func(o Object, _ *rand.Rand) (string, Entry) {
		return fmt.Sprintf("%s scale %s --replicas=2", kubectlNS(o), resource(o)),
			Entry{Field: "spec.replicas", Actor: "kubectl", Expect: "finding", Why: "kubectl scale"}
	}},
	{"set-image", func(o Object) bool { return len(o.Containers) > 0 }, func(o Object, r *rand.Rand) (string, Entry) {
		c := o.Containers[r.IntN(len(o.Containers))]
		return fmt.Sprintf("%s set image %s %s=public.ecr.aws/docker/library/busybox:1.36", kubectlNS(o), resource(o), c),
			Entry{Field: "spec.template.spec.containers", Actor: "kubectl-set", Expect: "finding", Why: "kubectl set image"}
	}},
	{"config-key", func(o Object) bool { return o.Kind == "ConfigMap" && len(o.Keys) > 0 }, func(o Object, r *rand.Rand) (string, Entry) {
		k := o.Keys[r.IntN(len(o.Keys))]
		p, _ := json.Marshal(map[string]any{"data": map[string]string{k: "changed-by-hand"}})
		return fmt.Sprintf("%s patch %s --type merge -p %s", kubectlNS(o), resource(o), q(string(p))),
			Entry{Field: "data." + k, Actor: "kubectl-patch", Expect: "finding", Why: "kubectl patch of a ConfigMap key"}
	}},
	{"secret-value", func(o Object) bool { return o.Kind == "Secret" && len(o.Keys) > 0 }, func(o Object, r *rand.Rand) (string, Entry) {
		k := o.Keys[r.IntN(len(o.Keys))]
		p, _ := json.Marshal(map[string]any{"stringData": map[string]string{k: "fake-harness-changed"}})
		return fmt.Sprintf("%s patch %s --type merge -p %s", kubectlNS(o), resource(o), q(string(p))),
			Entry{Field: "", Actor: "kubectl-patch", Expect: "finding", Why: "a Secret value changed by hand, fake values"}
	}},
	{"delete", func(o Object) bool { return o.Namespace != "" }, func(o Object, _ *rand.Rand) (string, Entry) {
		return fmt.Sprintf("%s delete %s --wait=false", kubectlNS(o), resource(o)),
			Entry{Field: "(removed)", Actor: "kubectl", Expect: "finding", Why: "an object deleted by hand"}
	}},
	{"status-only", func(o Object) bool { return o.Kind == "Service" && o.Service == "LoadBalancer" }, func(o Object, _ *rand.Rand) (string, Entry) {
		return fmt.Sprintf("%s patch %s --subresource=status --type merge -p %s", kubectlNS(o), resource(o),
				q(`{"status":{"loadBalancer":{"ingress":[{"ip":"203.0.113.20"}]}}}`)),
			Entry{Field: "status", Actor: "kubectl-patch", Expect: "none", Why: "a status-only write, a decoy"}
	}},
}

func runPlan(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	seed := fs.Uint64("seed", 0, "the seed")
	objPath := fs.String("objects", "", "the objects prep printed, one JSON list per line")
	n := fs.Int("changes", 10, "how many changes to make")
	beforePath := fs.String("before", "", "the before snapshot, only objects it holds get a change")
	keyPath := fs.String("key", "", "the answer key to write")
	scriptPath := fs.String("script", "", "the script of changes to write")
	minHeld := fs.Float64("min-held", defaultMinHeld, "warn when the before snapshot holds a smaller share of prep's objects than this")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := os.ReadFile(*objPath)
	if err != nil {
		return err
	}
	var objs []Object
	holdLine := ""
	dec := json.NewDecoder(bytes.NewReader(b))
	for {
		var part []Object
		if err := dec.Decode(&part); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		objs = append(objs, part...)
	}
	if *beforePath != "" {
		b, err := os.ReadFile(*beforePath)
		if err != nil {
			return err
		}
		snap, err := snapshot.Parse(b)
		if err != nil {
			return fmt.Errorf("%s: %w", *beforePath, err)
		}
		held := map[Ref]bool{}
		for _, r := range snap.GetResources() {
			g := ""
			if i := strings.LastIndexByte(r.GetApiVersion(), '/'); i >= 0 {
				g = r.GetApiVersion()[:i]
			}
			held[Ref{Group: g, Kind: r.GetKind(), Namespace: r.GetNamespace(), Name: r.GetName()}] = true
		}
		var line string
		objs, line = holdShare(objs, held, *minHeld)
		fmt.Fprintln(os.Stderr, line)
		holdLine = "# " + strings.ReplaceAll(line, "\n", "\n# ") + "\n"
	}
	key, script := plan(*seed, objs, *n)
	y, err := yaml.Marshal(key)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("# the answer key of seed %d, made by score plan from the change templates\n", *seed) + holdLine
	if err := os.WriteFile(*keyPath, append([]byte(header), y...), 0o644); err != nil {
		return err
	}
	return os.WriteFile(*scriptPath, []byte(script), 0o644)
}

// defaultMinHeld is the share of prep's objects the before snapshot should hold; below it a run tests much less of its sets than it picked
// the bulk sample of bad YAML from the-stack is the usual set to fall short, by design
const defaultMinHeld = 0.8

// holdShare keeps the objects the before snapshot holds, the ones that applied, and says how many of how many, which are missing,
// and with a WARNING line when the share is below minHeld
func holdShare(objs []Object, held map[Ref]bool, minHeld float64) ([]Object, string) {
	var kept []Object
	var missing []string
	for _, o := range objs {
		if held[o.Ref] {
			kept = append(kept, o)
		} else {
			missing = append(missing, refName(o))
		}
	}
	line := fmt.Sprintf("plan: %d of %d objects held by before", len(kept), len(objs))
	if len(missing) > 0 {
		line += ", missing: " + strings.Join(missing, ", ")
	}
	if len(objs) == 0 {
		line += "\nWARNING: prep wrote no objects, so the run tests nothing"
	} else if float64(len(kept)) < minHeld*float64(len(objs)) {
		line += fmt.Sprintf("\nWARNING: before holds %.0f%% of the objects prep wrote, below the %.0f%% floor (--min-held)",
			100*float64(len(kept))/float64(len(objs)), 100*minHeld)
	}
	return kept, line
}

// plan picks n objects with the seed, one change each, plus one object made
// by hand in each namespace it touched; the same seed and objects give the
// same plan
func plan(seed uint64, objs []Object, n int) (Key, string) {
	r := rand.New(rand.NewPCG(seed, seed^0x5e7d71f7))
	order := slices.Clone(objs)
	r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	var key Key
	var sb strings.Builder
	sb.WriteString("# the changes of this seed, sourced by seed.sh, with kc from e2e-lib.sh\n")
	nss := map[string]bool{}
	for _, o := range order {
		if len(key.Changes) >= n {
			break
		}
		var fit []template
		for _, t := range templates {
			if t.ok(o) {
				fit = append(fit, t)
			}
		}
		if len(fit) == 0 {
			continue
		}
		t := fit[r.IntN(len(fit))]
		cmd, e := t.apply(o, r)
		e.ID = fmt.Sprintf("%s-%s-%s", t.name, strings.ToLower(o.Kind), o.Name)
		e.Object = o.Ref
		key.Changes = append(key.Changes, e)
		fmt.Fprintf(&sb, "say 'change %s'\n%s >/dev/null || echo %s >>\"$e2e_keep/failed-changes.txt\"\n", e.ID, cmd, e.ID)
		if o.Namespace != "" {
			nss[o.Namespace] = true
		}
	}
	for _, ns := range slices.Sorted(func(yield func(string) bool) {
		for k := range nss {
			if !yield(k) {
				return
			}
		}
	}) {
		e := Entry{ID: "hand-configmap-" + ns, Object: Ref{Kind: "ConfigMap", Namespace: ns, Name: "drift-harness-hand"},
			Field: "(added)", Actor: "kubectl-create", Expect: "finding", Why: "an object made by hand in a managed namespace"}
		key.Changes = append(key.Changes, e)
		fmt.Fprintf(&sb, "say 'change %s'\nkc -n %s create configmap drift-harness-hand --from-literal=k=v >/dev/null || echo %s >>\"$e2e_keep/failed-changes.txt\"\n", e.ID, ns, e.ID)
	}
	return key, sb.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
