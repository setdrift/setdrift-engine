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

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/cloudread"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// cloudReader is a connection to the cluster's cloud, made and checked before the cluster read
type cloudReader interface {
	// signal is the platform evidence that finding the cluster in its cloud gives
	signal() platform.Signal
	// readCloud reads what the cloud holds about the cluster into the snapshot, after the cluster read since it needs the snapshot
	readCloud(ctx context.Context, snap *snapshotv1alpha1.Snapshot) error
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

// cloudCluster is the cluster as its cloud knows it, found by pkg/cloudread
type cloudCluster = cloudread.Cluster

// providerIDs takes the nodes and gives back their provider IDs, invoking cloudread.ProviderIDs, its defined in pkg/cloudread/discover.go
func providerIDs(nodes []unstructured.Unstructured) []string { return cloudread.ProviderIDs(nodes) }

// gkeCluster takes the context's name, the region the evidence shows and the nodes' provider IDs, and gives back the GKE cluster --cloud reads
// each value comes from its flag, else the context gcloud writes, else the nodes, invoking cloudread.GKE, its defined in pkg/cloudread/discover.go
func (t clusterTarget) gkeCluster(contextName, region string, nodes func() []string) (cloudCluster, error) {
	cl := cloudCluster{Name: t.cloudCluster, Location: t.cloudLocation, Project: t.cloudProject}
	// checking if a setting GKE doesnt have was given, if so its a mistake rather than ignored
	if t.cloudResourceGroup != "" {
		return cl, errors.New("--cloud-resource-group is for AKS, this cluster is GKE")
	}
	return cloudread.GKE(cl, contextName, region, nodes, cloudread.Flags)
}

// aksCluster takes the nodes' provider IDs and gives back the AKS cluster as far as the flags and the nodes show it, and the resource group the nodes are in
// invoking cloudread.AKS, its defined in pkg/cloudread/discover.go
func (t clusterTarget) aksCluster(nodes func() []string) (cloudCluster, string) {
	return cloudread.AKS(cloudCluster{Name: t.cloudCluster, Location: t.cloudLocation, Project: t.cloudProject, ResourceGroup: t.cloudResourceGroup}, nodes)
}

// azureReader is the Azure connection for --cloud on AKS, checked before the cluster read so bad credentials fail early
type azureReader struct {
	// ARM, counting each read in rec
	arm     azureinventory.ARM
	rec     *cloudread.Recorder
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
	if err := azureinventory.Collect(ctx, r.arm, r.cluster, snap); err != nil {
		return err
	}
	// invoking cloudread.Result for what was read and how each call went, its defined in pkg/cloudread/snapshot.go
	snap.Inventory.CloudRead = cloudread.Result(r.rec, cloudread.ReaderCLI, cloudread.Azure, "", snap.GetCapturedAt().AsTime(), snap.Inventory)
	return nil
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
	rec := &cloudread.Recorder{}
	// invoking cloudread.RecordARM so every read from here on is counted, its defined in pkg/cloudread/record.go
	arm = cloudread.RecordARM(arm, rec)
	// invoking cloudread.FindAKS for what the flags didnt give, its defined in pkg/cloudread/discover.go
	cl, err := cloudread.FindAKS(ctx, arm, cl, nodeGroup, region, cloudread.Flags)
	if err != nil {
		return nil, err
	}
	r := &azureReader{arm: arm, rec: rec, location: cl.Location,
		cluster: azureinventory.Cluster{Subscription: cl.Project, ResourceGroup: cl.ResourceGroup, Name: cl.Name, NodeResourceGroup: nodeGroup}}
	// reading the cluster once, so bad credentials or a wrong name, group or subscription fail right here
	if err := azureinventory.ReadCluster(ctx, r.arm, r.cluster); err != nil {
		return nil, fmt.Errorf("--cloud: reading AKS cluster %s in resource group %s: %w", cl.Name, cl.ResourceGroup, err)
	}
	return r, nil
}

// gcpReader is the Google Cloud connection for --cloud on GKE, checked before the cluster read so bad credentials fail early
type gcpReader struct {
	// the Google API, counting each call in rec
	api     gcpinventory.API
	rec     *cloudread.Recorder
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
	if err := gcpinventory.Collect(ctx, r.api, r.cluster, snap); err != nil {
		return err
	}
	// invoking cloudread.Result for what was read and how each call went, its defined in pkg/cloudread/snapshot.go
	snap.Inventory.CloudRead = cloudread.Result(r.rec, cloudread.ReaderCLI, cloudread.GCP, "", snap.GetCapturedAt().AsTime(), snap.Inventory)
	return nil
}

// connectGCP takes the GKE cluster, signs in to Google Cloud and reads the cluster once, so bad credentials or a wrong cluster fail before the cluster read
// it signs in with Google's application default credentials, which gcloud auth application-default login writes
func connectGCP(ctx context.Context, cl cloudCluster) (*gcpReader, error) {
	ts, err := gcpinventory.DefaultTokens(ctx)
	if err != nil {
		return nil, fmt.Errorf("--cloud: signing in to Google Cloud, run gcloud auth application-default login: %w", err)
	}
	rec := &cloudread.Recorder{}
	// invoking cloudread.RecordGoogle so every call is counted, its defined in pkg/cloudread/record.go
	r := &gcpReader{api: cloudread.RecordGoogle(gcpinventory.NewAPI(ts), rec), rec: rec, cluster: gcpinventory.Cluster{Project: cl.Project, Location: cl.Location, Name: cl.Name}}
	// reading the cluster once, so bad credentials or a wrong name, location or project fail right here
	if err := gcpinventory.ReadCluster(ctx, r.api, r.cluster); err != nil {
		return nil, fmt.Errorf("--cloud: reading GKE cluster %s in %s, project %s: %w", cl.Name, cl.Location, cl.Project, err)
	}
	return r, nil
}

// awsReader is the AWS connection for --cloud on EKS, checked before the cluster read so bad credentials fail early
type awsReader struct {
	// the EKS, IAM and EC2 clients awsinventory reads with
	clients awsinventory.Clients
	// counts each call the clients make
	rec *cloudread.Recorder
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
	if err := awsinventory.Collect(ctx, r.clients, r.name, r.region, snap); err != nil {
		return err
	}
	// invoking cloudread.Result for what was read and how each call went, its defined in pkg/cloudread/snapshot.go
	snap.Inventory.CloudRead = cloudread.Result(r.rec, cloudread.ReaderCLI, cloudread.AWS, "", snap.GetCapturedAt().AsTime(), snap.Inventory)
	return nil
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
	// one client each for EKS, IAM and EC2, every call made is a read, invoking cloudread.RecordAWS to count each one, its defined in pkg/cloudread/record.go
	rec := &cloudread.Recorder{}
	r := &awsReader{
		clients: cloudread.RecordAWS(awsinventory.Clients{EKS: eks.NewFromConfig(cfg), IAM: iam.NewFromConfig(cfg), EC2: ec2.NewFromConfig(cfg)}, rec),
		rec:     rec,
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
