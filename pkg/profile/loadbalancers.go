// lists the cloud load balancing that serves a LoadBalancer Service, GKE's L4 load balancing, AKS's Azure Standard Load Balancer and on EKS the AWS cloud provider's or Auto Mode's, by the platform the classification found
// none of them runs a workload or has kinds in the cluster, and a Service's class and annotations are whatever the user wrote, so an AKS Service applied to EKS carries AKS's annotations with no AKS load balancer behind it
// so AddLoadBalancers waits for the platform, on a known one the platform decides, and only with none known do the cloud's markers on the Service decide

package profile

import (
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gkeL4 is GKE's L4 load balancing for Services, the feature table's gke-l4-load-balancing
var gkeL4 = known{role: "load-balancer", name: "gke-l4-load-balancing"}

// aksStandardLB is AKS's Azure Standard Load Balancer for Services, the feature table's aks-standard-load-balancer
var aksStandardLB = known{role: "load-balancer", name: "aks-standard-load-balancer"}

// eksCloudLB is the AWS cloud provider's load balancers for Services, the feature table's eks-cloud-provider-load-balancer
var eksCloudLB = known{role: "load-balancer", name: "eks-cloud-provider-load-balancer"}

// eksAutoModeLB is EKS Auto Mode's load balancing, the feature table's eks-auto-mode-load-balancing, its class is eks.amazonaws.com/nlb
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-nlb.html
var eksAutoModeLB = known{role: "load-balancer", name: "eks-auto-mode-load-balancing"}

// eksAutoModeClass is the load balancer class Auto Mode serves and sets as the cluster default
const eksAutoModeClass = "eks.amazonaws.com/nlb"

// gkeL4Classes are the load balancer classes GKE's L4 controller serves
// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer-parameters
// l4-regional-internal-legacy is the cloud controller manager's older internal one, named in cloud-provider-gcp's code
// https://github.com/kubernetes/cloud-provider-gcp/blob/32874fd0d904/providers/gce/gce_annotations.go#L51-L57
var gkeL4Classes = []string{
	"networking.gke.io/l4-regional-external",
	"networking.gke.io/l4-regional-internal",
	"networking.gke.io/l4-regional-external-legacy",
	"networking.gke.io/l4-regional-internal-legacy",
}

// gkeL4Annotations are the annotations that show GKE's L4 controller serves a Service naming no class
// networking.gke.io/load-balancer-type and cloud.google.com/l4-rbs ask GKE for an internal or a backend service-based load balancer
// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer-parameters
// the L4 controller records the backend service and forwarding rules it made in service.kubernetes.io/ annotations of its own
// https://github.com/kubernetes/ingress-gce/blob/c54c06e38302/pkg/l4/annotations/service.go#L37-L82
var gkeL4Annotations = []string{
	"networking.gke.io/load-balancer-type",
	"cloud.google.com/l4-rbs",
	"service.kubernetes.io/backend-service",
	"service.kubernetes.io/tcp-forwarding-rule",
	"service.kubernetes.io/udp-forwarding-rule",
	"service.kubernetes.io/l3-forwarding-rule",
}

// gkeL4Finalizer matches the finalizers GKE's L4 controller puts on a Service it made a load balancer for, internal and external
// https://github.com/kubernetes/ingress-gce/blob/c54c06e38302/pkg/utils/common/finalizer.go#L38-L48
var gkeL4Finalizer = regexp.MustCompile(`^gke\.networking\.io/l4-(ilb|netlb)-v\d+$`)

// azurePortAnnotation matches AKS's per port load balancer annotations, like service.beta.kubernetes.io/port_80_health-probe_protocol
// https://learn.microsoft.com/azure/aks/configure-load-balancer-standard#custom-load-balancer-health-probe-for-port
var azurePortAnnotation = regexp.MustCompile(`^service\.beta\.kubernetes\.io/port_\d+_(no_lb_rule|no_probe_rule|health-probe_)`)

// gkeL4Marked takes a Service and tells if it carries GKE's markers, an annotation asking for or written by its L4 controller, or one of its finalizers
func gkeL4Marked(o *resource.Object) bool {
	ann := o.GetAnnotations()
	return slices.ContainsFunc(gkeL4Annotations, func(k string) bool { _, ok := ann[k]; return ok }) || slices.ContainsFunc(o.GetFinalizers(), gkeL4Finalizer.MatchString)
}

// aksMarked takes a Service and tells if it carries AKS's markers, its load balancer's settings are service.beta.kubernetes.io/azure- annotations and per port ones
// https://learn.microsoft.com/azure/aks/configure-load-balancer-standard#customize-the-load-balancer-using-kubernetes-annotations
func aksMarked(o *resource.Object) bool {
	// going through the annotations for one of AKS's
	for k := range o.GetAnnotations() {
		if strings.HasPrefix(k, "service.beta.kubernetes.io/azure-") || azurePortAnnotation.MatchString(k) {
			return true
		}
	}
	return false
}

// loadBalancer takes a Service, the cluster's distribution and whether the profile lists the AWS Load Balancer Controller, and gives back the cloud load balancing that serves it, or nil
// on GKE a LoadBalancer Service naming no class or one of GKE's gets GKE's, on AKS one naming no class gets AKS's, on EKS one naming Auto Mode's class gets Auto Mode's
// on EKS one still naming no class gets the AWS cloud provider's, Auto Mode and the controller's 2.5 and later webhook set the class when a Service is created and export keeps it, so one without was taken by neither
// the exception is one the controller takes by its aws-load-balancer-type annotation, the controller's row stands for it
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-nlb.html
// https://docs.aws.amazon.com/eks/latest/userguide/aws-load-balancer-controller.html
// with no distribution known, like a directory of manifests with no nodes, a GKE or Auto Mode class or the cloud's markers decide, and a Service with none could be any cloud's
func loadBalancer(o *resource.Object, have platform.Distribution, lbc bool) *known {
	// checking if its a LoadBalancer Service, the others get no cloud load balancer
	if t, _, _ := unstructured.NestedString(o.Object, "spec", "type"); t != "LoadBalancer" {
		return nil
	}
	class, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	switch {
	// checking if it names one of GKE's classes, if so GKE's L4 controller serves it, when the cluster is GKE or isnt known
	// invoking cloudOwns, its defined in dns.go
	case slices.Contains(gkeL4Classes, class):
		if cloudOwns(have, platform.GKE, true) {
			return &gkeL4
		}
	// checking if it names Auto Mode's class, if so Auto Mode serves it, when the cluster is EKS or isnt known
	case class == eksAutoModeClass:
		if cloudOwns(have, platform.EKS, true) {
			return &eksAutoModeLB
		}
	// checking if it names another class, if so another controller serves it, like the AWS Load Balancer Controller
	case class != "":
	// checking if the cluster is EKS, if so the AWS cloud provider serves it, unless the controller takes it by its annotation
	case have == platform.EKS:
		if lbc && slices.Contains(lbcTypes, o.GetAnnotations()["service.beta.kubernetes.io/aws-load-balancer-type"]) {
			return nil
		}
		return &eksCloudLB
	// checking if GKE's L4 controller serves it, invoking gkeL4Marked, its defined above
	case cloudOwns(have, platform.GKE, gkeL4Marked(o)):
		return &gkeL4
	// checking if AKS's Standard Load Balancer serves it, invoking aksMarked, its defined above
	case cloudOwns(have, platform.AKS, aksMarked(o)):
		return &aksStandardLB
	}
	return nil
}

// hasLBC takes the profile and tells if it lists the AWS Load Balancer Controller
func hasLBC(p *snapshotv1alpha1.Profile) bool {
	return slices.ContainsFunc(p.GetComponents(), func(c *snapshotv1alpha1.ProfileComponent) bool { return c.GetName() == "aws-load-balancer-controller" })
}

// lbcTypes are the service.beta.kubernetes.io/aws-load-balancer-type values that hand a Service naming no class to the AWS Load Balancer Controller, nlb-ip from before 2.2
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/service/nlb/
var lbcTypes = []string{"external", "nlb-ip"}

// LoadBalancerServices takes the objects as the redactor gave them and gives back a copy of the LoadBalancer Services, for AddLoadBalancers
// theyre copied so the stages between profile.Build and AddLoadBalancers cant change or drop them
func LoadBalancerServices(objs []*resource.Object) []*resource.Object {
	var out []*resource.Object
	// going through the objects for LoadBalancer Services
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		if t, _, _ := unstructured.NestedString(o.Object, "spec", "type"); gvk.Group == "" && gvk.Kind == "Service" && t == "LoadBalancer" {
			out = append(out, resource.New(o.DeepCopy()))
		}
	}
	return out
}

// AddLoadBalancers takes a profile, the snapshot's cluster and the Services LoadBalancerServices gave and lists the cloud load balancing that serves them
// it gives back the profile, a new one when p is nil
func AddLoadBalancers(p *snapshotv1alpha1.Profile, c *snapshotv1alpha1.Cluster, svcs []*resource.Object) *snapshotv1alpha1.Profile {
	b := newBuilder(p)
	// invoking distribution for the platform the classification is sure of, its defined in dns.go
	have := distribution(c)
	// invoking hasLBC for whether the profile as Build made it lists the AWS Load Balancer Controller, its defined above
	lbc := hasLBC(b.p)
	// going through the Services
	for _, o := range svcs {
		// invoking loadBalancer, its defined above, and addComponent to list it once, its defined in components.go
		if k := loadBalancer(o, have, lbc); k != nil {
			b.addComponent(*k, "", o.Ref())
		}
	}
	b.sort()
	return b.p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
