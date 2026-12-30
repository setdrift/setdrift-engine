// registers the probes a case can name, the fields each reads and how long each may wait for the cloud

package compare

import "time"

// Probe is one registered probe, a read-only function in lib/probe-<cloud>.sh that prints one JSON fact
type Probe struct {
	// Fields are the normalized fields its fact has
	Fields []string
	// Class is the deadline class, which sets how long the cloud may take to build what it reads
	Class string
	// AfterExport says the probe changes what it reads, like a delete, so on the source it runs after the export
	AfterExport bool
	// CostUSD is what one call of the probe bills at most, for what it makes and deletes itself, like a throwaway disk, zero for a read
	CostUSD float64
}

// Probes are the probes a case can name, by name, each one is a function probe_<name> with dashes as underscores in every lib/probe-<cloud>.sh
var Probes = map[string]Probe{
	// the exposure of the load balancer a Service of type LoadBalancer built, the controller that built it and its address
	"lb-exposure": {Fields: []string{"exposure", "controller", "address", "class"}, Class: "service-lb"},
	// the TCP idle timeout of the load balancer a Service built, in seconds, none where the cloud has no setting
	"idle-timeout": {Fields: []string{"exposure", "idle_timeout_seconds"}, Class: "service-lb"},
	// whether a private link was built for a Service, an Azure Private Link service, a GKE ServiceAttachment or an AWS endpoint service
	"private-link": {Fields: []string{"exposure", "private_link"}, Class: "service-lb"},
	// the exposure of the L7 load balancer an Ingress built, and the controller that built it
	"ingress-exposure": {Fields: []string{"exposure", "controller", "address"}, Class: "ingress"},
	// the IngressClass an Ingress names, whether it exists and the controller it names
	"ingress-class": {Fields: []string{"class_exists", "controller"}, Class: "pod"},
	// whether the cluster serves an object's kind, by a server-side dry-run of the object
	"kind-served": {Fields: []string{"served"}, Class: "pod"},
	// whether an object with a finalizer stays after its delete, the probe patches the finalizer off after
	"finalizer": {Fields: []string{"stuck"}, Class: "pod", AfterExport: true},
	// the platform and variant of the cluster, read from the cloud's API
	"cluster-platform": {Fields: []string{"platform", "variant"}, Class: "pod"},
	// the load balancer controller running in the cluster and its version, read from its Deployment's image
	"components": {Fields: []string{"lbc", "lbc_version"}, Class: "pod"},
	// the StorageClass a claim of the case got and its fields as the cluster has them, the classes the cluster marks default,
	// and the class the API server's DefaultStorageClass admission gives a claim naming none, by a server-side dry-run, nothing is built for a claim no Pod mounts
	"storage-class": {Fields: []string{"claim_class", "claim_phase", "class_exists", "provisioner", "parameters", "disk_type", "binding_mode", "default_classes", "admitted_class"}, Class: "claim"},
	// the IOPS and throughput the cloud gives a disk of the type the claim's class makes with none set, read from one throwaway disk the probe makes
	// at the claim's size, never attached, and deletes at once through a guard, a disk of a few GiB for a minute or two bills well under a cent
	"disk-baseline": {Fields: []string{"claim_class", "disk_type", "iops", "throughput"}, Class: "claim", CostUSD: 0.01},
}

// Deadlines are how long a probe of each class waits for the cloud to build what it reads, from design.md
// a deadline that passes fails the case with the object's events, never a blind retry
var Deadlines = map[string]time.Duration{
	"service-lb": 10 * time.Minute,
	"ingress":    15 * time.Minute,
	"claim":      5 * time.Minute,
	"pod":        5 * time.Minute,
	"snapshot":   10 * time.Minute,
}

// DeleteDeadlines are how long cleanup waits for each kind of cloud resource to go, past it the run stops for the owner with the delete command
var DeleteDeadlines = map[string]time.Duration{
	"load-balancer":   15 * time.Minute,
	"forwarding-rule": 10 * time.Minute,
	"disk":            10 * time.Minute,
	"snapshot":        10 * time.Minute,
}

// PollInterval is how often a probe reads the cloud while it waits
const PollInterval = 15 * time.Second

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
