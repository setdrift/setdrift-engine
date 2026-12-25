// lists the cloud load balancing that serves a LoadBalancer Service, GKE's L4 load balancing and AKS's Azure Standard Load Balancer, from what the Service carries
// neither runs a workload or has kinds in the cluster, and the profile doesnt know the platform yet when it reads the objects, so only a Service with a marker of the cloud's own shows it
// a Service with no marker, like one naming no class and no annotation, could be any cloud's, so it shows neither

package profile

import (
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// gkeL4 is GKE's L4 load balancing for Services, the feature table's gke-l4-load-balancing
var gkeL4 = known{role: "load-balancer", name: "gke-l4-load-balancing"}

// aksStandardLB is AKS's Azure Standard Load Balancer for Services, the feature table's aks-standard-load-balancer
var aksStandardLB = known{role: "load-balancer", name: "aks-standard-load-balancer"}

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

// loadBalancer takes a Service and, when its a LoadBalancer Service with a marker of GKE's L4 load balancing or AKS's Standard Load Balancer, lists that feature
func (b *builder) loadBalancer(o *resource.Object, src string) {
	// checking if its a LoadBalancer Service, the others get no cloud load balancer
	if t, _, _ := unstructured.NestedString(o.Object, "spec", "type"); t != "LoadBalancer" {
		return
	}
	class, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	// checking if it names one of GKE's classes, if so GKE's L4 controller serves it
	if slices.Contains(gkeL4Classes, class) {
		b.addComponent(gkeL4, "", src)
		return
	}
	// checking if it names another class, if so another controller serves it, like the AWS Load Balancer Controller
	if class != "" {
		return
	}
	ann := o.GetAnnotations()
	// checking for GKE's markers, an annotation asking for or written by its L4 controller, or one of its finalizers
	if slices.ContainsFunc(gkeL4Annotations, func(k string) bool { _, ok := ann[k]; return ok }) || slices.ContainsFunc(o.GetFinalizers(), gkeL4Finalizer.MatchString) {
		b.addComponent(gkeL4, "", src)
		return
	}
	// going through the annotations for AKS's, its load balancer's settings are service.beta.kubernetes.io/azure- annotations and per port ones
	// https://learn.microsoft.com/azure/aks/configure-load-balancer-standard#customize-the-load-balancer-using-kubernetes-annotations
	for k := range ann {
		if strings.HasPrefix(k, "service.beta.kubernetes.io/azure-") || azurePortAnnotation.MatchString(k) {
			b.addComponent(aksStandardLB, "", src)
			return
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
