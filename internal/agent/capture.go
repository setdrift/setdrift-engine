// reads the cluster into a snapshot with the same pipeline as setdrift export, so secret values are removed right after collect, as the CLI does

package agent

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"setdrift.io/setdrift-engine/pkg/cloudread"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ProducerName is the producer every agent snapshot names
const ProducerName = "setdrift-agent"

// Capturer reads a cluster, or a directory of manifests in tests, into a snapshot
type Capturer struct {
	// the cluster collector, or a collect.FileSource in tests
	Collector collect.Collector
	// reads the nodes and the kube-system namespace, nil skips both, like in tests
	Dynamic dynamic.Interface
	// the name the snapshot gives the cluster
	ClusterName string
	// the agent's version, recorded as the producer
	Version string
	// SecretReferences adds the Secrets the objects name to each snapshot's inventory, set when the agent reads no Secret data
	SecretReferences bool

	mu sync.Mutex
	// the nodes' provider IDs as the last capture listed them, the cloud read finds the cluster's cloud and account from them
	providerIDs []string
}

// ProviderIDs gives back the nodes' provider IDs from the last capture, none before the first or when nodes cant be listed
func (c *Capturer) ProviderIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.providerIDs
}

// Capture takes the capture time and reads everything into a snapshot with a new UUIDv7
func (c *Capturer) Capture(ctx context.Context, at time.Time) (*snapshotv1alpha1.Snapshot, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	// pipeline.New sets up the stages export uses, the redactor first, its defined in pkg/pipeline/pipeline.go
	p := pipeline.New(c.Collector)
	p.SecretReferences = c.SecretReferences
	s, err := p.Run(ctx, snapshot.Meta{
		ID:         id.String(),
		CapturedAt: at,
		Cluster:    &snapshotv1alpha1.Cluster{Name: c.ClusterName},
		Producer:   &snapshotv1alpha1.Producer{Name: ProducerName, Version: c.Version},
	})
	if err != nil {
		return nil, err
	}
	// adding the nodes' shape as export does, leaving it out when nodes cant be listed
	if c.Dynamic != nil {
		if nodes, err := inventory.ListNodes(ctx, c.Dynamic); err == nil {
			if s.Inventory == nil {
				s.Inventory = &snapshotv1alpha1.Inventory{}
			}
			s.Inventory.Nodes = inventory.SummarizeNodes(nodes)
			s.Inventory.Profile = profile.AddNodes(s.Inventory.Profile, nodes)
			// invoking cloudread.ProviderIDs to keep the nodes' provider IDs for the cloud read, its defined in pkg/cloudread/discover.go
			c.mu.Lock()
			c.providerIDs = cloudread.ProviderIDs(nodes)
			c.mu.Unlock()
		}
	}
	return s, nil
}

// Fingerprint gives back the kube-system namespace's UID, fixed for the cluster's life, empty without a cluster
func (c *Capturer) Fingerprint(ctx context.Context) (string, error) {
	if c.Dynamic == nil {
		return "", nil
	}
	ns, err := c.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the kube-system namespace for the cluster fingerprint: %w", err)
	}
	return string(ns.GetUID()), nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
