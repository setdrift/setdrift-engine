// tells who manages an object with no tool's marker from who wrote it, SetDrift's own agent from its labels and Argo CD from its field managers

package provenance

import (
	"encoding/json"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// SetDriftAgent is the manager of the objects SetDrift's agent creates for itself, like the Secret holding its signing key, and the label value it marks them with
// the agent's chart objects are the release's, Helm's or the GitOps tool's that installs the chart, only what the agent creates at run time carries this
const SetDriftAgent = "setdrift-agent"

// the labels SetDrift's agent puts on what it creates, see SecretStore in internal/agent/state.go
const (
	agentNameLabel = "app.kubernetes.io/name"
	// InferredEvidence is the evidence key saying the manager was told from who wrote the object rather than a marker on it, with the value writer
	InferredEvidence = "inferred"
)

// IsSetDriftOwn takes a provenance and tells if its an object SetDrift's agent created for itself, never a change of the user's
func IsSetDriftOwn(p *snapshotv1alpha1.Provenance) bool {
	return p.GetSource() == snapshotv1alpha1.Source_SOURCE_OPERATOR && p.GetManager() == SetDriftAgent && p.GetEvidence()[managedByLabel] == SetDriftAgent
}

// fromWriters takes the labels and field managers of an object no tool's marker names and gives back who manages it, or nil when it stays unmanaged
// first SetDrift's agent, from the managed-by and name labels it writes on what it creates, whoever wrote it since
// then Argo CD, when its controllers are the only ones besides the cluster's own that wrote the object, which Argo CD's CreateNamespace and some CRDs leave with no tracking marker
// the app isnt known, so the manager is left empty and the evidence says it was inferred from the writer
// a write by anyone else, kubectl included, leaves the object unmanaged, so a person's edit isnt taken for Argo CD's
// Flux isnt inferred, it labels everything it applies, and helm-controller is also the name of k3s's Helm controller
func fromWriters(labels map[string]string, managers []*snapshotv1alpha1.FieldManager) *snapshotv1alpha1.Provenance {
	// checking if SetDrift's agent labeled the object as its own, if so its the agent's
	if labels[managedByLabel] == SetDriftAgent && labels[agentNameLabel] == SetDriftAgent {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: SetDriftAgent,
			Evidence: map[string]string{managedByLabel: SetDriftAgent}}
	}
	var argo []string
	// going over who wrote the object
	for _, m := range managers {
		name := m.GetManager()
		// checking if its a status write or the cluster's own component, if so it doesnt say who manages the object
		if m.GetSubresource() == "status" || IsSystemManager(name) {
			continue
		}
		// checking if the writer isnt Argo CD's, if so Argo CD isnt the only writer and nothing is inferred
		if !ownerManagers[ToolArgoCD][name] {
			return nil
		}
		// checking if this manager is already listed, if not its added to the evidence
		if !slices.Contains(argo, name) {
			argo = append(argo, name)
		}
	}
	// checking if Argo CD never wrote it, if so nothing is inferred
	if len(argo) == 0 {
		return nil
	}
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_ARGO_CD,
		Evidence: map[string]string{"managedFields": strings.Join(argo, ","), InferredEvidence: "writer"}}
}

// weak tells if no tool claims p, its unmanaged or unclassified
func weak(p *snapshotv1alpha1.Provenance) bool {
	return p.GetSource() == snapshotv1alpha1.Source_SOURCE_UNMANAGED || p.GetSource() == snapshotv1alpha1.Source_SOURCE_UNSPECIFIED
}

// Resolve takes a resource from a snapshot and gives back its provenance with the writer rules of fromWriters applied, for snapshots taken before the classifier had them
// a resource a marker names keeps its provenance, only an unmanaged one is looked at again, from the labels in its manifest and its field managers
func Resolve(r *snapshotv1alpha1.Resource) *snapshotv1alpha1.Provenance {
	p := r.GetProvenance()
	// checking if a tool already claims the resource, if so its provenance stands
	if !weak(p) {
		return p
	}
	var m struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	// reading the labels from the manifest, a manifest that doesnt parse has none
	_ = json.Unmarshal([]byte(r.GetManifestJson()), &m)
	// invoking fromWriters to tell the manager from the labels and writers, its defined above
	if w := fromWriters(m.Metadata.Labels, r.GetFieldManagers()); w != nil {
		return w
	}
	return p
}

// byWriter takes an object and its provenance from the markers and the pipeline's annotations, and when no tool claims it applies fromWriters
func byWriter(o *resource.Object, p *snapshotv1alpha1.Provenance) *snapshotv1alpha1.Provenance {
	// checking if a tool already claims the object, if so its provenance stands
	if !weak(p) {
		return p
	}
	mf := o.GetManagedFields()
	managers := make([]*snapshotv1alpha1.FieldManager, 0, len(mf))
	// listing who wrote the object, by name and subresource
	for _, m := range mf {
		managers = append(managers, &snapshotv1alpha1.FieldManager{Manager: m.Manager, Subresource: m.Subresource})
	}
	// invoking fromWriters to tell the manager from the labels and writers, its defined above
	if w := fromWriters(o.GetLabels(), managers); w != nil {
		return w
	}
	return p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
