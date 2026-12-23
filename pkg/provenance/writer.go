// tells who manages an object with no tool's marker from who wrote it, SetDrift's own agent from its labels, a Helm hook from its annotation, and Argo CD, actions-runner-controller and Terraform from their field managers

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

// the labels SetDrift's agent puts on what it created at run time, its key Secret before v0.6.0
const (
	agentNameLabel = "app.kubernetes.io/name"
	// InferredEvidence is the evidence key saying the manager was told from who wrote the object rather than a marker on it, with the value writer
	InferredEvidence = "inferred"
)

// IsSetDriftOwn takes a provenance and tells if its an object SetDrift's agent created for itself, never a change of the user's
func IsSetDriftOwn(p *snapshotv1alpha1.Provenance) bool {
	return p.GetSource() == snapshotv1alpha1.Source_SOURCE_OPERATOR && p.GetManager() == SetDriftAgent && p.GetEvidence()[managedByLabel] == SetDriftAgent
}

// writtenObject is what fromWriters reads of an object, from a live object or a snapshot's manifest
type writtenObject struct {
	group, kind, namespace, name string
	labels, annotations          map[string]string
	managers                     []*snapshotv1alpha1.FieldManager
}

// the label and annotation Helm puts on a chart's hooks, which never get the release annotations, and the instance label naming the release
const (
	helmChartLabel     = "helm.sh/chart"
	helmHookAnnotation = "helm.sh/hook"
)

// arcScaleSetLabel is the label actions-runner-controller puts on the listener objects it creates for a runner scale set, and arcManager its field manager
const (
	arcScaleSetLabel   = "actions.github.com/scale-set-name"
	arcScaleSetNSLabel = "actions.github.com/scale-set-namespace"
	arcManager         = "manager"
)

// argoInstallManagers are the field managers of Argo CD's own server and CLI, which create a few objects of Argo CD's at install with no tracking marker
// theyre only trusted on argoInstallObjects, argocd-server also writes what a person changes in Argo CD's UI
var argoInstallManagers = map[string]bool{"argocd-server": true, "argocd": true}

// argoInstallObjects are the objects Argo CD creates for itself at install, by group, kind and name
// the first admin password and the Redis password the redis-secret-init job writes
// the default AppProject isnt one, people change it in Argo CD's UI and CLI, which write as argocd-server
var argoInstallObjects = map[string]bool{"/Secret/argocd-initial-admin-secret": true, "/Secret/argocd-redis": true}

// terraformManagers are the field managers of Terraform's and OpenTofu's Kubernetes and Helm providers
var terraformManagers = map[string]bool{"HashiCorp": true, "Terraform": true, "terraform-provider-kubernetes": true,
	"terraform-provider-helm": true}

// helmManagers are the field managers of the Helm SDK's writers, named after the binary that runs it, helm itself and Terraform's Helm provider
var helmManagers = map[string]bool{"helm": true, "terraform-provider-helm": true}

// TerraformManager is the manager of an object only Terraform or OpenTofu wrote, a CI/CD source told from its writer
const TerraformManager = "terraform"

// fromWriters takes an object no tool's marker names and gives back who manages it, or nil when it stays unmanaged
// first SetDrift's agent, from the managed-by and name labels it writes on what it creates, whoever wrote it since
// then a Helm hook only Helm wrote, from the hook annotation and chart label Helm leaves on it, its release named by the instance label
// then the objects only one tool wrote, besides the cluster's own components, the tool told from its field managers
// Argo CD, which Argo CD's CreateNamespace and some CRDs leave with no tracking marker, the app isnt known so the manager is left empty
// Argo CD's server or CLI, on the few objects Argo CD creates for itself at install
// actions-runner-controller, on the listener objects it labels with their runner scale set
// Terraform or OpenTofu, a CI/CD source
// the evidence says the manager was inferred from the writer
// a write by anyone else, kubectl included, leaves the object unmanaged, so a person's edit isnt taken for a tool's
// Flux isnt inferred, it labels everything it applies, and helm-controller is also the name of k3s's Helm controller
func fromWriters(o writtenObject) *snapshotv1alpha1.Provenance {
	labels := o.labels
	// checking if SetDrift's agent labeled the object as its own, if so its the agent's
	if labels[managedByLabel] == SetDriftAgent && labels[agentNameLabel] == SetDriftAgent {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: SetDriftAgent,
			Evidence: map[string]string{managedByLabel: SetDriftAgent}}
	}
	// checking if its a chart's hook with its release named that only Helm wrote, if so its Helm's, the manager as namespace/release
	// the hook's own namespace stands in for the release's, which the hook doesnt carry
	if hook, rel := o.annotations[helmHookAnnotation], labels[DefaultArgoInstanceLabel]; hook != "" && labels[helmChartLabel] != "" && rel != "" &&
		onlyWriters(o.managers, helmManagers) {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: join(o.namespace, rel),
			Evidence: map[string]string{helmHookAnnotation: hook, helmChartLabel: labels[helmChartLabel]}}
	}
	var argo, install, arc, tf []string
	// going over who wrote the object, sorting each writer into the tool its one of
	for _, m := range o.managers {
		name := m.GetManager()
		// checking if its a status write or the cluster's own component, if so it doesnt say who manages the object
		if m.GetSubresource() == "status" || IsSystemManager(name) {
			continue
		}
		switch {
		case ownerManagers[ToolArgoCD][name]:
			argo = appendNew(argo, name)
		case argoInstallManagers[name]:
			install = appendNew(install, name)
		case name == arcManager:
			arc = appendNew(arc, name)
		case terraformManagers[name]:
			tf = appendNew(tf, name)
		default:
			// someone else wrote it, so no tool is the only writer and nothing is inferred
			return nil
		}
	}
	inferred := func(src snapshotv1alpha1.Source, manager string, writers []string) *snapshotv1alpha1.Provenance {
		return &snapshotv1alpha1.Provenance{Source: src, Manager: manager,
			Evidence: map[string]string{"managedFields": strings.Join(writers, ","), InferredEvidence: "writer"}}
	}
	// checking which one tool wrote the object, two tools writing it leaves it unmanaged
	switch {
	case len(argo) > 0 && len(install)+len(arc)+len(tf) == 0:
		return inferred(snapshotv1alpha1.Source_SOURCE_ARGO_CD, "", argo)
	case len(install) > 0 && len(arc)+len(tf) == 0 && argoInstallObjects[o.group+"/"+o.kind+"/"+o.name]:
		return inferred(snapshotv1alpha1.Source_SOURCE_ARGO_CD, "", append(argo, install...))
	case len(arc) > 0 && len(argo)+len(install)+len(tf) == 0 && labels[arcScaleSetLabel] != "":
		return inferred(snapshotv1alpha1.Source_SOURCE_OPERATOR, "AutoscalingRunnerSet/"+join(labels[arcScaleSetNSLabel], labels[arcScaleSetLabel]), arc)
	case len(tf) > 0 && len(argo)+len(install)+len(arc) == 0:
		return inferred(snapshotv1alpha1.Source_SOURCE_CI_CD, TerraformManager, tf)
	}
	return nil
}

// onlyWriters tells if every writer of the object besides status writes and the cluster's own components is in names, and theres at least one
func onlyWriters(managers []*snapshotv1alpha1.FieldManager, names map[string]bool) bool {
	n := 0
	// going over who wrote the object
	for _, m := range managers {
		// checking if its a status write or the cluster's own component, if so it doesnt count
		if m.GetSubresource() == "status" || IsSystemManager(m.GetManager()) {
			continue
		}
		// checking if the writer isnt one of names, if so someone else wrote it
		if !names[m.GetManager()] {
			return false
		}
		n++
	}
	return n > 0
}

// appendNew takes a list and a name and adds the name when its not listed yet
func appendNew(list []string, name string) []string {
	// checking if the name is already listed, if so the list stands
	if slices.Contains(list, name) {
		return list
	}
	return append(list, name)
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
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	// reading the labels and annotations from the manifest, a manifest that doesnt parse has none
	_ = json.Unmarshal([]byte(r.GetManifestJson()), &m)
	group, _, _ := strings.Cut(r.GetApiVersion(), "/")
	// checking if the apiVersion has no group, like v1, if so its the core group
	if !strings.Contains(r.GetApiVersion(), "/") {
		group = ""
	}
	// invoking fromWriters to tell the manager from the labels, annotations and writers, its defined above
	if w := fromWriters(writtenObject{group: group, kind: r.GetKind(), namespace: r.GetNamespace(), name: r.GetName(),
		labels: m.Metadata.Labels, annotations: m.Metadata.Annotations, managers: r.GetFieldManagers()}); w != nil {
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
	gvk := o.GroupVersionKind()
	// invoking fromWriters to tell the manager from the labels, annotations and writers, its defined above
	if w := fromWriters(writtenObject{group: gvk.Group, kind: gvk.Kind, namespace: o.GetNamespace(), name: o.GetName(),
		labels: o.GetLabels(), annotations: o.GetAnnotations(), managers: managers}); w != nil {
		return w
	}
	return p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
