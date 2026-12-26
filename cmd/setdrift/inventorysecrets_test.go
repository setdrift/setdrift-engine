// tests which fields of a cloud inventory reach the files export and translate write, so a field a cloud read starts keeping is written only when someone says so

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// marked fills every string in a message, and in each message under it, with a value naming its field, like VALmark_iam_roles_arn_, so a value found in a written file says which field it came from
// a list gets one item and a bool is true, so the code reading the message takes every branch it can
func marked(m protoreflect.Message, path string) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		name := path + string(f.Name())
		switch {
		case f.IsMap():
			// no inventory field is a map today, a new one is filled by hand when it is
		case f.IsList() && f.Kind() == protoreflect.StringKind:
			m.Mutable(f).List().Append(protoreflect.ValueOfString(mark(name)))
		case f.IsList() && f.Kind() == protoreflect.MessageKind:
			l := m.Mutable(f).List()
			item := l.NewElement()
			marked(item.Message(), name+"_")
			l.Append(item)
		case f.Kind() == protoreflect.StringKind:
			m.Set(f, protoreflect.ValueOfString(mark(name)))
		case f.Kind() == protoreflect.BoolKind:
			m.Set(f, protoreflect.ValueOfBool(true))
		case f.Kind() == protoreflect.MessageKind:
			marked(m.Mutable(f).Message(), name+"_")
		}
	}
}

// mark gives back the value marked writes for a field
func mark(field string) string { return "VALmark_" + field + "_" }

// markRE finds the values marked wrote, in any file
var markRE = regexp.MustCompile(`VALmark_[a-z_]+?_(?:[^a-z_]|$)`)

// cloudCase is one cloud's inventory, its ServiceAccount's annotation, and the platform it translates to
type cloudCase struct {
	from, to platform.Distribution
	// fill sets the inventory, marked, with what ties it to the ServiceAccount, and gives back the annotation the ServiceAccount carries
	fill func(*snapshotv1alpha1.Inventory) (key, value string)
	// written are the inventory fields whose values reach a written file, by the path marked gives each
	written []string
}

// check that only the listed fields of each cloud's inventory reach any file export or translate writes
// every string field is filled with a value naming it, the export and a translation to another cloud are written, and each file is searched for those values
// a field missing from written fails the test: if its value is safe to write, add it; if it could hold a secret, keep it out of the output
func TestInventoryFieldsWritten(t *testing.T) {
	cases := []cloudCase{
		{from: platform.EKS, to: platform.GKE, fill: func(inv *snapshotv1alpha1.Inventory) (string, string) {
			inv.Aws = &snapshotv1alpha1.AwsInventory{}
			marked(inv.Aws.ProtoReflect(), "")
			role := "arn:aws:iam::111122223333:role/orders"
			inv.Aws.IamRoles[0].Arn = role
			inv.Aws.PodIdentityAssociations[0].Namespace, inv.Aws.PodIdentityAssociations[0].ServiceAccount, inv.Aws.PodIdentityAssociations[0].RoleArn = "shop", "cart", role
			inv.Aws.IamRoles[0].Statements[0].Effect = "Allow"
			return "eks.amazonaws.com/role-arn", role
		}, written: []string{
			"addons_name", "addons_service_account_role_arn", "addons_version", "cluster_name", "errors", "iam_roles_statements_actions",
			"iam_roles_statements_condition", "iam_roles_statements_not_actions", "iam_roles_statements_not_resources",
			"iam_roles_statements_policy", "iam_roles_statements_resources", "oidc_issuer", "region",
		}},
		{from: platform.AKS, to: platform.EKS, fill: func(inv *snapshotv1alpha1.Inventory) (string, string) {
			inv.Azure = &snapshotv1alpha1.AzureInventory{}
			marked(inv.Azure.ProtoReflect(), "")
			id := "00000000-0000-0000-0000-0000000000aa"
			inv.Azure.ManagedIdentities[0].ClientId = id
			inv.Azure.ManagedIdentities[0].ServiceAccounts = []string{"shop/orders"}
			return "azure.workload.identity/client-id", id
		}, written: []string{
			"addons", "errors", "kubernetes_version", "managed_identities_federated_credentials_audiences",
			"managed_identities_federated_credentials_name", "managed_identities_federated_credentials_subject",
			"managed_identities_name", "managed_identities_resource_group", "managed_identities_role_assignments_actions",
			"managed_identities_role_assignments_data_actions", "managed_identities_role_assignments_not_actions",
			"managed_identities_role_assignments_not_data_actions", "managed_identities_role_assignments_role",
			"managed_identities_role_assignments_scope", "network_dataplane", "network_dns_service_ip", "network_outbound_type",
			"network_plugin", "network_plugin_mode", "network_pod_cidr", "network_policy", "network_service_cidr", "node_pools_mode",
			"node_pools_name", "node_pools_os_type", "node_pools_vm_size", "node_pools_zones", "sku_tier",
		}},
		{from: platform.GKE, to: platform.AKS, fill: func(inv *snapshotv1alpha1.Inventory) (string, string) {
			inv.Gcp = &snapshotv1alpha1.GcpInventory{}
			marked(inv.Gcp.ProtoReflect(), "")
			email := "orders@example-project.iam.gserviceaccount.com"
			inv.Gcp.GoogleServiceAccounts[0].Email = email
			inv.Gcp.GoogleServiceAccounts[0].ServiceAccounts = []string{"shop/orders"}
			return "iam.gke.io/gcp-service-account", email
		}, written: []string{
			"direct_grants_role", "direct_grants_service_account", "errors", "google_service_accounts_project_roles",
			"google_service_accounts_workload_identity_users", "kubernetes_version", "network_datapath_provider", "network_network",
			"network_network_policy", "network_pod_cidr", "network_service_cidr", "network_subnetwork", "node_pools_locations",
			"node_pools_machine_type", "node_pools_name", "project_id", "release_channel", "workload_pool",
		}},
	}
	for _, c := range cases {
		t.Run(string(c.from), func(t *testing.T) {
			inv := &snapshotv1alpha1.Inventory{}
			key, value := c.fill(inv)
			s := &snapshotv1alpha1.Snapshot{
				Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Classification: platform.Decide([]platform.Signal{{Distribution: c.from, Weight: 100, Source: "test"}}).Proto()},
				Resources: []*snapshotv1alpha1.Resource{
					{ApiVersion: "v1", Kind: "Namespace", Name: "shop", ManifestJson: `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shop"}}`},
					{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
						ManifestJson: fmt.Sprintf(`{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"orders","namespace":"shop","annotations":{%q:%q}}}`, key, value)},
				},
				Inventory: proto.Clone(inv).(*snapshotv1alpha1.Inventory),
			}
			dir := t.TempDir()
			// invoking Emit to write the export, its defined in pkg/emit/kustomize/kustomize.go
			if err := (kustomize.Emitter{}).Emit(s, dir); err != nil {
				t.Fatal(err)
			}
			// invoking runCmd to translate the export to another cloud, its defined in cmd_test.go
			if _, stderr, err := runCmd(t, "translate", filepath.Join(dir, "clusters", "prod"), "--to", string(c.to), "--unmatched", "leave-out"); err != nil {
				t.Fatalf("translate: %v\n%s", err, stderr)
			}
			// invoking markedFields to collect the fields whose values a written file holds, its defined below
			found, files, err := markedFields(dir)
			if err != nil {
				t.Fatal(err)
			}
			// checking if the translation ran, its directory holds files of its own
			if tr, _ := filepath.Glob(filepath.Join(dir, "clusters", "prod", "translations", "*", "README.md")); len(tr) != 1 {
				t.Fatalf("no translation written, %d files in all", files)
			}
			got := slices.Sorted(func(yield func(string) bool) {
				for f := range found {
					if !yield(f) {
						return
					}
				}
			})
			if !slices.Equal(got, c.written) {
				t.Errorf("fields written %q\nwant %q", got, c.written)
			}
		})
	}
}

// markedFields takes the directory the export and translation wrote, and gives back the inventory fields whose marked values any file there holds, and how many files it read
func markedFields(dir string) (map[string]bool, int, error) {
	found := map[string]bool{}
	files := 0
	// going through every file written, collecting the fields whose values it holds
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) // #nosec G304 -- a file the test's own export or translation wrote
		if err != nil {
			return err
		}
		files++
		for _, m := range markRE.FindAllString(string(b), -1) {
			field := strings.TrimPrefix(m, "VALmark_")
			found[field[:strings.LastIndex(field, "_")]] = true
		}
		return nil
	})
	return found, files, err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
