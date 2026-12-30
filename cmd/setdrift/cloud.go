// export --cloud, reading what the cluster's cloud holds about it, outside the cluster, on EKS, AKS and GKE
// the cloud is detected from the platform evidence, then the cluster is found in it, from the flags, the kubeconfig context or the nodes
// each cloud's reader sits behind cloudReader, and checks the credentials once before the cluster read so they fail fast

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// cloudReader is a connection to the cluster's cloud, made and checked before the cluster read
type cloudReader interface {
	// signal is the platform evidence that finding the cluster in its cloud gives
	signal() platform.Signal
	// readCloud reads what the cloud holds about the cluster into the snapshot, after the cluster read since it needs the snapshot
	readCloud(ctx context.Context, snap *snapshotv1alpha1.Snapshot) error
}

// cloudCluster is the cluster as its cloud knows it
type cloudCluster struct {
	// the cluster's name and its region or zone
	name, location string
	// the GCP project or Azure subscription, empty on AWS where the credentials name the account
	project string
	// the AKS cluster's resource group, empty elsewhere
	resourceGroup string
}

// connectCloud takes the kubeconfig context, the cluster's collector and the platform evidence so far, and connects to the cluster's cloud
// the cloud is the one --aws names, otherwise the one the evidence shows, EKS, AKS or GKE
func (t clusterTarget) connectCloud(ctx context.Context, kc *kubeContext, c *collect.ClusterCollector, class *platform.Classification) (cloudReader, error) {
	dist := platform.EKS
	// checking if --aws named the cloud, if not its the platform the evidence shows, when it shows one with some confidence
	if !t.onAWS {
		dist = platform.Unknown
		// checking if the evidence is confident and names a managed cluster --cloud reads
		if class.Confidence == platform.HighConfidence || class.Confidence == platform.MediumConfidence {
			// checking which distribution it is
			switch class.Distribution {
			case platform.EKS, platform.AKS, platform.GKE:
				dist = class.Distribution
			}
		}
	}
	// nodes reads the nodes' provider IDs once, when the context doesnt name the cluster, credentials that cant list nodes give none
	var ids []string
	nodes := func() []string {
		// checking if theyre not read yet and theres a cluster to read them from
		if ids == nil && c != nil {
			list, _ := inventory.ListNodes(ctx, c.Dynamic)
			ids = providerIDs(list)
		}
		return ids
	}
	// checking which cloud the cluster is in, each finds the cluster there its own way
	switch dist {
	case platform.EKS:
		// checking if a setting AWS doesnt have was given, if so its a mistake rather than ignored
		if t.cloudProject != "" || t.cloudResourceGroup != "" {
			return nil, errors.New("--cloud-project and --cloud-resource-group are for GKE and AKS, on EKS the account comes from your AWS credentials")
		}
		return t.connectAWS(ctx, kc)
	case platform.GKE:
		cl, err := t.gkeCluster(kc.name, class.Region, nodes)
		if err != nil {
			return nil, err
		}
		// invoking connectGCP to sign in and read the cluster once, its defined below
		return connectGCP(ctx, cl)
	case platform.AKS:
		cl, nodeGroup := t.aksCluster(nodes)
		// invoking connectAzure to sign in, find the cluster and read it once, its defined below
		return connectAzure(ctx, cl, nodeGroup, class.Region)
	}
	return nil, fmt.Errorf("--cloud reads the cloud of an EKS, AKS or GKE cluster, and this one looks like %s; if it is EKS, pass --aws to say so", class.Summary())
}

// providerIDs takes the nodes and gives back their provider IDs, like gce://<project>/<zone>/<instance>, skipping nodes without one
func providerIDs(nodes []unstructured.Unstructured) []string {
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

// gkeCluster takes the context's name, the region the evidence shows and the nodes' provider IDs, and gives back the GKE cluster --cloud reads
// each value comes from its flag, else the context gcloud writes, gke_<project>_<location>_<name>, else the nodes, which name the project only
func (t clusterTarget) gkeCluster(contextName, region string, nodes func() []string) (cloudCluster, error) {
	cl := cloudCluster{name: t.cloudCluster, location: t.cloudLocation, project: t.cloudProject}
	// checking if a setting GKE doesnt have was given, if so its a mistake rather than ignored
	if t.cloudResourceGroup != "" {
		return cl, errors.New("--cloud-resource-group is for AKS, this cluster is GKE")
	}
	// checking if the context is in gcloud's format, GKE names and projects have no underscores so it splits cleanly
	if parts := strings.Split(contextName, "_"); len(parts) == 4 && parts[0] == "gke" {
		cl.project = cmp.Or(cl.project, parts[1])
		cl.location = cmp.Or(cl.location, parts[2])
		cl.name = cmp.Or(cl.name, parts[3])
	}
	// checking if the project is still unknown, if so a node's provider id names it
	if cl.project == "" {
		// going through the provider ids for the first GCE one
		for _, id := range nodes() {
			// checking if its a GCE one, gce://<project>/<zone>/<instance>
			if rest, ok := strings.CutPrefix(id, "gce://"); ok {
				cl.project, _, _ = strings.Cut(rest, "/")
				break
			}
		}
	}
	cl.location = cmp.Or(cl.location, region)
	return cl, missing("GKE", map[string]string{"--cloud-cluster": cl.name, "--cloud-location": cl.location, "--cloud-project": cl.project}, "")
}

// aksCluster takes the nodes' provider IDs and gives back the AKS cluster as far as the flags and the nodes show it, and the resource group the nodes are in
// the provider IDs name the subscription and that group, the cluster's own group, name and location come from the flags, else from Azure in findAKS
// the nodes' group counts only when its in the subscription read, so a --cloud-project naming another doesnt match the nodes against it
func (t clusterTarget) aksCluster(nodes func() []string) (cloudCluster, string) {
	cl := cloudCluster{name: t.cloudCluster, location: t.cloudLocation, project: t.cloudProject, resourceGroup: t.cloudResourceGroup}
	sub, nodeGroup := "", ""
	// going through the provider ids for the first Azure one
	for _, id := range nodes() {
		// checking if its an Azure one, azure:///subscriptions/<subscription>/resourceGroups/<group>/providers/...
		if rest, ok := strings.CutPrefix(id, "azure://"); ok {
			parts := strings.Split(rest, "/")
			// going through the parts for the subscription and the resource group, each followed by its value
			for i := 0; i+1 < len(parts); i++ {
				// checking which part this is
				switch strings.ToLower(parts[i]) {
				case "subscriptions":
					sub = parts[i+1]
				case "resourcegroups":
					nodeGroup = parts[i+1]
				}
			}
			break
		}
	}
	cl.project = cmp.Or(cl.project, sub)
	// checking if the nodes are in another subscription than the one read, if so their group says nothing about it
	if !strings.EqualFold(cl.project, sub) {
		nodeGroup = ""
	}
	return cl, nodeGroup
}

// findAKS takes ARM, the cluster as far as aksCluster found it, the nodes' resource group and the region the evidence shows, and fills in what the flags didnt give
// Azure's list of the subscription's managed clusters says which one keeps its nodes in that group, by its nodeResourceGroup, so AKS's MC_ default and a custom group both work
// a cluster found that way must also be the one any --cloud-cluster or --cloud-resource-group names
func findAKS(ctx context.Context, arm azureinventory.ARM, cl cloudCluster, nodeGroup, region string) (cloudCluster, error) {
	hint := ""
	// checking if the flags leave the cluster unknown and the nodes say where to look, if so Azure is asked which cluster keeps its nodes there
	if (cl.resourceGroup == "" || cl.name == "" || cmp.Or(cl.location, region) == "") && cl.project != "" && nodeGroup != "" {
		found, location, err := azureinventory.FindByNodeGroup(ctx, arm, cl.project, nodeGroup)
		// checking if Azure named the cluster, and whether it agrees with the flags
		switch {
		case err != nil:
			hint = ", " + redact.Scrub(err)
		case cl.resourceGroup != "" && !strings.EqualFold(cl.resourceGroup, found.ResourceGroup), cl.name != "" && !strings.EqualFold(cl.name, found.Name):
			return cl, fmt.Errorf("--cloud: the nodes are in resource group %s, which AKS cluster %s in resource group %s keeps, not the cluster --cloud-cluster and --cloud-resource-group name",
				nodeGroup, found.Name, found.ResourceGroup)
		default:
			cl.resourceGroup, cl.name = found.ResourceGroup, found.Name
			cl.location = cmp.Or(cl.location, location)
		}
	}
	cl.location = cmp.Or(cl.location, region)
	return cl, missing("AKS", map[string]string{"--cloud-cluster": cl.name, "--cloud-location": cl.location,
		"--cloud-project": cl.project, "--cloud-resource-group": cl.resourceGroup}, hint)
}

// missing takes the cloud, each flag with the value found for it, and a hint, and gives back an error naming the flags still needed, nil when none are
func missing(cloud string, values map[string]string, hint string) error {
	var need []string
	// going through the flags in a fixed order, so the error reads the same every time
	for _, f := range []string{"--cloud-cluster", "--cloud-location", "--cloud-project", "--cloud-resource-group"} {
		// checking if the flag applies here and its value is still unknown
		if v, ok := values[f]; ok && v == "" {
			need = append(need, f)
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
	return fmt.Errorf("--cloud needs more about this %s cluster than the kubeconfig context and the nodes show%s: pass %s", cloud, hint, list)
}

// azureReader is the Azure connection for --cloud on AKS, checked before the cluster read so bad credentials fail early
type azureReader struct {
	arm     azureinventory.ARM
	cluster azureinventory.Cluster
	// the region, for the platform signal
	location string
}

// signal says the AKS cluster was found, strong evidence the cluster is AKS on Azure
func (r *azureReader) signal() platform.Signal {
	return platform.Signal{Source: "azure", Detail: "AKS cluster " + r.cluster.Name + " found with --cloud",
		Distribution: platform.AKS, Infrastructure: platform.Azure, Region: r.location, Weight: platform.Strong}
}

// readCloud reads the AKS settings and identities held in Azure into the snapshot
func (r *azureReader) readCloud(ctx context.Context, snap *snapshotv1alpha1.Snapshot) error {
	// invoking azureinventory.Collect, its defined in pkg/azureinventory/azureinventory.go
	return azureinventory.Collect(ctx, r.arm, r.cluster, snap)
}

// connectAzure takes the AKS cluster as far as the flags and nodes show it, the nodes' resource group and the region the evidence shows, and signs in to Azure
// it signs in the standard Azure way, environment variables, a workload or managed identity, or the az cli's login
func connectAzure(ctx context.Context, cl cloudCluster, nodeGroup, region string) (*azureReader, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("--cloud: signing in to Azure: %w", err)
	}
	// invoking newAzureReader to find and read the cluster, its defined below
	return newAzureReader(ctx, azureinventory.NewARM(cred), cl, nodeGroup, region)
}

// newAzureReader takes ARM, the AKS cluster as far as the flags and nodes show it, the nodes' resource group and the region, finds the rest of the cluster and reads it once
// bad credentials, a wrong cluster, or one that doesnt keep its nodes in the nodes' group fail here, before the cluster read
func newAzureReader(ctx context.Context, arm azureinventory.ARM, cl cloudCluster, nodeGroup, region string) (*azureReader, error) {
	// invoking findAKS for what the flags didnt give, its defined above
	cl, err := findAKS(ctx, arm, cl, nodeGroup, region)
	if err != nil {
		return nil, err
	}
	r := &azureReader{arm: arm, location: cl.location,
		cluster: azureinventory.Cluster{Subscription: cl.project, ResourceGroup: cl.resourceGroup, Name: cl.name, NodeResourceGroup: nodeGroup}}
	// reading the cluster once, so bad credentials or a wrong name, group or subscription fail right here
	if err := azureinventory.ReadCluster(ctx, r.arm, r.cluster); err != nil {
		return nil, fmt.Errorf("--cloud: reading AKS cluster %s in resource group %s: %w", cl.name, cl.resourceGroup, err)
	}
	return r, nil
}

// gcpReader is the Google Cloud connection for --cloud on GKE, checked before the cluster read so bad credentials fail early
type gcpReader struct {
	api     gcpinventory.API
	cluster gcpinventory.Cluster
}

// signal says the GKE cluster was found, strong evidence the cluster is GKE on Google Cloud
func (r *gcpReader) signal() platform.Signal {
	return platform.Signal{Source: "gcp", Detail: "GKE cluster " + r.cluster.Name + " found with --cloud",
		Distribution: platform.GKE, Infrastructure: platform.GCP, Region: r.cluster.Location, Weight: platform.Strong}
}

// readCloud reads the GKE settings and workload identity IAM held in Google Cloud into the snapshot
func (r *gcpReader) readCloud(ctx context.Context, snap *snapshotv1alpha1.Snapshot) error {
	// invoking gcpinventory.Collect, its defined in pkg/gcpinventory/gcpinventory.go
	return gcpinventory.Collect(ctx, r.api, r.cluster, snap)
}

// connectGCP takes the GKE cluster, signs in to Google Cloud and reads the cluster once, so bad credentials or a wrong cluster fail before the cluster read
// it signs in with Google's application default credentials, which gcloud auth application-default login writes
func connectGCP(ctx context.Context, cl cloudCluster) (*gcpReader, error) {
	ts, err := gcpinventory.DefaultTokens(ctx)
	if err != nil {
		return nil, fmt.Errorf("--cloud: signing in to Google Cloud, run gcloud auth application-default login: %w", err)
	}
	r := &gcpReader{api: gcpinventory.NewAPI(ts), cluster: gcpinventory.Cluster{Project: cl.project, Location: cl.location, Name: cl.name}}
	// reading the cluster once, so bad credentials or a wrong name, location or project fail right here
	if err := gcpinventory.ReadCluster(ctx, r.api, r.cluster); err != nil {
		return nil, fmt.Errorf("--cloud: reading GKE cluster %s in %s, project %s: %w", cl.name, cl.location, cl.project, err)
	}
	return r, nil
}

// awsReader is the AWS connection for --cloud on EKS, checked before the cluster read so bad credentials fail early
type awsReader struct {
	// the EKS, IAM and EC2 clients awsinventory reads with
	clients awsinventory.Clients
	// the EKS cluster's name and region
	name, region string
}

// signal says the EKS cluster was found, strong evidence the cluster is EKS on AWS
func (r *awsReader) signal() platform.Signal {
	return platform.Signal{Source: "aws", Detail: "EKS cluster " + r.name + " found with --cloud",
		Distribution: platform.EKS, Infrastructure: platform.AWS, Region: r.region, Weight: platform.Strong}
}

// readCloud reads the EKS settings held in AWS into the snapshot
func (r *awsReader) readCloud(ctx context.Context, snap *snapshotv1alpha1.Snapshot) error {
	// invoking awsinventory.Collect, its defined in pkg/awsinventory/awsinventory.go
	return awsinventory.Collect(ctx, r.clients, r.name, r.region, snap)
}

// connectAWS takes the kubeconfig context, loads AWS credentials and reads the EKS cluster once, so bad credentials or a wrong cluster fail before the cluster read
func (t clusterTarget) connectAWS(ctx context.Context, kc *kubeContext) (*awsReader, error) {
	// invoking awsTarget for the EKS name and region, from the flags or the kubeconfig, its defined below
	name, region, err := t.awsTarget(kc)
	if err != nil {
		return nil, err
	}
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(region)}
	// checking if the kubeconfig names an AWS profile and AWS_PROFILE isnt set, if so AWS is read as the identity the kubeconfig reads the cluster with
	// AWS_PROFILE always wins
	if kc.awsProfile != "" && os.Getenv("AWS_PROFILE") == "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(kc.awsProfile))
	}
	// loading the credentials the standard AWS way, from the environment, ~/.aws config and SSO, or instance roles
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("--cloud: %w", err)
	}
	// one client each for EKS, IAM and EC2, every call made is a read
	r := &awsReader{
		clients: awsinventory.Clients{EKS: eks.NewFromConfig(cfg), IAM: iam.NewFromConfig(cfg), EC2: ec2.NewFromConfig(cfg)},
		name:    name,
		region:  region,
	}
	// reading the EKS cluster once, so bad credentials or a wrong name or region fail right here
	if _, err := r.clients.EKS.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: &name}); err != nil {
		return nil, fmt.Errorf("--cloud: reading EKS cluster %s in %s: %w", name, region, err)
	}
	return r, nil
}

// awsTarget takes the kubeconfig context and gives back the EKS cluster name and region --cloud reads, from the flags if set, otherwise what the context shows
func (t clusterTarget) awsTarget(kc *kubeContext) (name, region string, err error) {
	name, region = cmp.Or(t.cloudCluster, kc.eksName), cmp.Or(t.cloudLocation, kc.eksRegion)
	// checking if either is still unknown, if so thats a terminal error asking for the flags
	if name == "" || region == "" {
		return "", "", errors.New("--cloud needs the EKS cluster's name and region, which the kubeconfig context does not show: pass --cloud-cluster and --cloud-location")
	}
	return name, region, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
