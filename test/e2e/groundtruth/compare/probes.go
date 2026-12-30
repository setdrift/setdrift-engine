// registers the probes a case can name, the fields each reads and how long each may wait for the cloud

package compare

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Origin says where a probe's field comes from, every field declares one, and only an observed one can be judged on a target, see checkSelfRead in case.go
type Origin string

// the sources a field can declare
const (
	// FromCloud is read from the cloud's own API, like a load balancer's scheme or a disk's SKU
	FromCloud Origin = "cloud API"
	// FromController is written by a controller as it acted, a PV the CSI provisioner made, a claim's status or an event about that object
	FromController Origin = "controller"
	// FromNode is observed on a node, by the kubelet or the CSI node plugin, like a Pod's phase once its volume mounts
	FromNode Origin = "node"
	// FromCluster is answered by the cluster about what it had before the run, its API server's admission or discovery, or objects the run never applied
	FromCluster Origin = "cluster"
	// FromApplied is read back from an object the run applied, on a target the translation's, so judging it grades SetDrift by its own output
	FromApplied Origin = "applied"
	// FromHarness is filled in by the harness itself, like the proof a fact rests on or a value its normalizer names for the cloud, nothing observed
	FromHarness Origin = "harness"
)

// Observed says whether a field of the source can be judged on a target, the cloud, a controller, a node or the cluster said it, never the run's own objects or the harness
func (s Origin) Observed() bool {
	return s == FromCloud || s == FromController || s == FromNode || s == FromCluster
}

// Probe is one registered probe, a read-only function in lib/probe-<cloud>.sh that prints one JSON fact
type Probe struct {
	// Fields are the normalized fields its fact has, each with where it comes from, a field of no known source fails every case's loading, see CheckProbes
	Fields map[string]Origin
	// Class is the deadline class, which sets how long the cloud may take to build what it reads
	Class string
	// AfterExport says the probe changes what it reads, like a delete, so on the source it runs after the export
	AfterExport bool
	// CostUSD is what one call of the probe bills at most, for what it has the cluster build and the runner deletes, like a disk, zero for a read
	CostUSD float64
	// Provisions says the probe has the cluster build what it reads, so it runs only where its teardown and sweep reach, see the storage-provision probe
	Provisions bool
}

// Has says whether the probe reads the field
func (p Probe) Has(f string) bool { _, ok := p.Fields[f]; return ok }

// Names gives back the probe's fields in order
func (p Probe) Names() []string { return slices.Sorted(maps.Keys(p.Fields)) }

// CheckProbes says what is wrong with the registered probes, a field that declares no source, or one that isnt known, fails closed
func CheckProbes() error {
	for _, name := range slices.Sorted(maps.Keys(Probes)) {
		p := Probes[name]
		if len(p.Fields) == 0 {
			return fmt.Errorf("probe %s reads no fields", name)
		}
		for _, f := range p.Names() {
			switch p.Fields[f] {
			case FromCloud, FromController, FromNode, FromCluster, FromApplied, FromHarness:
			default:
				return fmt.Errorf("probe %s's field %s declares no known source, %q, every field says where it comes from", name, f, p.Fields[f])
			}
		}
	}
	return nil
}

// Probes are the probes a case can name, by name, each one is a function probe_<name> with dashes as underscores in every lib/probe-<cloud>.sh
var Probes = map[string]Probe{
	// the exposure of the load balancer a Service of type LoadBalancer built, the controller that built it and its address
	// its class is the Service's own loadBalancerClass, on a target the one the translation wrote, the controller is read from the tags the LBC wrote on AWS
	// and named by the normalizer for the cloud on Azure and GCP, so it isnt observed
	"lb-exposure": {Fields: map[string]Origin{"exposure": FromCloud, "controller": FromHarness, "address": FromCloud, "class": FromApplied}, Class: "service-lb"},
	// the TCP idle timeout of the load balancer a Service built, in seconds, none where the cloud has no setting
	"idle-timeout": {Fields: map[string]Origin{"exposure": FromCloud, "idle_timeout_seconds": FromCloud}, Class: "service-lb"},
	// whether a private link was built for a Service, an Azure Private Link service, a GKE ServiceAttachment or an AWS endpoint service
	"private-link": {Fields: map[string]Origin{"exposure": FromCloud, "private_link": FromCloud}, Class: "service-lb"},
	// the exposure of the L7 load balancer an Ingress built, and the controller that built it, named by the normalizer for the cloud
	"ingress-exposure": {Fields: map[string]Origin{"exposure": FromCloud, "controller": FromHarness, "address": FromCloud}, Class: "ingress"},
	// the IngressClass an Ingress names, whether it exists and the controller it names, the cluster's own classes, the run applies none
	"ingress-class": {Fields: map[string]Origin{"class_exists": FromCluster, "controller": FromCluster}, Class: "pod"},
	// whether the cluster serves an object's kind, by a server-side dry-run of the object
	"kind-served": {Fields: map[string]Origin{"served": FromCluster}, Class: "pod"},
	// whether an object with a finalizer stays after its delete, the probe patches the finalizer off after
	"finalizer": {Fields: map[string]Origin{"stuck": FromCluster}, Class: "pod", AfterExport: true},
	// the platform and variant of the cluster, read from the cloud's API
	"cluster-platform": {Fields: map[string]Origin{"platform": FromCloud, "variant": FromCloud}, Class: "pod"},
	// the load balancer controller running in the cluster and its version, read from its Deployment's image
	"components": {Fields: map[string]Origin{"lbc": FromCluster, "lbc_version": FromCluster}, Class: "pod"},
	// the StorageClass a claim of the case got and its fields as the cluster has them, the classes the cluster marks default,
	// and the class the API server's DefaultStorageClass admission gives a claim naming none, by a server-side dry-run, nothing is built for a claim no Pod mounts,
	// so its proof is dry-run: a class's dry-run checks its schema only, never what the driver makes of its parameters,
	// how the cluster binds the claim, its binding, read from the PV controller's events about the claim by its uid, counted only through a class the run applied,
	// and on a target the claim and its class are the translation's, so their fields are read back
	"storage-class": {Fields: map[string]Origin{"claim_class": FromApplied, "claim_phase": FromController, "class_exists": FromApplied, "provisioner": FromApplied,
		"parameters": FromApplied, "disk_type": FromApplied, "binding_mode": FromApplied, "binding": FromController, "default_classes": FromCluster,
		"admitted_class": FromCluster, "proof": FromHarness}, Class: "claim"},
	// the disk the fixture's own CSI driver made for a claim of the run's translated class, once the runner's consumer Pod mounts it, read back read-only from Azure,
	// its SKU, IOPS, MB/s and zones, its host caching from the node VM's data disks, the claim's and the Pod's phase, the volume's driver and reclaim policy, and after the teardown whether the disk is gone,
	// on setdrift-fixture only, a 4 GiB Premium SSD v2 disk for a few minutes bills well under a cent,
	// the driver is the one the CSI provisioner wrote on the volume it made for the claim, by its claimRef uid and provisioned-by annotation, whose handle Azure answers for,
	// the claim's class is the translation's, and the provisioner copies the volume's reclaim policy from the translated class, so both are read back
	"storage-provision": {Fields: map[string]Origin{"claim_class": FromApplied, "claim_phase": FromController, "pod_phase": FromNode, "driver": FromController,
		"disk_type": FromCloud, "iops": FromCloud, "throughput": FromCloud, "caching": FromCloud, "zones": FromCloud, "node_zone": FromNode,
		"reclaim_policy": FromApplied, "disk_after_delete": FromCloud, "proof": FromHarness}, Class: "volume", CostUSD: 0.01, Provisions: true},
}

// Deadlines are how long a probe of each class waits for the cloud to build what it reads, from design.md
// a deadline that passes fails the case with the object's events, never a blind retry
var Deadlines = map[string]time.Duration{
	"service-lb": 10 * time.Minute,
	"ingress":    15 * time.Minute,
	"claim":      5 * time.Minute,
	// a claim a Pod mounts, provisioned, attached and the Pod started, on a node the autoscaler may have to add
	"volume":   10 * time.Minute,
	"pod":      5 * time.Minute,
	"snapshot": 10 * time.Minute,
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
