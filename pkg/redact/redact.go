// Package redact drops secret values right after collect, keeping only key names, so no later stage, snapshot or output ever sees a secret value
// each value is replaced with a placeholder the moment its recognized and the original is dropped
// core Secrets and the last-applied annotation are handled here, other kinds in embedded.go, Kustomize's build metadata in origin.go
package redact

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Placeholder is what every redacted value is replaced with
const Placeholder = "SETDRIFT_REDACTED"

// SecretFilledByController is the code of the finding on a Secret a tool created empty and a controller filled in, filledByController below adds it
const SecretFilledByController = "SECRET_FILLED_BY_CONTROLLER"

// lastAppliedAnnotation is the annotation kubectl apply leaves on objects, it can hold a plain-text copy of a Secret so its always removed
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// SecretRedactor is the pipeline stage that replaces the values of core Secrets with Placeholder, keeping the keys so the exported manifest stays valid and reviewable
// it also strips the last-applied-configuration annotation from every object, because that annotation can hold a plain-text copy of a Secret
// a redacted Secret must never be applied, or the placeholders would replace the real values, so the kustomize emitter writes every resource with a SECRET_VALUE redaction outside the applied set (kustomize.ReferenceOnly)
// secret values in other kinds, like literal env values, ConfigMap keys and custom resource fields, are redacted the same way in embedded.go
type SecretRedactor struct{}

// Name gives back the stage name, redact, as the resource.Stage interface asks
func (SecretRedactor) Name() string { return "redact" }

// Process takes the collected objects and drops the secret values in each one, in place, as the resource.Stage interface asks
// Secrets get their data and stringData replaced, every other kind goes through redactEmbedded
// an object whose apiVersion, kind, name, namespace or generateName holds a credential is kept out, with a SECRET_IN_NAME finding that names only the field and counts the objects
// the objects of a namespace whose name holds one, and the Namespace itself, get one finding between them, not one each
// those fields are never replaced, two objects with a replaced name would be one, and the snapshot would keep only the first
func (SecretRedactor) Process(_ context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	out := make([]*resource.Object, 0, len(objs))
	var groups []*leftOut
	// byNamespace is the group of each namespace whose name holds a credential, by that name, which is never shown
	byNamespace := map[string]*leftOut{}
	// dropped are the objects kept out, as snapshot.Build tells one, by group, kind, namespace and name, so one the input has twice counts once
	dropped := map[string]bool{}
	// going through every object, the secret values are gone from each before the next stage sees it
	for _, o := range objs {
		// invoking Object to drop its values, unless the collector already did as it read the object, its defined below
		Object(o)
		// invoking identityHits to check the fields that name it, its defined in embedded.go
		hits := identityHits(o.Object)
		if len(hits) == 0 {
			out = append(out, o)
			continue
		}
		// invoking Ref and checking if the same object was kept out already, if so its not counted again, its defined in pkg/resource/resource.go
		ref := o.Ref()
		if dropped[ref] {
			continue
		}
		dropped[ref] = true
		// invoking heldNamespace and checking if its in a namespace whose name holds one, or is that Namespace, if so its added to that namespace's group, its defined below
		if ns := heldNamespace(o, hits); ns != "" {
			if g := byNamespace[ns]; g != nil {
				g.add(o, hits)
				continue
			}
			g := &leftOut{}
			g.add(o, hits)
			byNamespace[ns] = g
			groups = append(groups, g)
			continue
		}
		g := &leftOut{}
		g.add(o, hits)
		groups = append(groups, g)
	}
	findings := make([]*snapshotv1alpha1.Finding, 0, len(groups))
	// invoking finding on each group, its defined below
	for _, g := range groups {
		findings = append(findings, g.finding())
	}
	return out, findings, nil
}

// KeptOut takes an object and tells if Process keeps it out of the snapshot, because its apiVersion, kind, name, namespace or generateName holds a credential
// a stage before it, like the file source counting objects of a kind it cant place, uses it to count only the objects exported
func KeptOut(o *resource.Object) bool { return len(identityHits(o.Object)) > 0 }

// heldNamespace takes an object kept out and the fields that hold a credential, and gives back the namespace whose name holds one, its own namespace or, for a Namespace, its name, empty when its neither
func heldNamespace(o *resource.Object, hits []embeddedFinding) string {
	isNamespace := o.GroupVersionKind().Group == "" && o.GetKind() == "Namespace"
	// going through the fields to find the namespace's
	for _, h := range hits {
		if h.path == "metadata.namespace" {
			return o.GetNamespace()
		}
		if isNamespace && h.path == "metadata.name" {
			return o.GetName()
		}
	}
	return ""
}

// SecretInName is the code of the finding on an object kept out because a field that names it holds a credential
const SecretInName = "SECRET_IN_NAME"

// leftOut is one or more objects kept out because a field that names them holds a credential, with the fields and their kinds and namespace when those hold none
type leftOut struct {
	// count is how many objects
	count int
	// fields are each field with why, like metadata.name (a Slack token), each once in the order first found
	fields []string
	// kinds are the kinds that hold none, and namespace the namespace when it holds none and every object is in it
	kinds     []string
	namespace string
	// heldNamespace tells if the namespace of one of them holds one, so none is shown
	heldNamespace bool
}

// add takes an object kept out and the fields that hold a credential, and counts it in g
func (g *leftOut) add(o *resource.Object, hits []embeddedFinding) {
	held := map[string]bool{}
	// listing each field with why, once
	for _, h := range hits {
		held[h.path] = true
		if f := h.path + " (" + h.why + ")"; !slices.Contains(g.fields, f) {
			g.fields = append(g.fields, f)
		}
	}
	// checking if the kind is safe to show, if so its kept, so a reader can find the object
	if k := o.GetKind(); !held["kind"] && !slices.Contains(g.kinds, k) {
		g.kinds = append(g.kinds, k)
	}
	// checking if the namespace holds one, or differs from the others', if so none is shown
	if held["metadata.namespace"] || (o.GroupVersionKind().Group == "" && o.GetKind() == "Namespace" && held["metadata.name"]) {
		g.heldNamespace = true
	}
	if g.count == 0 {
		g.namespace = o.GetNamespace()
	} else if g.namespace != o.GetNamespace() {
		g.namespace = ""
	}
	g.count++
}

// finding gives back the finding that says g's objects were left out, it names the fields and why, and the kinds and namespace only when they hold none, never a value
func (g *leftOut) finding() *snapshotv1alpha1.Finding {
	what := "an object was left out"
	// checking if its more than one, if so the finding counts them
	if g.count > 1 {
		what = fmt.Sprintf("%d objects were left out", g.count)
	}
	rename := "the object"
	// checking if its a namespace whose name holds one, if so thats what to rename
	if g.heldNamespace {
		rename = "the namespace"
	}
	f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, SecretInName,
		"%s because %s %s what looks like a credential. A field that names an object can't be redacted. "+
			"Rotate the credential and rename %s", what, strings.Join(g.fields, ", "), text.Word(len(g.fields), "holds", "hold"), rename)
	f.Count = int32(g.count)
	slices.Sort(g.kinds)
	f.Kinds = g.kinds
	// checking if the namespace is safe to show
	if !g.heldNamespace {
		f.Namespace = g.namespace
	}
	return f
}

// Object drops the secret values in one object, in place, once, a collector calls it on each object as its list page arrives
// it marks the object Redacted, and does nothing to one already marked
func Object(o *resource.Object) {
	// checking if its done already, if so its left as it is, a second pass would record its redactions twice
	if o.Redacted {
		return
	}
	o.Redacted = true
	redactObject(o)
}

// redactObject is Object without the check, for an object not redacted yet
func redactObject(o *resource.Object) {
	isSecret := o.GroupVersionKind().Group == "" && o.GetKind() == "Secret"

	// checking if the object has annotations at all
	if ann := o.GetAnnotations(); ann != nil {
		// checking if it carries the last-applied annotation, if so its removed from every kind
		if last, ok := ann[lastAppliedAnnotation]; ok {
			// invoking keepLastApplied to hold on to what later stages need in memory, a Service's copy, a Pod's probe port names or a custom resource's shape, its defined below
			keepLastApplied(o, last)
			delete(ann, lastAppliedAnnotation)
			o.SetAnnotations(ann)
			// checking if its a Secret, if so the removal is recorded as a redaction
			if isSecret {
				o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
					Path:   "metadata.annotations." + lastAppliedAnnotation,
					Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION,
				})
			}
		}
	}

	// invoking cleanOrigins to drop credentials from the repo URLs in Kustomize's build metadata, its defined in origin.go
	cleanOrigins(o)

	// checking if its anything but a Secret, if so its fields are searched for secret values instead
	if !isSecret {
		// invoking redactEmbedded to replace secret values found in its fields, its defined in embedded.go
		redactEmbedded(o)
		return
	}
	secretType, _ := o.Object["type"].(string)
	// checking if its a service account token, if so all of its data is dropped
	if secretType == serviceAccountTokenType {
		// the token controller writes all of the data
		// without it the Secret is configuration only, its type and the service account annotation, and safe to apply
		delete(o.Object, "data")
		delete(o.Object, "stringData")
		return
	}
	// checking if its a Helm release record, if so the chart it runs is read before the data is replaced
	// thats the only thing the restore playbook needs from it
	// a collector that already read it, before dropping the values, leaves it set
	if secretType == helmReleaseType && o.HelmRelease == nil {
		// invoking helmRelease to read the chart metadata, never the values, its defined in helm.go
		o.HelmRelease = helmRelease(o)
	}
	// invoking redactMap on data, which is base64, and on stringData, which isnt, its defined below
	redactMap(o, "data", true)
	redactMap(o, "stringData", false)
	// invoking filledByController to flag a Secret a restore must create empty first, its defined below
	filledByController(o)
}

// filledByController adds a finding to a Secret whose values a controller wrote but which a tool created
// e.g. Argo CD's argocd-secret, its install manifest creates it empty and argocd-server adds its key
// the controller expects the Secret to exist and doesnt create it, so a restore must create it empty first
// a Secret the controller creates with its values, like argocd-initial-admin-secret, gets none, creating it first could stop the controller
func filledByController(o *resource.Object) {
	var generatedKeys, secretKeys int
	var controllers []string
	// counting the keys a controller generated and the ones a person wrote, from the redactions redactMap recorded
	for _, r := range o.Redactions {
		// checking why each key was redacted
		switch r.GetReason() {
		case snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE:
			generatedKeys++
			// checking if this controller is already named, so each is listed once
			if !slices.Contains(controllers, r.Controller) {
				controllers = append(controllers, r.Controller)
			}
		case snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE:
			secretKeys++
		}
	}
	// checking if no key was generated, or a person wrote some, if so the Secret gets no finding
	// a Secret with values a person wrote is created when those are restored
	if generatedKeys == 0 || secretKeys > 0 {
		return
	}
	var tools []string
	// collecting the apply tools among the Secret's field managers, each one once
	for _, e := range o.GetManagedFields() {
		// invoking isTool and checking if this manager is a tool not yet listed, its defined in generated.go
		if isTool(e.Manager) && !slices.Contains(tools, e.Manager) {
			tools = append(tools, e.Manager)
		}
	}
	// checking if no tool touched it, if so the controller created it with its values and gets no finding
	if len(tools) == 0 {
		return
	}
	// invoking AddFinding to attach the finding the restore reads, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, SecretFilledByController,
		"was created by %s and its values written by %s, which expects it to exist: the restore creates it empty",
		strings.Join(tools, ", "), strings.Join(controllers, ", "))
}

// serviceAccountTokenType is the type of the Secrets the token controller fills, Process drops all their data
const serviceAccountTokenType = "kubernetes.io/service-account-token" //#nosec G101 -- a Secret type name, not a credential

// redactMap takes a Secret and one of its fields, data or stringData, and drops every value in it, encoded says the values are base64 like in data
// a key a controller generated is deleted outright, since the controller writes it again in a new cluster, every other key keeps its name with a placeholder value
func redactMap(o *resource.Object, field string, encoded bool) {
	m, ok := o.Object[field].(map[string]any)
	// checking if the field is missing or not a map, if so the object is left as it is
	if !ok {
		return
	}
	keys := make([]string, 0, len(m))
	// collecting the keys so they can be sorted, the redactions then come out in the same order every run
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// invoking keyOwners to find the field managers of each key, its defined in generated.go
	owners := keyOwners(o, field)
	// replacing each key's value, in sorted order
	for _, k := range keys {
		// invoking generated and checking if only controllers own this key, if so its deleted, its defined in generated.go
		if controller, ok := generated(owners[k]); ok {
			// the controller writes it again in a new cluster
			delete(m, k)
			o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
				Path:       field + "." + k,
				Reason:     snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE,
				Controller: controller,
			})
			continue
		}
		// invoking placeholderFor to pick a placeholder of the shape this key needs, its defined below
		v := placeholderFor(k)
		// checking if the field holds base64, if so the placeholder is encoded the same way
		if encoded {
			v = base64.StdEncoding.EncodeToString([]byte(v))
		}
		m[k] = v
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   field + "." + k,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}
}

// placeholderFor takes a Secret key and gives back the placeholder for its value, before base64
// keys the API server validates the content of get a placeholder of the right shape, image pull secrets must hold JSON
// the placeholder keeps no part of the value, not even its registry host names
func placeholderFor(key string) string {
	// checking if its one of the image pull secret keys, those get a JSON placeholder
	switch key {
	case ".dockerconfigjson":
		return DockerConfigJSONPlaceholder
	case ".dockercfg":
		return DockerCfgPlaceholder
	}
	return Placeholder
}

// DockerConfigJSONPlaceholder and DockerCfgPlaceholder replace an image pull secret's value
// both are valid JSON, as the API server requires, naming one registry, SETDRIFT_REDACTED, with the auth SETDRIFT_REDACTED in base64
const (
	DockerConfigJSONPlaceholder = `{"auths":{"SETDRIFT_REDACTED":{"auth":"U0VURFJJRlRfUkVEQUNURUQ="}}}`
	DockerCfgPlaceholder        = `{"SETDRIFT_REDACTED":{"auth":"U0VURFJJRlRfUkVEQUNURUQ="}}`
)

// keepLastApplied takes an object and its last-applied annotation, and keeps a Service's copy parsed on the object
// its the only record of which node ports a client-side kubectl apply set by hand, pkg/normalize/defaults.go reads it, and its never written out
// only Services keep the copy, other kinds' copies could hold secret values, so a Pod and a custom resource keep only what they need, see below
// a kind in a group with a dot, which every custom resource is, keeps only the copy's shape, for the schema defaults pkg/normalize/crddefaults.go removes
// a Pod keeps only the port names its probes were sent with, for the probes Istio's injector rewrote, see pkg/normalize/injection.go
func keepLastApplied(o *resource.Object, last string) {
	gvk := o.GroupVersionKind()
	service := gvk.Group == "" && gvk.Kind == "Service"
	pod := gvk.Group == "" && gvk.Kind == "Pod"
	// checking if its neither a core Service or Pod nor in a group with a dot, if so nothing is kept
	if !service && !pod && !strings.Contains(gvk.Group, ".") {
		return
	}
	var m map[string]any
	// checking if the annotation doesnt parse as JSON, if so its left out
	if json.Unmarshal([]byte(last), &m) != nil || m == nil {
		return
	}
	// checking if its a Service, if so the copy itself is kept
	if service {
		o.LastApplied = m
		return
	}
	// checking if its a Pod, if so only its probes' port names are kept, invoking resource.ProbePortNames, its defined in pkg/resource/resource.go
	if pod {
		o.ProbePortNames = resource.ProbePortNames(m)
		return
	}
	// invoking resource.Shape to keep the fields without their values, its defined in pkg/resource/resource.go
	o.AppliedShape, _ = resource.Shape(m).(map[string]any)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
