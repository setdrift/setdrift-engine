// picks the cloud resources of one run out of a cloud's listing, by the tags and descriptions the clouds wrote for the run's namespaces,
// by the uids of the run's own Services, by the names the run's Ingresses recorded, or on a per-run cluster by that cluster's own tag
// it never matches a broad name, so nothing a fixture made for itself or another run is picked
// a resource of the run whose kind the sweep cant delete is an error, never a resource left out

package compare

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Leftover is one cloud resource of the run, with its kind for the delete order and deadline
type Leftover struct {
	// ID is the ARN, selfLink or Azure resource id, for a part of an Azure load balancer the load balancer's id, the part's kind and its name, joined by |
	ID string
	// Kind is one of deleteOrder
	Kind string
}

// SweepInput is what the sweep picks from, the cloud's listing and what the run recorded before its namespaces went
type SweepInput struct {
	// Cloud is aws, azure or gcp, Run the run's id
	Cloud, Run string
	// Listing is what the cloud's CLI printed, see SweepSelect
	Listing []byte
	// NodeRG is the Azure fixture's node resource group
	NodeRG string
	// UIDs are the uids of the run's load balancer Services, which Azure and GKE name the Service's resources by
	UIDs []string
	// Names are the GCP resource names the run's Ingresses recorded in their annotations, like the url map
	Names []string
	// AutoCluster is the name of a per-run EKS Auto Mode cluster of this run, whose load balancers carry eks:eks-cluster-name with it
	AutoCluster string
	// Fixture is the AWS fixture's name, which AutoCluster may never be
	Fixture string
}

// deleteOrder is the order the sweep deletes kinds in, a load balancer and its parts before what they use
var deleteOrder = []string{
	"forwarding-rule", "target-proxy", "url-map", "listener-rule", "listener", "load-balancer", "target-group", "target-pool",
	"backend-service", "neg", "health-check", "security-group", "firewall",
	"private-link-service", "lb-rule", "lb-probe", "lb-frontend", "address", "disk", "snapshot",
}

// SweepSelect takes what the sweep picks from and gives back the run's resources in delete order
// AWS takes resourcegroupstaggingapi get-resources, GCP a JSON list of compute resources each with its kind added,
// Azure {"resources": az resource list, "lbs": az network lb list}
func SweepSelect(in SweepInput) ([]Leftover, error) {
	if err := CheckRunID(in.Run); err != nil {
		return nil, err
	}
	p := Prefix(in.Run)
	var out []Leftover
	var err error
	switch in.Cloud {
	case "aws":
		out, err = sweepAWS(p, in)
	case "gcp":
		out, err = sweepGCP(p, in)
	case "azure":
		out, err = sweepAzure(p, in)
	default:
		return nil, fmt.Errorf("cloud %q", in.Cloud)
	}
	if err != nil {
		return nil, err
	}
	rank := map[string]int{}
	for i, k := range deleteOrder {
		rank[k] = i
	}
	for _, l := range out {
		if _, ok := rank[l.Kind]; !ok {
			return nil, fmt.Errorf("%s is the run's but of a kind the sweep cant delete, it stops for the owner", l.ID)
		}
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

// awsAutoTag is the tag EKS Auto Mode puts on what it creates, with the cluster's name
// https://docs.aws.amazon.com/eks/latest/userguide/auto-cluster-iam-role.html read 2026-12-29, the cluster role's aws:RequestTag/eks:eks-cluster-name
// the docs name no tag for the Service or Ingress, so only a per-run cluster, all of whose load balancers are the run's, is swept by it
const awsAutoTag = "eks:eks-cluster-name"

// sweepAWS takes the run's prefix and a tagging listing and picks every resource with a run tag whose namespace starts with the prefix,
// and on a per-run Auto Mode cluster every load balancer, listener and target group tagged with that cluster, never its security groups
func sweepAWS(prefix string, in SweepInput) ([]Leftover, error) {
	var tags awsTagging
	if err := json.Unmarshal(in.Listing, &tags); err != nil {
		return nil, fmt.Errorf("aws listing: %w", err)
	}
	if in.AutoCluster != "" && (in.AutoCluster == in.Fixture || in.Fixture == "") {
		return nil, fmt.Errorf("the Auto Mode cluster %q is the fixture, or the fixture isnt named, so its tag would pick what the fixture made", in.AutoCluster)
	}
	var out []Leftover
	for _, m := range tags.ResourceTagMappingList {
		for _, t := range m.Tags {
			run := awsRunTags[t.Key] && strings.HasPrefix(t.Value, prefix)
			auto := in.AutoCluster != "" && t.Key == awsAutoTag && t.Value == in.AutoCluster && strings.Contains(m.ResourceARN, ":elasticloadbalancing:")
			if run || auto {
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
	case strings.Contains(arn, ":listener-rule/"):
		return "listener-rule"
	case strings.Contains(arn, ":listener/"):
		return "listener"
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

// the description keys GKE and ingress-gce write the Service, Ingress or claim a resource was made for under, as JSON
// kubernetes/ingress-gce@v1.44.3 pkg/loadbalancers/l7.go:495-504 for an Ingress's forwarding rules and target proxies, pkg/utils/description.go:27 for backend services
var gcpRunKeys = []string{"kubernetes.io/service-name", "networking.gke.io/service-name", "kubernetes.io/ingress-name", "kubernetes.io/created-for/pvc/namespace", "kubernetes.io/created-for/volumesnapshot/namespace"}

// sweepGCP takes the run's prefix and a list of compute resources and picks those whose description names a namespace of the run,
// a NEG whose description names one, kubernetes/ingress-gce@v1.44.3 pkg/utils/negdescription.go:37-42, those named for a Service of the run,
// a<uid> as cloud-provider-gcp names an L4 load balancer's parts, and the url maps and target proxies the run's Ingresses recorded
func sweepGCP(prefix string, in SweepInput) ([]Leftover, error) {
	var rs []struct {
		Name        string `json:"name"`
		SelfLink    string `json:"selfLink"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(in.Listing, &rs); err != nil {
		return nil, fmt.Errorf("gcp listing: %w", err)
	}
	var lbNames []string
	for _, u := range in.UIDs {
		u = strings.ReplaceAll(u, "-", "")
		if len(u) < 31 {
			return nil, fmt.Errorf("uid %q isnt a Service uid", u)
		}
		lbNames = append(lbNames, "a"+u[:31])
	}
	var out []Leftover
	for _, r := range rs {
		kind := gcpKind(r.SelfLink)
		mine := slices.Contains(in.Names, r.Name)
		var desc map[string]any
		if json.Unmarshal([]byte(r.Description), &desc) == nil {
			for _, k := range gcpRunKeys {
				mine = mine || strings.HasPrefix(str(desc[k]), prefix)
			}
			mine = mine || (kind == "neg" && strings.HasPrefix(str(desc["namespace"]), prefix))
		}
		for _, n := range lbNames {
			mine = mine || strings.Contains(r.Name, n)
		}
		if mine {
			out = append(out, Leftover{ID: r.SelfLink, Kind: kind})
		}
	}
	return out, nil
}

// gcpKind takes a resource's selfLink and gives back the sweep's kind
func gcpKind(link string) string {
	for _, kv := range [][2]string{
		{"/forwardingRules/", "forwarding-rule"}, {"/targetHttpProxies/", "target-proxy"}, {"/targetHttpsProxies/", "target-proxy"},
		{"/urlMaps/", "url-map"}, {"/targetPools/", "target-pool"}, {"/backendServices/", "backend-service"},
		{"/networkEndpointGroups/", "neg"}, {"/healthChecks/", "health-check"}, {"/firewalls/", "firewall"},
		{"/addresses/", "address"}, {"/disks/", "disk"}, {"/snapshots/", "snapshot"},
	} {
		if strings.Contains(link, kv[0]) {
			return kv[1]
		}
	}
	return "other"
}

// azureKinds are the resource types the sweep deletes, by the tags that name the Service or claim they were made for
// k8s-azure-service on a public IP, consts.go:374, k8s-azure-owner-service on a Private Link service, consts.go:582 and azure_privatelinkservice.go:663-667,
// both namespace/name, azure_standard.go:311-313, kubernetes-sigs/cloud-provider-azure@v1.37.7
var azureKinds = map[string]string{
	"Microsoft.Network/publicIPAddresses": "address", "Microsoft.Network/privateLinkServices": "private-link-service",
	"Microsoft.Compute/disks": "disk", "Microsoft.Compute/snapshots": "snapshot",
}

// azureLBPart is a named part of an Azure load balancer, a rule, probe or frontend
type azureLBPart struct {
	Name string `json:"name"`
}

// sweepAzure takes the run's prefix and the node resource group's resources and load balancers, and picks addresses, Private Link services,
// disks and snapshots tagged for a namespace of the run, and the rules, probes and frontends of the shared kubernetes and kubernetes-internal
// load balancers named for a Service of the run, a<uid>, never the load balancers themselves, which other Services use
// it refuses a resource outside the node resource group, which the azure guard would refuse to delete anyway
func sweepAzure(prefix string, in SweepInput) ([]Leftover, error) {
	if in.NodeRG == "" || !strings.HasPrefix(strings.ToUpper(in.NodeRG), "MC_") {
		return nil, fmt.Errorf("node resource group %q isnt an MC_ group", in.NodeRG)
	}
	var listing struct {
		Resources []struct {
			ID   string            `json:"id"`
			Type string            `json:"type"`
			Tags map[string]string `json:"tags"`
		} `json:"resources"`
		LBs []struct {
			ID        string        `json:"id"`
			Frontends []azureLBPart `json:"frontendIPConfigurations"`
			Rules     []azureLBPart `json:"loadBalancingRules"`
			Probes    []azureLBPart `json:"probes"`
		} `json:"lbs"`
	}
	if err := json.Unmarshal(in.Listing, &listing); err != nil {
		return nil, fmt.Errorf("azure listing: %w", err)
	}
	if listing.Resources == nil || listing.LBs == nil {
		return nil, errors.New("azure listing needs both resources and lbs, a missing one would read as nothing left")
	}
	inGroup := func(id string) bool {
		return strings.Contains(strings.ToLower(id), "/resourcegroups/"+strings.ToLower(in.NodeRG)+"/")
	}
	var out []Leftover
	for _, r := range listing.Resources {
		mine := strings.HasPrefix(r.Tags["kubernetes.io-created-for-pvc-namespace"], prefix) || strings.HasPrefix(r.Tags["kubernetes.io-created-for-volumesnapshot-namespace"], prefix)
		// an address can serve several Services, listed comma separated, its the run's only when every one is
		for _, tag := range []string{"k8s-azure-service", "k8s-azure-owner-service"} {
			if svcs := r.Tags[tag]; svcs != "" {
				all := true
				for _, s := range strings.Split(svcs, ",") {
					all = all && strings.HasPrefix(strings.TrimSpace(s), prefix)
				}
				mine = mine || all
			}
		}
		if !mine {
			continue
		}
		if !inGroup(r.ID) {
			return nil, fmt.Errorf("resource %s is tagged for the run but isnt in %s", r.ID, in.NodeRG)
		}
		kind := azureKinds[r.Type]
		if kind == "" {
			kind = "other"
		}
		out = append(out, Leftover{ID: r.ID, Kind: kind})
	}
	var fes []string
	for _, u := range in.UIDs {
		if u = strings.ReplaceAll(u, "-", ""); len(u) < 32 {
			return nil, fmt.Errorf("uid %q isnt a Service uid", u)
		}
		fes = append(fes, "a"+u)
	}
	for _, lb := range listing.LBs {
		if !inGroup(lb.ID) {
			return nil, fmt.Errorf("load balancer %s isnt in %s", lb.ID, in.NodeRG)
		}
		parts := []struct {
			kind, sub string
			names     []azureLBPart
		}{{"lb-rule", "rule", lb.Rules}, {"lb-probe", "probe", lb.Probes}, {"lb-frontend", "frontend-ip", lb.Frontends}}
		for _, p := range parts {
			for _, n := range p.names {
				for _, fe := range fes {
					if strings.HasPrefix(n.Name, fe) {
						out = append(out, Leftover{ID: lb.ID + "|" + p.sub + "|" + n.Name, Kind: p.kind})
						break
					}
				}
			}
		}
	}
	return out, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
