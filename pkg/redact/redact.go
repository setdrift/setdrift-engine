// Package redact drops secret values right after collect, keeping only key names, so no later stage, snapshot or output ever sees a secret value
// each value is replaced with a placeholder the moment its recognized and the original is dropped
// core Secrets and the last-applied annotation are handled here, other kinds in embedded.go, Kustomize's build metadata in origin.go
package redact

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Placeholder is what every redacted value is replaced with, errclass's own, so the error text Scrub keeps knows one
const Placeholder = errclass.Placeholder

// SecretFilledByController is the code of the finding on a Secret a tool created empty and a controller filled in, filledByController below adds it
const SecretFilledByController = "SECRET_FILLED_BY_CONTROLLER"

// lastAppliedAnnotation is the annotation kubectl apply leaves on objects, it can hold a plain-text copy of a Secret so its always removed
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// addonModeLabel is the add-on manager's label, an object it reconciles has it set to Reconcile
const addonModeLabel = "addonmanager.kubernetes.io/mode"

// SecretRedactor is the pipeline stage that replaces the values of core Secrets with Placeholder, keeping the keys so the exported manifest stays valid and reviewable
// it also strips the last-applied-configuration annotation from every object, because that annotation can hold a plain-text copy of a Secret
// a redacted Secret must never be applied, or the placeholders would replace the real values, so the kustomize emitter writes every resource with a SECRET_VALUE redaction outside the applied set (kustomize.ReferenceOnly)
// secret values in other kinds, like literal env values, ConfigMap keys and custom resource fields, are redacted the same way in embedded.go
type SecretRedactor struct{}

// Name gives back the stage name, redact, as the resource.Stage interface asks
func (SecretRedactor) Name() string { return "redact" }

// Process takes the collected objects and drops the secret values in each one, in place, as the resource.Stage interface asks
// Secrets get their data and stringData replaced and their annotations searched, every other kind goes through redactEmbedded
func (SecretRedactor) Process(_ context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	// invoking BeginRun, so the words judged are kept for this run alone, its defined in runcache.go
	defer BeginRun()()
	// going through every object, the secret values are gone from each before the next stage sees it
	for _, o := range objs {
		// invoking Object to drop its values, unless the collector already did as it read the object, its defined below
		Object(o)
	}
	// invoking limitSnapshot to keep what the gatekeeper inflates for all of them under its limit, its defined below
	limitSnapshot(objs)
	return objs, nil, nil
}

// limitSnapshot takes a snapshot's objects, each read already, and keeps what the gatekeeper inflates reading all of them under maxSnapshotInflate, half its limit for a snapshot
// the objects are counted in a fixed order, by apiVersion, kind, namespace and name, so the same cluster gives the same snapshot whichever order its pages came in
// an object past what is left is read again with what is left, and each value that wouldnt fit is replaced as not checked, VALUE_NOT_CHECKED, never kept as it is
// each object counts at least what the gatekeeper inflates for it, so the snapshot never runs the gatekeeper's limit out, whichever objects the later stages drop
func limitSnapshot(objs []*resource.Object) {
	sorted := slices.Clone(objs)
	slices.SortFunc(sorted, func(a, b *resource.Object) int {
		return cmp.Or(cmp.Compare(a.GetAPIVersion(), b.GetAPIVersion()), cmp.Compare(a.GetKind(), b.GetKind()),
			cmp.Compare(a.GetNamespace(), b.GetNamespace()), cmp.Compare(a.GetName(), b.GetName()))
	})
	left := maxSnapshotInflate
	for _, o := range sorted {
		// checking if it fits what is left
		if o.Inflates <= left {
			left -= o.Inflates
			continue
		}
		// invoking previewInflate to read it again with what is left, its defined in preview.go
		var found []embeddedFinding
		o.Inflates = previewInflate(o.Object, left, func(path, why string) {
			found = append(found, embeddedFinding{path, why})
			o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{Path: path, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE})
		})
		left -= o.Inflates
		// invoking notCheckedFinding to say which values werent checked, its defined in embedded.go
		if len(found) > 0 {
			notCheckedFinding(o, found, "the snapshot's encoded values together would inflate past what one snapshot may hold. Keep compressed values small, or move them into a Secret")
		}
	}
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
	// invoking redactObjectIn with a full budget for the object's annotations, its defined below and newBudget in copies.go
	// its the object that goes into the snapshot, so its values are read as the gatekeeper inflates them too
	b := newBudget()
	b.preview = true
	redactObjectIn(o, b)
}

// redactObjectIn is redactObject with what the object's annotations may still decode, a copy found inside an annotation shares its object's budget
func redactObjectIn(o *resource.Object, b *budget) {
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

	// invoking dropCopies to drop every other annotation holding a copy of an object, like kapp's or wrangler's, plain or encoded, its defined in copies.go
	dropCopies(o, isSecret, b)

	// invoking cleanOrigins to drop credentials from the repo URLs in Kustomize's build metadata, its defined in origin.go
	cleanOrigins(o)

	// checking if its anything but a Secret, if so its fields are searched for secret values instead
	if !isSecret {
		// invoking redactEmbedded to replace secret values found in its fields, its defined in embedded.go
		redactEmbedded(o, b, newLabelBudget())
		return
	}
	// invoking redactAnnotations once the data is done, on every return below, so a credential in another annotation is dropped as on any kind, its defined in embedded.go
	// its last, so filledByController counts only the data's redactions
	defer redactAnnotations(o.Object["metadata"], b, func(path, _ string) {
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   path,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}, dropLink(o))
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
// a key that looks like a credential itself, as some tools write a token as a key, is renamed to its stand-in, redacted-key, so the name leaves the cluster in no export, snapshot or redaction path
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
	// invoking SiblingLabels to find the keys that look like a credential and the stand-in each is renamed to, its defined in label.go
	standIns := SiblingLabels(keys)
	// replacing each key's value, in sorted order
	for _, k := range keys {
		// checking if the key looks like a credential, if so its value goes under its stand-in from here on
		if standIn, ok := standIns[k]; ok {
			m[standIn] = m[k]
			delete(m, k)
			owners[standIn] = owners[k]
			k = standIn
		}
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
// an add-on manager's Reconcile object keeps its shape too, the fields its manifest names, which the add-on manager puts back, see holdRecentEdit in pkg/provenance/lasting.go
func keepLastApplied(o *resource.Object, last string) {
	gvk := o.GroupVersionKind()
	service := gvk.Group == "" && gvk.Kind == "Service"
	pod := gvk.Group == "" && gvk.Kind == "Pod"
	reconcile := o.GetLabels()[addonModeLabel] == "Reconcile"
	// checking if its neither a core Service or Pod, a Reconcile object nor in a group with a dot, if so nothing is kept
	if !service && !pod && !reconcile && !strings.Contains(gvk.Group, ".") {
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
		if !reconcile {
			return
		}
	}
	// invoking resource.Shape to keep the fields without their values, its defined in pkg/resource/resource.go
	o.AppliedShape, _ = resource.Shape(m).(map[string]any)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
