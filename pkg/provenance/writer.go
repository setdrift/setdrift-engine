// tells who manages an object with no tool's marker from who wrote it, SetDrift's own agent from its labels, a Helm hook from its annotation, an operator's objects from their labels, and Argo CD, Helm, cert-manager, actions-runner-controller and the deploy tools from their field managers

package provenance

import (
	"encoding/json"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/kube"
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
	// spec is the object's spec, for the rule on Argo CD's default AppProject
	spec any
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
// the default AppProject is one only as Argo CD creates it, people change it in Argo CD's UI and CLI, which write as argocd-server
var argoInstallObjects = map[string]bool{"/Secret/argocd-initial-admin-secret": true, "/Secret/argocd-redis": true}

// argoDefaultProject is the spec Argo CD gives the default AppProject it creates, anything else was changed by a person
const argoDefaultProject = `{"clusterResourceWhitelist":[{"group":"*","kind":"*"}],"destinations":[{"namespace":"*","server":"*"}],"sourceRepos":["*"]}`

// untouchedDefaultProject tells if o is Argo CD's default AppProject with the spec Argo CD gave it
func untouchedDefaultProject(o writtenObject) bool {
	// checking if its the default AppProject, if not the rule doesnt apply
	if o.group != "argoproj.io" || o.kind != "AppProject" || o.name != "default" {
		return false
	}
	// encoding the spec the same way, json sorts map keys
	b, err := json.Marshal(o.spec)
	return err == nil && string(b) == argoDefaultProject
}

// helmNamespaceManagers are the Helm SDK's writers that create a release's namespace, helm install --create-namespace and Flux's or k3s's helm-controller
// Helm doesnt record the namespace in the release, so it has no marker
var helmNamespaceManagers = map[string]bool{"helm": true, "terraform-provider-helm": true, "helm-controller": true}

// certManagerCertificate is the annotation cert-manager puts on the Secret it issues for a Certificate, naming the Certificate
const certManagerCertificate = "cert-manager.io/certificate-name"

// webhookCertgen is the field manager of kube-webhook-certgen, the job charts like ingress-nginx run as a Helm hook to write their admission webhook's certificate Secret
const webhookCertgen = "kube-webhook-certgen"

// notOperatorLabels are managed-by values that name an apply tool or a chart rather than an operator, every chart's templates set Helm
var notOperatorLabels = map[string]bool{"helm": true, "tiller": true, "kustomize": true, "kubectl": true, "argocd": true, "flux": true,
	"kapp": true, "pulumi": true, "terraform": true, "opentofu": true, "skaffold": true}

// applyPrefixes start the field managers of people and the tools they apply configuration with, kept in step with pkg/redact's toolPrefixes
var applyPrefixes = []string{"kubectl", "helm", "terraform", "Terraform", "HashiCorp", "pulumi", "kapp", "kpt", "k9s", "headlamp", "setdrift",
	"Go-http-client", "OpenAPI-Generator", "python-requests", "kubernetes-dashboard", "agentk", "fleetagent", "provider-kubernetes/"}

// onlyControllers tells if every writer of the object besides status writes and the cluster's own components is a controller, no person, apply tool or GitOps tool, and theres at least one
func onlyControllers(managers []*snapshotv1alpha1.FieldManager) bool {
	return onlyWritersFunc(managers, func(name string) bool {
		return !ownerManagers[ToolArgoCD][name] && !ownerManagers[ToolFlux][name] && !argoInstallManagers[name] &&
			!slices.ContainsFunc(applyPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	})
}

// terraformManagers are the field managers of Terraform's and OpenTofu's Kubernetes and Helm providers
var terraformManagers = map[string]bool{"HashiCorp": true, "Terraform": true, "terraform-provider-kubernetes": true,
	"terraform-provider-helm": true}

// helmManagers are the field managers of the Helm SDK's writers, named after the binary that runs it, helm itself and Terraform's Helm provider
var helmManagers = map[string]bool{"helm": true, "terraform-provider-helm": true}

// the managers of objects only one deploy tool wrote, CI/CD sources told from their writer
// Terraform and OpenTofu both write as HashiCorp, so TerraformManager names the two, as the platform names their managed-by labels
const (
	TerraformManager = "OpenTofu/Terraform"
	PulumiManager    = "Pulumi"
	KappManager      = "kapp"
)

// the labels kapp puts on what it deploys and on its own records, seen with kapp 0.66.3 on kind
// kapp.k14s.io/app holds the app's id, not its name, the name is the app record's, a ConfigMap in the app's namespace labelled kapp.k14s.io/is-app
// whose data.spec gives the id as labelValue, named after the app or app.apps.k14s.io with KAPP_FQ_CONFIGMAP_NAMES
// each deploy leaves a change record labelled kapp.k14s.io/is-app-change, in the app's namespace, with the app's name in kapp.k14s.io/app-change-app
const (
	kappAppLabel       = "kapp.k14s.io/app"
	kappIsAppLabel     = "kapp.k14s.io/is-app"
	kappIsChangeLabel  = "kapp.k14s.io/is-app-change"
	kappChangeAppLabel = "kapp.k14s.io/app-change-app"
	kappFQRecordSuffix = ".apps.k14s.io"
)

// kappRecord takes an object and tells if its a kapp app record, giving back the app's id and namespace/name
func kappRecord(group, kind, namespace, name string, labels map[string]string, data any) (id, app string, ok bool) {
	// checking if its a ConfigMap labelled as an app record, if not its no record
	if _, is := labels[kappIsAppLabel]; group != "" || kind != "ConfigMap" || !is {
		return "", "", false
	}
	d, _ := data.(map[string]any)
	spec, _ := d["spec"].(string)
	var s struct {
		LabelKey   string `json:"labelKey"`
		LabelValue string `json:"labelValue"`
	}
	// reading the id from the spec, a spec that doesnt parse or names another label key gives no id
	if json.Unmarshal([]byte(spec), &s) != nil || s.LabelKey != kappAppLabel {
		s.LabelValue = ""
	}
	return s.LabelValue, join(namespace, strings.TrimSuffix(name, kappFQRecordSuffix)), true
}

// kappApp takes a provenance and the object it was given to, and when kapp wrote it names its app as kapp/namespace/app, from apps that maps kapp's app ids to namespace/app
// an app record and a change record name the app themselves, an object kapp deployed names it by its id, and an id with no record collected leaves the manager as kapp
func kappApp(p *snapshotv1alpha1.Provenance, group, kind, namespace, name string, labels map[string]string, data any, apps map[string]string) {
	// checking if kapp is the object's only writer, if not its no kapp app's
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_CI_CD || p.GetManager() != KappManager {
		return
	}
	app, ev := "", ""
	_, change := labels[kappIsChangeLabel]
	// invoking kappRecord to tell if its the app record, its defined above
	_, record, isRecord := kappRecord(group, kind, namespace, name, labels, data)
	// checking if its the app record, a change record or an object deployed with the app's id
	switch {
	case isRecord:
		app, ev = record, kappIsAppLabel
	case change && group == "" && kind == "ConfigMap" && labels[kappChangeAppLabel] != "":
		app, ev = join(namespace, labels[kappChangeAppLabel]), kappChangeAppLabel
	case labels[kappAppLabel] != "":
		app, ev = apps[labels[kappAppLabel]], kappAppLabel
	}
	// checking if the app is known, if not the manager stays kapp
	if app == "" {
		return
	}
	p.Manager = KappManager + "/" + app
	evidence := make(map[string]string, len(p.GetEvidence())+1)
	// copying the writer's evidence, then adding the label the app was told from
	for k, v := range p.GetEvidence() {
		evidence[k] = v
	}
	evidence[ev] = labels[ev]
	p.Evidence = evidence
}

// deployTool is a deploy tool that leaves no marker on what it applies, told from its field managers
type deployTool struct {
	// name is the manager the provenance names
	name string
	// managers are the tool's field managers, prefixes start the ones it adds a suffix to
	managers map[string]bool
	prefixes []string
}

// deployTools are the deploy tools told from their field managers, each name seen on kind or set as a constant in the tool's source
// Pulumi's Kubernetes provider creates objects and client-side applies as pulumi-kubernetes, and server-side applies as pulumi-kubernetes-<random suffix>
// (provider/pkg/await/await.go line 246 and provider/pkg/provider/provider.go lines 2897 to 2912 in pulumi-kubernetes v4.35.2, both seen on kind)
// kapp writes as kapp, seen with kapp 0.66.3 on kind
var deployTools = []deployTool{
	{name: TerraformManager, managers: terraformManagers},
	{name: PulumiManager, managers: map[string]bool{"pulumi-kubernetes": true}, prefixes: []string{"pulumi-kubernetes-"}},
	{name: KappManager, managers: map[string]bool{"kapp": true}},
}

// deployToolOf takes a field manager's name and gives back the deploy tool it is, or empty when its none of them
func deployToolOf(manager string) string {
	// going over the deploy tools, checking if the manager is one of the tool's
	for _, t := range deployTools {
		if t.managers[manager] || slices.ContainsFunc(t.prefixes, func(p string) bool { return strings.HasPrefix(manager, p) }) {
			return t.name
		}
	}
	return ""
}

// fromWriters takes an object no tool's marker names and gives back who manages it, or nil when it stays unmanaged
// first SetDrift's agent, from the managed-by and name labels it writes on what it creates, whoever wrote it since
// then a Helm hook only Helm wrote, from the hook annotation and chart label Helm leaves on it, its release named by the instance label
// then a namespace only the Helm SDK wrote, a Secret cert-manager issued, a webhook certificate kube-webhook-certgen wrote, and an object an operator labels as its own that only controllers wrote
// then the objects only one tool wrote, besides the cluster's own components, the tool told from its field managers
// Argo CD, which Argo CD's CreateNamespace and some CRDs leave with no tracking marker, the app isnt known so the manager is left empty
// Argo CD's server or CLI, on the few objects Argo CD creates for itself at install and its default AppProject as Argo CD made it
// actions-runner-controller, on the listener objects it labels with their runner scale set
// a deploy tool from deployTools, Terraform or OpenTofu, Pulumi or kapp, a CI/CD source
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
	// checking if its a namespace only the Helm SDK wrote, if so Helm created it for a release, which one isnt known so the manager is left empty
	if o.group == "" && o.kind == "Namespace" && onlyWriters(o.managers, helmNamespaceManagers) {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM,
			Evidence: map[string]string{"managedFields": writerNames(o.managers), InferredEvidence: "writer"}}
	}
	// checking if its a Secret cert-manager issued for a Certificate and only cert-manager wrote, if so its that Certificate's
	if cert := o.annotations[certManagerCertificate]; o.group == "" && o.kind == "Secret" && cert != "" &&
		onlyWritersFunc(o.managers, func(name string) bool { return strings.HasPrefix(name, "cert-manager") }) {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: "Certificate/" + join(o.namespace, cert),
			Evidence: map[string]string{certManagerCertificate: cert, InferredEvidence: "writer"}}
	}
	// checking if its a webhook certificate only kube-webhook-certgen wrote, if so the chart's hook job made it
	if o.group == "" && o.kind == "Secret" && onlyWriters(o.managers, map[string]bool{webhookCertgen: true}) {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: webhookCertgen,
			Evidence: map[string]string{"managedFields": webhookCertgen, InferredEvidence: "writer"}}
	}
	// checking if an operator labeled the object as its own and only controllers wrote it, if so its that operator's, like cert-manager's webhook CA or CloudNativePG's monitoring ConfigMap
	if v := labels[managedByLabel]; v != "" && !notOperatorLabels[strings.ToLower(v)] && onlyControllers(o.managers) {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: v,
			Evidence: map[string]string{managedByLabel: v, "managedFields": writerNames(o.managers), InferredEvidence: "writer"}}
	}
	var argo, install, arc, deploy []string
	// tool is the deploy tool that wrote the object and deploy its field managers, two deploy tools writing it leave it unmanaged
	tool := ""
	// going over who wrote the object, sorting each writer into the tool its one of
	for _, m := range o.managers {
		name := m.GetManager()
		// checking if its a status write or the cluster's own component, if so it doesnt say who manages the object
		if m.GetSubresource() == "status" || IsSystemManager(name) {
			continue
		}
		dt := deployToolOf(name)
		switch {
		case ownerManagers[ToolArgoCD][name]:
			argo = appendNew(argo, name)
		case argoInstallManagers[name]:
			install = appendNew(install, name)
		case name == arcManager:
			arc = appendNew(arc, name)
		case dt != "":
			// checking if another deploy tool wrote it too, if so neither manages it alone
			if tool != "" && tool != dt {
				return nil
			}
			tool = dt
			deploy = appendNew(deploy, name)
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
	case len(argo) > 0 && len(install)+len(arc)+len(deploy) == 0:
		return inferred(snapshotv1alpha1.Source_SOURCE_ARGO_CD, "", argo)
	case len(install) > 0 && len(arc)+len(deploy) == 0 && (argoInstallObjects[o.group+"/"+o.kind+"/"+o.name] || untouchedDefaultProject(o)):
		return inferred(snapshotv1alpha1.Source_SOURCE_ARGO_CD, "", append(argo, install...))
	case len(arc) > 0 && len(argo)+len(install)+len(deploy) == 0 && labels[arcScaleSetLabel] != "":
		return inferred(snapshotv1alpha1.Source_SOURCE_OPERATOR, "AutoscalingRunnerSet/"+join(labels[arcScaleSetNSLabel], labels[arcScaleSetLabel]), arc)
	case len(deploy) > 0 && len(argo)+len(install)+len(arc) == 0:
		return inferred(snapshotv1alpha1.Source_SOURCE_CI_CD, tool, deploy)
	}
	return nil
}

// onlyWriters tells if every writer of the object besides status writes and the cluster's own components is in names, and theres at least one
func onlyWriters(managers []*snapshotv1alpha1.FieldManager, names map[string]bool) bool {
	return onlyWritersFunc(managers, func(name string) bool { return names[name] })
}

// onlyWritersFunc tells if every writer of the object besides status writes and the cluster's own components is one ok accepts, and theres at least one
func onlyWritersFunc(managers []*snapshotv1alpha1.FieldManager, ok func(string) bool) bool {
	n := 0
	// going over who wrote the object
	for _, m := range managers {
		// checking if its a status write or the cluster's own component, if so it doesnt count
		if m.GetSubresource() == "status" || IsSystemManager(m.GetManager()) {
			continue
		}
		// checking if ok doesnt accept the writer, if so someone else wrote it
		if !ok(m.GetManager()) {
			return false
		}
		n++
	}
	return n > 0
}

// writerNames gives back the names of who wrote the object besides status writes and the cluster's own components, for evidence
func writerNames(managers []*snapshotv1alpha1.FieldManager) string {
	var names []string
	// going over who wrote the object
	for _, m := range managers {
		// checking if its a status write or the cluster's own component, if so its left out
		if m.GetSubresource() == "status" || IsSystemManager(m.GetManager()) {
			continue
		}
		names = appendNew(names, m.GetManager())
	}
	return strings.Join(names, ",")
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

// installedBy takes an object and its provenance, and when no tool claims it and a package manager installed it as another package's dependency, like a Provider Crossplane installed, its the package manager's
// the ownership stage sets InstalledBy, from the package manager's lock, only Crossplane's so far
func installedBy(o *resource.Object, p *snapshotv1alpha1.Provenance) *snapshotv1alpha1.Provenance {
	// checking if a tool already claims it or no package manager installed it, if so its provenance stands
	if !weak(p) || o.InstalledBy == "" {
		return p
	}
	// the evidence is Crossplane's, its manager and Lock, the only package manager InstalledBy names so far
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_OPERATOR, Manager: o.InstalledBy,
		Evidence: map[string]string{"managedFields": "crossplane", "dependencyIn": "lock.pkg.crossplane.io/lock", InferredEvidence: "writer"}}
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
		Spec any `json:"spec"`
		Data any `json:"data"`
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
		labels: m.Metadata.Labels, annotations: m.Metadata.Annotations, managers: r.GetFieldManagers(), spec: m.Spec}); w != nil {
		// invoking kappApp to name the kapp app of kapp's own records, as Classify does, its defined above
		kappApp(w, group, r.GetKind(), r.GetNamespace(), r.GetName(), m.Metadata.Labels, m.Data, nil)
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
		// checking if, invoking kube.OwnsNothing, the entry owns nothing, if so its no writer, its defined in internal/kube/kube.go
		if kube.OwnsNothing(m, o) {
			continue
		}
		managers = append(managers, &snapshotv1alpha1.FieldManager{Manager: m.Manager, Subresource: m.Subresource})
	}
	gvk := o.GroupVersionKind()
	// invoking fromWriters to tell the manager from the labels, annotations and writers, its defined above
	if w := fromWriters(writtenObject{group: gvk.Group, kind: gvk.Kind, namespace: o.GetNamespace(), name: o.GetName(),
		labels: o.GetLabels(), annotations: o.GetAnnotations(), managers: managers, spec: o.Object["spec"]}); w != nil {
		return w
	}
	return p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
