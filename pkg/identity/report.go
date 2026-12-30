// Package identity builds the identity report, what each ServiceAccount's cloud identity may do, in one form for every cloud
// export writes it beside the platform set, as each identity's reference template and RESTORE.md's wording, and translate reads it back for the target's equivalent
// SetDrift never creates or assigns IAM, the report and templates are for people to read and apply
package identity

import (
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/capability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Statement is one grant or denial, as the cloud wrote it
type Statement struct {
	// Effect is Allow or Deny
	Effect string `json:"effect"`
	// Actions are the actions it grants or denies, empty for a grant of every action but its NotActions
	Actions []string `json:"actions,omitempty"`
	// NotActions are the actions it leaves out
	NotActions []string `json:"notActions,omitempty"`
	// Resources are the resources it applies to
	Resources []string `json:"resources,omitempty"`
	// NotResources are the resources it leaves out, for a grant on every resource but some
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
	Identity string `json:"identity"`
	// Statements are what the identity is granted and denied
	Statements []Statement `json:"statements"`
	// Via is pod-identity for an AWS role an EKS Pod Identity association gives, which the Pods run as even when an IRSA annotation names another, empty otherwise
	Via string `json:"via,omitempty"`
}

// PodIdentity is Report.Via for an EKS Pod Identity association
const PodIdentity = "pod-identity"

// File gives back the report's file name, <namespace>-<name>.json, or <namespace>-all.json for every ServiceAccount of a namespace
func (r Report) File() string {
	// splitting the ServiceAccount into namespace and name
	ns, name, _ := strings.Cut(r.ServiceAccount, "/")
	// checking if its every ServiceAccount of a namespace, if so the file is named all
	if name == "*" {
		name = "all"
	}
	return ns + "-" + name + ".json"
}

// FromSnapshot takes a snapshot and gives back the identity report of every ServiceAccount whose cloud identity its inventory read, sorted by ServiceAccount
// an identity whose permissions werent read gets no report
func FromSnapshot(s *snapshotv1alpha1.Snapshot) []Report {
	var out []Report
	inv := s.GetInventory()
	// invoking fromAWS, fromAzure and fromGCP for each cloud's reports, theyre defined below
	out = append(out, fromAWS(s.GetResources(), inv.GetAws())...)
	out = append(out, fromAzure(inv.GetAzure())...)
	out = append(out, fromGCP(inv.GetGcp())...)
	// sorting by ServiceAccount so the reports come out the same every run
	sort.Slice(out, func(i, j int) bool { return out[i].ServiceAccount < out[j].ServiceAccount })
	return out
}

// fromAWS takes the snapshot's resources and its AWS inventory and gives back a report for each ServiceAccount using a role the inventory read, by IRSA annotation or Pod Identity association
func fromAWS(resources []*snapshotv1alpha1.Resource, inv *snapshotv1alpha1.AwsInventory) []Report {
	// checking if --cloud didnt read AWS, if so theres no AWS report
	if inv == nil {
		return nil
	}
	// the ServiceAccounts using each role, by role ARN
	users := map[string][]string{}
	// going through the ServiceAccounts for IRSA annotations
	for _, r := range resources {
		// checking if its a ServiceAccount
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking kube.ManifestAnnotation to read its IRSA role, its defined in internal/kube/kube.go, and checking if it has one
			if arn := kube.ManifestAnnotation(r.ManifestJson, capability.IdentityAnnotation(capability.AWS)); arn != "" {
				users[arn] = append(users[arn], r.Namespace+"/"+r.Name)
			}
		}
	}
	// going through the Pod Identity associations too, noting each, since an association's role is the one the Pods' containers run as
	// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/handler/handler.go:450-475 gives container credentials precedence over an IRSA annotation
	assoc := map[string]bool{}
	for _, a := range inv.GetPodIdentityAssociations() {
		// checking if its role couldn't be read, if so theres no role to report on
		if a.GetRoleArn() == "" {
			continue
		}
		sa := a.GetNamespace() + "/" + a.GetServiceAccount()
		users[a.GetRoleArn()] = append(users[a.GetRoleArn()], sa)
		assoc[sa+" "+a.GetRoleArn()] = true
	}
	var out []Report
	// going over the roles the inventory read
	for _, role := range inv.GetIamRoles() {
		// checking if no statement was read for the role, if so it gets no report
		if len(role.GetStatements()) == 0 {
			continue
		}
		// turning each of the role's statements into a Statement
		var sts []Statement
		for _, st := range role.GetStatements() {
			sts = append(sts, Statement{Effect: st.GetEffect(), Actions: st.GetActions(), NotActions: st.GetNotActions(), Resources: st.GetResources(),
				NotResources: st.GetNotResources(), Condition: st.GetCondition(), From: st.GetPolicy()})
		}
		// giving each ServiceAccount using the role its own report, invoking dedupe so one found both ways gets one, its defined below
		for _, sa := range dedupe(users[role.GetArn()]) {
			r := Report{ServiceAccount: sa, Cloud: capability.AWS, Identity: role.GetArn(), Statements: sts}
			if assoc[sa+" "+role.GetArn()] {
				r.Via = PodIdentity
			}
			out = append(out, r)
		}
	}
	return out
}

// fromAzure takes the snapshot's Azure inventory and gives back a report for each ServiceAccount using a managed identity it read, a statement per role assignment
func fromAzure(inv *snapshotv1alpha1.AzureInventory) []Report {
	var out []Report
	// going over the managed identities the inventory read
	for _, mi := range inv.GetManagedIdentities() {
		var sts []Statement
		// going over the identity's role assignments
		for _, ra := range mi.GetRoleAssignments() {
			// checking if the role's permissions werent read, if so the assignment is skipped
			if len(ra.GetActions())+len(ra.GetDataActions()) == 0 {
				continue
			}
			// a statement on the assignment's scope, its actions and data actions together
			sts = append(sts, Statement{Effect: "Allow", Actions: append(append([]string{}, ra.GetActions()...), ra.GetDataActions()...),
				NotActions: append(append([]string{}, ra.GetNotActions()...), ra.GetNotDataActions()...), Resources: []string{ra.GetScope()}, From: ra.GetRole()})
		}
		// checking if no assignment had its permissions read, if so the identity gets no report
		if len(sts) == 0 {
			continue
		}
		// giving each ServiceAccount using the identity its own report
		for _, sa := range mi.GetServiceAccounts() {
			out = append(out, Report{ServiceAccount: sa, Cloud: capability.Azure, Identity: mi.GetName(), Statements: sts})
		}
	}
	return out
}

// fromGCP takes the snapshot's Google Cloud inventory and gives back a report for each ServiceAccount that may act as a Google service account it read, and for each the project grants roles directly
func fromGCP(inv *snapshotv1alpha1.GcpInventory) []Report {
	// checking if --cloud didnt read Google Cloud, if so theres no Google report
	if inv == nil {
		return nil
	}
	// each role's permissions, by role name
	perms := map[string][]string{}
	// going over the roles the inventory read
	for _, r := range inv.GetRoles() {
		perms[r.GetName()] = r.GetPermissions()
	}
	project := "projects/" + inv.GetProjectId()
	// statement takes a role and makes it into a statement on the project, its binding's condition kept by title, false when its permissions werent read
	statement := func(role string) (Statement, bool) {
		// splitting the role name from its condition, written as "<role> (when <title>)"
		name, cond, _ := strings.Cut(role, " (when ")
		p, ok := perms[name]
		return Statement{Effect: "Allow", Actions: p, Resources: []string{project}, Condition: strings.TrimSuffix(cond, ")"), From: name}, ok && len(p) > 0
	}
	var out []Report
	// going over the Google service accounts the inventory read
	for _, ga := range inv.GetGoogleServiceAccounts() {
		var sts []Statement
		// going over the account's project roles
		for _, role := range ga.GetProjectRoles() {
			// checking if the role's permissions were read, if so it becomes a statement
			if st, ok := statement(role); ok {
				sts = append(sts, st)
			}
		}
		// checking if no role had its permissions read, if so the account gets no report
		if len(sts) == 0 {
			continue
		}
		// only the ServiceAccounts the account lets act as it get its permissions, naming it in an annotation isnt enough
		for _, sa := range ga.GetWorkloadIdentityUsers() {
			out = append(out, Report{ServiceAccount: sa, Cloud: capability.GCP, Identity: ga.GetEmail(), Statements: sts})
		}
	}
	// the roles granted to each ServiceAccount directly, and the ServiceAccounts in the order first seen
	direct := map[string][]Statement{}
	var sas []string
	// going over the project's direct grants to ServiceAccounts
	for _, g := range inv.GetDirectGrants() {
		// checking if the role's permissions were read, if so it becomes a statement
		if st, ok := statement(g.GetRole()); ok {
			// checking if its the first grant to this ServiceAccount, if so its added to the order
			if _, seen := direct[g.GetServiceAccount()]; !seen {
				sas = append(sas, g.GetServiceAccount())
			}
			direct[g.GetServiceAccount()] = append(direct[g.GetServiceAccount()], st)
		}
	}
	// giving each ServiceAccount with direct grants a report of its own
	for _, sa := range sas {
		out = append(out, Report{ServiceAccount: sa, Cloud: capability.GCP, Identity: "direct", Statements: direct[sa]})
	}
	return out
}

// dedupe takes strings and gives back a sorted copy with each one once, s itself is left as it was
func dedupe(s []string) []string {
	// sorting a copy, so repeats sit side by side
	out := append([]string{}, s...)
	sort.Strings(out)
	var keep []string
	// going over the sorted copy, keeping each string that differs from the one before
	for i, v := range out {
		// checking if its the first string or differs from the one before, if so its kept
		if i == 0 || v != out[i-1] {
			keep = append(keep, v)
		}
	}
	return keep
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
