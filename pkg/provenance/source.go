// reads where each Argo CD or Flux object comes from, the repository, path, revision and renderer, from the Applications, Kustomizations, HelmReleases and Flux sources among the collected objects
// read-only and from fields those objects already carry, never their credentials, a URL loses its userinfo, query and fragment

package provenance

import (
	"strings"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// originAnnotation is the annotation kustomize writes on what it builds when buildMetadata sets originAnnotations, naming the file the object came from
const originAnnotation = "config.kubernetes.io/origin"

// fluxSourceGroup is the API group of Flux's sources, GitRepository, OCIRepository, Bucket, HelmRepository and HelmChart
const fluxSourceGroup = "source.toolkit.fluxcd.io"

// fluxSource is what a Flux source names, its URL, the ref it asks for and the revision it last fetched
type fluxSource struct {
	url, ref, revision string
	// the chart and the source a HelmChart names, only set for a HelmChart
	chart, chartSourceRef string
}

// sourceIndex holds the coordinates of each Argo CD Application and Flux Kustomization or HelmRelease among the collected objects
type sourceIndex struct {
	// apps maps group/namespace/name of each Application, Kustomization and HelmRelease to its sources
	apps map[string][]*snapshotv1alpha1.SourceCoordinates
}

// newSourceIndex takes the collected objects and reads the coordinates of each GitOps app among them
func newSourceIndex(objs []*resource.Object) *sourceIndex {
	idx := &sourceIndex{apps: map[string][]*snapshotv1alpha1.SourceCoordinates{}}
	sources := map[string]fluxSource{}
	// noting Flux's sources first, the Kustomizations and HelmReleases below name them
	for _, o := range objs {
		// checking if the object is one of Flux's sources, if so its noted by kind/namespace/name
		if gvk := o.GroupVersionKind(); gvk.Group == fluxSourceGroup {
			// invoking readFluxSource to read its URL, ref and revision, its defined below
			sources[gvk.Kind+"/"+o.GetNamespace()+"/"+o.GetName()] = readFluxSource(o.Object, gvk.Kind)
		}
	}
	// reading each app's sources
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		key := gvk.Group + "/" + o.GetNamespace() + "/" + o.GetName()
		// checking which kind of app it is, if any
		switch {
		case gvk.Group == argoGroup && gvk.Kind == "Application":
			// invoking argoSources, its defined below
			idx.apps[key] = argoSources(o.Object)
		case gvk.Group == fluxKustomizeGroup && gvk.Kind == "Kustomization":
			// invoking fluxKustomizationSource, its defined below
			idx.apps[key] = []*snapshotv1alpha1.SourceCoordinates{fluxKustomizationSource(o.Object, o.GetNamespace(), sources)}
		case gvk.Group == fluxHelmGroup && gvk.Kind == "HelmRelease":
			// invoking fluxHelmReleaseSource, its defined below
			idx.apps[key] = []*snapshotv1alpha1.SourceCoordinates{fluxHelmReleaseSource(o.Object, o.GetNamespace(), sources)}
		}
	}
	return idx
}

// attach takes an object whose provenance is set and adds the coordinates of the app that manages it, when that app was collected, and the file kustomize built it from, when its origin annotation says
func (idx *sourceIndex) attach(o *resource.Object) {
	p := o.Provenance
	// checking if theres no provenance, if so theres nothing to add to
	if p == nil {
		return
	}
	// invoking kustomizeOrigin to read the origin annotation, its defined below
	p.Origin = kustomizeOrigin(o.GetAnnotations()[originAnnotation])
	// checking if theres no index or no manager, if so theres no app to look up
	if idx == nil || p.GetManager() == "" {
		return
	}
	key := ""
	// checking which tool manages the object, only Argo CD's and Flux's apps have sources
	switch p.GetSource() {
	case snapshotv1alpha1.Source_SOURCE_ARGO_CD:
		key = argoGroup + "/" + p.GetManager()
	case snapshotv1alpha1.Source_SOURCE_FLUX:
		group := fluxKustomizeGroup
		// checking if the evidence is the HelmRelease label, if so its a HelmRelease
		if _, ok := p.GetEvidence()[fluxHelmName]; ok {
			group = fluxHelmGroup
		}
		key = group + "/" + p.GetManager()
	default:
		return
	}
	// copying the app's sources, so no two objects share one message
	for _, s := range idx.apps[key] {
		p.Sources = append(p.Sources, proto.Clone(s).(*snapshotv1alpha1.SourceCoordinates))
	}
}

// argoSources takes an Argo CD Application and gives back its sources, spec.sources for a multi-source Application, otherwise spec.source
// the synced revision and the renderer come from status.sync and status.sourceType, by index for a multi-source one
func argoSources(app map[string]any) []*snapshotv1alpha1.SourceCoordinates {
	specs, _, _ := unstructured.NestedSlice(app, "spec", "sources")
	revs, _, _ := unstructured.NestedStringSlice(app, "status", "sync", "revisions")
	types, _, _ := unstructured.NestedStringSlice(app, "status", "sourceTypes")
	// checking if its a single-source Application, if so its one source, revision and type stand alone
	if len(specs) == 0 {
		src, ok, _ := unstructured.NestedMap(app, "spec", "source")
		// checking if theres no source at all, if so there are no coordinates
		if !ok {
			return nil
		}
		specs = []any{src}
		rev, _, _ := unstructured.NestedString(app, "status", "sync", "revision")
		typ, _, _ := unstructured.NestedString(app, "status", "sourceType")
		revs, types = []string{rev}, []string{typ}
	}
	out := make([]*snapshotv1alpha1.SourceCoordinates, 0, len(specs))
	// reading each source
	for i, s := range specs {
		src, ok := s.(map[string]any)
		// checking if the source isnt a map, if so its skipped
		if !ok {
			continue
		}
		str := func(fields ...string) string {
			v, _, _ := unstructured.NestedString(src, fields...)
			return v
		}
		c := &snapshotv1alpha1.SourceCoordinates{
			Tool: ToolArgoCD, Path: str("path"), Chart: str("chart"), TargetRevision: str("targetRevision"), Ref: str("ref"),
		}
		// checking if the source is a chart, if so its repository is a Helm or OCI one, kept as written, otherwise its Git, written in its canonical form
		if c.Chart != "" {
			// invoking cleanURL, its defined below
			c.RepoUrl = cleanURL(str("repoURL"))
		} else {
			// invoking gitURL, its defined below
			c.RepoUrl = gitURL(str("repoURL"))
		}
		// checking if the status has this source's revision and type
		if i < len(revs) {
			c.Revision = revs[i]
		}
		if i < len(types) {
			c.Renderer = strings.ToLower(types[i])
		}
		// checking if the status didnt name the renderer, if so its told from the spec when the spec says, invoking argoRenderer, its defined below
		if c.Renderer == "" {
			c.Renderer = argoRenderer(src)
		}
		opts := map[string]string{}
		// the options that change what is rendered, names and paths only, never values or parameters, which can hold secrets
		set := func(key, v string) {
			if v != "" {
				opts[key] = v
			}
		}
		set("releaseName", str("helm", "releaseName"))
		set("valueFiles", joinStrings(src, "helm", "valueFiles"))
		set("namePrefix", str("kustomize", "namePrefix"))
		set("nameSuffix", str("kustomize", "nameSuffix"))
		set("namespace", str("kustomize", "namespace"))
		set("components", joinStrings(src, "kustomize", "components"))
		// checking if the directory is read recursively, if so its noted
		if r, _, _ := unstructured.NestedBool(src, "directory", "recurse"); r {
			opts["recurse"] = "true"
		}
		set("include", str("directory", "include"))
		set("exclude", str("directory", "exclude"))
		set("plugin", str("plugin", "name"))
		// checking if any option was set, if so theyre kept
		if len(opts) > 0 {
			c.Options = opts
		}
		out = append(out, c)
	}
	return out
}

// argoRenderer takes an Argo CD source and tells how its rendered when the spec says, a chart or helm settings for Helm, kustomize settings for Kustomize, a plugin, or directory settings, otherwise empty since Argo CD tells from the files
func argoRenderer(src map[string]any) string {
	// checking the spec for each renderer's settings in turn
	switch {
	case src["chart"] != nil || src["helm"] != nil:
		return "helm"
	case src["kustomize"] != nil:
		return "kustomize"
	case src["plugin"] != nil:
		return "plugin"
	case src["directory"] != nil:
		return "directory"
	}
	return ""
}

// fluxKustomizationSource takes a Flux Kustomization, its namespace and Flux's sources, and gives back its coordinates
// the revision is the one it last applied, or the source's latest when it hasnt applied one
func fluxKustomizationSource(k map[string]any, ns string, sources map[string]fluxSource) *snapshotv1alpha1.SourceCoordinates {
	str := func(fields ...string) string {
		v, _, _ := unstructured.NestedString(k, fields...)
		return v
	}
	c := &snapshotv1alpha1.SourceCoordinates{Tool: ToolFlux, Path: str("spec", "path"), Renderer: "kustomize", Revision: str("status", "lastAppliedRevision")}
	opts := map[string]string{}
	// invoking fluxSourceRef to name the source as kind/namespace/name, its defined below
	ref := fluxSourceRef(k, ns, "spec", "sourceRef")
	// checking if the Kustomization names its source, if so its noted and read
	if ref != "" {
		opts["sourceRef"] = ref
		// checking if the source was collected, if so its URL, ref and revision fill in
		if s, ok := sources[ref]; ok {
			c.RepoUrl, c.TargetRevision = s.url, s.ref
			// checking if the Kustomization hasnt applied a revision yet, if so the source's stands in
			if c.Revision == "" {
				c.Revision = s.revision
			}
		}
	}
	// checking each option that changes what is built, if set its kept
	for key, v := range map[string]string{"targetNamespace": str("spec", "targetNamespace"), "namePrefix": str("spec", "namePrefix"),
		"nameSuffix": str("spec", "nameSuffix"), "components": joinStrings(k, "spec", "components")} {
		if v != "" {
			opts[key] = v
		}
	}
	c.Options = opts
	return c
}

// fluxHelmReleaseSource takes a Flux HelmRelease, its namespace and Flux's sources, and gives back its coordinates
// its chart comes from spec.chart.spec, a chart in a HelmRepository or a path in a GitRepository or Bucket, or from spec.chartRef, an OCIRepository or HelmChart
// the revision is the chart version it last installed, status.history in helm.toolkit.fluxcd.io/v2, else status.lastAppliedRevision or lastAttemptedRevision
func fluxHelmReleaseSource(hr map[string]any, ns string, sources map[string]fluxSource) *snapshotv1alpha1.SourceCoordinates {
	str := func(fields ...string) string {
		v, _, _ := unstructured.NestedString(hr, fields...)
		return v
	}
	c := &snapshotv1alpha1.SourceCoordinates{Tool: ToolFlux, Renderer: "helm"}
	opts := map[string]string{}
	// checking if the HelmRelease names a chart template, if so the chart is read from it
	if chart := str("spec", "chart", "spec", "chart"); chart != "" {
		// invoking fluxSourceRef to name the source as kind/namespace/name, its defined below
		ref := fluxSourceRef(hr, ns, "spec", "chart", "spec", "sourceRef")
		opts["sourceRef"] = ref
		s := sources[ref]
		c.RepoUrl = s.url
		// checking if the source is a Helm repository, if so its a chart name and version there, otherwise a path in a Git repository or Bucket at its ref
		if strings.HasPrefix(ref, "HelmRepository/") {
			c.Chart, c.TargetRevision = chart, str("spec", "chart", "spec", "version")
		} else {
			c.Path, c.TargetRevision = chart, s.ref
		}
		set := joinStrings(hr, "spec", "chart", "spec", "valuesFiles")
		// checking if values files are named, if so theyre kept
		if set != "" {
			opts["valuesFiles"] = set
		}
	} else if ref := fluxSourceRef(hr, ns, "spec", "chartRef"); ref != "" {
		opts["sourceRef"] = ref
		s := sources[ref]
		// checking if its a HelmChart, if so the chart and its own source come from it
		if s.chartSourceRef != "" {
			repo := sources[s.chartSourceRef]
			c.RepoUrl, c.TargetRevision = repo.url, s.ref
			// checking if the HelmChart's source is a Helm repository, if so its a chart name there, otherwise a path
			if strings.HasPrefix(s.chartSourceRef, "HelmRepository/") {
				c.Chart = s.chart
			} else {
				c.Path = s.chart
			}
		} else {
			c.RepoUrl, c.TargetRevision = s.url, s.ref
		}
	}
	// reading the revision from the newest entry of the history, then the older fields
	if hist, _, _ := unstructured.NestedSlice(hr, "status", "history"); len(hist) > 0 {
		if h, ok := hist[0].(map[string]any); ok {
			c.Revision, _, _ = unstructured.NestedString(h, "chartVersion")
		}
	}
	// checking if the history gave no revision, if so the older status fields stand in
	if c.Revision == "" {
		c.Revision = str("status", "lastAppliedRevision")
	}
	if c.Revision == "" {
		c.Revision = str("status", "lastAttemptedRevision")
	}
	// checking each option that changes what is installed, if set its kept
	for key, v := range map[string]string{"releaseName": str("spec", "releaseName"), "targetNamespace": str("spec", "targetNamespace")} {
		if v != "" {
			opts[key] = v
		}
	}
	// checking if any option was set, if so theyre kept
	if len(opts) > 0 {
		c.Options = opts
	}
	return c
}

// fluxSourceRef takes a Flux object, its namespace and the path of a sourceRef in it, and names the source as kind/namespace/name, the object's namespace when the ref names none, or empty when theres no ref
func fluxSourceRef(o map[string]any, ns string, fields ...string) string {
	ref, ok, _ := unstructured.NestedMap(o, fields...)
	// checking if theres no ref, if so theres no source
	if !ok {
		return ""
	}
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	// checking if the ref names no kind or name, if so it names no source
	if kind == "" || name == "" {
		return ""
	}
	// checking if the ref names its namespace, if so its used
	if n, _ := ref["namespace"].(string); n != "" {
		ns = n
	}
	return kind + "/" + ns + "/" + name
}

// readFluxSource takes one of Flux's sources and its kind, and reads its URL, the ref it asks for and the revision it last fetched
func readFluxSource(o map[string]any, kind string) fluxSource {
	str := func(fields ...string) string {
		v, _, _ := unstructured.NestedString(o, fields...)
		return v
	}
	s := fluxSource{revision: str("status", "artifact", "revision")}
	// checking the kind, each names its URL and ref its own way
	switch kind {
	case "GitRepository":
		// invoking gitURL to write it in its canonical form, its defined below
		s.url = gitURL(str("spec", "url"))
		// the first ref field set, in the order Flux gives them precedence
		for _, f := range []string{"commit", "name", "semver", "tag", "branch"} {
			if v := str("spec", "ref", f); v != "" {
				s.ref = v
				break
			}
		}
	case "OCIRepository":
		// invoking cleanURL, its defined below
		s.url = cleanURL(str("spec", "url"))
		for _, f := range []string{"digest", "semver", "tag"} {
			if v := str("spec", "ref", f); v != "" {
				s.ref = v
				break
			}
		}
	case "HelmRepository":
		s.url = cleanURL(str("spec", "url"))
	case "Bucket":
		// a bucket is named by its endpoint and bucket name
		s.url = cleanURL(strings.TrimSuffix(str("spec", "endpoint"), "/") + "/" + str("spec", "bucketName"))
	case "HelmChart":
		s.chart, s.ref = str("spec", "chart"), str("spec", "version")
		// a HelmChart's source is always in its own namespace
		ns, _, _ := unstructured.NestedString(o, "metadata", "namespace")
		s.chartSourceRef = fluxSourceRef(o, ns, "spec", "sourceRef")
	}
	return s
}

// kustomizeOrigin takes the value of a config.kubernetes.io/origin annotation and reads its path, repo and ref, or gives back nil when theres none or it doesnt parse
func kustomizeOrigin(v string) *snapshotv1alpha1.KustomizeOrigin {
	// checking if theres no annotation, if so theres no origin
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var o struct {
		Path string `json:"path"`
		Repo string `json:"repo"`
		Ref  string `json:"ref"`
	}
	// invoking yaml.Unmarshal to read the annotation, kustomize writes it as YAML, if it doesnt parse or names no file its left out
	if err := yaml.Unmarshal([]byte(v), &o); err != nil || o.Path == "" {
		return nil
	}
	out := &snapshotv1alpha1.KustomizeOrigin{Path: o.Path, Ref: o.Ref}
	// checking if the file came from a remote repository, if so its written in its canonical form, invoking gitURL, its defined below
	if o.Repo != "" {
		out.Repo = gitURL(o.Repo)
	}
	return out
}

// gitURL takes a Git repository's URL, or an OCI one, and writes a Git one as CanonicalRepo does, which drops its userinfo, then drops a query and fragment, so no credentials reach a snapshot
// the userinfo goes first, a password can hold a ? or #
func gitURL(u string) string {
	// checking if theres no URL, if so theres nothing to write
	if strings.TrimSpace(u) == "" {
		return ""
	}
	// checking if its an OCI repository, which Argo CD reads with a path too, if so its kept as written, invoking cleanURL, its defined below
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), "oci://") {
		return cleanURL(u)
	}
	// invoking CanonicalRepo and withoutQuery, theyre defined in provenance.go and below
	return strings.TrimSuffix(withoutQuery(CanonicalRepo(u)), ".git")
}

// cleanURL takes a Helm, OCI or bucket URL and gives it back as written, without its userinfo, query and fragment, so no credentials reach a snapshot
// the userinfo goes first, a password can hold a ? or #
func cleanURL(u string) string {
	// invoking withoutUserinfo and withoutQuery, theyre defined in provenance.go and below
	return withoutQuery(withoutUserinfo(u))
}

// withoutQuery takes a URL and drops what comes from its first ? or #
func withoutQuery(u string) string {
	// checking if theres a query or fragment, if so its cut off
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

// joinStrings takes an object and a path to a list of strings in it and joins them with commas, or gives back empty when theres none
func joinStrings(o map[string]any, fields ...string) string {
	v, _, _ := unstructured.NestedStringSlice(o, fields...)
	return strings.Join(v, ",")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
