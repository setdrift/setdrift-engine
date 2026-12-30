// the largest snapshots the gatekeeper's contract takes, in the shapes that cost its memory the most, for test/e2e/split-load.sh

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// room is what a snapshot keeps under the contract's limit for what sealing adds to it
const room = 64 << 10

// shapes are what a load snapshot is filled with, each gives the i-th object and whether to stop before the limit
var shapes = map[string]func(i int) *snapshotv1alpha1.Resource{
	// the largest real-looking snapshot measured: ConfigMaps as large as a manifest may be, base64 of base64 of base64 text, which reads the most for its size
	"encoded": func(i int) *snapshotv1alpha1.Resource {
		return configMap(i, thrice(prose((contract.MaxManifest-256)*27/64)))
	},
	// the same size of plain text, the manifests filling the limit exactly
	"plain": func(i int) *snapshotv1alpha1.Resource {
		return configMap(i, prose(contract.MaxManifest-contract.MaxManifest/16))
	},
	// as many small objects as the contract takes, what a massive cluster looks like, each sized so the two limits are met together
	"many": func(i int) *snapshotv1alpha1.Resource { return configMap(i, prose(48)) },
}

func load(shape string) {
	if k, ok := scaleOf(shape); ok {
		send(enterpriseSnapshot(k), 30*time.Minute)
		return
	}
	object, ok := shapes[shape]
	if !ok {
		fmt.Fprintln(os.Stderr, "splittest load <encoded|plain|many|large-enterprise>")
		os.Exit(2)
	}
	send(fill(object), 30*time.Minute)
}

// fill gives a snapshot of the objects object makes, as many as the contract takes, the last bytes filled with smaller plain ones
func fill(object func(int) *snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	s := &snapshotv1alpha1.Snapshot{
		Id: uuid.Must(uuid.NewV7()).String(), CapturedAt: timestamppb.Now(),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.0.0-crafted"},
	}
	left := contract.MaxDecompressed - room - proto.Size(s)
	add := func(r *snapshotv1alpha1.Resource) bool {
		// the field's tag and length, at most 6 bytes, go on top of the message's own size
		n := proto.Size(r) + 6
		if n > left || len(s.Resources) >= contract.MaxObjects {
			return false
		}
		left -= n
		s.Resources = append(s.Resources, r)
		return true
	}
	for i := 0; add(object(i)); i++ {
	}
	for size := 1 << 20; size >= 1<<10; size /= 2 {
		add(configMap(len(s.Resources), prose(size)))
	}
	return s
}

func configMap(i int, value string) *snapshotv1alpha1.Resource {
	name := fmt.Sprintf("web-%06d", i)
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "shop"}, "data": map[string]any{"blob": value}})
	if err != nil {
		panic(err)
	}
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: name, ManifestJson: string(b)}
}

// prose gives back n bytes of settings text with nothing secret or encoded in it
func prose(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %d of the shop's settings, region us-east-1, owner team-%d\n", i, i%1000)
	}
	return b.String()[:n]
}

// thrice gives back base64 of base64 of base64 of s, the deepest a value can be read and pass
func thrice(s string) string {
	for range 3 {
		s = base64.StdEncoding.EncodeToString([]byte(s))
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
