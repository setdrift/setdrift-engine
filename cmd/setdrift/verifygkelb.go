// verify's check for a GKE to GKE move across 1.37, where a LoadBalancer Service naming no class gets another kind of load balancer
// below 1.37 GKE gives it a target pool-based external passthrough Network Load Balancer, from 1.37 a backend service-based one
// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer-parameters
// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/backend-service-based-external-load-balancer

package main

import (
	"fmt"
	"io"
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/version"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// gkeBackendServiceDefault is the first GKE version that gives a Service naming no class a backend service-based load balancer
var gkeBackendServiceDefault = version.MustParseGeneric("1.37")

// gkeRules is the embedded capability map, read once, for GKE's load balancer rules
var gkeRules = sync.OnceValues(capability.Load)

// gkeLegacyExternalClass keeps a target pool-based load balancer on GKE 1.37 and later
const gkeLegacyExternalClass = "networking.gke.io/l4-regional-external-legacy"

// loadBalancerCheck is the Services whose load balancer changes in a GKE to GKE move across 1.37, for people, it never fails a run
type loadBalancerCheck struct {
	Message  string   `json:"message"`
	Services []string `json:"services"`
}

// checkGKELoadBalancers takes what was checked and both sides' GKE versions, and gives back the external LoadBalancer Services naming no class, nil when theres none or the move doesnt cross 1.37
// both sides are GKE, a version that doesnt read is taken as unknown and nothing is said
func checkGKELoadBalancers(objs []*unstructured.Unstructured, namespaces []string, sourceVersion, targetVersion string) *loadBalancerCheck {
	src, err := version.ParseGeneric(sourceVersion)
	if err != nil || src.AtLeast(gkeBackendServiceDefault) {
		return nil
	}
	tgt, err := version.ParseGeneric(targetVersion)
	if err != nil || !tgt.AtLeast(gkeBackendServiceDefault) {
		return nil
	}
	c := &loadBalancerCheck{}
	for _, o := range objs {
		// checking if its a Service in a namespace verify checks, and one GKE gives a default external load balancer
		if o.GetAPIVersion() == "v1" && o.GetKind() == "Service" && (len(namespaces) == 0 || slices.Contains(namespaces, o.GetNamespace())) && takesDefaultGKELoadBalancer(o) {
			c.Services = append(c.Services, verify.Ref(o))
		}
	}
	if len(c.Services) == 0 {
		return nil
	}
	n := len(c.Services)
	them := text.Word(n, "it", "them")
	c.Message = fmt.Sprintf("%s %s no loadBalancerClass. GKE %s gave %s a target pool-based load balancer, and GKE %s here gives %s a backend service-based one. "+
		"Like any Service created on another cluster, %s a new external IP unless spec.loadBalancerIP names a static address you reserved in this cluster's region. "+
		"To keep a target pool, set spec.loadBalancerClass to %s.",
		text.Plural(n, "LoadBalancer Service", "LoadBalancer Services"), text.Word(n, "names", "name"), sourceVersion, them, targetVersion, them,
		text.Word(n, "it gets", "each gets"), gkeLegacyExternalClass)
	return c
}

// takesDefaultGKELoadBalancer tells if a Service is a LoadBalancer naming no class, not internal and not already asking for a backend service-based one
func takesDefaultGKELoadBalancer(o *unstructured.Unstructured) bool {
	typ, _, _ := unstructured.NestedString(o.Object, "spec", "type")
	cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	if typ != "LoadBalancer" || cls != "" {
		return false
	}
	// checking if it serves IPv6, if so its backend service-based already, target pools dont serve IPv6
	families, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "ipFamilies")
	if slices.Contains(families, "IPv6") {
		return false
	}
	a := o.GetAnnotations()
	// checking if its internal by GKE's own exposure keys, the annotation or the older one GKE still reads, invoking OwnExposure, its defined in pkg/capability/readers.go
	// another cloud's keys don't count, verify asks what GKE itself builds
	if m, err := gkeRules(); err == nil {
		if p := m.For(platform.GKE); p != nil && p.Translate.LoadBalancer.OwnExposure(a) == "internal" {
			return false
		}
	}
	// checking if it already asks for a backend service-based load balancer, ingress-gce takes only enabled, as written
	return a["cloud.google.com/l4-rbs"] != "enabled"
}

// printLoadBalancers takes the output and the check, and says which Services get another load balancer
func printLoadBalancers(w io.Writer, c *loadBalancerCheck) {
	if c == nil {
		return
	}
	fmt.Fprintf(w, "\nLoad balancers:\n  %s\n", c.Message)
	for _, s := range c.Services {
		fmt.Fprintf(w, "    %s\n", s)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
