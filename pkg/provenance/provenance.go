// Package provenance classifies which system manages each object, Argo CD, Flux, Helm, an operator, a CI/CD pipeline, the platform, or none, meaning a person's kubectl apply
package provenance

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the labels and annotations that tell an external system manages an object
const (
	argoTrackingID = "argocd.argoproj.io/tracking-id"
	// DefaultArgoInstanceLabel is the label Argo CD's label tracking uses unless argocd-cm sets instanceLabelKey
	DefaultArgoInstanceLabel = "app.kubernetes.io/instance"
	fluxKustomizeName        = "kustomize.toolkit.fluxcd.io/name"
	fluxKustomizeNS          = "kustomize.toolkit.fluxcd.io/namespace"
	fluxHelmName             = "helm.toolkit.fluxcd.io/name"
	fluxHelmNS               = "helm.toolkit.fluxcd.io/namespace"
	managedByLabel           = "app.kubernetes.io/managed-by"
	helmReleaseName          = "meta.helm.sh/release-name"
	helmReleaseNS            = "meta.helm.sh/release-namespace"
	// lastAppliedAnnotation is kubectl's record of a client-side apply
	lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"
)

// the API groups of the external systems' own objects, for finding the managers among the collected objects
const (
	argoGroup          = "argoproj.io"
	fluxKustomizeGroup = "kustomize.toolkit.fluxcd.io"
	fluxHelmGroup      = "helm.toolkit.fluxcd.io"
)

// LabelClassifier classifies objects from the labels and annotations that GitOps tools stamp on what they apply
// the checks run from the strongest evidence to the weakest, and tool-specific markers before Helm's, since Flux and Argo CD also render Helm charts so their objects can carry Helm markers too
// first the Kubernetes platform, see the platform package, objects EKS creates and keeps up to date, which a new cluster gets from EKS anyway
// second the Flux labels, the Kustomization one then the HelmRelease one
// third the Argo CD tracking-id annotation, if it names this object, a tracking id naming another object was copied with kubectl get | kubectl apply and Argo CD doesnt manage the copy
// fourth the meta.helm.sh/release-* annotations, which only `helm install` and `helm upgrade` write
// fifth a custom Argo CD instance label, from label tracking with application.instanceLabelKey set in argocd-cm, which no chart sets
// only markers a tool writes itself count, the labels every Helm chart's templates set dont, app.kubernetes.io/instance (also Argo CD's default tracking label before 3.0) and app.kubernetes.io/managed-by=Helm
// theyre on whatever renders the chart, helm install, helm template | kubectl apply, Argo CD or Flux, so they cant say who applied it, and an object with only those is unmanaged
// on its own a managed-by label is shown as a stated owner only, never as proof, the operator rule in fromWriters also needs only controllers to have written the object
// a pipeline makes its objects clear with the setdrift.io/source-* annotations, see pipeline below
// the stage then checks that each manager exists in the collected objects, see managerIndex.check below, and drops Helm's release records, which are Helm's state rather than configuration
// last an owner reference to an object outside the export, meaning an operator created it
// an object none of these claim is then told from who wrote it, see fromWriters in writer.go, SetDrift's agent from its own labels, a Helm hook or namespace only Helm wrote, a Secret cert-manager or kube-webhook-certgen wrote, and an operator's labeled objects only controllers wrote
// after those an object only one tool wrote besides the cluster's components is that tool's, Argo CD, Argo CD's server or CLI, actions-runner-controller, or a deploy tool like Terraform, Pulumi, kapp or a CI/CD source
// TODO detect operators that dont set a managed-by label from their managedFields managers alone, that needs real cluster dumps to learn the manager names
type LabelClassifier struct {
	// ArgoInstanceLabel is the label Argo CD's label tracking uses, when its not DefaultArgoInstanceLabel, from application.instanceLabelKey in argocd-cm
	// the default label is never read, every Helm chart sets it too
	ArgoInstanceLabel string
	// Platform is the stage that classified the platform, which runs before this one, its Result decides which name-based platform rules apply, like kind's add-ons
	// with nil or an unsure result only the rules whose evidence names its platform apply, like EKS's and kubeadm's field managers
	Platform *platform.Stage
}

// ManagerNotFound is the code of the finding on an object whose markers name a manager that isnt in the cluster, like an Argo CD Application, a Flux object or a Helm release
const ManagerNotFound = "MANAGER_NOT_FOUND"

// Name gives back the stage's name, it implements resource.Stage, which is defined in pkg/resource/resource.go
func (LabelClassifier) Name() string { return "provenance" }

// Process implements resource.Stage, it sets each object's provenance and drops Helm's release records, with a finding per namespace saying how many
// the most specific evidence wins, an Argo CD Application that deploys a Helm chart makes its objects Argo CD's
func (c LabelClassifier) Process(ctx context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	// invoking newManagerIndex to note which managers exist among the objects, its defined below
	idx := newManagerIndex(objs)
	// invoking resource.ReadScope for what the capture read, so a RootSync or RepoSync is only missed where it would have been read, its defined in pkg/resource/resource.go
	idx.scope = resource.ReadScope(ctx)
	// invoking newSourceIndex to read where each Argo CD and Flux app comes from, its defined in source.go
	sources := newSourceIndex(objs)
	// invoking k3sReleases to find the Helm releases k3s installs from its own charts, its defined in local.go
	k3sRels := k3sReleases(objs, c.platformResult())
	out := make([]*resource.Object, 0, len(objs))
	// invoking resource.ServerTime for the API server's time at the capture and captureNow to measure ages to it, a change to a platform's object is kept only once it has lasted
	// theyre defined in pkg/resource/resource.go and lasting.go, the capture's own clock is never used, it can be off from the server's
	server, live := resource.ServerTime(ctx)
	capture, _ := resource.CaptureTime(ctx)
	now := captureNow(server, live, capture)
	// releases counts the dropped Helm release records per namespace
	releases := map[string]int{}
	// running each object through the classifier checks
	for _, o := range objs {
		// invoking helmReleaseRecord and checking if the object is one of Helm's release records, if so its counted and left out, its defined below
		if _, ok := helmReleaseRecord(o); ok {
			releases[o.GetNamespace()]++
			continue
		}
		// invoking fromMarkers to classify the object from its markers, with platformResult giving the platform, theyre defined below
		o.Provenance = c.fromMarkers(o, c.platformResult())
		// invoking k3sRelease to make the objects of k3s's own Helm releases k3s's, its defined in local.go
		o.Provenance = k3sRelease(o, o.Provenance, k3sRels)
		// invoking check to fill in the manager's namespace or flag a missing manager, its defined below
		idx.check(o)
		// invoking pipeline to apply a CI/CD pipeline's evidence on top, its defined below
		o.Provenance = c.pipeline(o, o.Provenance)
		// invoking byWriter to tell the manager of an object no tool claims from who wrote it, its defined in writer.go
		o.Provenance = byWriter(o, o.Provenance)
		// invoking installedBy to make a package a package manager installed as a dependency the package manager's, its defined in writer.go
		o.Provenance = installedBy(o, o.Provenance)
		// invoking changedPlatformWrites to say when the platform's object was changed by someone else, its defined below
		changedPlatformWrites(o, o.Provenance, c.platformResult())
		// invoking holdRecentEdit to keep such a change the platform's until it has lasted, its defined in lasting.go
		o.Provenance = holdRecentEdit(o, o.Provenance, now, live)
		gvk := o.GroupVersionKind()
		// invoking kappApp to name the kapp app of what kapp wrote, its defined in writer.go
		kappApp(o.Provenance, gvk.Group, gvk.Kind, o.GetNamespace(), o.GetName(), o.GetLabels(), o.Object["data"], idx.kappApps)
		// invoking attach to add the coordinates of its app and its kustomize origin, its defined in source.go
		sources.attach(o)
		out = append(out, o)
	}
	var findings []*snapshotv1alpha1.Finding
	// reporting the dropped release records, one finding per namespace in sorted order
	for _, ns := range slices.Sorted(maps.Keys(releases)) {
		// invoking resource.NewFinding to build the finding, its defined in pkg/resource/resource.go
		// text.Plural and text.Word pick the wording for the count, theyre defined in internal/text/text.go
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "HELM_RELEASE_RECORDS_SKIPPED",
			"%s in namespace %q %s not exported (Helm's release history; applying it would corrupt Helm's state)",
			text.Plural(releases[ns], "Helm release record", "Helm release records"), ns, text.Word(releases[ns], "was", "were"))
		// the namespace and the count as fields, so a reader doesnt parse the message
		f.Namespace, f.Count = ns, int32(releases[ns])
		findings = append(findings, f)
	}
	return out, findings, nil
}

// platformResult gives back the platform classification from the Platform stage, or nil when theres no stage
func (c LabelClassifier) platformResult() *platform.Classification {
	// checking if no platform stage was given, if so theres no classification
	if c.Platform == nil {
		return nil
	}
	return c.Platform.Result
}

// Classify gives back o's provenance from its labels, annotations and field managers, as Process does, without the checks against the other objects
func (c LabelClassifier) Classify(o *resource.Object) *snapshotv1alpha1.Provenance {
	// invoking fromMarkers, pipeline and byWriter, the same as Process, theyre defined below and in writer.go
	// invoking installedBy too, for a package the ownership stage found a package manager installed, its defined in writer.go
	p := installedBy(o, byWriter(o, c.pipeline(o, c.fromMarkers(o, c.platformResult()))))
	// invoking changedPlatformWrites to say when the platform's object was changed by someone else, its defined below
	changedPlatformWrites(o, p, c.platformResult())
	// invoking holdRecentEdit with no time, so only a change that cant be told from the platform's own is held back, its defined in lasting.go
	p = holdRecentEdit(o, p, time.Time{}, false)
	gvk := o.GroupVersionKind()
	// invoking kappApp to name the kapp app of kapp's own records, with no app records to read an object kapp deployed keeps kapp, its defined in writer.go
	kappApp(p, gvk.Group, gvk.Kind, o.GetNamespace(), o.GetName(), o.GetLabels(), o.Object["data"], nil)
	// invoking kustomizeOrigin to add the file kustomize built o from, the apps' sources arent known here, its defined in source.go
	p.Origin = kustomizeOrigin(o.GetAnnotations()[originAnnotation])
	return p
}

// the annotations a CI/CD pipeline stamps on what it deploys, so its objects arent taken for ones applied by hand, only the repository is required
// in GitHub Actions setdrift.io/source-repo takes $GITHUB_SERVER_URL/$GITHUB_REPOSITORY
// setdrift.io/source-path takes the path in the repository, e.g. deploy/prod
// setdrift.io/source-branch takes $GITHUB_REF_NAME, or $GITHUB_HEAD_REF on a pull request
// setdrift.io/source-tag takes $GITHUB_REF_NAME when a tag is deployed
// setdrift.io/source-revision takes $GITHUB_SHA
// setdrift.io/deployed-by takes $GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID
const (
	SourceRepoAnnotation     = "setdrift.io/source-repo"
	SourcePathAnnotation     = "setdrift.io/source-path"
	SourceBranchAnnotation   = "setdrift.io/source-branch"
	SourceTagAnnotation      = "setdrift.io/source-tag"
	SourceRevisionAnnotation = "setdrift.io/source-revision"
	DeployedByAnnotation     = "setdrift.io/deployed-by"
)

// repoHosts maps the shorthands for the common Git hosts, like github/acme/shop, to their full host names
var repoHosts = map[string]string{"github": "github.com", "gitlab": "gitlab.com", "bitbucket": "bitbucket.org"}

// CanonicalRepo takes a repository however a pipeline names it and writes it as one url, so the same repository always groups the same
// e.g. https://github.com/acme/shop, http://github.com/acme/shop/, github.com/acme/shop, github/acme/shop, https://github.com/acme/shop.git, git@github.com:acme/shop.git and ssh://git@github.com/acme/shop all become https://github.com/acme/shop
// credentials in it, like https://user:token@host/..., are dropped so they never reach a snapshot
// a value that names no host is kept as written
func CanonicalRepo(repo string) string {
	r := strings.TrimSpace(repo)
	r = strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
	// checking if its the scp-like form git@host:owner/repo, the part before the @ has no slash or colon in that form
	if at, rest, ok := strings.Cut(r, "@"); ok && !strings.Contains(at, "/") && !strings.Contains(at, ":") {
		// checking if theres a colon after the host that doesnt start a //, if so it becomes a slash
		if host, path, ok := strings.Cut(rest, ":"); ok && !strings.HasPrefix(path, "//") {
			r = host + "/" + path
		}
	}
	// checking if theres a scheme, as in scheme://[user[:token]@]host/path, if so its dropped
	if _, rest, ok := strings.Cut(r, "://"); ok {
		r = rest
	}
	// checking for an @ in the host part, the last one there ends the userinfo, an @ in the path isnt userinfo
	if at := strings.LastIndex(r[:strings.Index(r+"/", "/")], "@"); at >= 0 {
		r = r[at+1:]
	}
	host, path, ok := strings.Cut(r, "/")
	// checking if theres no path after the host, if so it names no repository and is kept as written, minus credentials
	if !ok || path == "" {
		// invoking withoutUserinfo to drop any credentials, its defined below
		return withoutUserinfo(repo)
	}
	host = strings.ToLower(host)
	// checking if the host is one of the shorthands, if so its full name is used
	if full, ok := repoHosts[host]; ok {
		host = full
	}
	// checking if the host has no dot or port, if so no host is named and its kept as written, minus credentials
	if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		// invoking withoutUserinfo to drop any credentials, its defined below
		return withoutUserinfo(repo)
	}
	return "https://" + host + "/" + strings.TrimSuffix(path, "/")
}

// withoutUserinfo gives back repo trimmed, without what comes before an @ in its first path element, as in [scheme://]user:token@host/...
func withoutUserinfo(repo string) string {
	r := strings.TrimSpace(repo)
	start := 0
	// checking if theres a scheme, if so the host part starts after it
	if i := strings.Index(r, "://"); i >= 0 {
		start = i + len("://")
	}
	end := len(r)
	// checking if theres a slash after the host part, if so the host part ends there
	if i := strings.Index(r[start:], "/"); i >= 0 {
		end = start + i
	}
	// checking if the host part has an @, if so everything up to the last one is dropped
	if at := strings.LastIndex(r[start:end], "@"); at >= 0 {
		r = r[:start] + r[start+at+1:]
	}
	return r
}

// SourceAnnotations lists the CI/CD source annotations, in the order theyre read
var SourceAnnotations = []string{SourceRepoAnnotation, SourcePathAnnotation, SourceBranchAnnotation, SourceTagAnnotation,
	SourceRevisionAnnotation, DeployedByAnnotation}

// pipeline takes o and the provenance its markers gave, and applies a CI/CD pipeline's evidence on top
// the source annotations make an object CI/CD's, managed from its repository, when no tool claims it, like what helm template | kubectl apply leaves
// on an object Argo CD, Flux, Helm, an operator or the platform manages, theyre kept as extra evidence since those markers are stronger
// only the annotations make an object a pipeline's, they name the repository and path its deployed from, which is where a change to it goes back to
func (c LabelClassifier) pipeline(o *resource.Object, p *snapshotv1alpha1.Provenance) *snapshotv1alpha1.Provenance {
	ann := o.GetAnnotations()
	src := map[string]string{}
	// collecting the source annotations the object carries
	for _, k := range SourceAnnotations {
		// checking if the annotation is set, empty ones are skipped
		if v := ann[k]; v != "" {
			src[k] = v
		}
	}
	// invoking weak to tell if no tool claims the object, its unmanaged or unclassified, its defined in writer.go
	unclaimed := weak(p)
	// checking if theres a repository annotation, if so its written in its canonical form
	if repo, ok := src[SourceRepoAnnotation]; ok {
		// invoking CanonicalRepo to write it as one url, its defined above
		src[SourceRepoAnnotation] = CanonicalRepo(repo)
	}
	// checking if theres a repository and the markers are weak, if so the object is CI/CD's, managed from that repository
	if repo := src[SourceRepoAnnotation]; repo != "" && unclaimed {
		manager := repo
		// checking if theres a path too, if so the manager names it after a //
		if path := src[SourcePathAnnotation]; path != "" {
			manager += "//" + strings.TrimPrefix(path, "/")
		}
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CI_CD, Manager: manager, Evidence: src}
	}
	// checking if theres source evidence on an object something stronger manages, if so its added to that evidence
	if len(src) > 0 && !unclaimed {
		ev := make(map[string]string, len(p.GetEvidence())+len(src))
		// copying the markers' evidence first
		for k, v := range p.GetEvidence() {
			ev[k] = v
		}
		// then adding the source annotations
		for k, v := range src {
			ev[k] = v
		}
		p.Evidence = ev
		return p
	}
	return p
}

// fromMarkers takes o and the platform classification and classifies o from the markers GitOps tools, Helm, operators and the platform leave, in the order LabelClassifier describes
func (c LabelClassifier) fromMarkers(o *resource.Object, cls *platform.Classification) *snapshotv1alpha1.Provenance {
	labels, ann := o.GetLabels(), o.GetAnnotations()
	instanceLabel := c.ArgoInstanceLabel
	// checking if the instance label is the default one, if so its never read, every Helm chart sets it too
	if instanceLabel == DefaultArgoInstanceLabel {
		instanceLabel = ""
	}
	// p builds a provenance from its source, manager and evidence
	p := func(src snapshotv1alpha1.Source, manager string, evidence map[string]string) *snapshotv1alpha1.Provenance {
		return &snapshotv1alpha1.Provenance{Source: src, Manager: manager, Evidence: evidence}
	}
	// invoking platformObject and checking if the platform manages the object, its defined below
	if manager, ev := platformObject(o, cls); ev != nil {
		return p(snapshotv1alpha1.Source_SOURCE_PLATFORM, manager, ev)
	}
	// checking if its AKS's own Flux's on AKS that platformObject left out, if so someone changed it, and its Flux labels name AKS's control plane, not a Flux of the user's
	// invoking aksFluxEvidence for that, its defined below, the change makes it the user's, applied by hand
	if ev := aksFluxEvidence(o); ev != nil && cls.Is(platform.AKS) {
		return p(snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ev)
	}
	// checking if theres a Flux Kustomization name label, if so Flux manages it, the manager as namespace/name
	// the namespace label is kept as evidence too, so a stored snapshot names the same Kustomization when its replayed, see RestoreMarkers in replay.go
	if labels[fluxKustomizeName] != "" {
		// invoking join to write the manager as namespace/name, its defined below
		return p(snapshotv1alpha1.Source_SOURCE_FLUX, join(labels[fluxKustomizeNS], labels[fluxKustomizeName]),
			markers(labels, fluxKustomizeName, fluxKustomizeNS))
	}
	// checking if theres a Flux HelmRelease name label, if so Flux manages it, the manager as namespace/name
	if labels[fluxHelmName] != "" {
		// invoking markers to keep the name and namespace labels, its defined below
		ev := markers(labels, fluxHelmName, fluxHelmNS)
		// helm-controller installs through the Helm SDK, so the Helm release annotations are there too, kept as evidence since the export writes them back for Helm to adopt the object
		// the release name and namespace can differ from the HelmRelease's, see fluxRelease in pkg/emit/kustomize/helmownership.go
		maps.Copy(ev, markers(ann, helmReleaseName, helmReleaseNS))
		return p(snapshotv1alpha1.Source_SOURCE_FLUX, join(labels[fluxHelmNS], labels[fluxHelmName]), ev)
	}
	// invoking configSyncEvidence and checking if Config Sync syncs it from Git, if so its RootSync's or RepoSync's, its defined in configsync.go
	if manager, ev := configSyncEvidence(o); ev != nil {
		return p(snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, manager, ev)
	}
	// checking if theres an Argo CD tracking id annotation
	if id := ann[argoTrackingID]; id != "" {
		// invoking parseTrackingID and matches and checking if the tracking id names this object, if so Argo CD manages it, theyre defined below
		if t, ok := parseTrackingID(id); ok && t.matches(o) {
			return p(snapshotv1alpha1.Source_SOURCE_ARGO_CD, t.app, map[string]string{argoTrackingID: id})
		}
		// the tracking id names another object, so it was probably copied, invoking AddFinding to say so, its defined in pkg/resource/resource.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "ARGOCD_TRACKING_ID_MISMATCH",
			"the %s annotation %q names another object, so Argo CD does not manage this one; it was probably copied from that object",
			argoTrackingID, id)
	}
	// checking if theres a Helm release name annotation, if so Helm manages it, the manager as namespace/release
	if name := ann[helmReleaseName]; name != "" {
		// the release namespace annotation is kept as evidence too, it can name another namespace than the object's, like on a cluster-scoped object
		ev := markers(ann, helmReleaseName, helmReleaseNS)
		// checking if theres a managed-by label too, if so its kept as evidence
		if v := labels[managedByLabel]; v != "" {
			ev[managedByLabel] = v
		}
		ns := ann[helmReleaseNS]
		// checking if the release namespace annotation is missing, if so the object's own namespace stands in
		if ns == "" {
			ns = o.GetNamespace()
		}
		return p(snapshotv1alpha1.Source_SOURCE_HELM, join(ns, name), ev)
	}
	// checking if a custom Argo CD instance label is set and the object has it, if so Argo CD manages it from label tracking
	if app := labels[instanceLabel]; instanceLabel != "" && app != "" {
		// invoking argoApp to write the instance name as namespace/app, its defined below
		return p(snapshotv1alpha1.Source_SOURCE_ARGO_CD, argoApp(app), map[string]string{instanceLabel: app})
	}

	// looking for an owner in a custom resource group, an object that wasnt collected and that an operator runs
	for _, r := range o.GetOwnerReferences() {
		// invoking customGroup and checking if the owner's group is a custom resource group, if so an operator manages it, its defined below
		if group, _, _ := strings.Cut(r.APIVersion, "/"); customGroup(group) {
			return p(snapshotv1alpha1.Source_SOURCE_OPERATOR, r.Kind+"/"+r.Name,
				map[string]string{"ownerReference": r.APIVersion + " " + r.Kind + " " + r.Name})
		}
	}
	return p(snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", nil)
}

// eksManagers are the field managers of the components EKS runs, its add-ons (eks), the control plane's own objects (eks-internal) and Auto Mode (eks-auto-mode)
// eks-resource-optimizer is Auto Mode's resource optimizer, which writes its MutatingAdmissionPolicy resource-optimization.eks.amazonaws.com (seen on 1.37)
var eksManagers = map[string]bool{"eks": true, "eks-internal": true, "eks-auto-mode": true, "eks-resource-optimizer": true}

// coreManagers are the field managers of Kubernetes' own components, which write status and defaults into objects whoever created them, so theyre ignored
var coreManagers = map[string]bool{
	"kube-apiserver": true, "kube-controller-manager": true, "api-priority-and-fairness-config-consumer-v1": true,
}

// aksManagers are the field managers of the components AKS runs in the cluster, eno and its reconciler (AKS's own deployer of its add-ons), the live patching controller, azure cni's dnc-rc, and the reconciler of AKS's webhooks
var aksManagers = map[string]bool{"eno": true, "eno-reconciler": true, "live-patching-controller": true, "dnc-rc": true, "aks-webhook-reconciler": true,
	// CoreDNS's autoscaler, seen writing coredns-autoscaler on AKS 1.36 (v0.3.0's Azure run)
	"cluster-proportional-autoscaler": true,
	// the cluster autoscaler AKS runs in its control plane, the only writer of kube-system's cluster-autoscaler-status ConfigMap
	"cluster-autoscaler": true,
	// seen in the kept AKS Automatic snapshots (2026-12-21), the Azure Policy add-on writing its Gatekeeper templates, constraints and config,
	// the cluster extension agent writing its ExtensionConfig and settings, the add-on token reconciler writing the add-ons' identity tokens,
	// Azure Monitor's configuration reader writing its TLS Secret, deployment safeguards writing the aks-managed ValidatingAdmissionPolicies,
	// and App Routing's Istio gateway controller writing the ServiceAccount of each Gateway
	"azurepolicyaddon": true, "ConfigurationAgent": true, "addon-token-reconciler": true, "configurationreader": true, "guardrails": true,
	"istio.aks.azure.com/gateway-controller": true,
	// the cluster extension manager, which installs each cluster extension's Helm chart from Azure, like the Azure Monitor add-on's
	// aks-managed-azure-monitor-logs release (kept AKS Automatic snapshots, 2026-12-21), see https://learn.microsoft.com/azure/aks/cluster-extensions
	"extensionmanager": true,
}

// aksGroups are API groups only AKS's own components use, an object of one of them on AKS is AKS's, like the CheckNodeHealth records its node health monitor writes per node
// the monitor writes them as controller, too common a name to trust
var aksGroups = map[string]bool{"clusterhealthmonitor.azure.com": true}

// aksUnmarked are AKS's own objects that carry no label and no field manager of AKS's, keyed by namespace/kind/name, the known exceptions, named and checked only on AKS like gkeUnmarked
// azure-cns and bootstrap-signer are ServiceAccounts AKS creates with the cluster with no field manager at all (AKS 1.36)
// overlay-upgrade-data is a ConfigMap AKS's own Flux writes from its control plane, its Flux labels name a namespace that isnt in the cluster
// checknodehealth-checker and cluster-health-monitor are ServiceAccounts of AKS's node health monitor with no field manager (AKS Automatic, 2026-12-21)
// the vpa-webhook-tls-manager objects and vpa-webhook-config are the Helm hooks of AKS's managed VPA, written by AKS's own Flux, which leaves its labels off hooks, so only its helm-controller manager is on them, the same name a Flux you install has (AKS Automatic, 2026-12-21)
var aksUnmarked = map[string]bool{
	"kube-system/ServiceAccount/azure-cns":                   true,
	"kube-system/ServiceAccount/bootstrap-signer":            true,
	"kube-system/ConfigMap/overlay-upgrade-data":             true,
	"kube-system/ServiceAccount/checknodehealth-checker":     true,
	"kube-system/ServiceAccount/cluster-health-monitor":      true,
	"kube-system/ServiceAccount/vpa-webhook-tls-manager":     true,
	"kube-system/Role/vpa-webhook-tls-manager-secret":        true,
	"kube-system/RoleBinding/vpa-webhook-tls-manager-secret": true,
	"/ClusterRole/vpa-webhook-tls-manager-webhook":           true,
	"/ClusterRoleBinding/vpa-webhook-tls-manager-webhook":    true,
	"kube-system/ConfigMap/vpa-webhook-config":               true,
}

// eksAddonUnmarked are the objects an EKS add-on creates with only a name, so the API server keeps no field manager on them, keyed by namespace/kind/name
// named and checked only on EKS and only with no writer at all, like aksUnmarked, a person's kubectl apply of the same name leaves a manager
// the amazon-cloudwatch-observability add-on's namespace and its agent's ServiceAccount, which the add-on's Pod Identity association names,
// see https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/install-CloudWatch-Observability-EKS-addon.html,
// and the namespace of the aws-secrets-store-csi-driver-provider add-on (kept EKS snapshots, 2026-12-21)
var eksAddonUnmarked = map[string]bool{
	"/Namespace/amazon-cloudwatch":                      true,
	"/Namespace/aws-secrets-manager":                    true,
	"amazon-cloudwatch/ServiceAccount/cloudwatch-agent": true,
}

// gkeManagers are the field managers of the components GKE runs in the cluster, its add-on manager, its common webhooks, the load balancer controller (glbc), the GCP controller manager, the volume populator and its managed cluster autoscaler
var gkeManagers = map[string]bool{
	"kube-addon-manager": true, "gke-common-webhooks": true, "glbc": true, "gcp-controller-manager": true, "gke-volume-populator": true, "cluster-autoscaler": true,
	// kube-dns's autoscaler and the metrics-server's APIService minder, seen writing kube-dns-autoscaler and v1beta1.metrics.k8s.io (M1 of v0.3.0)
	"cluster-proportional-autoscaler": true, "api-service-nanny": true,
	// seen in the kept GKE snapshots (2026-12-21 to 12-23), the egress NAT controller writing ip-masq-agent and its EgressNATPolicies, Dataplane V2's fast start controller,
	// the GKE Gateway controller writing its gke-l7-* GatewayClasses, and the controller writing a MachineConfig per machine family
	"egress-nat-controller": true, "fast-start-controller": true, "Google GKE Gateway Controller": true, "machine-config-sot-controller": true,
	// seen with Config Sync turned on from the fleet (2026-12-25), ConfigSync-applyset applying Config Sync's install, configsync.gke.io/reconciler-manager writing each RootSync's and RepoSync's reconciler,
	// config-delivery-config-sync writing the ConfigSync object, and gkehub-clh writing the fleet Membership and its RBAC, see configsync.go
	"ConfigSync-applyset": true, "configsync.gke.io/reconciler-manager": true, "config-delivery-config-sync": true, "gkehub-clh": true,
}

// gkeNamespaceManagers are field managers that are GKE's only in their namespace, Managed Prometheus's operator is named operator, too common a name to trust anywhere else
// an object there written only by these and gkeManagers is GKE's, so OperatorConfig gmp-public/config stays the user's once anyone else edits it
var gkeNamespaceManagers = map[string]map[string]bool{
	"gmp-system": {"operator": true},
	"gmp-public": {"operator": true},
	// Autopilot's Managed Prometheus namespace (2026-12-21)
	"gke-gmp-system": {"operator": true},
	// Config Sync's reconciler manager applies each reconciler's Deployment as reconciler-manager (2026-12-25)
	"config-management-system": {"reconciler-manager": true},
}

// gkeManagersIn takes a namespace and gives back GKE's field managers there, gkeManagers with the namespace's own from gkeNamespaceManagers added
func gkeManagersIn(ns string) map[string]bool {
	extra, ok := gkeNamespaceManagers[ns]
	// checking if the namespace has no managers of its own, if so its GKE's usual ones
	if !ok {
		return gkeManagers
	}
	both := maps.Clone(gkeManagers)
	maps.Copy(both, extra)
	return both
}

// gkeUnmarked are GKE's own objects that carry no label and no field manager, so no marker on them says GKE wrote them, keyed by namespace/kind/name
// the rule is to recognize a platform's objects by the markers it writes, these are the known exceptions, named and checked only on GKE
// gke-common-webhook-heartbeat is a ConfigMap GKE rewrites constantly, so left in it shows as a difference in every verify
// system:gke-kcm-ccm-leader-election is a Role and RoleBinding GKE creates with kubectl, the same field manager a person's commands have
// cloud-provider is a ServiceAccount GKE creates with the cluster (seen on 1.36), shown as applied by hand without this
// gke-vpa-webhook-config is the webhook of GKE's managed vertical pod autoscaler, written as vpa-admission-controller, the same name a VPA you install yourself has
var gkeUnmarked = map[string]bool{
	"/MutatingWebhookConfiguration/gke-vpa-webhook-config":       true,
	"kube-system/ServiceAccount/cloud-provider":                  true,
	"kube-system/ConfigMap/gke-common-webhook-heartbeat":         true,
	"kube-system/Role/system:gke-kcm-ccm-leader-election":        true,
	"kube-system/RoleBinding/system:gke-kcm-ccm-leader-election": true,
}

// the labels a platform's add-on manager and AKS put on the objects they own
const (
	// addonModeLabel is the add-on manager's, on GKE, AKS and other clusters built with it, Reconcile means it keeps the object as it set it, EnsureExists that it creates it once and leaves it to you
	addonModeLabel = "addonmanager.kubernetes.io/mode"
	// aksManagedByLabel is AKS's, with the value aks
	aksManagedByLabel = "kubernetes.azure.com/managedby"
	// clusterServiceLabel is the add-on manager's older mark of its add-ons, still on AKS's, see https://github.com/kubernetes/kubernetes/blob/master/cluster/addons/addon-manager/README.md
	clusterServiceLabel = "kubernetes.io/cluster-service"
)

// platformMarkerLabels are the labels a platform puts on the objects it owns, the ones addonEvidence reads, a writer that owns one of them writes as the platform
// like the add-on manager's kubectl apply of kube-system on AKS, which sets them with kubectl's field manager
var platformMarkerLabels = []string{addonModeLabel, aksManagedByLabel, clusterServiceLabel}

// eksJavaClient is the field manager EKS's own service writes kube-system's aws-auth with, seen in the kept EKS snapshots (2026-12-23)
// too generic to trust anywhere else
const eksJavaClient = "Kubernetes Java Client"

// eksBootstrap names the objects EKS creates with kubectl when it creates a cluster, keyed by group/kind
// their only field manager is kubectl-client-side-apply, as if a person had applied them
// rbac names starting with "eks:" are EKS's too, eksEvidence checks those separately
var eksBootstrap = map[string]map[string]bool{
	"rbac.authorization.k8s.io/ClusterRole":        {"vpc-resource-controller-role": true},
	"rbac.authorization.k8s.io/ClusterRoleBinding": {"vpc-resource-controller-rolebinding": true},
	"rbac.authorization.k8s.io/Role":               {"eks-vpc-resource-controller-role": true},
	"rbac.authorization.k8s.io/RoleBinding":        {"eks-vpc-resource-controller-rolebinding": true},
	"admissionregistration.k8s.io/MutatingWebhookConfiguration": {
		"pod-identity-webhook": true, "vpc-resource-mutating-webhook": true,
	},
	"admissionregistration.k8s.io/ValidatingWebhookConfiguration": {"vpc-resource-validating-webhook": true},
	"storage.k8s.io/CSIDriver":                                    {"efs.csi.aws.com": true},
}

// builtinNamespaces are the namespaces Kubernetes creates in every cluster
var builtinNamespaces = map[string]bool{"default": true, "kube-system": true, "kube-public": true, "kube-node-lease": true}

// eksCRDGroups are the CRD groups of the controllers EKS runs in its control plane, the VPC resource controller, the network policy controller and Auto Mode
var eksCRDGroups = []string{"eks.amazonaws.com", "vpcresources.k8s.aws", "networking.k8s.aws"}

// platformObject takes o and the platform classification and gives back which part of the platform manages o, like eks, kubeadm, kind, k3s, rke2, openshift, minikube or calico, with the evidence, or nil evidence
// a new cluster gets its own copy of these objects from its platform, exported they would carry the old cluster's values like webhook CA bundles, endpoints and kubelet settings, and applied to another cluster overwrite its own
// EKS's and kubeadm's own field managers name their platform, so those rules apply on any cluster
// Calico's startup defaults are named the same wherever it runs, so that rule applies on any cluster too
// kind's add-ons were applied with kubectl and are known only by name, so those rules apply only on a cluster classified as kind, and k3s's, RKE2's, Rancher Desktop's, OpenShift's and minikube's only on theirs
func platformObject(o *resource.Object, cls *platform.Classification) (string, map[string]string) {
	// checking if its one of the namespaces Kubernetes itself creates in every cluster, if so a new cluster has its own
	if gvk := o.GroupVersionKind(); gvk.Group == "" && gvk.Kind == "Namespace" && builtinNamespaces[o.GetName()] {
		// invoking builtinNamespaceEdit to tell if someone set labels or annotations on it, like istio-injection or a Pod Security label on default, its defined below
		// if so its exported with only those, normalize leaves out the rest, so applied it adds them to the new cluster's own namespace
		if builtinNamespaceEdit(o) {
			return "", nil
		}
		return "kubernetes", map[string]string{"namespace": o.GetName()}
	}
	// invoking eksEvidence and checking if EKS manages the object, its defined below
	if ev := eksEvidence(o); ev != nil {
		return "eks", ev
	}
	// checking if the cluster is confidently EKS and its one of the add-ons' objects with no writer at all, if so its EKS's by name
	if cls.Is(platform.EKS) && len(writers(o)) == 0 && eksAddonUnmarked[o.GetNamespace()+"/"+o.GroupVersionKind().Kind+"/"+o.GetName()] {
		return "eks", map[string]string{"name": o.GetName()}
	}
	// invoking addonEvidence and checking if the platform's add-on manager or AKS owns the object, its defined below
	if manager, ev := addonEvidence(o, cls); ev != nil {
		return manager, ev
	}
	// invoking aksPlatformEvidence and checking if the cluster is confidently AKS and AKS manages the object, or the user changed what AKS applied, its defined below
	if manager, ev, done := aksPlatformEvidence(o, cls); done {
		return manager, ev
	}
	// invoking gkePlatformEvidence and checking if the cluster is confidently GKE and GKE manages the object, its defined below
	if ev := gkePlatformEvidence(o, cls); ev != nil {
		return "gke", ev
	}
	// going over k3s, RKE2 and Rancher Desktop, checking if the cluster is confidently one of them, their managers and annotations are only theirs on their own clusters
	for _, r := range rancherDists {
		// invoking on and evidence and checking if the distribution's rules apply and it wrote the object itself, theyre defined in local.go
		if r.on(cls) {
			if ev := r.evidence(o); ev != nil {
				return r.name, ev
			}
		}
	}
	// checking if the cluster is confidently OpenShift, its release annotations are only the cluster version operator's there
	if cls.Is(platform.OpenShift) {
		// invoking openshiftEvidence and checking if the cluster version operator applied the object from the release, its defined in openshift.go
		if ev := openshiftEvidence(o); ev != nil {
			return "openshift", ev
		}
	}
	// checking if the cluster is confidently minikube, before kubeadm's rule, which would call the objects minikube changed after kubeadm the user's
	if cls.Is(platform.Minikube) {
		// invoking minikubeEvidence and checking if minikube wrote the object itself, its defined in local.go
		if ev := minikubeEvidence(o); ev != nil {
			return "minikube", ev
		}
	}
	// invoking kubeadmEvidence and checking if kubeadm created it, its defined below
	if ev := kubeadmEvidence(o, cls); ev != nil {
		return "kubeadm", ev
	}
	// invoking Is and checking if the cluster is confidently kind, its defined in pkg/platform/platform.go
	if cls.Is(platform.Kind) {
		// invoking kindEvidence and checking if the object is one of kind's add-ons, its defined below
		if ev := kindEvidence(o); ev != nil {
			return "kind", ev
		}
	}
	// invoking calicoEvidence and checking if its one of the defaults Calico creates at startup, its defined in calico.go
	// Calico runs on any platform, and its defaults are named the same on each
	if ev := calicoEvidence(o); ev != nil {
		return "calico", ev
	}
	return "", nil
}

// aksPlatformEvidence gives back "aks" and the evidence if the cluster is confidently AKS and AKS manages o, its managers names are only AKS's on AKS
// done is true when the answer is final, also for an object AKS's Flux applied that the user changed since, which gets an empty manager so its exported
func aksPlatformEvidence(o *resource.Object, cls *platform.Classification) (manager string, ev map[string]string, done bool) {
	// invoking Is and checking if the cluster isnt confidently AKS, if so none of AKS's rules apply, its defined in pkg/platform/platform.go
	if !cls.Is(platform.AKS) {
		return "", nil, false
	}
	// checking if the managed-by label says aks, as EKS's says eks, like on the webhook and TLS Secret of AKS's managed VPA, which its webhook-tls-manager writes
	// invoking changedByName and checking if someone changed it since AKS created it, if so the change is exported, its defined below
	if v := o.GetLabels()[managedByLabel]; strings.EqualFold(v, "aks") {
		if changedByName(o, platform.AKS) {
			return "", nil, true
		}
		return "aks", map[string]string{managedByLabel: v}, true
	}
	// invoking onlyManagers to check every writer is one of AKS's, its defined below
	if ev := onlyManagers(o, aksManagers); ev != nil {
		return "aks", ev, true
	}
	// invoking ciliumCRD and checking if its a CRD of Cilium's, the network AKS runs (Azure CNI powered by Cilium), its defined below
	if ciliumCRD(o) {
		return "aks", map[string]string{"crd": o.GetName()}, true
	}
	// checking if its in one of the groups only AKS's own components use
	if g := o.GroupVersionKind().Group; aksGroups[g] {
		return "aks", map[string]string{"group": g}, true
	}
	// checking if its one of AKS's known objects that carry no marker of AKS's, if so its AKS's by name
	// invoking changedByName and checking if someone changed it since AKS created it, if so the change is exported, its defined below
	if aksUnmarked[o.GetNamespace()+"/"+o.GroupVersionKind().Kind+"/"+o.GetName()] {
		if changedByName(o, platform.AKS) {
			return "", nil, true
		}
		return "aks", map[string]string{"name": o.GetName()}, true
	}
	// invoking aksFluxEvidence and checking if AKS's own Flux applied it from the control plane, its defined below
	if ev := aksFluxEvidence(o); ev != nil {
		// invoking aksFluxChanges to list who else wrote it, its defined below
		// checking if anyone did, if so its a change of the user's, like a limit patched into the default NodePool of node auto-provisioning, which AKS lets you edit
		if others := aksFluxChanges(o); len(others) > 0 {
			// invoking AddFinding to say the object was changed after AKS created it, its defined in pkg/resource/resource.go
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by AKS and changed since by %s, so the change is exported; a new cluster gets AKS's own", strings.Join(others, ", "))
			o.Edit = &resource.PlatformEdit{Platform: "aks", Changers: others}
			// invoking markPlatformEdit to note AKS's Flux controllers as the platform's for normalize, its defined below
			markPlatformEdit(o, aksFluxManager)
			return "", nil, true
		}
		return "aks", ev, true
	}
	return "", nil, false
}

// gkePlatformEvidence gives back the evidence that GKE manages o, or nil, its checked only on a cluster confidently GKE, its managers names are only GKE's on GKE
func gkePlatformEvidence(o *resource.Object, cls *platform.Classification) map[string]string {
	// invoking Is and checking if the cluster isnt confidently GKE, if so none of GKE's rules apply
	if !cls.Is(platform.GKE) {
		return nil
	}
	// invoking onlyManagers to check every writer is one of GKE's, with gkeManagersIn adding the namespace's own, like Managed Prometheus's operator, theyre defined above and below
	if ev := onlyManagers(o, gkeManagersIn(o.GetNamespace())); ev != nil {
		return ev
	}
	// invoking ciliumCRD and checking if its a CRD of Cilium's, the network of GKE's Dataplane V2, its defined below
	if ciliumCRD(o) {
		return map[string]string{"crd": o.GetName()}
	}
	// invoking gkeConfigSyncEvidence and checking if GKE's fleet installed it, like Config Sync's RootSync and the RBAC of the fleet's features, its defined in configsync.go
	if ev := gkeConfigSyncEvidence(o); ev != nil {
		return ev
	}
	// checking if its one of GKE's known objects that carry no marker at all, if so its GKE's by name
	// invoking changedByName and checking if someone changed it since GKE created it, if so the change is exported, its defined below
	if gkeUnmarked[o.GetNamespace()+"/"+o.GroupVersionKind().Kind+"/"+o.GetName()] && !changedByName(o, platform.GKE) {
		return map[string]string{"name": o.GetName()}
	}
	return nil
}

// aksFluxEvidence gives back the evidence that AKS's own Flux applied o, or nil, its checked only on AKS
// AKS installs its add-ons, like its managed VPA, Istio, KEDA and Karpenter, with a Flux in its control plane, the objects carry Flux's labels as any Flux's do
// but the namespace the labels name is the control plane's, a 24 character hex id like 6b29709c4fd5d7000100ec03, never in the cluster, so a Flux you run never names it
// without this they showed as Flux's with a manager that isnt in the cluster (AKS Standard and Automatic, 2026-12-21)
func aksFluxEvidence(o *resource.Object) map[string]string {
	labels := o.GetLabels()
	// going over the namespace labels of a HelmRelease and a Kustomization
	for _, k := range []string{fluxHelmNS, fluxKustomizeNS} {
		// invoking aksControlPlaneID and checking if the label names AKS's control plane, its defined below
		if v := labels[k]; aksControlPlaneID(v) {
			return map[string]string{k: v}
		}
	}
	return nil
}

// aksFluxChanges gives back who wrote o besides AKS's own Flux, the cluster's components and Karpenter, for an object aksFluxEvidence says AKS's Flux applied
// AKS lets you edit some of what it applies, like node auto-provisioning's default NodePool, see https://learn.microsoft.com/azure/aks/node-auto-provisioning-node-pools
// such an edit is the user's configuration, so the object is exported, as an EnsureExists add-on someone changed is in addonEvidence
func aksFluxChanges(o *resource.Object) []string {
	// invoking writers and IsSystemManager to leave out Flux's controllers and the cluster's own components, theyre defined above and in owner.go
	return slices.DeleteFunc(writers(o), func(m string) bool {
		return aksFluxManager(m) || IsSystemManager(m)
	})
}

// aksFluxManager tells if m is one of the controllers of the Flux AKS runs from its control plane
func aksFluxManager(m string) bool { return m == "helm-controller" || m == "kustomize-controller" }

// aksControlPlaneID tells if s is shaped like the id of an AKS control plane's namespace, 24 lowercase hex digits
func aksControlPlaneID(s string) bool {
	// checking if its the wrong length, if so it isnt one
	if len(s) != 24 {
		return false
	}
	// going over each character, every one must be a lowercase hex digit
	for _, r := range s {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			return false
		}
	}
	return true
}

// ciliumCRD tells if o is a CRD of Cilium's, which its operator and Helm release create with no marker of the platform's
// on AKS and GKE Cilium is the cluster's network, and a Cilium installed by hand there is too, a new cluster gets it from its own setup, not from the export
func ciliumCRD(o *resource.Object) bool {
	return o.GroupVersionKind().Kind == "CustomResourceDefinition" && strings.HasSuffix(o.GetName(), ".cilium.io")
}

// addonEvidence takes o and the platform classification and gives back which platform owns o and the evidence, from the labels the platform itself puts on it, or nil evidence
// AKS labels its objects kubernetes.azure.com/managedby=aks, and the add-on manager (GKE, AKS and others) labels them addonmanager.kubernetes.io/mode
// Reconcile objects are the platform's, the add-on manager puts back any change, EnsureExists ones it creates once for you to change, like AKS's coredns-custom
// so an EnsureExists object is the platform's only while one manager has written it, once someone else has its the user's configuration and is exported
func addonEvidence(o *resource.Object, cls *platform.Classification) (string, map[string]string) {
	labels := o.GetLabels()
	// name gives the platform the object belongs to, by the cluster's classification
	name := "platform"
	// checking if the cluster is confidently AKS or GKE, otherwise the generic name stays
	switch {
	case cls.Is(platform.AKS):
		name = "aks"
	case cls.Is(platform.GKE):
		name = "gke"
	case cls.Is(platform.Minikube):
		// minikube labels its storage provisioner and other add-ons with the add-on manager's mode
		name = "minikube"
	}
	// checking if AKS's own label is on it, if so AKS owns it
	// invoking changedByName and checking if someone changed it since AKS created it, if so the change is exported, its defined below
	// a Reconcile object stays AKS's, the add-on manager puts a change back
	// invoking changedBy with reconcile set for a Reconcile object, its defined below, the add-on manager puts back only the fields of its manifest, so a change to another field lasts
	if v := labels[aksManagedByLabel]; strings.EqualFold(v, "aks") {
		if changedBy(o, platform.AKS, noManager, labels[addonModeLabel] == "Reconcile") {
			return "", nil
		}
		return "aks", map[string]string{aksManagedByLabel: v}
	}
	// own tells if a manager is the platform's own, on GKE with the namespace's own too, like Managed Prometheus's operator, which writes OperatorConfig gmp-public/config after the add-on manager creates it
	// https://docs.cloud.google.com/stackdriver/docs/managed-prometheus/setup-managed
	own := noManager
	// checking if the cluster is confidently GKE, if so invoking gkeManagersIn for its managers in o's namespace, its defined above
	if cls.Is(platform.GKE) {
		managers := gkeManagersIn(o.GetNamespace())
		own = func(m string) bool { return managers[m] }
	}
	// checking the add-on manager's mode, a Reconcile object is the platform's but for a change outside its manifest, an EnsureExists one only until someone else writes it
	switch mode := labels[addonModeLabel]; mode {
	case "Reconcile":
		// invoking changedBy and checking if someone changed it since the platform created it, if so holdRecentEdit keeps a lasting change to a field outside the add-on's manifest, and drops one inside it
		// the add-on manager's kubectl apply puts back only the fields in its manifest, a label or key it doesnt name lasts, see who-manages-a-resource.md
		if changedBy(o, platform.Distribution(name), own, true) {
			return "", nil
		}
		return name, map[string]string{addonModeLabel: mode}
	case "EnsureExists":
		// invoking clearedWrites and checking if its managedFields were cleared, if so who changed it isnt known, holdRecentEdit asks about it on a live capture, its defined below
		if clearedWrites(o, platform.Distribution(name)) {
			return name, map[string]string{addonModeLabel: mode}
		}
		// invoking changedSince to list who wrote it after the platform created it, leaving out the platform's own components, like GKE's fast start controller on dpv2-fast-start-config, its defined below
		creator, others := changedSince(o, anyManager, own)
		// checking if anyone else wrote it, if so someone changed it after the platform created it
		if len(others) > 0 {
			// invoking AddFinding to say the object was changed after the platform created it, its defined in pkg/resource/resource.go
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by the platform for you to change, and changed since by %s, so the change is exported", strings.Join(others, ", "))
			o.Edit = &resource.PlatformEdit{Platform: name, Changers: others}
			// invoking createdBy and checking if the write times tell the creator, not only managedFields' order, if so invoking markPlatformEdit to note it and the platform's own for normalize, theyre defined below
			// otherwise its exported whole, a guessed creator could be the one who changed it
			if timed, _ := createdBy(o, anyManager, own); timed == creator {
				markPlatformEdit(o, func(m string) bool { return m == creator || own(m) })
			}
			return "", nil
		}
		// invoking editedAfterCreation and checking if the creator's own manager wrote it again after creating it, if so thats a change too, its defined below
		if m, unsure := editedAfterCreation(o, own); m != "" {
			// checking if the write set the platform's own labels, if so it cant be told from the platform applying it again, so its held back and asked about
			if unsure {
				o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditUnknown,
					"was created by the platform for you to change, and written again since by %s, setting the platform's own labels; the platform applying it again, as on an upgrade, "+
						"and someone applying its manifest again look the same, so the change isn't kept. If you changed it, make the change with kubectl edit and export again, or set it by hand in the new cluster", m)
				o.Edit = &resource.PlatformEdit{Platform: name, Changers: []string{m}, Unknown: []string{m}}
				return "", nil
			}
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by the platform for you to change, and written again since by %s, which the add-on manager never does, so it is exported whole to keep the change", m)
			o.Edit = &resource.PlatformEdit{Platform: name, Changers: []string{m}}
			return "", nil
		}
		return name, map[string]string{addonModeLabel: mode}
	}
	return "", nil
}

// editedAfterCreation takes o, an EnsureExists add-on, and who the platform's own managers are, and gives back the manager that wrote it after it was created, or "",
// and whether that write set the platform's own labels, then it cant be told from the platform applying the add-on again, as on an upgrade, and is to be asked about
// the add-on manager only creates an EnsureExists object and never writes it again, see https://github.com/kubernetes/kubernetes/blob/master/cluster/addons/addon-manager/README.md
// AKS's writes with kubectl's field managers, so a user's kubectl apply merges into the same entry and the managers alone dont tell it apart, the entry's time does
// a write more than a second after metadata.creationTimestamp, by a manager that isnt the platform's own or the cluster's components, is a change, the second covers a create whose two times fall on either side of one
// the export keeps the object whole, the change shares its entry with the platform's fields, so they cant be split
// a stored snapshot keeps no creationTimestamp, so this tells only on a live capture
func editedAfterCreation(o *resource.Object, own func(string) bool) (string, bool) {
	created := o.GetCreationTimestamp()
	// checking if the creation time isnt known, if so a write cant be compared with it
	if created.IsZero() {
		return "", false
	}
	unsure := ""
	// going over the writes, invoking writes, its defined below, it leaves out Kubernetes' own components, status writes and finalizer writes
	for _, m := range writes(o) {
		// checking if its the platform's own or the cluster's components, invoking IsSystemManager, or has no time, if so its no change
		if own(m.Manager) || IsSystemManager(m.Manager) || m.Time == nil {
			continue
		}
		// checking if it wrote more than a second after the object was created
		if m.Time.Sub(created.Time) <= time.Second {
			continue
		}
		// checking if, invoking ownsMarkerKeys, it sets the platform's own labels, if so its the platform applying again or someone applying its manifest, kept to ask about, its defined below
		if ownsMarkerKeys(m) {
			unsure = m.Manager
			continue
		}
		return m.Manager, false
	}
	return unsure, unsure != ""
}

// onlyManagers takes o and a platform's field managers and gives back the evidence when every manager that wrote o, besides Kubernetes' own components, is one of them, or nil
func onlyManagers(o *resource.Object, platformManagers map[string]bool) map[string]string {
	// invoking writers to list who wrote the object, its defined below
	w := writers(o)
	// checking if no one wrote it, if so its managers dont make it the platform's
	if len(w) == 0 {
		return nil
	}
	// going over each writer
	for _, m := range w {
		// checking if this writer isnt the platform's, if so the object isnt only the platform's
		if !platformManagers[m] {
			return nil
		}
	}
	return map[string]string{"managedFields": strings.Join(w, ",")}
}

// writersRule is a platform's rule that its objects are the ones only its own field managers wrote
type writersRule struct {
	// the platform, for the finding's message
	dist platform.Distribution
	// its field managers
	managers map[string]bool
}

// writersRules takes o and the platform classification and gives back the writers rules that apply to o, the same ones platformObject checks with onlyManagers
// EKS's on any cluster, AKS's and GKE's only on their own, GKE's with the managers of o's namespace added
func writersRules(o *resource.Object, cls *platform.Classification) []writersRule {
	rules := []writersRule{{platform.EKS, eksManagers}}
	// checking if the cluster is confidently AKS, if so AKS's managers count
	if cls.Is(platform.AKS) {
		rules = append(rules, writersRule{platform.AKS, aksManagers})
	}
	// checking if the cluster is confidently GKE, if so GKE's managers count, with its namespace's own
	if cls.Is(platform.GKE) {
		// invoking gkeManagersIn for o's namespace's own, like Managed Prometheus's operator, its defined above
		rules = append(rules, writersRule{platform.GKE, gkeManagersIn(o.GetNamespace())})
	}
	return rules
}

// changedPlatformWrites takes o, its provenance and the platform classification, and adds a PLATFORM_OBJECT_CHANGED finding when a platform's writers rule would have claimed o but someone else wrote it too
// thats when one of the platform's field managers wrote the object's content, more than its metadata, before anyone else wrote it, so the platform created it,
// and a later writer is neither the platform's nor one of Kubernetes' or the clouds' own components
// like AKS's coredns-custom, written by eno-reconciler, after a kubectl edit, its exported to keep the change as an EnsureExists object is
// an object a user created, even with a platform-like name, gets none, a platform controller that only adds its finalizers or annotations, like EKS Auto Mode on your NodePool, doesnt make it the platform's
// only an unmanaged object gets it, one another rule claims, like the platform by name or an operator, isnt exported for the change
func changedPlatformWrites(o *resource.Object, p *snapshotv1alpha1.Provenance, cls *platform.Classification) {
	// checking if its unmanaged, if not its export doesnt depend on the change
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED {
		return
	}
	// checking if a platform rule already said the object was changed or asked about it, like the EnsureExists one, if so its not said twice
	if o.Edit != nil || slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "PLATFORM_OBJECT_CHANGED" }) {
		return
	}
	// going over the writers rules that apply, invoking writersRules, its defined above
	for _, r := range writersRules(o, cls) {
		// ours tells if the manager is one of the platform's
		ours := func(m string) bool { return r.managers[m] }
		// invoking createdBy to tell which of the platform's managers created it and who wrote it since, the platform's managers are each other's own, its defined below
		creator, others := createdBy(o, ours, ours)
		// checking if the writes dont tell a creator, if so invoking forcedApplyEdit for an object the platform server-side applies whose fields someone took, its defined below
		if creator == "" && forcedApplyEdit(o, r.dist, ours, ours, false) {
			return
		}
		// checking if the platform created it and anyone else wrote it since, if so its the platform's object changed, invoking AddFinding to say so, its defined in pkg/resource/resource.go
		if creator != "" && len(others) > 0 {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by %s, as %s, and changed since by %s, so the change is exported; a new %s cluster creates its own",
				r.dist.Name(), creator, strings.Join(others, ", "), r.dist.Name())
			o.Edit = &resource.PlatformEdit{Platform: string(r.dist), Changers: others}
			// invoking markPlatformEdit to note the platform's managers for normalize, its defined below
			markPlatformEdit(o, ours)
			return
		}
	}
}

// forcedApplyEdit takes o, the platform, who could have applied it and who counts as the platform's own, and whether a rule already knows o is the platform's, by its name or labels,
// and tells if o is an object the platform server-side applies whose Apply entry owns no content, only metadata, because someone's Update or forced apply took the fields it applied,
// server-side apply moves a changed field to whoever changed it, like AKS's coredns after a kubectl edit of its Corefile, Eno's entry left with its labels, or EKS's coredns,
// see https://kubernetes.io/docs/reference/using-api/server-side-apply/#field-management
// the platform may apply those fields again, on its next reconcile, or may have stopped, Eno reconciles on a change or a restart unless told an interval, and the managedFields dont say which
// so the change is held back and asked about, never exported or dropped, it adds the PLATFORM_EDIT_UNKNOWN finding, and the Edit holdRecentEdit holds back
// the Apply entry the managed-by label names is the platform's, otherwise its the oldest, and every other writer must have written after it, so its the platform applying first, not labeling someone's object later,
// and when no rule knows o is the platform's, an entry the label doesnt name must also have been written within a second of o's creation
func forcedApplyEdit(o *resource.Object, dist platform.Distribution, appliers, own func(string) bool, known bool) bool {
	ws := writes(o)
	var applier *metav1.ManagedFieldsEntry
	labeled := false
	// going over the writes for the platform's Apply entries left with only metadata, invoking writesContent, its defined below
	for _, m := range ws {
		if !appliers(m.Manager) || m.Operation != metav1.ManagedFieldsOperationApply || writesContent(m) || labeled {
			continue
		}
		// checking if the managed-by label names its manager, if so its the one, otherwise the oldest with a time
		switch {
		case strings.EqualFold(o.GetLabels()[managedByLabel], m.Manager):
			applier, labeled = m, true
		case m.Time != nil && (applier == nil || m.Time.Before(applier.Time)):
			applier = m
		}
	}
	// checking if theres no such entry, or its manager wrote content in an Update entry of its own, then it created the object that way and kept its fields, if so its not one
	if applier == nil || slices.ContainsFunc(ws, func(m *metav1.ManagedFieldsEntry) bool { return m.Manager == applier.Manager && writesContent(m) }) {
		return false
	}
	// checking if no rule knows its the platform's and the label doesnt name the entry, if so it must have been written when o was created
	if created := o.GetCreationTimestamp(); !known && !labeled && (created.IsZero() || applier.Time.Sub(created.Time) > time.Second) {
		return false
	}
	var others []string
	// going over the writes for the ones that arent the applier's, the platform's own or the cluster's own components, invoking IsSystemManager, its defined in owner.go
	for _, m := range ws {
		if m.Manager == applier.Manager || own(m.Manager) || IsSystemManager(m.Manager) || slices.Contains(others, m.Manager) {
			continue
		}
		// checking if the label doesnt name the entry and this write wasnt after it, to the second, if so the platform may have applied later, onto someone's object
		if !labeled && (m.Time == nil || applier.Time == nil || !applier.Time.Before(m.Time)) {
			return false
		}
		others = append(others, m.Manager)
	}
	// checking if no one else wrote it, if so nothing was changed
	if len(others) == 0 {
		return false
	}
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditUnknown,
		"is applied by %s, as %s, and %s changed fields it applied; the platform may apply them again, or may no longer apply them, and the cluster doesn't say which, so the change isn't kept. "+
			"If it's yours, make it through %s's own settings, or set it by hand in the new cluster", distName(dist), applier.Manager, strings.Join(others, ", "), distName(dist))
	o.Edit = &resource.PlatformEdit{Platform: string(dist), Changers: others, Unknown: others}
	return true
}

// distName gives back the platform's display name, or "the platform" when it has none, like the add-on manager's on a cluster that isnt confidently one platform
func distName(d platform.Distribution) string {
	if n := d.Name(); n != "" {
		return n
	}
	return "the platform"
}

// builtinNamespaceEdit takes o, one of the namespaces Kubernetes creates in every cluster, and tells if someone besides the cluster's own components wrote it, setting its labels or annotations
// the API server creates these namespaces as kube-apiserver, one of Kubernetes' own managers writers leaves out, and sets only kubernetes.io/metadata.name on them
// so a writer that isnt IsSystemManager wrote the keys it owns for the user, like kubectl label ns default istio-injection=enabled
// when one did, it adds the PLATFORM_OBJECT_CHANGED finding and, invoking markPlatformEdit, notes every other writer as the platform's, so normalize keeps only that writer's keys
func builtinNamespaceEdit(o *resource.Object) bool {
	var users []string
	// going over the writes for the ones of a manager that isnt the cluster's own component, invoking writes and IsSystemManager, theyre defined below and in owner.go
	for _, m := range writes(o) {
		// checking if its the cluster's, already listed, invoking ownsMarkerKeys, the platform writing its own labels with kubectl's manager,
		// or, invoking ownsMetadataKeys, owns no label or annotation, if so it set nothing the export would carry, theyre defined below
		if IsSystemManager(m.Manager) || slices.Contains(users, m.Manager) || ownsMarkerKeys(m) || !ownsMetadataKeys(m) {
			continue
		}
		users = append(users, m.Manager)
	}
	// checking if no one else set a label or annotation on it, if so its as Kubernetes made it
	if len(users) == 0 {
		return false
	}
	// invoking AddFinding to say what the export carries, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
		"is created by Kubernetes in every cluster, and its labels or annotations were set since by %s, so only those are exported, for the new cluster's own namespace",
		strings.Join(users, ", "))
	o.Edit = &resource.PlatformEdit{Platform: "kubernetes", Changers: users}
	markPlatformEdit(o, noManager)
	return true
}

// ownsMetadataKeys tells if the managedFields entry m owns a label or an annotation, read from its fields, kubectl's record of a client-side apply isnt one, the redactor removes it
func ownsMetadataKeys(m *metav1.ManagedFieldsEntry) bool {
	labels, annotations := metadataKeys(m)
	return len(labels) > 0 || slices.ContainsFunc(annotations, func(k string) bool { return k != lastAppliedAnnotation })
}

// metadataKeys gives back the label and annotation keys the managedFields entry m owns, read from its fields, nil when its fields cant be read
func metadataKeys(m *metav1.ManagedFieldsEntry) (labels, annotations []string) {
	// checking if the entry has no fields, if so what it owns isnt known
	if m.FieldsV1 == nil {
		return nil, nil
	}
	var fields struct {
		Metadata map[string]map[string]json.RawMessage `json:"f:metadata"`
	}
	// checking if its fields cant be read, if so none are given back
	if json.Unmarshal(m.FieldsV1.GetRawBytes(), &fields) != nil {
		return nil, nil
	}
	// keys takes one of the metadata maps and gives back its keys, the "." entry is the map itself
	keys := func(k string) []string {
		var out []string
		for key := range fields.Metadata[k] {
			if name, ok := strings.CutPrefix(key, "f:"); ok {
				out = append(out, name)
			}
		}
		return out
	}
	return keys("f:labels"), keys("f:annotations")
}

// ownsMarkerKeys tells if the managedFields entry m owns one of the platform's own labels, platformMarkerLabels, then its the platform writing, whatever its manager's name
func ownsMarkerKeys(m *metav1.ManagedFieldsEntry) bool {
	// checking if its fields name none of the labels, if so it owns none, without parsing them
	if m.FieldsV1 == nil || !slices.ContainsFunc(platformMarkerLabels, func(k string) bool { return bytes.Contains(m.FieldsV1.GetRawBytes(), []byte(`"f:`+k+`"`)) }) {
		return false
	}
	labels, _ := metadataKeys(m)
	return slices.ContainsFunc(labels, func(k string) bool { return slices.Contains(platformMarkerLabels, k) })
}

// onlyCABundle tells if the managedFields entry m owns CA bundles and nothing else, a cert injector's write, like cert-manager's cainjector on a webhook
// the bundle is the cluster's own CA, a new cluster's injector writes its own, so the write neither created the object nor changed its configuration
func onlyCABundle(m *metav1.ManagedFieldsEntry) bool {
	// checking if its fields dont name a caBundle at all, if so it isnt one, without parsing them, writes reads every entry of every object
	if m.FieldsV1 == nil || !bytes.Contains(m.FieldsV1.GetRawBytes(), []byte(`"f:caBundle"`)) {
		return false
	}
	// invoking kube.FieldSet to read the entry's fields, its defined in internal/kube/kube.go
	s, err := kube.FieldSet(*m)
	if err != nil || s == nil || s.Empty() {
		return false
	}
	only := true
	// going over its leaves, each must end in a caBundle
	s.Leaves().Iterate(func(p fieldpath.Path) {
		if last := p[len(p)-1]; last.FieldName == nil || *last.FieldName != "caBundle" {
			only = false
		}
	})
	return only
}

// markPlatformEdit takes o, a platform's object someone changed, and who the platform's managers are, and notes them on o as PlatformManagers, with every one of the cluster's own components that wrote it
// normalize then removes the fields only they own, so the export carries the change alone, as a server-side apply of it merges into the new cluster's own object
// server-side apply moves a field to the manager that last changed it, on an Update too, so whats left is exactly what was changed since
// a platform manager with the same name as someone who changed it can't be told apart, so callers pass only managers that didnt change it
func markPlatformEdit(o *resource.Object, platformManagers func(string) bool) {
	set := map[string]bool{}
	// going over the managedFields entries for the platform's managers and the cluster's components, invoking IsSystemManager, its defined in owner.go
	for _, m := range o.GetManagedFields() {
		// invoking ownsMarkerKeys for a writer that sets the platform's own labels, the platform writing with another manager's name, its defined below
		if coreManagers[m.Manager] || platformManagers(m.Manager) || IsSystemManager(m.Manager) || ownsMarkerKeys(&m) {
			set[m.Manager] = true
		}
	}
	o.PlatformManagers = set
}

// changedByName takes o, an object a platform rule claims by its name or a label, and the platform's name, and tells if someone changed it after it was created, invoking changedBy, its defined below
func changedByName(o *resource.Object, dist platform.Distribution) bool {
	return changedBy(o, dist, noManager, false)
}

// changedBy takes o, an object a platform rule claims by its name or a label, the platform's name, who counts as the platform's own, and whether its an add-on manager's Reconcile object,
// and tells if someone changed it after it was created
// the rule names the object, not who wrote it, so the same change test the writers rules use runs after it, invoking createdBy, its defined below
// the object stays the platform's while no one but its creator and the cluster's own components wrote it, or when the write times dont tell who created it
// the add-on manager's Reconcile mode puts back only the fields in the add-on's manifest, and its own write sets the platform's labels, so ownsMarkerKeys leaves it out, a lasting change to another field is the user's,
// holdRecentEdit drops a change to the manifest's fields, read from its last-applied-configuration
// when someone did change it, it adds the PLATFORM_OBJECT_CHANGED finding and, invoking markPlatformEdit, notes the creator for normalize, like a gp2 StorageClass whose default annotation was edited
// when the platform's server-side apply was left with only metadata, invoking forcedApplyEdit, or a writer that sets the platform's own labels wrote content after the object was created,
// invoking markerRewrite, the change cant be told from the platform's own, so its asked about, theyre defined above and below
// an object with no managedFields at all, invoking clearedWrites, is asked about on a live capture, its defined below
func changedBy(o *resource.Object, dist platform.Distribution, own func(string) bool, reconcile bool) bool {
	// checking if its managedFields were cleared, if so who wrote it isnt known
	if clearedWrites(o, dist) {
		return false
	}
	// checking if the platform's apply was left with only its metadata, if so the change is asked about
	if forcedApplyEdit(o, dist, anyManager, own, true) {
		return true
	}
	creator, others := createdBy(o, anyManager, own)
	// checking if its a Reconcile object the write times dont tell the change of, if so invoking reconcileChanges for who changed it by what they write, its defined below
	if reconcile && (creator == "" || len(others) == 0) {
		creator, others = reconcileChanges(o, own)
	}
	// checking if the creator is known and someone else wrote it since
	if creator != "" && len(others) > 0 {
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
			"was created by %s, as %s, and changed since by %s, so the change is exported; a new %s cluster creates its own",
			distName(dist), creator, strings.Join(others, ", "), distName(dist))
		o.Edit = &resource.PlatformEdit{Platform: string(dist), Changers: others}
		markPlatformEdit(o, func(m string) bool { return m == creator || own(m) })
		return true
	}
	// checking if its not a Reconcile object, the add-on manager applies those again, and a writer setting the platform's labels wrote its content after it was created
	// invoking platformManagers for the platform's own field managers, its write is the platform's, its defined below
	ours := platformManagers(dist, o.GetNamespace())
	// on AKS, invoking aksFluxEvidence, AKS's own Flux, whose labels name AKS's control plane, writing it again is AKS upgrading it, its defined above
	flux := dist == platform.AKS && aksFluxEvidence(o) != nil
	if m := markerRewrite(o, func(m string) bool { return own(m) || ours[m] || flux && aksFluxManager(m) }); !reconcile && m != "" {
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditUnknown,
			"is %s's, and was written again since it was created by %s, setting the platform's own labels; the platform applying it again, as on an upgrade, "+
				"and someone applying its manifest again look the same, so the change isn't kept. If you changed it, make the change with kubectl edit and export again, or set it by hand in the new cluster",
			distName(dist), m)
		o.Edit = &resource.PlatformEdit{Platform: string(dist), Changers: []string{m}, Unknown: []string{m}}
		return true
	}
	return false
}

// reconcileChanges takes o, an add-on manager's Reconcile object, and who counts as the platform's own, and gives back the writer that sets the platform's own labels and the others who wrote o, or "" and none
// the add-on manager applies the manifest again whenever a field it names drifts, and on an upgrade, which moves its write time past an older change someone made,
// so createdBy no longer finds the creator by time, the writer that sets the platform's labels is the add-on manager, whenever it wrote, and every other writer changed it
// holdRecentEdit then judges each change, a field the manifest names goes back on the next apply, a list item or field it doesnt name lasts (kind 1.37, 2026-12-31)
func reconcileChanges(o *resource.Object, own func(string) bool) (string, []string) {
	ws := writes(o)
	var creator string
	marker := map[string]bool{}
	// going over the writes for the ones that set the platform's labels, invoking ownsMarkerKeys, its defined above
	for _, m := range ws {
		if ownsMarkerKeys(m) {
			marker[m.Manager] = true
			if creator == "" {
				creator = m.Manager
			}
		}
	}
	// checking if no writer sets the platform's labels, if so the add-on manager's write isnt known
	if creator == "" {
		return "", nil
	}
	var others []string
	// going over the other writers, leaving out the platform's, its own and, invoking IsSystemManager, Kubernetes' and the clouds' own components, its defined in owner.go
	for _, m := range ws {
		if marker[m.Manager] || own(m.Manager) || IsSystemManager(m.Manager) || slices.Contains(others, m.Manager) {
			continue
		}
		others = append(others, m.Manager)
	}
	return creator, others
}

// platformManagers gives back the field managers of the platform's own components, EKS's, AKS's, or GKE's with those of namespace ns, or none
func platformManagers(dist platform.Distribution, ns string) map[string]bool {
	switch dist {
	case platform.EKS:
		return eksManagers
	case platform.AKS:
		return aksManagers
	case platform.GKE:
		// invoking gkeManagersIn for the namespace's own, its defined above
		return gkeManagersIn(ns)
	}
	return nil
}

// markerRewrite takes o and who counts as the platform's own, and gives back the manager that set the platform's own labels and wrote o's content more than a second after o was created, or ""
// thats the platform applying it again or someone applying a manifest with its labels, the same check editedAfterCreation makes for an EnsureExists add-on, its defined above
func markerRewrite(o *resource.Object, own func(string) bool) string {
	created := o.GetCreationTimestamp()
	// checking if the creation time isnt known, if so a write cant be compared with it
	if created.IsZero() {
		return ""
	}
	// going over the writes for one that sets the platform's labels, invoking ownsMarkerKeys and writesContent, theyre defined below
	for _, m := range writes(o) {
		if own(m.Manager) || IsSystemManager(m.Manager) || m.Time == nil || m.Time.Sub(created.Time) <= time.Second || !ownsMarkerKeys(m) || !writesContent(m) {
			continue
		}
		return m.Manager
	}
	return ""
}

// clearedWrites takes o, an object a platform rule claims by its name or a label, and the platform's name, and tells if o has no managedFields, then who changed it isnt known
// a person can clear them, with a patch of managedFields to [{}], so it notes an Edit holdRecentEdit turns into a PLATFORM_EDIT_UNKNOWN finding on a live capture, the object stays the platform's
// a directory of manifests or a stored snapshot often has none, so then theres no finding
func clearedWrites(o *resource.Object, dist platform.Distribution) bool {
	if len(o.GetManagedFields()) > 0 {
		return false
	}
	o.Edit = &resource.PlatformEdit{Platform: string(dist), Cleared: true}
	return true
}

// createdBy takes o, who could have created it and who counts as the creator's own, and gives back the manager that created o, with the writers since that arent the creator's own or Kubernetes' or the clouds' own components
// the creator is the manager of the oldest write of o's content, a field outside metadata and status, older than every later writer's last write, or "" when the writes dont tell
// managedFields keep only each writer's last write time, to the second, and the API server lists Apply entries before Update ones, then ties by name, so the first entry isnt the creator,
// and a write in the same second as another's, or without a time, never tells who came first
// a creator no one wrote after gives back no writers, invoking writes for the entries, its defined below
func createdBy(o *resource.Object, creators, own func(string) bool) (string, []string) {
	ws := writes(o)
	var creator *metav1.ManagedFieldsEntry
	// tied tells if another manager that isnt the creator's own wrote content in the creator's second
	tied := false
	// going over the writes for the oldest content write of a manager that could have created it
	for _, m := range ws {
		// checking if it couldnt have created it, has no time, or wrote only metadata, if so its no creator
		if !creators(m.Manager) || m.Time == nil || !writesContent(m) {
			continue
		}
		// checking if its older than the creator so far, or in the same second by a manager thats not the creator's own
		switch {
		case creator == nil || m.Time.Before(creator.Time):
			creator, tied = m, false
		case m.Time.Equal(creator.Time) && m.Manager != creator.Manager && !(own(m.Manager) && own(creator.Manager)):
			tied = true
		}
	}
	// checking if no one could have created it, or two managers wrote in its first second, if so the writes dont tell who created it
	if creator == nil || tied {
		return "", nil
	}
	var names []string
	// going over the other writers, leaving out the creator's own and, invoking IsSystemManager, Kubernetes' and the clouds' own components, its defined in owner.go
	for _, m := range ws {
		// invoking ownsMarkerKeys to leave out a writer that sets the platform's own labels, its the platform writing, its defined below
		if m.Manager == creator.Manager || own(m.Manager) || IsSystemManager(m.Manager) || ownsMarkerKeys(m) {
			continue
		}
		// checking if it has no time or didnt write after the creator, to the second, if so the writes dont tell who created it
		if m.Time == nil || !creator.Time.Before(m.Time) {
			return "", nil
		}
		// checking if its already listed, if not its added
		if !slices.Contains(names, m.Manager) {
			names = append(names, m.Manager)
		}
	}
	return creator.Manager, names
}

// changedSince takes o, an object a platform creates once for you to change, like an EnsureExists add-on, OpenShift's create-only objects or Calico's defaults,
// who could have created it and who counts as the creator's own, and gives back its creator and who changed it since, leaving out Kubernetes' and the clouds' own components
// when the write times tell who created it, invoking createdBy, its defined above, the writers after the creator changed it
// when they dont, the first writer in managedFields' order is taken as the creator, as before, so an object two people wrote is still exported
// it gives back "" when the creator isnt one of creators, or no one wrote it
func changedSince(o *resource.Object, creators, own func(string) bool) (string, []string) {
	// checking if the write times tell who created it
	if creator, others := createdBy(o, creators, own); creator != "" {
		return creator, others
	}
	var w []string
	// going over the writes for their managers, once each, in managedFields' order, invoking writes, its defined below
	for _, m := range writes(o) {
		if !slices.Contains(w, m.Manager) {
			w = append(w, m.Manager)
		}
	}
	// checking if no one wrote it, or the first writer couldnt have created it, if so it has no creator
	if len(w) == 0 || !creators(w[0]) {
		return "", nil
	}
	// the writers after the first, leaving out the creator's own and the clouds' own components
	return w[0], slices.DeleteFunc(w[1:], func(m string) bool { return own(m) || IsSystemManager(m) })
}

// anyManager and noManager tell that any manager, or none, is one of a set, for changedSince and createdBy when any manager could have created an object
func anyManager(string) bool { return true }
func noManager(string) bool  { return false }

// writes takes o and gives back its managedFields entries, leaving out Kubernetes' own components, status-only writes and writes of only finalizers
// a controller that only adds its finalizer, like EKS Auto Mode on your NodePool, neither created the object nor changed its configuration
func writes(o *resource.Object) []*metav1.ManagedFieldsEntry {
	var out []*metav1.ManagedFieldsEntry
	mf := o.GetManagedFields()
	// going through the managedFields entries
	for i := range mf {
		m := &mf[i]
		// checking if its Kubernetes' own component, a status-only write or, invoking onlyFinalizers, a write of only finalizers, if so its skipped, its defined below
		// or, invoking kube.OwnsNothing, an entry that owns nothing, its defined in internal/kube/kube.go
		// or, invoking onlyCABundle, a cert injector's write of only a CA bundle, its defined below
		if coreManagers[m.Manager] || m.Subresource == "status" || onlyFinalizers(m) || onlyCABundle(m) || kube.OwnsNothing(*m, o) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// onlyFinalizers tells if the managedFields entry m owns finalizers and no other field
func onlyFinalizers(m *metav1.ManagedFieldsEntry) bool {
	// checking if the entry has no fields, if so it isnt one
	if m.FieldsV1 == nil {
		return false
	}
	// checking if its fields dont name finalizers, if so it isnt one, without parsing them
	if !bytes.Contains(m.FieldsV1.GetRawBytes(), []byte(`"f:finalizers"`)) {
		return false
	}
	var fields map[string]map[string]json.RawMessage
	// checking if its fields cant be read as metadata alone, or hold anything but finalizers, if so it isnt one
	if json.Unmarshal(m.FieldsV1.GetRawBytes(), &fields) != nil || len(fields) != 1 || len(fields["f:metadata"]) != 1 {
		return false
	}
	_, ok := fields["f:metadata"]["f:finalizers"]
	return ok
}

// writesContent tells if the managedFields entry m owns a field outside metadata and status, like a ConfigMap's data or a Deployment's spec
// a controller that only adds its finalizers, labels or annotations to an object owns metadata alone
func writesContent(m *metav1.ManagedFieldsEntry) bool {
	// checking if the entry has no fields, if so it owns nothing
	if m.FieldsV1 == nil {
		return false
	}
	var fields map[string]json.RawMessage
	// checking if its fields cant be read, if so its not counted
	if json.Unmarshal(m.FieldsV1.GetRawBytes(), &fields) != nil {
		return false
	}
	// going over the top-level fields for one outside metadata and status
	for k := range fields {
		if k != "f:metadata" && k != "f:status" {
			return true
		}
	}
	return false
}

// writers takes o and gives back the field managers that wrote it, in the order managedFields lists them, once each, leaving out Kubernetes' own components, status-only writes and entries that own nothing
func writers(o *resource.Object) []string {
	var out []string
	// going through the managedFields entries
	for _, m := range o.GetManagedFields() {
		// checking if its Kubernetes' own component, a status-only write, already listed or, invoking kube.OwnsNothing, owns nothing, if so its skipped
		// like a kubectl label entry left owning a bare labels map after the label it set was taken and dropped, its defined in internal/kube/kube.go
		// or, invoking onlyCABundle, a cert injector's write of only a CA bundle, its defined below
		if coreManagers[m.Manager] || m.Subresource == "status" || slices.Contains(out, m.Manager) || onlyCABundle(&m) || kube.OwnsNothing(m, o) {
			continue
		}
		out = append(out, m.Manager)
	}
	return out
}

// kubeadmEvidence gives back the evidence that kubeadm created o and no one changed it since, meaning its only field manager is kubeadm, besides Kubernetes' own
// an object kubeadm created that someone changed, like a CoreDNS Corefile edit, is the user's configuration, its exported with a finding saying so
// on a cluster known to be built with kubeadm, so kubeadm, kind, minikube or Docker Desktop, the service accounts kubeadm creates without a field manager count too
func kubeadmEvidence(o *resource.Object, cls *platform.Classification) map[string]string {
	// invoking writers to list who wrote the object besides Kubernetes' own components, its defined above
	managers := writers(o)
	// the writers that arent kubeadm, meaning someone else who wrote to the object
	others := slices.DeleteFunc(slices.Clone(managers), func(m string) bool { return m == "kubeadm" })
	// checking if kubeadm is the only manager, or kubeadm and others wrote to it
	switch {
	case len(managers) > 0 && len(others) == 0:
		return map[string]string{"managedFields": "kubeadm"}
	case len(others) < len(managers):
		// invoking AddFinding to say the object was changed after kubeadm created it, its defined in pkg/resource/resource.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
			"was created by kubeadm and changed since by %s, so the change is exported; a cluster built with kubeadm creates its own",
			strings.Join(others, ", "))
		o.Edit = &resource.PlatformEdit{Platform: "kubeadm", Changers: others}
		// invoking markPlatformEdit to note kubeadm as the platform for normalize, its defined above
		markPlatformEdit(o, func(m string) bool { return m == "kubeadm" })
		return nil
	}
	// invoking Is to tell if the cluster is confidently built with kubeadm, its defined in pkg/platform/platform.go
	builtWithKubeadm := cls.Is(platform.Kubeadm) || cls.Is(platform.Kind) || cls.Is(platform.Minikube) || cls.Is(platform.DockerDesktop)
	// checking if its one of the kube-system service accounts kubeadm creates without a field manager, on a cluster built with kubeadm
	if builtWithKubeadm && len(managers) == 0 && o.GetNamespace() == "kube-system" && o.GetKind() == "ServiceAccount" &&
		kubeadmServiceAccounts[o.GetName()] {
		return map[string]string{"name": o.GetName()}
	}
	return nil
}

// kubeadmServiceAccounts are the kube-system service accounts kubeadm creates without a field manager
var kubeadmServiceAccounts = map[string]bool{"coredns": true, "kube-proxy": true, "bootstrap-signer": true}

// kindEvidence gives back the evidence that o is one of kind's own add-ons, or nil
// those are the kindnet network plugin and the local-path storage provisioner, with its namespace and its "standard" StorageClass
func kindEvidence(o *resource.Object) map[string]string {
	gk := o.GroupVersionKind().GroupKind()
	name, ns := o.GetName(), o.GetNamespace()
	// checking if the object is in or is the local-path-storage namespace, is kindnet, is the provisioner's rbac, or is its standard StorageClass
	switch {
	case ns == "local-path-storage":
		return map[string]string{"namespace": ns}
	case gk.Group == "" && gk.Kind == "Namespace" && name == "local-path-storage":
		return map[string]string{"name": name}
	case kindnet(o):
		return map[string]string{"name": name}
	case gk.Group == "rbac.authorization.k8s.io" && strings.HasPrefix(name, "local-path-provisioner-"):
		return map[string]string{"name": name}
	case gk.Group == "storage.k8s.io" && gk.Kind == "StorageClass" && name == "standard" && o.Object["provisioner"] == "rancher.io/local-path":
		return map[string]string{"name": name}
	}
	return nil
}

// eksEvidence gives back the evidence that EKS manages o, or nil
// EKS creates these objects in every cluster, or with an add-on, and keeps them up to date
// exported they would carry the old cluster's values, like webhook CA bundles and endpoints, and some are rejected on apply
func eksEvidence(o *resource.Object) map[string]string {
	// checking if the managed-by label says eks, in any case, if so thats the evidence
	// invoking changedByName and checking if someone changed it since EKS created it, if so the change is exported, its defined below
	if v := o.GetLabels()[managedByLabel]; strings.EqualFold(v, "eks") {
		if changedByName(o, platform.EKS) {
			return nil
		}
		return map[string]string{managedByLabel: v}
	}
	// invoking onlyManagers to tell if every field manager that wrote it is EKS's, its defined above
	if ev := onlyManagers(o, eksManagers); ev != nil {
		return ev
	}

	gvk := o.GroupVersionKind()
	gk := gvk.Group + "/" + gvk.Kind
	name := o.GetName()
	// checking if the object is one EKS is known to create by name
	switch {
	case strings.HasPrefix(gk, "rbac.authorization.k8s.io/") && strings.HasPrefix(name, "eks:"), eksBootstrap[gk][name]:
		// invoking changedByName and checking if someone changed it since EKS created it, if so the change is exported, its defined above
		if changedByName(o, platform.EKS) {
			return nil
		}
		return map[string]string{"name": name}
	case gk == "/ConfigMap" && o.GetNamespace() == "kube-system" && name == "aws-auth" && slices.Contains(writers(o), eksJavaClient):
		// EKS writes aws-auth itself when it adds a managed node group, as its Java client, once anyone else writes its data, like a role added to mapRoles, its the user's
		// invoking awsAuthChanges to list who else wrote its data, its defined below
		if others := awsAuthChanges(o); len(others) > 0 {
			// invoking AddFinding to say what the export carries, its defined in pkg/resource/resource.go
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by EKS and its data changed since by %s, so it is exported whole to keep the change, without the node role mappings; a new EKS cluster adds its own",
				strings.Join(others, ", "))
			o.Edit = &resource.PlatformEdit{Platform: "eks", Changers: others}
			return nil
		}
		return map[string]string{"managedFields": eksJavaClient}
	case gk == "storage.k8s.io/StorageClass" && name == "gp2" && o.Object["provisioner"] == "kubernetes.io/aws-ebs":
		// EKS creates gp2 in every cluster, with the in-tree provisioner
		// invoking changedByName and checking if someone changed it since, like taking its default annotation off, if so the change is exported, its defined above
		if changedByName(o, platform.EKS) {
			return nil
		}
		return map[string]string{"name": name}
	case gk == "apiextensions.k8s.io/CustomResourceDefinition":
		_, group, _ := strings.Cut(name, ".")
		// checking if the CRD's group is one of the groups of EKS's controllers
		for _, g := range eksCRDGroups {
			// checking if its this group, if so the CRD belongs to EKS
			if group == g {
				return map[string]string{"group": group}
			}
		}
	}
	return nil
}

// awsAuthChanges gives back who wrote aws-auth's data besides EKS's Java client and the clouds' own components, a write of only labels, annotations or finalizers leaves it EKS's
// a write whose fields the snapshot doesnt keep counts as a change of its data, so a possible edit is exported, not dropped
func awsAuthChanges(o *resource.Object) []string {
	var out []string
	// going over the writes, invoking writes, its defined above, it leaves out Kubernetes' own components, status writes and finalizer writes
	for _, m := range writes(o) {
		// checking if its EKS's, the clouds' own component, metadata alone, or already listed, if so its no change, invoking IsSystemManager and onlyMetadata, theyre defined in owner.go and below
		if m.Manager == eksJavaClient || IsSystemManager(m.Manager) || onlyMetadata(m) || slices.Contains(out, m.Manager) {
			continue
		}
		out = append(out, m.Manager)
	}
	return out
}

// onlyMetadata tells if the managedFields entry m is known to own metadata and no other field, like a label or an annotation
func onlyMetadata(m *metav1.ManagedFieldsEntry) bool {
	// checking if the entry has no fields, if so what it owns isnt known
	if m.FieldsV1 == nil {
		return false
	}
	var fields map[string]json.RawMessage
	// checking if its fields can be read and are metadata alone
	if json.Unmarshal(m.FieldsV1.GetRawBytes(), &fields) != nil || len(fields) != 1 {
		return false
	}
	_, ok := fields["f:metadata"]
	return ok
}

// trackingID is a parsed Argo CD tracking id, in the format app:group/kind:namespace/name
type trackingID struct {
	// the application, as namespace/app when the id names its namespace
	app string
	// the group, kind, namespace and name of the object the id names
	group, kind, ns, name string
}

// parseTrackingID takes an Argo CD tracking id and splits it into its parts, telling if it had the expected format
func parseTrackingID(s string) (trackingID, bool) {
	app, rest, ok := strings.Cut(s, ":")
	// checking if theres an app before the first colon, if not its not a tracking id
	if !ok || app == "" {
		return trackingID{}, false
	}
	gk, nsName, ok := strings.Cut(rest, ":")
	// checking if theres a second colon between group/kind and namespace/name
	if !ok {
		return trackingID{}, false
	}
	group, kind, ok := strings.Cut(gk, "/")
	// checking if theres a kind after the group, the group itself may be empty for core objects
	if !ok || kind == "" {
		return trackingID{}, false
	}
	ns, name, ok := strings.Cut(nsName, "/")
	// checking if theres a name after the namespace, the namespace may be empty for cluster-scoped objects
	if !ok || name == "" {
		return trackingID{}, false
	}
	// invoking argoApp to write the app as namespace/app, its defined below
	return trackingID{app: argoApp(app), group: group, kind: kind, ns: ns, name: name}, true
}

// matches tells if the tracking id names o, the namespace isnt compared when either side is cluster-scoped
func (t trackingID) matches(o *resource.Object) bool {
	gvk := o.GroupVersionKind()
	// invoking matchesRef with the object's group, kind, namespace and name, its defined in owner.go
	return t.matchesRef(gvk.Group, gvk.Kind, o.GetNamespace(), o.GetName())
}

// argoApp takes an Argo CD app instance name, which writes namespace_app for an app outside argocd's namespace, and gives back namespace/app
func argoApp(s string) string {
	// checking if the name has both a namespace and an app around an underscore, if not its kept as is
	if ns, app, ok := strings.Cut(s, "_"); ok && ns != "" && app != "" {
		return ns + "/" + app
	}
	return s
}

// helmReleaseRecord tells if o is one of the records Helm keeps per release revision, and gives back the release name
// thats a Secret of type helm.sh/release.v1 with the default driver, or a ConfigMap labelled owner=helm with HELM_DRIVER=configmap
func helmReleaseRecord(o *resource.Object) (string, bool) {
	gvk := o.GroupVersionKind()
	// checking if the object is in the core group and named like a release revision, if not its no record
	if gvk.Group != "" || !strings.HasPrefix(o.GetName(), "sh.helm.release.v1.") {
		return "", false
	}
	// checking if its a release Secret or a release ConfigMap
	switch gvk.Kind {
	case "Secret":
		// checking if the Secret has the release type
		if t, _ := o.Object["type"].(string); t != "helm.sh/release.v1" {
			return "", false
		}
	case "ConfigMap":
		// checking if the ConfigMap carries Helm's owner label
		if o.GetLabels()["owner"] != "helm" {
			return "", false
		}
	default:
		return "", false
	}
	return o.GetLabels()["name"], true
}

// managerIndex holds the managers found in the collected objects, so an object whose manager was deleted can be flagged
type managerIndex struct {
	// argoApps maps each Application name to the namespaces its found in
	argoApps map[string][]string
	// flux holds group/namespace/name of each Kustomization and HelmRelease
	flux map[string]bool
	// helm holds namespace/release of each Helm release record
	helm map[string]bool

	// whether any Argo CD Application or Flux object was collected, without them a missing one cant be told, e.g. Argo CD running in a remote cluster
	argoSeen, fluxSeen bool
	// the namespaces any Secret was collected from, Helm's records are Secrets so a namespace without them cant be checked
	secretNamespaces map[string]bool
	// kappApps maps each kapp app's id to its namespace/name, from the app records
	kappApps map[string]string
	// configSyncs holds namespace/name of each RootSync and RepoSync
	configSyncs map[string]bool
	// scope is what the capture read, nil when not known, a RootSync or RepoSync is only checked where its kind was listed in a namespace that was read
	scope *snapshotv1alpha1.ReadScope
}

// newManagerIndex takes the collected objects and indexes the Argo CD Applications, Flux objects and Helm releases among them
func newManagerIndex(objs []*resource.Object) *managerIndex {
	idx := &managerIndex{
		argoApps:         map[string][]string{},
		flux:             map[string]bool{},
		helm:             map[string]bool{},
		secretNamespaces: map[string]bool{},
		kappApps:         map[string]string{},
		configSyncs:      map[string]bool{},
	}
	// noting each manager object and each namespace with Secrets
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if the object is an Argo CD Application, a Flux Kustomization or HelmRelease, or a Secret
		switch {
		case gvk.Group == argoGroup && gvk.Kind == "Application":
			idx.argoSeen = true
			idx.argoApps[o.GetName()] = append(idx.argoApps[o.GetName()], o.GetNamespace())
		case (gvk.Group == fluxKustomizeGroup && gvk.Kind == "Kustomization") || (gvk.Group == fluxHelmGroup && gvk.Kind == "HelmRelease"):
			idx.fluxSeen = true
			idx.flux[gvk.Group+"/"+o.GetNamespace()+"/"+o.GetName()] = true
		case gvk.Group == "" && gvk.Kind == "Secret":
			idx.secretNamespaces[o.GetNamespace()] = true
		case gvk.Group == configSyncGroup && (gvk.Kind == "RootSync" || gvk.Kind == "RepoSync"):
			idx.configSyncs[o.GetNamespace()+"/"+o.GetName()] = true
		}
		// invoking helmReleaseRecord and checking if the object is a release record with a name, if so the release is noted, its defined above
		if name, ok := helmReleaseRecord(o); ok && name != "" {
			idx.helm[o.GetNamespace()+"/"+name] = true
		}
		// invoking kappRecord and checking if the object is a kapp app record with an id, if so the app is noted, its defined in writer.go
		if id, app, ok := kappRecord(gvk.Group, gvk.Kind, o.GetNamespace(), o.GetName(), o.GetLabels(), o.Object["data"]); ok && id != "" {
			idx.kappApps[id] = app
		}
	}
	return idx
}

// check takes a classified object and fills in its Argo CD app's namespace when it can, and flags it when its manager isnt in the cluster
// for Config Sync the manager is also dropped, so the object doesnt name a RootSync or RepoSync that isnt there, the finding names it instead
func (idx *managerIndex) check(o *resource.Object) {
	p := o.Provenance
	missing := ""
	// checking which kind of manager claims the object, only Argo CD, Flux, Helm and Config Sync are checked
	switch p.Source {
	case snapshotv1alpha1.Source_SOURCE_ARGO_CD:
		// checking if Argo CD's Applications cant be seen or no app is named, if so the object is left as is
		if !idx.argoSeen || p.Manager == "" {
			return
		}
		// checking if the manager names its namespace, if so that Application must be in it
		// otherwise a single Application of that name gives its namespace, and several leave it out as ambiguous
		if ns, app, ok := strings.Cut(p.Manager, "/"); ok {
			// looking for the Application in the named namespace, if its there all is well
			for _, n := range idx.argoApps[app] {
				// checking if the Application is in that namespace, if so the tracking id is fine
				if n == ns {
					return
				}
			}
		} else if nss := idx.argoApps[p.Manager]; len(nss) == 1 {
			p.Manager = nss[0] + "/" + p.Manager
			return
		} else if len(nss) > 1 {
			return
		}
		missing = "Argo CD Application " + p.Manager
	case snapshotv1alpha1.Source_SOURCE_FLUX:
		// checking if Flux's objects cant be seen, if so the object is left as is
		if !idx.fluxSeen {
			return
		}
		group, kind := fluxKustomizeGroup, "Kustomization"
		// checking if the evidence is the HelmRelease label, if so its a HelmRelease to look for
		if _, ok := p.Evidence[fluxHelmName]; ok {
			group, kind = fluxHelmGroup, "HelmRelease"
		}
		// checking if the Flux object was collected, if so all is well
		if idx.flux[group+"/"+p.Manager] {
			return
		}
		missing = "Flux " + kind + " " + p.Manager
	case snapshotv1alpha1.Source_SOURCE_HELM:
		ns, _, ok := strings.Cut(p.Manager, "/")
		// checking if theres no release namespace, no Secrets were read there, or the release record was found, in each case the object is left unflagged
		if !ok || !idx.secretNamespaces[ns] || idx.helm[p.Manager] {
			return
		}
		missing = "Helm release " + p.Manager
	case snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC:
		// checking if the RootSync or RepoSync was collected, or couldnt have been, if so its left as is, configSyncRead is defined in configsync.go
		if idx.configSyncs[p.Manager] || !configSyncRead(idx.scope, p.Manager) {
			return
		}
		// invoking configSyncKind to tell a RootSync from a RepoSync by its namespace, its defined in configsync.go
		missing = "Config Sync " + configSyncKind(p.Manager) + " " + p.Manager
		// dropping the manager, so the object isnt shown as synced by a RootSync or RepoSync that isnt there, the evidence keeps the inventory it named
		p.Manager = ""
	default:
		return
	}
	// invoking AddFinding to warn that the manager is gone, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, ManagerNotFound,
		"carries the markers of %s, which is not in the cluster; it was probably deleted without deleting this object, so no tool manages it now",
		missing)
}

// markers takes an object's labels or annotations and gives back the keys named that are set, as evidence, empty values are skipped
func markers(m map[string]string, keys ...string) map[string]string {
	ev := make(map[string]string, len(keys))
	// going through the keys to keep the ones set
	for _, k := range keys {
		// checking if the key is set, if so its kept
		if v := m[k]; v != "" {
			ev[k] = v
		}
	}
	return ev
}

// join takes a namespace and a name and writes them as namespace/name, or only the name when theres no namespace
func join(ns, name string) string {
	// checking if theres no namespace, if so the name stands alone
	if ns == "" {
		return name
	}
	return ns + "/" + name
}

// customGroup tells if an API group is a custom resource group, Kubernetes' own groups have no dot, like apps and batch, or end in .k8s.io
func customGroup(group string) bool {
	return strings.Contains(group, ".") && !strings.HasSuffix(group, ".k8s.io")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
