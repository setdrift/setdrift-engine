// tests pairing what two clusters on different clouds name each their own way, storage classes by tier, ingress and load balancer classes by the feature table, and each cloud's load balancer annotations

package diff

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// claim gives back the shop/data claim naming the class given, none when its empty
func claim(class string) *snapshotv1alpha1.Resource {
	spec := `{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"10Gi"}}}`
	if class != "" {
		spec = `{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"10Gi"}},"storageClassName":"` + class + `"}`
	}
	return res("v1", "PersistentVolumeClaim", "shop", "data", `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"data","namespace":"shop"},"spec":`+spec+`}`, unmanaged, "")
}

// statefulSet gives back the shop/db StatefulSet whose claim template names the class given
func statefulSet(class string) *snapshotv1alpha1.Resource {
	return res("apps/v1", "StatefulSet", "shop", "db", `{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"db","namespace":"shop"},"spec":{"serviceName":"db","volumeClaimTemplates":[{"metadata":{"name":"data"},"spec":{"accessModes":["ReadWriteOnce"],"storageClassName":"`+class+`"}}]}}`, unmanaged, "")
}

// storageClass gives back a StorageClass the platform made, of the provisioner and type given
func storageClass(name, prov, param, value string) *snapshotv1alpha1.Resource {
	return res("storage.k8s.io/v1", "StorageClass", "", name, `{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"name":"`+name+`"},"provisioner":"`+prov+`","parameters":{"`+param+`":"`+value+`"}}`, snapshotv1alpha1.Source_SOURCE_PLATFORM, "")
}

// ingress gives back the shop/web Ingress with the metadata and spec fields given, each a JSON fragment, empty for none
func ingress(annotations, class string) *snapshotv1alpha1.Resource {
	meta := `"name":"web","namespace":"shop"`
	if annotations != "" {
		meta = `"annotations":` + annotations + `,` + meta
	}
	spec := `"rules":[{"http":{"paths":[{"path":"/","pathType":"Prefix","backend":{"service":{"name":"web","port":{"number":80}}}}]}}]`
	if class != "" {
		spec = `"ingressClassName":"` + class + `",` + spec
	}
	return res("networking.k8s.io/v1", "Ingress", "shop", "web", `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{`+meta+`},"spec":{`+spec+`}}`, unmanaged, "")
}

// service gives back the shop/web load balancer Service with the annotations and class given, empty for none
func service(annotations, class string) *snapshotv1alpha1.Resource {
	meta := `"name":"web","namespace":"shop"`
	if annotations != "" {
		meta = `"annotations":` + annotations + `,` + meta
	}
	spec := `"type":"LoadBalancer","ports":[{"port":80}]`
	if class != "" {
		spec = `"loadBalancerClass":"` + class + `",` + spec
	}
	return res("v1", "Service", "shop", "web", `{"apiVersion":"v1","kind":"Service","metadata":{`+meta+`},"spec":{`+spec+`}}`, unmanaged, "")
}

// hasReason tells if the change has a reason starting with the prefix
func hasReason(c Change, prefix string) bool {
	return slices.ContainsFunc(c.Reasons, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// check that a claim whose class is each cloud's class of the same tier pairs, either way round, built in or read from the snapshot
func TestStorageClassPaired(t *testing.T) {
	m := featureMap(t)
	for _, tc := range []struct{ da, ca, db, cb, want string }{
		{"eks", "gp3", "gke", "standard-rwo", StoragePaired + ", both general-ssd: gp3 in eks-prod, standard-rwo in gke-prod"},
		{"gke", "standard-rwo", "eks", "gp2", StoragePaired + ", both general-ssd: standard-rwo in gke-prod, gp2 in eks-prod"},
		{"eks", "gp3", "aks", "managed-csi", StoragePaired + ", both general-ssd: gp3 in eks-prod, managed-csi in aks-prod"},
		{"aks", "default", "eks", "gp2", StoragePaired + ", both general-ssd: default in aks-prod, gp2 in eks-prod"},
		// Premium SSD (v1) sets its performance by size, so the map reads it as general SSD, like gp3
		{"aks", "managed-csi-premium", "gke", "standard-rwo", StoragePaired + ", both general-ssd: managed-csi-premium in aks-prod, standard-rwo in gke-prod"},
	} {
		r := mustCompare(t, identitySnap(tc.da+"-prod", tc.da, claim(tc.ca)), identitySnap(tc.db+"-prod", tc.db, claim(tc.cb)), Options{Capability: m})
		c := changeOf(t, r, "PersistentVolumeClaim", "data")
		if !c.EnvOnly() || !r.Same() || !slices.Contains(c.Reasons, tc.want) {
			t.Errorf("%s vs %s: fields %+v, reasons %q, want %q", tc.ca, tc.cb, c.Fields, c.Reasons, tc.want)
		}
	}
	// a StatefulSet's claim template naming the cluster's own io2 class pairs with GKE's premium-rwo, the EKS class read from the snapshot
	a := identitySnap("eks-prod", "eks", statefulSet("fast"), storageClass("fast", "ebs.csi.aws.com", "type", "io2"))
	b := identitySnap("gke-prod", "gke", statefulSet("premium-rwo"))
	for _, pair := range [][2]*snapshotv1alpha1.Snapshot{{a, b}, {b, a}} {
		r := mustCompare(t, pair[0], pair[1], Options{Capability: m})
		c := changeOf(t, r, "StatefulSet", "db")
		if !c.EnvOnly() || !r.Same() || !hasReason(c, StoragePaired+", both premium-ssd: ") {
			t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
		}
	}
}

// check that a claim whose classes are different tiers still counts, naming both, either way round
func TestStorageClassTierDiffers(t *testing.T) {
	m := featureMap(t)
	r := mustCompare(t, identitySnap("eks-prod", "eks", claim("gp3")), identitySnap("gke-prod", "gke", claim("premium-rwo")), Options{Capability: m})
	c := changeOf(t, r, "PersistentVolumeClaim", "data")
	want := "storage tier differs: gp3 is general-ssd in eks-prod, premium-rwo is premium-ssd in gke-prod"
	if c.EnvOnly() || r.Same() || !slices.Contains(c.Reasons, want) {
		t.Errorf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	r = mustCompare(t, identitySnap("gke-prod", "gke", claim("premium-rwo")), identitySnap("aks-prod", "aks", claim("managed-csi-premium")), Options{Capability: m})
	c = changeOf(t, r, "PersistentVolumeClaim", "data")
	if c.EnvOnly() || !slices.Contains(c.Reasons, "storage tier differs: premium-rwo is premium-ssd in gke-prod, managed-csi-premium is general-ssd in aks-prod") {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// a class neither side has nor knows, like kind's standard named from EKS, says nothing and counts
	r = mustCompare(t, identitySnap("eks-prod", "eks", claim("gp3")), identitySnap("aks-prod", "aks", claim("standard")), Options{Capability: m})
	if c := changeOf(t, r, "PersistentVolumeClaim", "data"); c.EnvOnly() || len(c.Reasons) != 0 {
		t.Errorf("unknown: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that a claim's bound volumes, each from its own cloud's driver, are set apart when the classes pair, and that claims naming no class pair by each cluster's default
func TestStorageVolumesPaired(t *testing.T) {
	m := featureMap(t)
	vol := func(s *snapshotv1alpha1.Snapshot, class, driver string) *snapshotv1alpha1.Snapshot {
		s.Inventory.Volumes = []*snapshotv1alpha1.Volume{{Namespace: "shop", Claim: "data", StorageClass: class, Driver: driver, Capacity: "10Gi"}}
		return s
	}
	a := vol(identitySnap("eks-prod", "eks", claim("")), "gp3", "ebs.csi.aws.com")
	a.Resources = append(a.Resources, storageClass("gp3", "ebs.csi.aws.com", "type", "gp3"))
	b := vol(identitySnap("gke-prod", "gke", claim("")), "standard-rwo", "pd.csi.storage.gke.io")
	r := mustCompare(t, a, b, Options{Capability: m})
	c := changeOf(t, r, "PersistentVolumeClaim", "data")
	if !c.EnvOnly() || len(c.EnvFields) != 2 || !slices.Contains(c.Reasons, StoragePaired+", both general-ssd: gp3 in eks-prod, standard-rwo in gke-prod") {
		t.Fatalf("fields %+v, env %+v, reasons %q", c.Fields, c.EnvFields, c.Reasons)
	}
	// a different tier, the volume's class and driver count
	b = vol(identitySnap("gke-prod", "gke", claim("")), "premium-rwo", "pd.csi.storage.gke.io")
	c = changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "PersistentVolumeClaim", "data")
	if len(c.Fields) != 2 || len(c.EnvFields) != 0 {
		t.Errorf("fields %+v, env %+v", c.Fields, c.EnvFields)
	}
}

// check that nothing pairs on one cloud, without the capability map, or through a translation
func TestCloudPairsNotPaired(t *testing.T) {
	m := featureMap(t)
	for _, tc := range []struct {
		name string
		db   string
		opts Options
	}{{"one cloud", "eks", Options{Capability: m}}, {"no map", "gke", Options{}}, {"translated", "gke", Options{Capability: m, Translated: true}}} {
		cb := map[string]string{"eks": "gp2", "gke": "standard-rwo"}[tc.db]
		r := mustCompare(t, identitySnap("eks-prod", "eks", claim("gp3"), service(`{"service.beta.kubernetes.io/aws-load-balancer-type":"external"}`, "")),
			identitySnap("other", tc.db, claim(cb), service("", "")), tc.opts)
		for _, kind := range []string{"PersistentVolumeClaim", "Service"} {
			k := map[string]string{"PersistentVolumeClaim": "data", "Service": "web"}[kind]
			if c := changeOf(t, r, kind, k); c.EnvOnly() || len(c.Reasons) != 0 {
				t.Errorf("%s: %s fields %+v, reasons %q", tc.name, kind, c.Fields, c.Reasons)
			}
		}
	}
}

// check that an Ingress whose classes are served by counterpart controllers pairs, either way round, with each cloud's own annotations set apart
func TestIngressClassPaired(t *testing.T) {
	m := featureMap(t)
	// read across the whole cluster, so it holds no IngressClass for certain and alb loads no params
	eks := wholeCluster(identitySnap("eks-prod", "eks", ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing","alb.ingress.kubernetes.io/target-type":"ip"}`, "alb")))
	gke := gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, "")))
	r := mustCompare(t, eks, gke, Options{Capability: m})
	c := changeOf(t, r, "Ingress", "web")
	for _, want := range []string{IngressClassPaired + ", counterparts: alb (the AWS Load Balancer Controller) in eks-prod, gce (GKE Ingress) in gke-prod",
		LoadBalancerSettings + ": alb.ingress.kubernetes.io/scheme, alb.ingress.kubernetes.io/target-type in eks-prod"} {
		if !c.EnvOnly() || !r.Same() || !slices.Contains(c.Reasons, want) {
			t.Errorf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
		}
	}
	// the other way round
	c = changeOf(t, mustCompare(t, gke, eks, Options{Capability: m}), "Ingress", "web")
	if !c.EnvOnly() || !slices.Contains(c.Reasons, IngressClassPaired+", counterparts: gce (GKE Ingress) in gke-prod, alb (the AWS Load Balancer Controller) in eks-prod") {
		t.Errorf("reversed: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// AKS's application routing names the AWS controller back as its counterpart
	aks := identitySnap("aks-prod", "aks", ingress("", "webapprouting.kubernetes.azure.com"))
	c = changeOf(t, mustCompare(t, aks, eks, Options{Capability: m}), "Ingress", "web")
	if !hasReason(c, IngressClassPaired+", counterparts: webapprouting.kubernetes.azure.com (AKS's application routing add-on) in aks-prod") {
		t.Errorf("aks: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// its exposure is its NginxIngressController's, which an Ingress alone doesn't show, so its unknown, never taken as public
	// https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration#control-the-default-nginx-ingress-controller-configuration read 2026-12-29
	if c.EnvOnly() || !hasReason(c, "load balancer exposure differs: unknown in aks-prod") {
		t.Errorf("aks exposure: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that classes whose controllers arent counterparts count, naming both, and a class no row serves counts without a reason
func TestIngressClassNotPaired(t *testing.T) {
	m := featureMap(t)
	// taking the pairing of GKE Ingress and Application Gateway for Containers out of the table
	gi, agc := m.Feature("gke-ingress"), m.Feature("application-gateway-for-containers")
	e := gi.On["aks"]
	e.Features = nil
	gi.On["aks"] = e
	e = agc.On["gke"]
	e.Features = nil
	agc.On["gke"] = e
	r := mustCompare(t, gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))), identitySnap("aks-prod", "aks", ingress("", "azure-alb-external")), Options{Capability: m})
	c := changeOf(t, r, "Ingress", "web")
	want := "ingress classes aren't counterparts: gce (GKE Ingress) in gke-prod, azure-alb-external (Application Gateway for Containers) in aks-prod"
	if c.EnvOnly() || r.Same() || !slices.Contains(c.Reasons, want) {
		t.Errorf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// a self-managed class, the same name on both sides, is no difference, and another name no row serves counts
	r = mustCompare(t, identitySnap("eks-prod", "eks", ingress("", "alb")), identitySnap("gke-prod", "gke", ingress("", "nginx")), Options{Capability: featureMap(t)})
	if c := changeOf(t, r, "Ingress", "web"); c.EnvOnly() || len(c.Reasons) != 0 {
		t.Errorf("nginx: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that an internal Ingress on one cloud and a public one on the other counts, though its class and annotations pair
func TestIngressExposureDiffers(t *testing.T) {
	m := featureMap(t)
	// the AWS controller's Ingress without a scheme is internal, GKE's gce class is public
	r := mustCompare(t, wholeCluster(identitySnap("eks-prod", "eks", ingress("", "alb"))), gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))), Options{Capability: m})
	c := changeOf(t, r, "Ingress", "web")
	want := "load balancer exposure differs: internal in eks-prod (no scheme set, the AWS Load Balancer Controller's default (its --default-load-balancer-scheme flag isn't in an export, taken as internal)), external in gke-prod (class gce)"
	if c.EnvOnly() || r.Same() || len(c.Fields) != 1 || c.Fields[0].Path != "(load balancer) exposure" || !slices.Contains(c.Reasons, want) {
		t.Errorf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
}

// check that diff reads an EKS Ingress's scheme from its IngressClassParams when the snapshot holds them, so an internet-facing annotation the params override doesn't hide an internal Ingress becoming public
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L151
func TestIngressParamsSchemeDiffers(t *testing.T) {
	m := featureMap(t)
	cls := res("networking.k8s.io/v1", "IngressClass", "", "alb", `{"apiVersion":"networking.k8s.io/v1","kind":"IngressClass","metadata":{"name":"alb"},"spec":{"controller":"ingress.k8s.aws/alb","parameters":{"apiGroup":"elbv2.k8s.aws","kind":"IngressClassParams","name":"internal"}}}`, unmanaged, "")
	params := res("elbv2.k8s.aws/v1beta1", "IngressClassParams", "", "internal", `{"apiVersion":"elbv2.k8s.aws/v1beta1","kind":"IngressClassParams","metadata":{"name":"internal"},"spec":{"scheme":"internal"}}`, unmanaged, "")
	eks := identitySnap("eks-prod", "eks", cls, params, ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb"))
	gke := gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, "")))
	c := changeOf(t, mustCompare(t, eks, gke, Options{Capability: m}), "Ingress", "web")
	if c.EnvOnly() || !hasReason(c, "load balancer exposure differs: internal in eks-prod (IngressClassParams internal scheme: internal)") {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// the IngressClass names params the snapshot doesn't hold, so the exposure can't be read
	eks = identitySnap("eks-prod", "eks", cls, ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb"))
	c = changeOf(t, mustCompare(t, eks, gke, Options{Capability: m}), "Ingress", "web")
	if c.EnvOnly() || !hasReason(c, "load balancer exposure differs: unknown in eks-prod") {
		t.Errorf("params not in the snapshot: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that a Service's load balancer class pairs when a row of each side serves it and theyre counterparts, and counts when the other side's class has no row
func TestLoadBalancerClass(t *testing.T) {
	m := featureMap(t)
	a := identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-scheme":"internet-facing"}`, "service.k8s.aws/nlb"))
	b := identitySnap("gke-prod", "gke", service("", "networking.gke.io/l4-regional-external"))
	// GKE's L4 load balancing serves the class, a counterpart of the AWS controller, so it pairs either way round
	for _, pair := range [][2]*snapshotv1alpha1.Snapshot{{a, b}, {b, a}} {
		r := mustCompare(t, pair[0], pair[1], Options{Capability: m})
		c := changeOf(t, r, "Service", "web")
		if !c.EnvOnly() || !r.Same() || !hasReason(c, LoadBalancerClassPaired+", counterparts: ") {
			t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
		}
	}
	want := LoadBalancerClassPaired + ", counterparts: service.k8s.aws/nlb (the AWS Load Balancer Controller) in eks-prod, networking.gke.io/l4-regional-external (GKE's L4 load balancing for Services) in gke-prod"
	if c := changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "Service", "web"); !slices.Contains(c.Reasons, want) {
		t.Errorf("reasons %q, want %q", c.Reasons, want)
	}
	// Auto Mode's internal class pairs with GKE's internal one, both internal
	a = identitySnap("eks-prod", "eks", service("", "eks.amazonaws.com/nlb"))
	b = identitySnap("gke-prod", "gke", service("", "networking.gke.io/l4-regional-internal"))
	if r := mustCompare(t, a, b, Options{Capability: m}); !r.Same() || !hasReason(changeOf(t, r, "Service", "web"), LoadBalancerClassPaired+", counterparts: ") {
		t.Errorf("auto mode: %+v", r.Changed)
	}
	// the cloud controller manager's legacy internal class pairs too, GKE's L4 load balancing serves it
	b = identitySnap("gke-prod", "gke", service("", "networking.gke.io/l4-regional-internal-legacy"))
	if r := mustCompare(t, a, b, Options{Capability: m}); !r.Same() || !hasReason(changeOf(t, r, "Service", "web"), LoadBalancerClassPaired+", counterparts: ") {
		t.Errorf("legacy internal: %+v", r.Changed)
	}
	// a class the table has no row for counts
	b = identitySnap("gke-prod", "gke", service("", "acme.example.com/shop-lb"))
	c := changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "Service", "web")
	if c.EnvOnly() || !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Path == "spec.loadBalancerClass" }) {
		t.Errorf("no row: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that each cloud's own load balancer annotations, unset on the other side, are set apart with their keys named, either way round
func TestLoadBalancerSettings(t *testing.T) {
	m := featureMap(t)
	// the legacy cloud provider's nlb type, internet-facing like GKE's default, external would hand it to the Load Balancer Controller and read internal
	eks := identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-nlb-target-type":"ip","service.beta.kubernetes.io/aws-load-balancer-type":"nlb"}`, ""))
	gke := identitySnap("gke-prod", "gke", service(`{"cloud.google.com/l4-rbs":"enabled"}`, ""))
	r := mustCompare(t, eks, gke, Options{Capability: m})
	c := changeOf(t, r, "Service", "web")
	want := LoadBalancerSettings + ": service.beta.kubernetes.io/aws-load-balancer-nlb-target-type, service.beta.kubernetes.io/aws-load-balancer-type in eks-prod; cloud.google.com/l4-rbs in gke-prod"
	if !c.EnvOnly() || !r.Same() || len(c.EnvFields) != 3 || !slices.Contains(c.Reasons, want) {
		t.Errorf("fields %+v, env %+v, reasons %q, want %q", c.Fields, c.EnvFields, c.Reasons, want)
	}
	// the other way round, against AKS with no annotations at all, so the map splits key by key and a label among them still counts
	aks := identitySnap("aks-prod", "aks", service("", ""))
	az := identitySnap("aks-prod", "aks", service(`{"service.beta.kubernetes.io/azure-dns-label-name":"shop","team":"shop"}`, ""))
	c = changeOf(t, mustCompare(t, az, identitySnap("gke-prod", "gke", service("", "")), Options{Capability: m}), "Service", "web")
	if len(c.Fields) != 1 || c.Fields[0].Path != "metadata.annotations.team" || !slices.Contains(c.Reasons, LoadBalancerSettings+": service.beta.kubernetes.io/azure-dns-label-name in aks-prod") {
		t.Errorf("split: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// another cloud's annotation on a side still counts
	c = changeOf(t, mustCompare(t, aks, identitySnap("gke-prod", "gke", service(`{"service.beta.kubernetes.io/aws-load-balancer-type":"external"}`, "")), Options{Capability: m}), "Service", "web")
	if c.EnvOnly() || hasReason(c, LoadBalancerSettings) {
		t.Errorf("foreign: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that setting apart an internal load balancer against a public default counts the exposure
// a live EKS Service naming no class was built by the legacy provider, which reads aws-load-balancer-internal and not the scheme, so the scheme alone is as public as GKE's default
func TestLoadBalancerExposureDiffers(t *testing.T) {
	m := featureMap(t)
	if r := mustCompare(t, identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-scheme":"internal"}`, "")), identitySnap("gke-prod", "gke", service("", "")), Options{Capability: m}); hasReason(changeOf(t, r, "Service", "web"), "load balancer exposure differs: ") {
		t.Errorf("the scheme alone against GKE's default: %+v", r.Changed)
	}
	eks := identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-internal":"true"}`, ""))
	gke := identitySnap("gke-prod", "gke", service("", ""))
	for _, pair := range [][2]*snapshotv1alpha1.Snapshot{{eks, gke}, {gke, eks}} {
		r := mustCompare(t, pair[0], pair[1], Options{Capability: m})
		c := changeOf(t, r, "Service", "web")
		if r.Same() || len(c.Fields) != 1 || c.Fields[0].Path != "(load balancer) exposure" || !hasReason(c, "load balancer exposure differs: ") {
			t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
		}
	}
	// internal on both sides, each by its own cloud's annotation, is no difference
	gke = identitySnap("gke-prod", "gke", service(`{"networking.gke.io/load-balancer-type":"Internal"}`, ""))
	if r := mustCompare(t, eks, gke, Options{Capability: m}); !r.Same() {
		t.Errorf("both internal: %+v", r.Changed)
	}
}

// check that a load balancer annotation SetDrift doesn't know, whose key looks like a secret, shows as its stand-in in the exposure reason, as it does in the field path
func TestLoadBalancerExposureHidesKey(t *testing.T) {
	m := featureMap(t)
	// a random-looking, made-up key in the source's load balancer family
	tok := randomName
	eks := identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-nlb-target-type":"ip","service.beta.kubernetes.io/aws-load-balancer-`+tok+`":"x"}`, ""))
	c := changeOf(t, mustCompare(t, eks, identitySnap("gke-prod", "gke", service("", "")), Options{Capability: m}), "Service", "web")
	shown := slices.ContainsFunc(c.Reasons, func(s string) bool {
		return strings.HasPrefix(s, "load balancer exposure differs: ") && strings.Contains(s, "redacted-key")
	})
	if !shown || slices.ContainsFunc(c.Reasons, func(s string) bool { return strings.Contains(s, tok) }) {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// gkeRead gives back a GKE snapshot that read its cluster from the cloud, with the HttpLoadBalancing add-on on, as it is by default, so its Ingress controller runs
func gkeRead(s *snapshotv1alpha1.Snapshot) *snapshotv1alpha1.Snapshot {
	if s.Inventory == nil {
		s.Inventory = &snapshotv1alpha1.Inventory{}
	}
	s.Inventory.Gcp = &snapshotv1alpha1.GcpInventory{KubernetesVersion: "1.33.5-gke.1000", Addons: []string{"httpLoadBalancing"}}
	return s
}

// wholeCluster gives back a snapshot marked as read across the whole cluster, cluster-scoped kinds included
func wholeCluster(s *snapshotv1alpha1.Snapshot) *snapshotv1alpha1.Snapshot {
	s.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}
	return s
}

// check that an EKS side that may not have read IngressClasses, like one read with -n, doesn't take class alb as loading no params, so an internet-facing annotation the chart's IngressClassParams may override counts
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167, the params' scheme comes before the annotation
func TestIngressUnreadClassCounts(t *testing.T) {
	m := featureMap(t)
	for name, eks := range map[string]*snapshotv1alpha1.Snapshot{
		"no scope recorded": identitySnap("eks-prod", "eks", ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb")),
		"read with -n":      identitySnap("eks-prod", "eks", ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb")),
	} {
		if name == "read with -n" {
			eks.Scope = &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeNamespaces, Namespaces: []string{"shop"}}
		}
		r := mustCompare(t, eks, gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))), Options{Capability: m})
		if c := changeOf(t, r, "Ingress", "web"); r.Same() || c.EnvOnly() || !hasReason(c, "load balancer exposure differs: unknown in eks-prod") {
			t.Errorf("%s: fields %+v, reasons %q", name, c.Fields, c.Reasons)
		}
	}
}

// check that a GKE Ingress of class gce is external only while the HttpLoadBalancing add-on runs ingress-gce, so with it off or unread on the GKE side it counts against a public EKS Ingress
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L333-L354, class gce is served only where ingress-gce runs
// https://cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress read 2026-12-29, GKE runs it as the HttpLoadBalancing add-on
func TestIngressGKEAddon(t *testing.T) {
	m := featureMap(t)
	eks := wholeCluster(identitySnap("eks-prod", "eks", ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb")))
	gke := func(inv *snapshotv1alpha1.GcpInventory) *snapshotv1alpha1.Snapshot {
		s := identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))
		s.Inventory.Gcp = inv
		return s
	}
	for name, tc := range map[string]struct {
		inv  *snapshotv1alpha1.GcpInventory
		want string
	}{
		"add-on on":    {&snapshotv1alpha1.GcpInventory{KubernetesVersion: "1.33.5-gke.1000", Addons: []string{"httpLoadBalancing"}}, ""},
		"add-on off":   {&snapshotv1alpha1.GcpInventory{KubernetesVersion: "1.33.5-gke.1000"}, "internal in gke-prod (served by nothing"},
		"no inventory": {nil, "unknown in gke-prod"},
	} {
		c := changeOf(t, mustCompare(t, eks, gke(tc.inv), Options{Capability: m}), "Ingress", "web")
		if tc.want == "" {
			if !c.EnvOnly() {
				t.Errorf("%s: fields %+v, reasons %q", name, c.Fields, c.Reasons)
			}
			continue
		}
		if c.EnvOnly() || !hasReason(c, "load balancer exposure differs: external in eks-prod (alb.ingress.kubernetes.io/scheme: internet-facing), "+tc.want) {
			t.Errorf("%s: fields %+v, reasons %q", name, c.Fields, c.Reasons)
		}
	}
}

// check that a whole-cluster side whose IngressClasses were refused, excluded, skipped or left unlisted doesn't take class alb as loading no params, so the public annotation counts
func TestIngressClassesUnreadCount(t *testing.T) {
	m := featureMap(t)
	ingressClass := &snapshotv1alpha1.ListedType{Group: "networking.k8s.io", Kind: "IngressClass"}
	for name, sc := range map[string]*snapshotv1alpha1.ReadScope{
		"unread forbidden": {Unread: []*snapshotv1alpha1.Unread{{Group: "networking.k8s.io", Kind: "IngressClass", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}},
		"unread excluded":  {Unread: []*snapshotv1alpha1.Unread{{Group: "networking.k8s.io", Kind: "IngressClass", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_EXCLUDED}}},
		"skipped":          {Skipped: []*snapshotv1alpha1.SkippedType{{Group: "networking.k8s.io", Kind: "IngressClass"}}},
		"not listed":       {Listed: []*snapshotv1alpha1.ListedType{{Group: "networking.k8s.io", Kind: "Ingress"}}},
		"listed":           {Listed: []*snapshotv1alpha1.ListedType{{Group: "networking.k8s.io", Kind: "Ingress"}, ingressClass}},
	} {
		sc.Mode = snapshot.ScopeCluster
		eks := identitySnap("eks-prod", "eks", ingress(`{"alb.ingress.kubernetes.io/scheme":"internet-facing"}`, "alb"))
		eks.Scope = sc
		r := mustCompare(t, eks, gkeRead(identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))), Options{Capability: m})
		c := changeOf(t, r, "Ingress", "web")
		if counts := !c.EnvOnly() && hasReason(c, "load balancer exposure differs: unknown in eks-prod"); counts == (name == "listed") {
			t.Errorf("%s: fields %+v, reasons %q", name, c.Fields, c.Reasons)
		}
	}
}

// check that two sides with the same gce Ingress, neither showing GKE's HttpLoadBalancing add-on, never read as the same exposure, the add-on may be on one and off on the other
// diff pairs exposures only across two clouds, so this reads the pairing directly, as one built for two GKE sides would
func TestIngressGKEAddonUnreadBothSides(t *testing.T) {
	m := featureMap(t)
	a := identitySnap("gke-prod", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))
	b := identitySnap("gke-dr", "gke", ingress(`{"kubernetes.io/ingress.class":"gce"}`, ""))
	p := &cloudPairs{m: m, a: sideOf(m, a, "gke-prod", platform.GKE), b: sideOf(m, b, "gke-dr", platform.GKE)}
	var ing map[string]any
	if err := json.Unmarshal([]byte(a.Resources[0].GetManifestJson()), &ing); err != nil {
		t.Fatal(err)
	}
	c := &cloudChange{p: p, k: Key{Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "web"}, ma: ing, mb: ing, lb: true}
	if f, why := c.exposure(); f == nil || !strings.Contains(why, "unknown in gke-prod") {
		t.Errorf("field %+v, %q", f, why)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// TestProbePlanted is a planted failure, the probe PR never merges
func TestProbePlanted(t *testing.T) { t.Fatal("planted failure") }
