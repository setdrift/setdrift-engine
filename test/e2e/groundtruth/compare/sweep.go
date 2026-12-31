// picks the cloud resources of one run out of a cloud's listing, by the tags and descriptions the clouds wrote for the run's namespaces,
// by the uids of the run's own Services, by the names the run's Ingresses recorded, or on a per-run cluster by that cluster's own tag
// it never matches a broad name, so nothing a fixture made for itself or another run is picked
// a resource of the run whose kind the sweep cant delete is an error, never a resource left out
// the rules AWS adds to a shared security group for the run's Services are found only, see FoundOnly, the owner deletes them,
// on Azure azure-guard.sh takes only the run's addresses out of a shared security rule

package compare

import (
	"encoding/json"
	"net"
	"regexp"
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
	// NodeRG is the Azure fixture's node resource group, ClusterID the fixture's resource id as az aks show gives it,
	// and NodeRGManagedBy the group's managedBy as az group show gives it, which must be that cluster
	NodeRG, ClusterID, NodeRGManagedBy string
	// UIDs are the uids of the run's load balancer Services, which Azure and GKE name the Service's resources by
	UIDs []string
	// Names are the GCP resource names the run's Ingresses recorded in their annotations, by kind, see RecordKinds,
	// each matched only against a resource of its own kind
	Names map[string][]string
	// IPs are the addresses of the run's load balancer Services, which the Azure security rules of a Service name as their destination
	IPs []string
	// AutoCluster is the name of a per-run EKS Auto Mode cluster of this run, sd-gt-<run>-, whose load balancers carry eks:eks-cluster-name with it
	AutoCluster string
	// Fixture is the AWS fixture's name, which AutoCluster may never be
	Fixture string
}

// deleteOrder is the order the sweep deletes kinds in, a load balancer and its parts before what they use
var deleteOrder = []string{
	"service-attachment", "forwarding-rule", "target-proxy", "url-map", "listener-rule", "listener", "load-balancer", "target-group", "target-pool",
	"backend-service", "neg", "health-check", "security-group", "firewall",
	"private-link-service", "lb-rule", "lb-probe", "lb-frontend", "address", "disk", "snapshot", "sg-rule", "nsg-rule",
}

// FoundOnly are the kinds the sweep lists but never deletes, rules in an AWS security group the cluster shares with other Services, which the owner deletes
// an Azure nsg-rule isnt one, guard_gt_delete in azure-guard.sh removes only the run's addresses from it and deletes it only when none other is left
var FoundOnly = map[string]bool{"sg-rule": true}

// RecordKinds maps the ingress-gce annotation an Ingress records a name under to the sweep's kind of that name
// kubernetes/ingress-gce@v1.44.3 pkg/annotations, every name starts k8s, k8s-um- or k8s2-um- for a url map, pkg/utils/namer/namer.go and frontendnamer.go
// the static-ip annotation isnt recorded, it can name an address the user reserved, which the sweep must never delete
var RecordKinds = map[string]string{
	"url-map": "url-map", "target-proxy": "target-proxy", "https-target-proxy": "target-proxy",
	"forwarding-rule": "forwarding-rule", "https-forwarding-rule": "forwarding-rule",
}

// ParseRecord takes a record file's lines, uid <uid>, ip <address> and name <kind> <name>, into the sweep's input
func ParseRecord(in *SweepInput, b []byte) error {
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case f[0] == "uid" && len(f) == 2:
			in.UIDs = append(in.UIDs, f[1])
		case f[0] == "ip" && len(f) == 2 && net.ParseIP(f[1]) != nil:
			in.IPs = append(in.IPs, f[1])
		case f[0] == "name" && len(f) == 3 && slices.Contains(recordedKinds(), f[1]) && strings.HasPrefix(f[2], "k8s"):
			if in.Names == nil {
				in.Names = map[string][]string{}
			}
			in.Names[f[1]] = append(in.Names[f[1]], f[2])
		default:
			return Faultf("record line %d isnt uid <uid>, ip <address> or name <kind> <k8s name>", i+1)
		}
	}
	return nil
}

// recordedKinds are the kinds a record names, the values of RecordKinds
func recordedKinds() []string {
	var out []string
	for _, k := range RecordKinds {
		out = append(out, k)
	}
	return out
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
		return nil, Faultf("cloud %s isnt aws, azure or gcp", NameOf(in.Cloud))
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
			return nil, Faultf("%s is the run's but of a kind the sweep cant delete, it stops for the owner", NameOf(l.ID))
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
// PerRunAutoMode matches the name of an EKS Auto Mode cluster test/e2e/eks-auto.sh makes and deletes for one run, setdrift-e2e-auto-<run>
var PerRunAutoMode = regexp.MustCompile(`^setdrift-e2e-auto-[0-9]{10}[0-9a-f]{4}$`)

func sweepAWS(prefix string, in SweepInput) ([]Leftover, error) {
	var tags awsTagging
	if err := json.Unmarshal(in.Listing, &tags); err != nil {
		return nil, Within(err, "decoding the aws listing")
	}
	if in.AutoCluster != "" && (in.AutoCluster == in.Fixture || in.Fixture == "") {
		return nil, Faultf("the Auto Mode cluster %s is the fixture, or the fixture isnt named, so its tag would pick what the fixture made", NameOf(in.AutoCluster))
	}
	// only a cluster named for the run, or one test/e2e/eks-auto.sh made for a 6-way run and deletes after it, is all the run's,
	// any other cluster's tag could pick what someone else made
	if in.AutoCluster != "" && !strings.HasPrefix(in.AutoCluster, prefix) && !PerRunAutoMode.MatchString(in.AutoCluster) {
		return nil, Faultf("the Auto Mode cluster %s isnt named %s..., so it isnt the run's own", NameOf(in.AutoCluster), prefix)
	}
	var out []Leftover
	groups := map[string]bool{}
	for _, m := range tags.ResourceTagMappingList {
		for _, t := range m.Tags {
			run := awsRunTags[t.Key] && strings.HasPrefix(t.Value, prefix)
			auto := in.AutoCluster != "" && t.Key == awsAutoTag && t.Value == in.AutoCluster && strings.Contains(m.ResourceARN, ":elasticloadbalancing:")
			if run || auto {
				l := Leftover{ID: m.ResourceARN, Kind: awsKind(m.ResourceARN)}
				out = append(out, l)
				if l.Kind == "security-group" {
					groups[m.ResourceARN[strings.LastIndex(m.ResourceARN, "/")+1:]] = true
				}
				break
			}
		}
	}
	// a rule another group, like the nodes', has for a group of the run, which a controller added for the run's Service, found only
	for _, r := range tags.SecurityGroupRefs {
		if groups[r.ReferencedGroupID] && !groups[r.GroupID] {
			out = append(out, Leftover{ID: r.GroupID + "|" + r.ReferencedGroupID, Kind: "sg-rule"})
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
		return nil, Within(err, "decoding the gcp listing")
	}
	lbNames, err := lbNamesOf(in.UIDs)
	if err != nil {
		return nil, err
	}
	var out []Leftover
	for _, r := range rs {
		kind := gcpKind(r.SelfLink)
		// a recorded name picks only a resource of its own kind, and never an address, which the user may have reserved
		mine := kind != "address" && slices.Contains(in.Names[kind], r.Name)
		var desc map[string]any
		if json.Unmarshal([]byte(r.Description), &desc) == nil {
			for _, k := range gcpRunKeys {
				mine = mine || strings.HasPrefix(str(desc[k]), prefix)
			}
			mine = mine || (kind == "neg" && strings.HasPrefix(str(desc["namespace"]), prefix))
			// a PSC service attachment names its ServiceAttachment /namespaces/<ns>/serviceattachments/<name>,
			// kubernetes/ingress-gce@v1.44.3 pkg/utils/serviceattachment/svcattachmentdesc.go:32-36 and pkg/utils/descutils/utils.go:33-35
			mine = mine || (kind == "service-attachment" && strings.HasPrefix(str(desc["k8sResource"]), "/namespaces/"+prefix))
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
		{"/addresses/", "address"}, {"/disks/", "disk"}, {"/snapshots/", "snapshot"}, {"/serviceAttachments/", "service-attachment"},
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

// azureKind takes a resource type and gives back its kind in azureKinds, compared without case since Azure gives types in either, other when its none
func azureKind(t string) string {
	for k, v := range azureKinds {
		if strings.EqualFold(k, t) {
			return v
		}
	}
	return "other"
}

// inAzureGroup takes a resource id, a subscription id and a resource group and says whether the id is a resource of that group in that subscription,
// /subscriptions/<sub>/resourceGroups/<group>/<more>, compared without case from the start of the id, so a group of that name further along,
// or in another subscription, never passes
func inAzureGroup(id, sub, group string) bool {
	p := strings.SplitN(strings.ToLower(id), "/", 6)
	return sub != "" && group != "" && !strings.Contains(id, "..") && len(p) == 6 && p[0] == "" && p[1] == "subscriptions" &&
		p[2] == strings.ToLower(sub) && p[3] == "resourcegroups" && p[4] == strings.ToLower(group) && p[5] != ""
}

// azureNodeRGOwned says whether the node resource group is the one AKS manages for the fixture, whatever its name, and gives the fixture's subscription:
// its managedBy is the cluster's id, compared without case, and it isnt the cluster's own group or the group the e2e keeps
func azureNodeRGOwned(in SweepInput) (string, error) {
	// /subscriptions/<id>/resourceGroups/<group>/providers/Microsoft.ContainerService/managedClusters/<name>
	p := strings.Split(strings.ToLower(in.ClusterID), "/")
	if len(p) != 9 || p[0] != "" || p[1] != "subscriptions" || p[2] == "" || p[3] != "resourcegroups" || p[4] == "" ||
		p[5] != "providers" || p[6] != "microsoft.containerservice" || p[7] != "managedclusters" || p[8] == "" {
		return "", Faultf("cluster id %s isnt an AKS cluster's", NameOf(in.ClusterID))
	}
	if in.NodeRG == "" || strings.ContainsAny(in.NodeRG, "/ ") || strings.EqualFold(in.NodeRG, p[4]) || strings.EqualFold(in.NodeRG, "setdrift-e2e-testing-rg") {
		return "", Faultf("node resource group %s isnt a group of its own", NameOf(in.NodeRG))
	}
	if !strings.EqualFold(in.NodeRGManagedBy, in.ClusterID) {
		return "", Faultf("node resource group %s is managed by %s, not the fixture %s", NameOf(in.NodeRG), NameOf(in.NodeRGManagedBy), NameOf(p[8]))
	}
	return p[2], nil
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
	sub, err := azureNodeRGOwned(in)
	if err != nil {
		return nil, err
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
		NSGs []struct {
			ID    string `json:"id"`
			Rules []struct {
				Name     string   `json:"name"`
				Dest     string   `json:"destinationAddressPrefix"`
				DestList []string `json:"destinationAddressPrefixes"`
			} `json:"securityRules"`
		} `json:"nsgs"`
	}
	if err := json.Unmarshal(in.Listing, &listing); err != nil {
		return nil, Within(err, "decoding the azure listing")
	}
	if listing.Resources == nil || listing.LBs == nil || listing.NSGs == nil {
		return nil, Faultf("azure listing needs resources, lbs and nsgs, a missing one would read as nothing left")
	}
	inGroup := func(id string) bool { return inAzureGroup(id, sub, in.NodeRG) }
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
			return nil, Faultf("resource %s is tagged for the run but isnt in %s", NameOf(r.ID), NameOf(in.NodeRG))
		}
		out = append(out, Leftover{ID: r.ID, Kind: azureKind(r.Type)})
	}
	fes, err := lbNamesOf(in.UIDs)
	if err != nil {
		return nil, err
	}
	for _, lb := range listing.LBs {
		if !inGroup(lb.ID) {
			return nil, Faultf("load balancer %s isnt in %s", NameOf(lb.ID), NameOf(in.NodeRG))
		}
		parts := []struct {
			kind, sub string
			names     []azureLBPart
		}{{"lb-rule", "rule", lb.Rules}, {"lb-probe", "probe", lb.Probes}, {"lb-frontend", "frontend-ip", lb.Frontends}}
		for _, p := range parts {
			for _, n := range p.names {
				for _, fe := range fes {
					if OwnsPart(n.Name, fe) {
						out = append(out, Leftover{ID: lb.ID + "|" + p.sub + "|" + n.Name, Kind: p.kind})
						break
					}
				}
			}
		}
	}
	// a Service's security rules arent named by its uid, k8s-azure-lb_allow_IPv4_<hash of protocol, sources and ports>,
	// shared by every Service with those, kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/securitygroup/securityrule.go:44-71,
	// so a rule is the run's when its destination names an address of the run's Services, and the guard takes only those addresses out of it
	ips := map[string]bool{}
	for _, ip := range in.IPs {
		if net.ParseIP(ip) == nil {
			return nil, Faultf("an address of the record isnt an IP")
		}
		ips[ip] = true
	}
	for _, g := range listing.NSGs {
		if !inGroup(g.ID) {
			return nil, Faultf("network security group %s isnt in %s", NameOf(g.ID), NameOf(in.NodeRG))
		}
		for _, r := range g.Rules {
			if !strings.HasPrefix(r.Name, "k8s-azure-lb_") {
				continue
			}
			for _, d := range append([]string{r.Dest}, r.DestList...) {
				if ips[d] {
					out = append(out, Leftover{ID: g.ID + "|rule|" + r.Name, Kind: "nsg-rule"})
					break
				}
			}
		}
	}
	return out, nil
}

// lbNamesOf takes the run's Service uids and gives back each one's LBName, refusing anything that isnt a uid, which could match a broad name
func lbNamesOf(uids []string) ([]string, error) {
	var out []string
	for _, u := range uids {
		if !uidPattern.MatchString(u) {
			return nil, Faultf("a uid of the record isnt a Service uid")
		}
		out = append(out, LBName(u))
	}
	return out, nil
}

// uidPattern is a Kubernetes object uid
var uidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
