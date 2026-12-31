// checks that the cloud read can only ever make metadata reads, never a call that returns a secret value or data, on any cloud

package cloudread

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
)

// neverCalled are the calls that return a secret value, data or credentials, which no read set may ever hold, per cloud
var neverCalled = map[string][]string{
	"aws": {"secretsmanager:GetSecretValue", "ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath", "s3:GetObject",
		"kms:Decrypt", "lambda:GetFunction", "lambda:GetFunctionConfiguration", "eks:DescribeAddonConfiguration", "sts:AssumeRole", "iam:PassRole"},
	"azure": {"Microsoft.Storage/storageAccounts/listKeys/action", "Microsoft.ContainerService/managedClusters/listClusterUserCredential/action",
		"Microsoft.ContainerService/managedClusters/listClusterAdminCredential/action", "Microsoft.Web/sites/config/list/action",
		"Microsoft.KeyVault/vaults/secrets/getSecret/action", "Microsoft.KeyVault/vaults/secrets/readMetadata/action"},
	"gcp": {"secretmanager.versions.access", "storage.objects.get", "container.clusters.getCredentials", "run.services.get",
		"iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.actAs", "iam.serviceAccounts.signBlob"},
}

// safe are the shapes of a metadata read on each cloud, every action in a read set must have one
var safe = map[string]*regexp.Regexp{
	"aws":   regexp.MustCompile(`^(eks|iam|ec2):(Describe|List|Get)[A-Za-z]+$`),
	"azure": regexp.MustCompile(`^Microsoft\.(ContainerService|ManagedIdentity|Authorization)/[A-Za-z/]+/read$`),
	"gcp":   regexp.MustCompile(`^(container\.clusters\.get|iam\.roles\.get|[a-z]+\.[a-zA-Z]+\.getIamPolicy)$`),
}

// readSets are each cloud's read set, from the inventory packages
func readSets() map[string][]string {
	return map[string][]string{"aws": awsinventory.Reads(), "azure": azureinventory.Reads(), "gcp": gcpinventory.Reads()}
}

// check that every action in each read set is a metadata read and none is on the never-called list
func TestReadsAreSafe(t *testing.T) {
	for cloud, reads := range readSets() {
		if len(reads) == 0 {
			t.Errorf("%s: no reads", cloud)
		}
		for _, a := range reads {
			if !safe[cloud].MatchString(a) {
				t.Errorf("%s: %s isn't a metadata read", cloud, a)
			}
			if slices.Contains(neverCalled[cloud], a) {
				t.Errorf("%s: %s returns a secret value or data and must never be read", cloud, a)
			}
		}
	}
}

// check that the counts the docs give hold, 17 on AWS, 5 on Azure and 4 on Google Cloud
func TestReadCounts(t *testing.T) {
	for cloud, want := range map[string]int{"aws": 17, "azure": 5, "gcp": 4} {
		if got := len(readSets()[cloud]); got != want {
			t.Errorf("%s: %d reads, the docs say %d", cloud, got, want)
		}
	}
}

// check that the cloud read links no SDK that reaches a data plane, like S3 objects, secrets, parameters, keys or blobs
// pkg/cloudread is what the agent links for its cloud read, so a data-plane client there would be one bug away from a secret read
func TestNoDataPlaneClient(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go isn't on the PATH")
	}
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	forbidden := regexp.MustCompile(`aws-sdk-go-v2/service/(s3|secretsmanager|ssm|kms|lambda|dynamodb)\b|azure-sdk-for-go/sdk/(security/keyvault|storage)|cloud\.google\.com/go/(secretmanager|storage)`)
	for _, dep := range strings.Fields(string(out)) {
		if forbidden.MatchString(dep) {
			t.Errorf("pkg/cloudread links %s, a data-plane client", dep)
		}
	}
}

// check that Google is only ever called on the three APIs the read set covers, and ARM only on its endpoint, so a token never reaches a data plane
func TestHostsAreControlPlane(t *testing.T) {
	b, err := os.ReadFile("../gcpinventory/google.go")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, m := range regexp.MustCompile(`"([a-z]+\.googleapis\.com)":\s*true`).FindAllStringSubmatch(string(b), -1) {
		hosts = append(hosts, m[1])
	}
	slices.Sort(hosts)
	if want := []string{"cloudresourcemanager.googleapis.com", "container.googleapis.com", "iam.googleapis.com"}; !slices.Equal(hosts, want) {
		t.Errorf("Google hosts %v, want %v", hosts, want)
	}
	b, err = os.ReadFile("../azureinventory/arm.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `const endpoint = "https://management.azure.com"`) {
		t.Error("ARM's endpoint isn't management.azure.com alone")
	}
}

// check that every Azure and Google read maps to its permission from the paths Collect reads, and that any other path maps to none
func TestPermissionOfPath(t *testing.T) {
	const sub = "/subscriptions/00000000-0000-0000-0000-000000000000"
	azure := map[string]string{
		sub + "/resourceGroups/acme/providers/Microsoft.ContainerService/managedClusters/shop?api-version=2024-09-01":                                    "Microsoft.ContainerService/managedClusters/read",
		sub + "/providers/Microsoft.ContainerService/managedClusters?api-version=2024-09-01":                                                             "Microsoft.ContainerService/managedClusters/read",
		sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities?api-version=2023-01-31":                                                       "Microsoft.ManagedIdentity/userAssignedIdentities/read",
		sub + "/resourceGroups/acme/providers/Microsoft.ManagedIdentity/userAssignedIdentities/shop/federatedIdentityCredentials?api-version=2023-01-31": "Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials/read",
		sub + "/providers/Microsoft.Authorization/roleAssignments?$filter=assignedTo('x')&api-version=2022-04-01":                                        "Microsoft.Authorization/roleAssignments/read",
		sub + "/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7?api-version=2022-04-01":                           "Microsoft.Authorization/roleDefinitions/read",
		"https://management.azure.com" + sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities?$skiptoken=x":                                "Microsoft.ManagedIdentity/userAssignedIdentities/read",
		sub + "/resourceGroups/acme/providers/Microsoft.KeyVault/vaults/shop":                                                                            "",
	}
	var seen []string
	for path, want := range azure {
		if got := azureinventory.Permission(path); got != want {
			t.Errorf("Azure %s: got %q, want %q", path, got, want)
		}
		if want != "" && !slices.Contains(seen, want) {
			seen = append(seen, want)
		}
	}
	slices.Sort(seen)
	if !slices.Equal(seen, azureinventory.Reads()) {
		t.Errorf("Azure paths reach %v, Reads is %v", seen, azureinventory.Reads())
	}
	google := map[string]string{
		"https://container.googleapis.com/v1/projects/acme/locations/us-central1/clusters/shop":                                       "container.clusters.get",
		"https://iam.googleapis.com/v1/projects/-/serviceAccounts/orders@example-project.iam.gserviceaccount.com:getIamPolicy":        "iam.serviceAccounts.getIamPolicy",
		"https://cloudresourcemanager.googleapis.com/v1/projects/acme:getIamPolicy":                                                   "resourcemanager.projects.getIamPolicy",
		"https://iam.googleapis.com/v1/roles/container.developer":                                                                     "iam.roles.get",
		"https://iam.googleapis.com/v1/projects/acme/roles/sd_gcp_cloudread_role":                                                     "iam.roles.get",
		"https://secretmanager.googleapis.com/v1/projects/acme/secrets/shop/versions/latest:access":                                   "",
		"https://iam.googleapis.com/v1/projects/-/serviceAccounts/orders@example-project.iam.gserviceaccount.com:generateAccessToken": "",
	}
	seen = nil
	for u, want := range google {
		if got := gcpinventory.Permission(u); got != want {
			t.Errorf("Google %s: got %q, want %q", u, got, want)
		}
		if want != "" && !slices.Contains(seen, want) {
			seen = append(seen, want)
		}
	}
	slices.Sort(seen)
	if !slices.Equal(seen, gcpinventory.Reads()) {
		t.Errorf("Google URLs reach %v, Reads is %v", seen, gcpinventory.Reads())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
