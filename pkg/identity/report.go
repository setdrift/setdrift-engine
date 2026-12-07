// Package identity is the identity report, what each ServiceAccount's cloud identity may do, in one form for every cloud
// export writes it beside the platform set, as each identity's reference template and RESTORE.md's plain words, and translate reads it back for the target's equivalent
// SetDrift never creates or assigns IAM, the report and templates are for people to read and apply
package identity

import (
	"sort"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the clouds a report can be from, as the capability map names them
const (
	AWS   = "aws"
	Azure = "azure"
	GCP   = "gcp"
)

// Statement is one grant or denial, as the cloud wrote it
type Statement struct {
	// Effect is Allow or Deny
	Effect       string   `json:"effect"`
	Actions      []string `json:"actions,omitempty"`
	NotActions   []string `json:"notActions,omitempty"`
	Resources    []string `json:"resources,omitempty"`
	NotResources []string `json:"notResources,omitempty"`
	// Condition is the statement's condition, as the cloud wrote it, empty when it has none
	Condition string `json:"condition,omitempty"`
	// From is the policy or role the statement is in
	From string `json:"from"`
}

// Report is what one ServiceAccount's cloud identity may do
type Report struct {
	// ServiceAccount is namespace/name, or namespace/* for a grant to every ServiceAccount of a namespace
	ServiceAccount string `json:"serviceAccount"`
	// Cloud is aws, azure or gcp
	Cloud string `json:"cloud"`
	// Identity is the role ARN, the managed identity, the Google service account, or direct for a role granted to the ServiceAccount itself
	Identity   string      `json:"identity"`
	Statements []Statement `json:"statements"`
}

// File gives back the report's file name, <namespace>-<name>.json, or <namespace>-all.json for a whole namespace
func (r Report) File() string {
	ns, name, _ := strings.Cut(r.ServiceAccount, "/")
	// checking if its a whole namespace
	if name == "*" {
		name = "all"
	}
	return ns + "-" + name + ".json"
}

// FromSnapshot gives back the identity report of every ServiceAccount whose cloud identity the snapshot's inventory read, sorted by ServiceAccount
// an identity with nothing read about what it may do has no report
func FromSnapshot(s *snapshotv1alpha1.Snapshot) []Report {
	var out []Report
	inv := s.GetInventory()
	// invoking fromAWS, fromAzure and fromGCP for each cloud's, theyre defined below
	out = append(out, fromAWS(s.GetResources(), inv.GetAws())...)
	out = append(out, fromAzure(inv.GetAzure())...)
	out = append(out, fromGCP(inv.GetGcp())...)
	sort.Slice(out, func(i, j int) bool { return out[i].ServiceAccount < out[j].ServiceAccount })
	return out
}

// fromAWS gives back a report for each ServiceAccount using a role the inventory read, by IRSA annotation or Pod Identity association
func fromAWS(resources []*snapshotv1alpha1.Resource, inv *snapshotv1alpha1.AwsInventory) []Report {
	// checking if --cloud read AWS
	if inv == nil {
		return nil
	}
	users := map[string][]string{} // role ARN to the ServiceAccounts using it
	// going through the ServiceAccounts for IRSA annotations
	for _, r := range resources {
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			if arn := annotation(r.ManifestJson, "eks.amazonaws.com/role-arn"); arn != "" {
				users[arn] = append(users[arn], r.Namespace+"/"+r.Name)
			}
		}
	}
	// and the Pod Identity associations
	for _, a := range inv.GetPodIdentityAssociations() {
		users[a.GetRoleArn()] = append(users[a.GetRoleArn()], a.GetNamespace()+"/"+a.GetServiceAccount())
	}
	var out []Report
	for _, role := range inv.GetIamRoles() {
		// checking if anything was read about what it may do
		if len(role.GetStatements()) == 0 {
			continue
		}
		var sts []Statement
		for _, st := range role.GetStatements() {
			sts = append(sts, Statement{Effect: st.GetEffect(), Actions: st.GetActions(), NotActions: st.GetNotActions(), Resources: st.GetResources(),
				NotResources: st.GetNotResources(), Condition: st.GetCondition(), From: st.GetPolicy()})
		}
		for _, sa := range dedupe(users[role.GetArn()]) {
			out = append(out, Report{ServiceAccount: sa, Cloud: AWS, Identity: role.GetArn(), Statements: sts})
		}
	}
	return out
}

// fromAzure gives back a report for each ServiceAccount using a managed identity the inventory read, a statement per role assignment
func fromAzure(inv *snapshotv1alpha1.AzureInventory) []Report {
	var out []Report
	for _, mi := range inv.GetManagedIdentities() {
		var sts []Statement
		for _, ra := range mi.GetRoleAssignments() {
			// checking if the role's permissions were read
			if len(ra.GetActions())+len(ra.GetDataActions()) == 0 {
				continue
			}
			sts = append(sts, Statement{Effect: "Allow", Actions: append(append([]string{}, ra.GetActions()...), ra.GetDataActions()...),
				NotActions: append(append([]string{}, ra.GetNotActions()...), ra.GetNotDataActions()...), Resources: []string{ra.GetScope()}, From: ra.GetRole()})
		}
		// checking if anything was read about what it may do
		if len(sts) == 0 {
			continue
		}
		for _, sa := range mi.GetServiceAccounts() {
			out = append(out, Report{ServiceAccount: sa, Cloud: Azure, Identity: mi.GetName(), Statements: sts})
		}
	}
	return out
}

// fromGCP gives back a report for each ServiceAccount that may act as a Google service account the inventory read, and for each the project grants roles directly
func fromGCP(inv *snapshotv1alpha1.GcpInventory) []Report {
	// checking if --cloud read Google Cloud
	if inv == nil {
		return nil
	}
	perms := map[string][]string{} // role to its permissions
	for _, r := range inv.GetRoles() {
		perms[r.GetName()] = r.GetPermissions()
	}
	project := "projects/" + inv.GetProjectId()
	// statement makes a role into a statement on the project, its binding's condition kept by title
	statement := func(role string) (Statement, bool) {
		name, cond, _ := strings.Cut(role, " (when ")
		p, ok := perms[name]
		return Statement{Effect: "Allow", Actions: p, Resources: []string{project}, Condition: strings.TrimSuffix(cond, ")"), From: name}, ok && len(p) > 0
	}
	var out []Report
	for _, ga := range inv.GetGoogleServiceAccounts() {
		var sts []Statement
		for _, role := range ga.GetProjectRoles() {
			if st, ok := statement(role); ok {
				sts = append(sts, st)
			}
		}
		// checking if anything was read about what it may do
		if len(sts) == 0 {
			continue
		}
		// only the ServiceAccounts the account lets act as it get its permissions, naming it in an annotation isnt enough
		for _, sa := range ga.GetWorkloadIdentityUsers() {
			out = append(out, Report{ServiceAccount: sa, Cloud: GCP, Identity: ga.GetEmail(), Statements: sts})
		}
	}
	direct := map[string][]Statement{} // ServiceAccount to the roles granted it directly
	var sas []string
	for _, g := range inv.GetDirectGrants() {
		if st, ok := statement(g.GetRole()); ok {
			// checking if its the first grant to this ServiceAccount
			if _, seen := direct[g.GetServiceAccount()]; !seen {
				sas = append(sas, g.GetServiceAccount())
			}
			direct[g.GetServiceAccount()] = append(direct[g.GetServiceAccount()], st)
		}
	}
	for _, sa := range sas {
		out = append(out, Report{ServiceAccount: sa, Cloud: GCP, Identity: "direct", Statements: direct[sa]})
	}
	return out
}

// dedupe gives back s sorted, each once
func dedupe(s []string) []string {
	out := append([]string{}, s...)
	sort.Strings(out)
	var keep []string
	for i, v := range out {
		if i == 0 || v != out[i-1] {
			keep = append(keep, v)
		}
	}
	return keep
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
