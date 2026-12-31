// Package cloudread finds a cluster in its cloud and reads what the cloud holds about it, read-only, for export --cloud and the agent
// both share it, so the CLI and the agent find the cluster the same way and record each call the same way
// it reads through pkg/awsinventory, pkg/azureinventory and pkg/gcpinventory, and adds no call of its own
package cloudread

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// Cluster is the cluster as its cloud knows it
type Cluster struct {
	// the cluster's name and its region or zone
	Name, Location string
	// the GCP project or Azure subscription, empty on AWS where the credentials name the account
	Project string
	// the AKS cluster's resource group, empty elsewhere
	ResourceGroup string
}

// Names are what the caller calls each setting, so an error names the flag or the value to set
type Names struct {
	// what starts an error, like --cloud
	Prefix string
	// where the values came from, for the error naming those still needed
	Source string
	// the verb before the names still needed, like pass or set
	Verb string
	// the names of the cluster, location, project and resource group settings
	Cluster, Location, Project, ResourceGroup string
}

// Flags are export's names for the settings
var Flags = Names{Prefix: "--cloud", Source: "the kubeconfig context and the nodes", Verb: "pass",
	Cluster: "--cloud-cluster", Location: "--cloud-location", Project: "--cloud-project", ResourceGroup: "--cloud-resource-group"}

// Values are the agent chart's names for the settings, each the flag's name as a value
var Values = Names{Prefix: "cloud", Source: "the chart's values and the nodes", Verb: "set",
	Cluster: "cloud.cluster", Location: "cloud.location", Project: "cloud.project", ResourceGroup: "cloud.resourceGroup"}

// ProviderIDs takes the nodes and gives back their provider IDs, like gce://<project>/<zone>/<instance>, skipping nodes without one
func ProviderIDs(nodes []unstructured.Unstructured) []string {
	out := []string{}
	// going through the nodes, keeping each one's provider id
	for _, n := range nodes {
		// checking if the node has one, kind and bare metal nodes dont
		if id, _, _ := unstructured.NestedString(n.Object, "spec", "providerID"); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// GKE takes the cluster as far as the settings give it, the kubeconfig context's name, the region the evidence shows and the nodes' provider IDs, and gives back the GKE cluster to read
// each value comes from its setting, else the context gcloud writes, gke_<project>_<location>_<name>, else the nodes, which name the project only
func GKE(cl Cluster, contextName, region string, nodes func() []string, n Names) (Cluster, error) {
	// checking if the context is in gcloud's format, GKE names and projects have no underscores so it splits cleanly
	if parts := strings.Split(contextName, "_"); len(parts) == 4 && parts[0] == "gke" {
		cl.Project = cmp.Or(cl.Project, parts[1])
		cl.Location = cmp.Or(cl.Location, parts[2])
		cl.Name = cmp.Or(cl.Name, parts[3])
	}
	// checking if the project is still unknown, if so a node's provider id names it
	if cl.Project == "" {
		// going through the provider ids for the first GCE one
		for _, id := range nodes() {
			// checking if its a GCE one, gce://<project>/<zone>/<instance>
			if rest, ok := strings.CutPrefix(id, "gce://"); ok {
				cl.Project, _, _ = strings.Cut(rest, "/")
				break
			}
		}
	}
	cl.Location = cmp.Or(cl.Location, region)
	return cl, missing("GKE", n, "", setting{n.Cluster, cl.Name}, setting{n.Location, cl.Location}, setting{n.Project, cl.Project})
}

// AKS takes the cluster as far as the settings give it and the nodes' provider IDs, and gives back the AKS cluster as far as the settings and the nodes show it, and the resource group the nodes are in
// the provider IDs name the subscription and that group, the cluster's own group, name and location come from the settings, else from Azure in FindAKS
// the nodes' group counts only when its in the subscription read, so a setting naming another subscription doesnt match the nodes against it
func AKS(cl Cluster, nodes func() []string) (Cluster, string) {
	sub, nodeGroup := "", ""
	// going through the provider ids for the first Azure one
	for _, id := range nodes() {
		// checking if its an Azure one, azure:///subscriptions/<subscription>/resourceGroups/<group>/providers/...
		if rest, ok := strings.CutPrefix(id, "azure://"); ok {
			sub, nodeGroup = AzureNode(rest)
			break
		}
	}
	cl.Project = cmp.Or(cl.Project, sub)
	// checking if the nodes are in another subscription than the one read, if so their group says nothing about it
	if !strings.EqualFold(cl.Project, sub) {
		nodeGroup = ""
	}
	return cl, nodeGroup
}

// AzureNode takes an Azure provider ID after azure://, and gives back the subscription and resource group it names
func AzureNode(id string) (subscription, group string) {
	parts := strings.Split(id, "/")
	// going through the parts for the subscription and the resource group, each followed by its value
	for i := 0; i+1 < len(parts); i++ {
		// checking which part this is
		switch strings.ToLower(parts[i]) {
		case "subscriptions":
			subscription = parts[i+1]
		case "resourcegroups":
			group = parts[i+1]
		}
	}
	return subscription, group
}

// FindAKS takes ARM, the cluster as far as AKS found it, the nodes' resource group and the region the evidence shows, and fills in what the settings didnt give
// Azure's list of the subscription's managed clusters says which one keeps its nodes in that group, by its nodeResourceGroup, so AKS's MC_ default and a custom group both work
// a cluster found that way must also be the one any cluster or resource group setting names
func FindAKS(ctx context.Context, arm azureinventory.ARM, cl Cluster, nodeGroup, region string, n Names) (Cluster, error) {
	hint := ""
	// checking if the settings leave the cluster unknown and the nodes say where to look, if so Azure is asked which cluster keeps its nodes there
	if (cl.ResourceGroup == "" || cl.Name == "" || cmp.Or(cl.Location, region) == "") && cl.Project != "" && nodeGroup != "" {
		found, location, err := azureinventory.FindByNodeGroup(ctx, arm, cl.Project, nodeGroup)
		// checking if Azure named the cluster, and whether it agrees with the settings
		switch {
		case err != nil:
			hint = ", " + redact.Scrub(err)
		case cl.ResourceGroup != "" && !strings.EqualFold(cl.ResourceGroup, found.ResourceGroup), cl.Name != "" && !strings.EqualFold(cl.Name, found.Name):
			return cl, fmt.Errorf("%s: the nodes are in resource group %s, which AKS cluster %s in resource group %s keeps, not the cluster %s and %s name",
				n.Prefix, nodeGroup, found.Name, found.ResourceGroup, n.Cluster, n.ResourceGroup)
		default:
			cl.ResourceGroup, cl.Name = found.ResourceGroup, found.Name
			cl.Location = cmp.Or(cl.Location, location)
		}
	}
	cl.Location = cmp.Or(cl.Location, region)
	return cl, missing("AKS", n, hint, setting{n.Cluster, cl.Name}, setting{n.Location, cl.Location},
		setting{n.Project, cl.Project}, setting{n.ResourceGroup, cl.ResourceGroup})
}

// setting is one setting's name and the value found for it
type setting struct{ name, value string }

// missing takes the cloud, the names, a hint and each setting with the value found for it, in the order to name them, and gives back an error naming the settings still needed, nil when none are
func missing(cloud string, n Names, hint string, settings ...setting) error {
	var need []string
	// going through the settings in the order given, so the error reads the same every time
	for _, s := range settings {
		// checking if its value is still unknown
		if s.value == "" {
			need = append(need, s.name)
		}
	}
	if len(need) == 0 {
		return nil
	}
	list := need[len(need)-1]
	// checking if theres more than one, if so theyre joined with commas and a last and
	if len(need) > 1 {
		list = strings.Join(need[:len(need)-1], ", ") + " and " + list
	}
	return fmt.Errorf("%s needs more about this %s cluster than %s show%s: %s %s", n.Prefix, cloud, n.Source, hint, n.Verb, list)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
