// Package resource defines the object that flows through the pipeline, and the Stage interface each pipeline step implements
package resource

import (
	"context"
	"fmt"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Object is a Kubernetes object plus the metadata SetDrift attaches to it as it moves through the pipeline
type Object struct {
	// the manifest itself, as read from the cluster or a file
	*unstructured.Unstructured

	// true for an object that will be dropped before the snapshot is built
	Partial bool

	// where the object came from
	Provenance *snapshotv1alpha1.Provenance
	// what was redacted from it on the way
	Redactions []*snapshotv1alpha1.Redaction
	// what the stages found about it on the way
	Findings []*snapshotv1alpha1.Finding

	// what the collector found out about a controller owner missing from the collected objects, the ownership stage reads it
	OwnerStatus OwnerStatus

	// the parsed last-applied-configuration annotation, which the redactor removes
	// only Services keep the copy, for their node ports, a Pod keeps only its probe port names in ProbePortNames, and its never written to a snapshot or output
	LastApplied map[string]any

	// the shape of the last-applied-configuration annotation, its fields and list lengths with each value replaced by true, for any kind in a group with a dot
	// pkg/normalize/crddefaults.go reads which fields a client-side apply sent, the values arent kept so no secret value is held, and its never written out
	AppliedShape map[string]any

	// the port names a client-side apply sent in a Pod's probes, from its last-applied-configuration annotation, see ProbePortNames
	// pkg/normalize/injection.go puts them back in the probes Istio's injector rewrote, it keeps only each port's number, and its never written out
	// nil means the Pod had no such record, as one made by kubectl create, server-side apply or Helm
	ProbePortNames map[string]string

	// true once the redactor removed the object's secret values, so the redact stage doesnt run on it again
	Redacted bool

	// the bytes the gatekeeper inflates reading what the redactor kept of the object's values, as the redactor counted them, the redact stage keeps a snapshot's objects together under the gatekeeper's limit
	Inflates int

	// the chart metadata of a Helm release record, a Secret of type helm.sh/release.v1, read by the redactor before it replaces the record's data
	// only the non-secret chart metadata, no values and no manifests
	HelmRelease *snapshotv1alpha1.HelmRelease

	// the package manager that installed the object as another package's dependency, like a Provider Crossplane installed for provider-aws-s3
	// the ownership stage sets it, it reads the package manager's lock, which it then drops, and provenance makes the object the package manager's
	InstalledBy string

	// the object's uid in the cluster, kept by the normalizer when it removes metadata.uid from the manifest, for the snapshot's source_uid
	SourceUID string

	// who wrote the object and when, kept by the normalizer when it removes metadata.managedFields from the manifest, for the snapshot's field_managers
	FieldManagers []*snapshotv1alpha1.FieldManager

	// PlatformManagers are the field managers of the platform that created an object someone changed since, and the cluster's own components that wrote it, provenance sets them with its PLATFORM_OBJECT_CHANGED finding
	// normalize removes the fields only they own, so the export carries the change alone, not the platform's object, which a new cluster's platform makes itself
	// nil when the object isnt the platform's or the change cant be told apart from the platform's writes, then its kept whole, its never written to a snapshot
	PlatformManagers map[string]bool

	// Edit is the change someone made to a platform's object, provenance sets it with its PLATFORM_OBJECT_CHANGED finding, nil otherwise, its never written to a snapshot
	Edit *PlatformEdit

	// metadata.managedFields parsed once, taken out of the manifest by CompactManagedFields
	// as decoded JSON they take more memory than the rest of most objects, and every reader parsed them again
	managedFields []metav1.ManagedFieldsEntry
	// true once CompactManagedFields moved them, GetManagedFields and SetManagedFields use managedFields from then on
	compacted bool
}

// PlatformEdit is a change someone made to a platform's object after the platform created it
type PlatformEdit struct {
	// Platform names the platform as a platform's provenance does, like eks, kubeadm or kubernetes
	Platform string
	// Changers are the field managers that changed it
	Changers []string
	// Unknown are the changers whose change cant be told from the platform's own write, held back whatever its age, the rule that found them adds the finding saying why
	Unknown []string
	// Cleared tells that the object had no managedFields, so who changed it isnt known, on a live capture its asked about, the object stays the platform's
	Cleared bool
}

// OwnerStatus says what happened to a controller owner that is not in the collected objects
type OwnerStatus int

// the OwnerStatus values
const (
	// OwnerUnknown means not checked, like for manifests read from files
	OwnerUnknown OwnerStatus = iota
	// OwnerDeleted means the owner was deleted, or replaced by a new object of the same name
	// the object is garbage the garbage collector is deleting
	OwnerDeleted
	// OwnerNotCollected means the owner's type was not collected, it was skipped, cluster-scoped while namespaces were asked for, not readable, or failed to list
	OwnerNotCollected
)

// New takes a manifest and wraps it in an Object, collectors create Objects and every later stage receives them
func New(u *unstructured.Unstructured) *Object {
	return &Object{Unstructured: u}
}

// CompactManagedFields moves metadata.managedFields out of the manifest into the object, parsed once
// the collectors call it on each object as its read, so a large cluster's objects never all hold them as decoded JSON
// a collector that replaces the manifest calls it again, the new manifest's managedFields then replace the moved ones
// the normalizer drops them as before, and ExpandManagedFields puts them back for a pipeline without one
func (o *Object) CompactManagedFields() {
	// checking if theres no manifest, or it has no managedFields, if so theres nothing to move
	if o.Unstructured == nil {
		return
	}
	meta, _ := o.Object["metadata"].(map[string]any)
	if _, ok := meta["managedFields"]; !ok {
		return
	}
	m := o.Unstructured.GetManagedFields()
	// checking if they couldnt be read, if so theyre left in the manifest, where every reader gets nil for them as before
	if m == nil {
		o.managedFields, o.compacted = nil, false
		return
	}
	o.managedFields, o.compacted = m, true
	unstructured.RemoveNestedField(o.Object, "metadata", "managedFields")
}

// ExpandManagedFields puts managedFields CompactManagedFields moved back into the manifest, for a pipeline that writes them out
func (o *Object) ExpandManagedFields() {
	// checking if they were never moved
	if !o.compacted {
		return
	}
	o.compacted = false
	o.Unstructured.SetManagedFields(o.managedFields)
	o.managedFields = nil
}

// GetManagedFields gives back the object's managedFields, from the manifest or where CompactManagedFields moved them
// the slice is a copy, as the manifest's is
func (o *Object) GetManagedFields() []metav1.ManagedFieldsEntry {
	// checking if they were moved
	if o.compacted {
		return slices.Clone(o.managedFields)
	}
	return o.Unstructured.GetManagedFields()
}

// SetManagedFields replaces the object's managedFields, where CompactManagedFields moved them or in the manifest, nil removes them
func (o *Object) SetManagedFields(m []metav1.ManagedFieldsEntry) {
	// checking if they were moved
	if o.compacted {
		o.managedFields = slices.Clone(m)
		return
	}
	o.Unstructured.SetManagedFields(m)
}

// AddFinding takes a severity, a code and a message and attaches the finding to the object, for an object that stays in the snapshot
func (o *Object) AddFinding(sev snapshotv1alpha1.Severity, code, format string, args ...any) {
	// invoking NewFinding to build the finding, its defined below
	o.Findings = append(o.Findings, NewFinding(sev, code, format, args...))
}

// Ref names the object for messages and as its identity in a snapshot, [group/]Kind [namespace/]name
// like apps/Deployment shop/web or ClusterRole system:aggregate-to-shop
func (o *Object) Ref() string {
	gvk := o.GroupVersionKind()
	gk := gvk.Kind
	// checking if the kind has a group, the core group has none and is left out
	if gvk.Group != "" {
		gk = gvk.Group + "/" + gvk.Kind
	}
	// checking if the object is namespaced, if so the namespace goes before the name
	if ns := o.GetNamespace(); ns != "" {
		return gk + " " + ns + "/" + o.GetName()
	}
	return gk + " " + o.GetName()
}

// Stage is a step of the pipeline, it may change objects in place
// Process gives back the objects to pass to the next step, with findings about the run itself
type Stage interface {
	// Name gives back the stage's name
	Name() string
	// Process takes the objects and runs the step on them
	Process(ctx context.Context, objs []*Object) ([]*Object, []*snapshotv1alpha1.Finding, error)
}

// NewFinding takes a severity, a code and a message and builds a finding about the run itself, or about objects the stage drops before the snapshot is built
func NewFinding(sev snapshotv1alpha1.Severity, code, format string, args ...any) *snapshotv1alpha1.Finding {
	return &snapshotv1alpha1.Finding{Severity: sev, Code: code, Message: fmt.Sprintf(format, args...)}
}

// ClaimTemplatePrefixes takes the objects and gives back, for every StatefulSet volume claim template, the name prefix of the claims it creates mapped to the StatefulSet's name
// the prefix is "<namespace>/<template>-<statefulset>-", the claim's name without its ordinal
func ClaimTemplatePrefixes(objs []*Object) map[string]string {
	out := map[string]string{}
	// going over each object looking for StatefulSets
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its a StatefulSet, if not the object is skipped
		if gvk.Group != "apps" || gvk.Kind != "StatefulSet" {
			continue
		}
		templates, _, _ := unstructured.NestedSlice(o.Object, "spec", "volumeClaimTemplates")
		// going over each volume claim template
		for _, t := range templates {
			tm, _ := t.(map[string]any)
			// checking if the template has a name, a nameless one creates no claims we can match
			if name, _, _ := unstructured.NestedString(tm, "metadata", "name"); name != "" {
				out[o.GetNamespace()+"/"+name+"-"+o.GetName()+"-"] = o.GetName()
			}
		}
	}
	return out
}

// captureTimeKey is the context key the capture time is stored under, its own type so no other package's key can collide with it
type captureTimeKey struct{}

// ProbePortNames takes a Pod as a client-side apply sent it and gives back each named port its probes use, keyed by container and probe like app/startupProbe
// only a valid port name is kept, at most 15 lowercase letters, digits and dashes, so no secret value is held, only httpGet and tcpSocket take one
// its empty, never nil, when no probe uses a name, so a Pod whose record shows only numbers isnt taken for one with no record
func ProbePortNames(pod map[string]any) map[string]string {
	out := map[string]string{}
	// going through each container and each of its probes
	for _, field := range []string{"initContainers", "containers"} {
		list, _, _ := unstructured.NestedSlice(pod, "spec", field)
		for _, item := range list {
			c, _ := item.(map[string]any)
			name, _ := c["name"].(string)
			for _, kind := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
				for _, action := range []string{"httpGet", "tcpSocket"} {
					port, _, _ := unstructured.NestedFieldNoCopy(c, kind, action, "port")
					// checking if the port was sent as a valid port name, if not theres nothing to keep, so no other string the annotation holds is kept
					if s, ok := port.(string); ok && name != "" && len(validation.IsValidPortName(s)) == 0 {
						out[name+"/"+kind] = s
					}
				}
			}
		}
	}
	return out
}

// Shape takes a JSON value and gives back its shape, objects keep their keys and lists their length, and each other value becomes true
func Shape(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		// going through each field to keep its shape
		for k, c := range n {
			out[k] = Shape(c)
		}
		return out
	case []any:
		out := make([]any, len(n))
		// going through each item to keep its shape
		for i, c := range n {
			out[i] = Shape(c)
		}
		return out
	}
	return true
}

// WithCaptureTime takes a context and the time of the capture and gives back a context carrying it, so stages can tell how old a timestamp in an object is
// its a context value rather than a Stage parameter because it belongs to the run, set once, and only the stages that judge ages read it
func WithCaptureTime(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, captureTimeKey{}, t)
}

// CaptureTime takes a context and gives back the time WithCaptureTime set, and false when none was set or it is zero
func CaptureTime(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(captureTimeKey{}).(time.Time)
	return t, ok && !t.IsZero()
}

// serverTimeKey is the context key the API server's time is stored under
type serverTimeKey struct{}

// WithServerTime takes a context of a capture read from a cluster and the API server's time at its end, from its responses' Date header, zero when it gave none, and gives back a context carrying it
// a stage comparing the server's own timestamps, like managedFields write times, compares them with it rather than with this machine's clock alone, which can be off
func WithServerTime(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, serverTimeKey{}, t)
}

// ServerTime takes a context and gives back the time WithServerTime set, zero when the server gave none, and whether it was set, meaning the capture was read from a cluster
func ServerTime(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(serverTimeKey{}).(time.Time)
	return t, ok
}

// readScopeKey is the context key the read scope is stored under, its own type so no other package's key can collide with it
type readScopeKey struct{}

// WithReadScope takes a context and the capture's read scope, which namespaces were read and which types listed, and gives back a context carrying it
// a stage that flags what it didnt find, like a missing manager, reads it to tell missing from not read
func WithReadScope(ctx context.Context, s *snapshotv1alpha1.ReadScope) context.Context {
	return context.WithValue(ctx, readScopeKey{}, s)
}

// ReadScope takes a context and gives back the scope WithReadScope set, or nil when none was set, as in a replay of a stored snapshot
func ReadScope(ctx context.Context) *snapshotv1alpha1.ReadScope {
	s, _ := ctx.Value(readScopeKey{}).(*snapshotv1alpha1.ReadScope)
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
