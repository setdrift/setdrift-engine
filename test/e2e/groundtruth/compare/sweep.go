// picks the cloud resources of one run out of a cloud's listing, by the tags the clouds wrote for the run's namespaces only
// it never matches a broad name, so nothing a fixture made for itself or another run is picked

package compare

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Leftover is one cloud resource of the run, with its kind for the delete order and deadline
type Leftover struct {
	// ID is the ARN, selfLink or Azure resource id
	ID string
	// Kind is load-balancer, target-group, security-group, forwarding-rule, backend-service, health-check, address, disk or snapshot
	Kind string
}

// deleteOrder is the order the sweep deletes kinds in, a load balancer before what it uses
var deleteOrder = []string{"forwarding-rule", "load-balancer", "target-group", "target-pool", "backend-service", "health-check", "security-group", "firewall", "address", "frontend", "disk", "snapshot"}

// SweepSelect takes a cloud, the run's id, the listing the cloud's CLI printed, and for Azure the fixture's node resource group, and gives back the run's resources in delete order
// AWS takes resourcegroupstaggingapi get-resources, GCP a JSON list of compute resources each with its kind added, Azure az resource list
func SweepSelect(cloud, run string, listing []byte, nodeRG string) ([]Leftover, error) {
	if err := CheckRunID(run); err != nil {
		return nil, err
	}
	p := Prefix(run)
	var out []Leftover
	var err error
	switch cloud {
	case "aws":
		out, err = sweepAWS(p, listing)
	case "gcp":
		out, err = sweepGCP(p, listing)
	case "azure":
		out, err = sweepAzure(p, listing, nodeRG)
	default:
		return nil, fmt.Errorf("cloud %q", cloud)
	}
	if err != nil {
		return nil, err
	}
	rank := map[string]int{}
	for i, k := range deleteOrder {
		rank[k] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Kind] != rank[out[j].Kind] {
			return rank[out[i].Kind] < rank[out[j].Kind]
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// the AWS tags that name the namespace a resource was made for, the value is namespace/name or the namespace itself
var awsRunTags = map[string]bool{
	"service.k8s.aws/stack":                              true,
	"ingress.k8s.aws/stack":                              true,
	"kubernetes.io/service-name":                         true,
	"kubernetes.io/created-for/pvc/namespace":            true,
	"kubernetes.io/created-for/volumesnapshot/namespace": true,
}

// sweepAWS takes the run's prefix and a tagging listing and picks every resource with a run tag whose namespace starts with the prefix
func sweepAWS(prefix string, listing []byte) ([]Leftover, error) {
	var tags awsTagging
	if err := json.Unmarshal(listing, &tags); err != nil {
		return nil, fmt.Errorf("aws listing: %w", err)
	}
	var out []Leftover
	for _, m := range tags.ResourceTagMappingList {
		for _, t := range m.Tags {
			if awsRunTags[t.Key] && strings.HasPrefix(t.Value, prefix) {
				out = append(out, Leftover{ID: m.ResourceARN, Kind: awsKind(m.ResourceARN)})
				break
			}
		}
	}
	return out, nil
}

// awsKind takes an ARN and gives back its kind
func awsKind(arn string) string {
	switch {
	case strings.Contains(arn, ":loadbalancer/"):
		return "load-balancer"
	case strings.Contains(arn, ":targetgroup/"):
		return "target-group"
	case strings.Contains(arn, ":security-group/"):
		return "security-group"
	case strings.Contains(arn, ":volume/"):
		return "disk"
	case strings.Contains(arn, ":snapshot/"):
		return "snapshot"
	}
	return "other"
}

// sweepGCP takes the run's prefix and a list of compute resources and picks those whose description names a namespace of the run
// GKE writes the Service, Ingress or claim it made a resource for as JSON in the description
func sweepGCP(prefix string, listing []byte) ([]Leftover, error) {
	var rs []struct {
		Kind        string `json:"kind"`
		SelfLink    string `json:"selfLink"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(listing, &rs); err != nil {
		return nil, fmt.Errorf("gcp listing: %w", err)
	}
	keys := []string{"kubernetes.io/service-name", "networking.gke.io/service-name", "kubernetes.io/ingress-name", "kubernetes.io/created-for/pvc/namespace", "kubernetes.io/created-for/volumesnapshot/namespace"}
	var out []Leftover
	for _, r := range rs {
		var desc map[string]any
		if json.Unmarshal([]byte(r.Description), &desc) != nil {
			continue
		}
		for _, k := range keys {
			if strings.HasPrefix(str(desc[k]), prefix) {
				out = append(out, Leftover{ID: r.SelfLink, Kind: gcpKind(r.Kind, r.SelfLink)})
				break
			}
		}
	}
	return out, nil
}

// gcpKind takes a resource's kind and selfLink and gives back the sweep's kind
func gcpKind(kind, link string) string {
	for k, v := range map[string]string{"/forwardingRules/": "forwarding-rule", "/targetPools/": "target-pool", "/backendServices/": "backend-service", "/healthChecks/": "health-check", "/firewalls/": "firewall", "/addresses/": "address", "/disks/": "disk", "/snapshots/": "snapshot"} {
		if strings.Contains(link, k) {
			return v
		}
	}
	return kind
}

// sweepAzure takes the run's prefix, an az resource list and the node resource group, and picks addresses, disks and snapshots tagged for a namespace of the run
// it refuses a resource outside the node resource group, which the azure guard would refuse to delete anyway
func sweepAzure(prefix string, listing []byte, nodeRG string) ([]Leftover, error) {
	if nodeRG == "" || !strings.HasPrefix(strings.ToUpper(nodeRG), "MC_") {
		return nil, fmt.Errorf("node resource group %q isnt an MC_ group", nodeRG)
	}
	var rs []struct {
		ID   string            `json:"id"`
		Type string            `json:"type"`
		Tags map[string]string `json:"tags"`
	}
	if err := json.Unmarshal(listing, &rs); err != nil {
		return nil, fmt.Errorf("azure listing: %w", err)
	}
	var out []Leftover
	for _, r := range rs {
		mine := strings.HasPrefix(r.Tags["kubernetes.io-created-for-pvc-namespace"], prefix) || strings.HasPrefix(r.Tags["kubernetes.io-created-for-volumesnapshot-namespace"], prefix)
		// an address can serve several Services, listed comma separated, its the run's only when every one is
		if svcs := r.Tags["k8s-azure-service"]; svcs != "" {
			all := true
			for _, s := range strings.Split(svcs, ",") {
				all = all && strings.HasPrefix(strings.TrimSpace(s), prefix)
			}
			mine = mine || all
		}
		if !mine {
			continue
		}
		if !strings.Contains(strings.ToLower(r.ID), "/resourcegroups/"+strings.ToLower(nodeRG)+"/") {
			return nil, fmt.Errorf("resource %s is tagged for the run but isnt in %s", r.ID, nodeRG)
		}
		kind := map[string]string{"Microsoft.Network/publicIPAddresses": "address", "Microsoft.Compute/disks": "disk", "Microsoft.Compute/snapshots": "snapshot"}[r.Type]
		if kind == "" {
			kind = "other"
		}
		out = append(out, Leftover{ID: r.ID, Kind: kind})
	}
	return out, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
