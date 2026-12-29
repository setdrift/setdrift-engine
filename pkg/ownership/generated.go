// recognizes objects the cluster creates and keeps up to date itself, without an ownerReference to drop them by
// exported, they would make a GitOps tool fight the component that writes them, and they add noise to every namespace
// each rule names what generates the object, and Process counts them per reason
// a rule must only match objects nobody configures by hand, when an object can be either, like the default ServiceAccount, it matches only the untouched form

package ownership

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// index holds what the rules need to know about the other objects
type index struct {
	// "<namespace>/<name>" of each Service with a selector
	services map[string]bool
	// "<namespace>/<template>-<statefulset>-" for each volume claim template, the name of each claim it creates without the ordinal
	claims map[string]bool
	// the package sources Crossplane's Lock lists as another package's dependencies, like xpkg.crossplane.io/crossplane-contrib/provider-family-aws
	xpDeps []string
}

// newIndex takes the objects and builds the index the rules read, the Services with a selector, the StatefulSet claim prefixes and Crossplane's dependencies
func newIndex(objs []*resource.Object) index {
	claims := map[string]bool{}
	// invoking resource.ClaimTemplatePrefixes for the claim prefixes, its defined in pkg/resource/resource.go, only the prefixes are kept
	for prefix := range resource.ClaimTemplatePrefixes(objs) {
		claims[prefix] = true
	}
	// invoking servicesWithSelector for the Services and crossplaneDependencies for the dependencies, theyre defined below
	return index{services: servicesWithSelector(objs), claims: claims, xpDeps: crossplaneDependencies(objs)}
}

// generatedBy takes an object and the index and gives back what generates it, worded for a finding, or empty when its configuration
//
//revive:disable-next-line:cognitive-complexity one independent rule per kind, clearest as one switch
func generatedBy(o *resource.Object, idx index) string {
	// reading what the rules look at, the kind, labels, annotations, namespace and name
	gvk := o.GroupVersionKind()
	labels, ann := o.GetLabels(), o.GetAnnotations()
	ns, name := o.GetNamespace(), o.GetName()

	// checking if its one of Gatekeeper's status records, it writes one per pod for each template, constraint, mutator and config, nobody writes these by hand
	if gvk.Group == "status.gatekeeper.sh" {
		return "Gatekeeper (its per-pod status records)"
	}
	// checking the object's group and kind, each one has its own rules
	switch gvk.Group + "/" + gvk.Kind {
	case "/ConfigMap":
		// checking if its one of the ConfigMaps the cluster publishes itself
		switch {
		case name == "kube-root-ca.crt":
			return "the root CA publisher (kube-root-ca.crt ConfigMaps)"
		case ns == "kube-system" && name == "extension-apiserver-authentication":
			return "the API server (extension-apiserver-authentication)"
		case ns == "kube-system" && name == "kube-apiserver-legacy-service-account-token-tracking":
			return "the API server (legacy token tracking)"
		case ann[leaderAnnotation] != "":
			return "leader election (lock ConfigMaps)"
		case (name == "istio-ca-root-cert" || name == "istio-ca-crl") && labels["istio.io/config"] == "true":
			return "Istio (the CA ConfigMaps istiod publishes in each namespace)"
		}
	case "/Secret":
		// checking if its a bootstrap token, those come from node bootstrapping
		if t, _ := o.Object["type"].(string); t == "bootstrap.kubernetes.io/token" {
			return "node bootstrapping (bootstrap tokens)"
		}
		// checking if its a certificate a controller generates for itself when none is given, only it having written the Secret, invoking onlyWriter, its defined below
		switch {
		case name == "istio-ca-secret" && onlyWriter(o, "pilot-discovery"):
			return "Istio (istiod's self-signed CA)"
		case name == "kedaorg-certs" && onlyWriter(o, "keda"):
			return "KEDA (its operator's own certificates)"
		}
	case "/ServiceAccount":
		// checking if its a default ServiceAccount nobody changed, invoking untouchedDefaultServiceAccount, its defined below
		if name == "default" && untouchedDefaultServiceAccount(o) {
			return "the service account controller (default ServiceAccounts)"
		}
		// invoking controllerServiceAccount and checking if its one of kube-controller-manager's own, its defined below
		if controllerServiceAccount(o) {
			return "kube-controller-manager (its controllers' ServiceAccounts)"
		}
	case "/Service":
		// checking if its the kubernetes Service the API server keeps
		if ns == "default" && name == "kubernetes" {
			return "the API server (the kubernetes Service)"
		}
		// invoking prometheusOperated to check if its one of the governing Services the Prometheus Operator creates for its StatefulSets, its defined below
		if prometheusOperated(name, labels) {
			return "the Prometheus Operator (the governing Services of its StatefulSets)"
		}
		// invoking operatorKubelet to check if its the kubelet Service the Prometheus Operator keeps, its defined below
		if operatorKubelet(labels) {
			return "the Prometheus Operator (the kubelet Service it keeps for scraping)"
		}
	case "/Endpoints":
		// checking if its the kubelet Service's, the Prometheus Operator writes those itself, the Service has no selector
		if operatorKubelet(labels) {
			return "the Prometheus Operator (the kubelet Service it keeps for scraping)"
		}
		// the endpoints controller writes these for every Service with a selector, and the API server for the kubernetes Service
		// Endpoints for a Service without a selector are configuration
		// checking if its the kubernetes Service's or a selector Service's
		if (ns == "default" && name == "kubernetes") || idx.services[ns+"/"+name] {
			return "the endpoints controller (Endpoints of Services with a selector)"
		}
	case "discovery.k8s.io/EndpointSlice":
		// the slices Kubernetes controllers manage carry a managed-by label ending in .k8s.io
		// those from a Service have an owner reference too, but mirrored ones from selectorless Endpoints and the kubernetes Service's dont
		// checking if the managed-by label ends in .k8s.io
		if strings.HasSuffix(labels["endpointslice.kubernetes.io/managed-by"], ".k8s.io") {
			return "the EndpointSlice controllers"
		}
		// checking if its the kubernetes Service's slice
		if ns == "default" && name == "kubernetes" {
			return "the API server (the kubernetes Service's EndpointSlice)"
		}
		// checking if its the kubelet Service's slice, which the Prometheus Operator writes itself
		if operatorKubelet(labels) {
			return "the Prometheus Operator (the kubelet Service it keeps for scraping)"
		}
	case "networking.k8s.io/ServiceCIDR":
		// checking if its the default ServiceCIDR the API server creates
		if name == "kubernetes" {
			return "the API server (the default ServiceCIDR)"
		}
	case "certificates.k8s.io/ClusterTrustBundle":
		// checking if its the bundle of the API server's serving CA
		if strings.HasPrefix(name, "kubernetes.io:kube-apiserver-serving:") {
			return "kube-controller-manager (the API server's serving CA bundle)"
		}
	case "scheduling.k8s.io/PriorityClass":
		// checking if its one of the two built-in PriorityClasses
		if name == "system-cluster-critical" || name == "system-node-critical" {
			return "the API server (built-in PriorityClasses)"
		}
	case "rbac.authorization.k8s.io/ClusterRole", "rbac.authorization.k8s.io/ClusterRoleBinding",
		"rbac.authorization.k8s.io/Role", "rbac.authorization.k8s.io/RoleBinding":
		// checking if its one of the default RBAC objects, the API server labels those
		if labels["kubernetes.io/bootstrapping"] == "rbac-defaults" {
			return "the API server (default RBAC)"
		}
	case "apiregistration.k8s.io/APIService":
		// checking if the aggregator manages it, either way it labels them
		if v := labels["kube-aggregator.kubernetes.io/automanaged"]; v == "true" || v == "onstart" {
			return "the API server (built-in APIServices)"
		}
	case "flowcontrol.apiserver.k8s.io/FlowSchema", "flowcontrol.apiserver.k8s.io/PriorityLevelConfiguration":
		// checking if the API server still keeps it up to date, "false" means someone took the object over from the API server
		if ann["apf.kubernetes.io/autoupdate-spec"] == "true" {
			return "the API server (default API priority and fairness)"
		}
	case "cilium.io/CiliumEndpoint", "cilium.io/CiliumEndpointSlice", "cilium.io/CiliumIdentity", "cilium.io/CiliumNode":
		// Cilium's agent and operator record each pod's endpoint, each security identity and each node, nobody writes these by hand
		return "Cilium (the endpoints, identities and nodes it records)"
	case "crd.projectcalico.org/IPAMBlock", "crd.projectcalico.org/BlockAffinity", "crd.projectcalico.org/IPAMHandle":
		// Calico's IPAM writes a block per node's address range, its claim on the block and a handle per pod address as pods come and go, nobody writes these by hand
		return "Calico (the IPAM blocks, affinities and handles it records)"
	case "gateway.networking.k8s.io/GatewayClass":
		// checking if only istiod wrote it, if so its one of the GatewayClasses istiod creates for itself, like istio and istio-remote
		if onlyWriter(o, "pilot-discovery") {
			return "Istio (the GatewayClasses istiod creates)"
		}
	case "pkg.crossplane.io/Lock":
		// Crossplane's package manager keeps its state in one Lock, which it creates at start and rewrites as packages resolve, nobody writes it by hand
		return "Crossplane (its package manager's Lock)"
	case "pkg.crossplane.io/DeploymentRuntimeConfig":
		// checking if its the default one Crossplane creates at start and nobody changed, invoking onlyWriter, its defined below
		if name == "default" && onlyWriter(o, crossplaneManager) {
			return "Crossplane (its default DeploymentRuntimeConfig)"
		}
	case "apiextensions.crossplane.io/ManagedResourceActivationPolicy":
		// checking if its the default one Crossplane's init creates from the chart's defaultActivations and nobody changed, invoking onlyWriter and activateOnly, theyre defined below
		// init never updates it, so the chart's values are the configuration, and restoring an old copy could activate MRDs the new cluster leaves off, which can't be undone
		if name == "default" && onlyWriter(o, crossplaneManager) && activateOnly(o) {
			return "Crossplane (its default ManagedResourceActivationPolicy)"
		}
	case "eraser.sh/ImageJob":
		// Eraser, the image cleaner AKS runs too, creates one ImageJob for each cleanup run
		return "Eraser (its image cleanup jobs)"
	case "elbv2.k8s.aws/TargetGroupBinding":
		// checking if the AWS Load Balancer Controller made it for an Ingress, Service or Gateway, it labels those with the stack, one you create yourself has no such label
		for _, prefix := range lbcStackLabels {
			// checking if either stack label is there, stack-name for one object, stack for an IngressGroup
			if labels[prefix+"/stack-name"] != "" || labels[prefix+"/stack"] != "" {
				return "the AWS Load Balancer Controller (TargetGroupBindings of its Ingresses, Services and Gateways)"
			}
		}
	case "/PersistentVolume":
		// checking if it was dynamically provisioned, if so the PersistentVolumeClaim, which is exported, provisions a new one
		if ann["pv.kubernetes.io/provisioned-by"] != "" {
			return "dynamic provisioning (PersistentVolumes created for a claim)"
		}
	case "/PersistentVolumeClaim":
		// a claim named <template>-<statefulset>-<ordinal> was created from a volume claim template, which the StatefulSet exports
		// with the default Retain policy the claims have no ownerReference, and a new cluster's StatefulSet creates them with new volumes
		// checking if the name ends in an ordinal and the rest matches a claim template, invoking isOrdinal, its defined below
		if i := strings.LastIndex(name, "-"); i > 0 && isOrdinal(name[i+1:]) && idx.claims[ns+"/"+name[:i+1]] {
			return "StatefulSets (claims from volumeClaimTemplates)"
		}
	}
	return ""
}

// leaderAnnotation is the annotation client-go's leader election writes on a ConfigMap lock, holding who leads
const leaderAnnotation = "control-plane.alpha.kubernetes.io/leader"

// crossplaneManager is the field manager Crossplane's core writes with, the one that creates its defaults and installs dependencies
const crossplaneManager = "crossplane"

// lbcStackLabels start the labels the AWS Load Balancer Controller puts on the TargetGroupBindings it creates, naming the Ingress group, Service or Gateway
var lbcStackLabels = []string{"ingress.k8s.aws", "service.k8s.aws", "gateway.k8s.aws.alb", "gateway.k8s.aws.nlb"}

// operatedServices are the governing Services the Prometheus Operator creates for the StatefulSets of its Prometheus, Alertmanager and ThanosRuler objects, by name, with the label it puts on each
// a Prometheus object can name its own governing Service, which is then the user's, so only the operator's default names match
var operatedServices = map[string]string{
	"prometheus-operated":   "operated-prometheus",
	"alertmanager-operated": "operated-alertmanager",
	"thanos-ruler-operated": "operated-thanos-ruler",
}

// prometheusOperated takes a Service's name and labels and tells if its one of the Prometheus Operator's governing Services, its default name with its label set to true
func prometheusOperated(name string, labels map[string]string) bool {
	label, ok := operatedServices[name]
	return ok && labels[label] == "true"
}

// operatorKubelet takes an object's labels and tells if the Prometheus Operator's kubelet controller wrote it, the Service it keeps with --kubelet-service, its Endpoints and EndpointSlices
// the operator labels each of them as its own and as the kubelet's
func operatorKubelet(labels map[string]string) bool {
	return labels["app.kubernetes.io/managed-by"] == "prometheus-operator" && labels["app.kubernetes.io/name"] == "kubelet" && labels["k8s-app"] == "kubelet"
}

// onlyWriter takes an object and a field manager and tells if that manager wrote it and no one else did, leaving out status writes
// a manifest read from a file has no managedFields, so it never matches
func onlyWriter(o *resource.Object, manager string) bool {
	n := 0
	// going over who wrote the object
	for _, m := range o.GetManagedFields() {
		// checking if its a status write or, invoking kube.OwnsNothing, an entry that owns nothing, if so it doesnt count, its defined in internal/kube/kube.go
		if m.Subresource == "status" || kube.OwnsNothing(m, o) {
			continue
		}
		// checking if someone else wrote it
		if m.Manager != manager {
			return false
		}
		n++
	}
	return n > 0
}

// untouchedDefaultServiceAccount takes a ServiceAccount and tells if it is as the controller created it
// pull secrets, an IRSA role annotation or automountServiceAccountToken make it configuration
// its content is the only sound signal that someone changed it, since the service account controller creates it with no managedFields entry,
// and the API server adds none for a later Update or Patch to an object that has none, so kubectl annotate, label, edit, patch, replace and
// a client-side kubectl apply leave no field manager, only a server-side apply does (kind v1.35.1 and v1.37.0, 2026-12-26)
// so a change to it is kept as the user's, but nothing names who wrote it, a client-side apply's last-applied-configuration annotation
// says only that kubectl apply sent it, and resourceVersion is opaque, so neither stands in for a field manager
func untouchedDefaultServiceAccount(o *resource.Object) bool {
	// checking if it has any labels or annotations, if so someone configured it
	if len(o.GetLabels()) > 0 || len(o.GetAnnotations()) > 0 {
		return false
	}
	// going over the fields a person would set
	for _, f := range []string{"imagePullSecrets", "secrets", "automountServiceAccountToken"} {
		// checking if the field is there, if so its configuration
		if _, ok := o.Object[f]; ok {
			return false
		}
	}
	return true
}

// controllerServiceAccount takes a ServiceAccount and tells if its one of the ServiceAccounts kube-controller-manager, or a cloud controller manager, creates in kube-system, one per controller, when it runs with --use-service-account-credentials
// theyre created with no managed fields, which no client writing through the API can do
// the name check keeps manifests read from files, which usually lack managedFields, from matching every ServiceAccount in kube-system
func controllerServiceAccount(o *resource.Object) bool {
	// checking if its outside kube-system, has managed fields, or was changed, invoking untouchedDefaultServiceAccount, its defined above
	if o.GetNamespace() != "kube-system" || len(o.GetManagedFields()) > 0 || !untouchedDefaultServiceAccount(o) {
		return false
	}
	name := o.GetName()
	// going over the name endings the controllers' ServiceAccounts have
	for _, suffix := range []string{"-controller", "-publisher", "cleaner", "-collector", "-binder", "-autoscaler", "-cloud-provider"} {
		// checking if the name ends that way
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// servicesWithSelector takes the objects and gives back "<namespace>/<name>" of every Service that has a selector, whose Endpoints the endpoints controller writes
func servicesWithSelector(objs []*resource.Object) map[string]bool {
	out := map[string]bool{}
	// going over each object looking for Services
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its a core Service, if not its skipped
		if gvk.Group != "" || gvk.Kind != "Service" {
			continue
		}
		// checking if the Service has a non-empty selector
		if sel, _, _ := unstructured.NestedMap(o.Object, "spec", "selector"); len(sel) > 0 {
			out[o.GetNamespace()+"/"+o.GetName()] = true
		}
	}
	return out
}

// crossplaneDependencies takes the objects and gives back the package sources Crossplane's Lock lists as dependencies of the packages it holds
func crossplaneDependencies(objs []*resource.Object) []string {
	var out []string
	// going over each object looking for Crossplane's Lock
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its the Lock, if not its skipped
		if gvk.Group != "pkg.crossplane.io" || gvk.Kind != "Lock" {
			continue
		}
		pkgs, _, _ := unstructured.NestedSlice(o.Object, "packages")
		// going over each package and its dependencies, keeping each dependency's source
		for _, p := range pkgs {
			pm, _ := p.(map[string]any)
			deps, _, _ := unstructured.NestedSlice(pm, "dependencies")
			for _, d := range deps {
				dm, _ := d.(map[string]any)
				// checking if it names a package, if so its kept
				if src, _ := dm["package"].(string); src != "" {
					out = append(out, src)
				}
			}
		}
	}
	return out
}

// isDependency takes a Crossplane package and the Lock's dependency sources and tells if its spec.package is one of them, with its tag or digest left off
// a dependency can leave out the registry, which Crossplane adds as it installs the package, so a source matches the end of the package too
func isDependency(o *resource.Object, deps []string) bool {
	ref, _, _ := unstructured.NestedString(o.Object, "spec", "package")
	// taking off the digest, then a tag, the part after the last colon past the last slash, a registry's port comes before a slash
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	// going over the dependencies, checking if one is the package's source
	for _, d := range deps {
		if ref != "" && (ref == d || strings.HasSuffix(ref, "/"+d)) {
			return true
		}
	}
	return false
}

// crossplaneDependency takes a Crossplane package and the index and tells if Crossplane installed it as another package's dependency
// thats when only Crossplane wrote it and the Lock lists its source as a dependency, the crossplane CLI's xpkg install writes as crossplane too, so the manager alone isnt enough
// its exported with the rest, since a missing dependency gets the newest version its constraint allows, but its Crossplane's, not applied by hand
func crossplaneDependency(o *resource.Object, idx index) bool {
	gvk := o.GroupVersionKind()
	// checking if its a package kind, if not its no dependency
	if gvk.Group != "pkg.crossplane.io" || (gvk.Kind != "Provider" && gvk.Kind != "Configuration" && gvk.Kind != "Function") {
		return false
	}
	// invoking onlyWriter, isDependency and resolverWrites, theyre defined above and below
	return onlyWriter(o, crossplaneManager) && isDependency(o, idx.xpDeps) && resolverWrites(o)
}

// resolverWrites tells if every non-status crossplane entry of a package owns no spec field but spec.package, as the resolver's NewPackage writes it
// the crossplane CLI's xpkg install writes as crossplane with the same default name, but its entry also owns spec.revisionActivationPolicy and spec.revisionHistoryLimit
// an entry that records no fields or can't be read isnt known to be the resolver's
func resolverWrites(o *resource.Object) bool {
	// going over who wrote the object
	for _, e := range o.GetManagedFields() {
		// checking if its a status write or someone else's, if so it doesnt count, onlyWriter checks the others
		if e.Subresource == "status" || e.Manager != crossplaneManager {
			continue
		}
		// invoking kube.FieldSet to read the fields it owns, its defined in internal/kube/kube.go
		set, err := kube.FieldSet(e)
		if err != nil || set == nil {
			return false
		}
		ok := true
		// going over the fields it owns, checking if one under spec is anything but spec.package
		set.Leaves().Iterate(func(p fieldpath.Path) {
			if len(p) > 0 && p[0].FieldName != nil && *p[0].FieldName == "spec" &&
				(len(p) != 2 || p[1].FieldName == nil || *p[1].FieldName != "package") {
				ok = false
			}
		})
		if !ok {
			return false
		}
	}
	return true
}

// activateOnly tells if every non-status crossplane entry of a ManagedResourceActivationPolicy owns spec.activate and nothing else, as Crossplane's init creates the default one
// an entry that records no fields or can't be read isnt known to be init's
func activateOnly(o *resource.Object) bool {
	// going over who wrote the object
	for _, e := range o.GetManagedFields() {
		// checking if its a status write or someone else's, if so it doesnt count, onlyWriter checks the others
		if e.Subresource == "status" || e.Manager != crossplaneManager {
			continue
		}
		// invoking kube.FieldSet to read the fields it owns, its defined in internal/kube/kube.go
		set, err := kube.FieldSet(e)
		if err != nil || set == nil {
			return false
		}
		ok := true
		// going over the fields it owns, checking if one is anything but spec.activate
		set.Leaves().Iterate(func(p fieldpath.Path) {
			if len(p) != 2 || p[0].FieldName == nil || *p[0].FieldName != "spec" || p[1].FieldName == nil || *p[1].FieldName != "activate" {
				ok = false
			}
		})
		if !ok {
			return false
		}
	}
	return true
}

// isOrdinal takes a string and tells if its a StatefulSet ordinal, one or more digits only
func isOrdinal(s string) bool {
	// checking if its empty, an empty string isnt an ordinal
	if s == "" {
		return false
	}
	// going over each character
	for _, r := range s {
		// checking if its not a digit
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
