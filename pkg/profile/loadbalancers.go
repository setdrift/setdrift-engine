// lists the cloud load balancing that serves a LoadBalancer Service, GKE's L4 load balancing, AKS's Azure Standard Load Balancer and on EKS the AWS cloud provider's or Auto Mode's, by the platform the classification found
// none of them runs a workload or has kinds in the cluster, and a Service's class and annotations are whatever the user wrote, so an AKS Service applied to EKS carries AKS's annotations with no AKS load balancer behind it
// so AddLoadBalancers waits for the platform, on a known one the platform decides, and only with none known do the cloud's markers on the Service decide

package profile

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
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

// rules is the embedded capability map, read once, whose load balancer rules and feature table say which classes and annotations are each cloud's, so the profile keeps no list of its own
var rules = sync.OnceValues(capability.Load)

// warnings is where AddLoadBalancers says the embedded map didn't read, stderr, a test swaps it
var warnings io.Writer = os.Stderr

// classOf takes a load balancer class and tells if its one of the feature table's row name serves, like GKE's L4 classes or Auto Mode's eks.amazonaws.com/nlb
func classOf(m *capability.Map, name, class string) bool {
	f := m.Feature(name)
	return f != nil && slices.Contains(f.LoadBalancerClasses, class)
}

// gkeL4Written are the annotations GKE's L4 controller writes on a Service naming no class, recording the backend service and forwarding rules it made
// the ones asking GKE for a load balancer are GKE's load balancer family in platforms/gke.yaml
// https://github.com/kubernetes/ingress-gce/blob/c54c06e38302/pkg/l4/annotations/service.go#L37-L82
var gkeL4Written = []string{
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

// gkeL4Marked takes a Service and tells if it carries GKE's markers, an annotation of GKE's load balancer family or one its L4 controller writes, or one of its finalizers
func gkeL4Marked(m *capability.Map, o *resource.Object) bool {
	var lb *capability.LoadBalancer
	if p := m.For(platform.GKE); p != nil {
		lb = &p.Translate.LoadBalancer
	}
	// going through the annotations for one of GKE's
	for k := range o.GetAnnotations() {
		if (lb != nil && lb.InFamily(k)) || slices.Contains(gkeL4Written, k) {
			return true
		}
	}
	return slices.ContainsFunc(o.GetFinalizers(), gkeL4Finalizer.MatchString)
}

// aksMarked takes a Service and tells if it carries AKS's markers, its load balancer's settings are the Service annotations the map gives AKS, service.beta.kubernetes.io/azure-, and per port ones
// https://learn.microsoft.com/azure/aks/configure-load-balancer-standard#customize-the-load-balancer-using-kubernetes-annotations
func aksMarked(m *capability.Map, o *resource.Object) bool {
	// going through the annotations for one of AKS's
	for k := range o.GetAnnotations() {
		if slices.Contains(m.ServiceAnnotationOwners(k), platform.AKS) || azurePortAnnotation.MatchString(k) {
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
func loadBalancer(m *capability.Map, o *resource.Object, have platform.Distribution, lbc bool) *known {
	// checking if its a LoadBalancer Service, the others get no cloud load balancer
	if t, _, _ := unstructured.NestedString(o.Object, "spec", "type"); t != "LoadBalancer" {
		return nil
	}
	class, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	switch {
	// checking if it names one of GKE's classes, if so GKE's L4 controller serves it, when the cluster is GKE or isnt known
	// invoking cloudOwns, its defined in dns.go
	// invoking classOf, its defined above
	case classOf(m, gkeL4.name, class):
		if cloudOwns(have, platform.GKE, true) {
			return &gkeL4
		}
	// checking if it names Auto Mode's class, if so Auto Mode serves it, when the cluster is EKS or isnt known
	case classOf(m, eksAutoModeLB.name, class):
		if cloudOwns(have, platform.EKS, true) {
			return &eksAutoModeLB
		}
	// checking if it names another class, if so another controller serves it, like the AWS Load Balancer Controller
	case class != "":
	// checking if the cluster is EKS, if so the AWS cloud provider serves it, unless the controller takes it by its annotation
	case have == platform.EKS:
		// invoking ServiceController for the controller the Service's type hands it to, its defined in pkg/capability/readers.go
		if lbc && m.ServiceController(o.GetAnnotations(), platform.EKS) == lbcName {
			return nil
		}
		return &eksCloudLB
	// checking if GKE's L4 controller serves it, invoking gkeL4Marked, its defined above
	case cloudOwns(have, platform.GKE, gkeL4Marked(m, o)):
		return &gkeL4
	// checking if AKS's Standard Load Balancer serves it, invoking aksMarked, its defined above
	case cloudOwns(have, platform.AKS, aksMarked(m, o)):
		return &aksStandardLB
	}
	return nil
}

// lbcName is the AWS Load Balancer Controller's component and feature table row
const lbcName = "aws-load-balancer-controller"

// hasLBC takes the profile and tells if it lists the AWS Load Balancer Controller
func hasLBC(p *snapshotv1alpha1.Profile) bool {
	return slices.ContainsFunc(p.GetComponents(), func(c *snapshotv1alpha1.ProfileComponent) bool { return c.GetName() == lbcName })
}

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
	m, err := rules()
	// checking if the embedded map reads, it always does in a released binary, a test reads it too, if not no load balancing is listed rather than a guess, and the warning says so
	if err != nil {
		fmt.Fprintf(warnings, "warning. SetDrift's capability map didn't read, so no load balancing is listed (%s)\n", redact.Scrub(err))
		b.sort()
		return b.p
	}
	// going through the Services
	for _, o := range svcs {
		// invoking loadBalancer, its defined above, and addComponent to list it once, its defined in components.go
		if k := loadBalancer(m, o, have, lbc); k != nil {
			b.addComponent(*k, "", o.Ref())
		}
	}
	b.sort()
	return b.p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
