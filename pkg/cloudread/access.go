// checks the cloud identity the agent reads as holds nothing it must not, the cloud's side of the agent's refusal of broad Kubernetes RBAC
// a fixed must-not list per cloud: any write or delete, any secret-value or data read, any way to grant itself more, wildcards and broad roles
// holding any of them stops the cloud read, with each grant named and how to remove it, and there's no setting to turn this off
// extra metadata reads outside the read set that are on none of the lists only warn
// SetDrift's own documented permission, s3:PutObject on the agent's own bucket path, is allowed by exact action and resource

package cloudread

import (
	"fmt"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Access is what the check found about the identity
type Access struct {
	// each grant on the must-not list, what it is and how to remove it, one sentence each
	Refused []string
	// the actions or roles beyond the read set, on none of the lists, which only warn
	Extra []string
	// what the check can't see, named so the gap is never silent
	Unchecked string
}

// broadAWS are AWS managed policies that read far more than SetDrift needs, some of them values, refused by name whatever else the role holds
var broadAWS = []string{"AdministratorAccess", "PowerUserAccess", "ReadOnlyAccess", "ViewOnlyAccess", "SecurityAudit"}

// dataAWS are AWS read actions that return a value, data or a credential rather than metadata, refused like a write
// a trailing * matches every action starting with what comes before it
var dataAWS = []string{"secretsmanager:GetSecretValue", "secretsmanager:BatchGetSecretValue", "ssm:GetParameter*", "s3:GetObject*",
	"kms:Decrypt", "lambda:GetFunction*", "eks:DescribeAddonConfiguration", "ecr:GetAuthorizationToken", "ecr:GetDownloadUrlForLayer",
	"ecr:BatchGetImage", "dynamodb:GetItem", "dynamodb:BatchGetItem", "sts:GetSessionToken", "sts:GetFederationToken",
	"rds:DownloadDBLogFilePortion", "logs:GetLogEvents", "codecommit:GetFile", "codecommit:GetBlob", "cloudformation:GetTemplate"}

// readVerbsAWS start every AWS action that only reads
var readVerbsAWS = []string{"Describe", "List", "Get", "BatchGet"}

// matches tells if an action matches a pattern, exact or with a trailing * for a prefix
func matches(action, pattern string) bool {
	if p, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(action, p)
	}
	return action == pattern
}

// S3Allow is the agent's own S3 destination, whose s3:PutObject is the one write allowed
type S3Allow struct {
	// the bucket and key prefix the agent writes to, empty when it doesnt send to S3
	Bucket, Prefix string
}

// resources gives back the resource ARNs s3:PutObject may name for the agent's own objects, the bucket path under the prefix
// the agent writes <prefix>/<id>.pb.zst, so the prefix followed by * or by /*, and the whole bucket only without a prefix
func (a S3Allow) resources() []string {
	if a.Bucket == "" {
		return nil
	}
	base := "arn:aws:s3:::" + a.Bucket + "/"
	p := strings.Trim(a.Prefix, "/")
	if p == "" {
		return []string{base + "*"}
	}
	return []string{base + p + "/*", base + p + "*"}
}

// allowed tells if a statement's action is the agent's own s3:PutObject, on its own bucket path and nothing wider
func (a S3Allow) allowed(action string, st *snapshotv1alpha1.PolicyStatement) bool {
	ok := a.resources()
	// checking if its the one action, with resources that are all the agent's own path
	if action != "s3:PutObject" || len(ok) == 0 || len(st.Resources) == 0 || len(st.NotResources) > 0 {
		return false
	}
	for _, r := range st.Resources {
		if !slices.Contains(ok, r) {
			return false
		}
	}
	return true
}

// CheckAWS takes the agent's own role as ReadRoles read it and its S3 destination, and checks each Allow statement of its policies
// a Deny only narrows what the role may do, so it's never refused
func CheckAWS(role *snapshotv1alpha1.IamRole, s3 S3Allow) Access {
	acc := Access{Unchecked: "resource policies that name the role, like bucket, key or queue policies, aren't visible to this check"}
	name := role.GetArn()[strings.LastIndex(role.GetArn(), "/")+1:]
	extra := map[string]bool{}
	reads := awsinventory.Reads()
	// going through the statements of every policy on the role
	for _, st := range role.GetStatements() {
		// checking if its an Allow, only those can grant
		if st.Effect != "Allow" {
			continue
		}
		// checking if the policy is a broad managed one, refused by name
		if slices.Contains(broadAWS, st.Policy) {
			acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s has the managed policy %s; remove it with aws iam detach-role-policy --role-name %s --policy-arn arn:aws:iam::aws:policy/%s",
				name, st.Policy, name, st.Policy))
			continue
		}
		// checking if the statement allows everything but some actions, which is a wildcard
		if len(st.NotActions) > 0 {
			acc.Refused = append(acc.Refused, fmt.Sprintf("policy %s on the role %s allows every action but %s (NotAction); replace it with the actions SetDrift lists",
				st.Policy, name, strings.Join(st.NotActions, ", ")))
			continue
		}
		// going through the actions the statement allows
		for _, a := range st.Actions {
			// invoking refuseAWS for why the action is refused, if it is, its defined below
			if why := refuseAWS(a, st, s3); why != "" {
				acc.Refused = append(acc.Refused, fmt.Sprintf("policy %s on the role %s allows %s, %s; remove it from the policy", st.Policy, name, a, why))
				continue
			}
			// checking if its a read outside the read set, which only warns
			if !slices.Contains(reads, a) && !s3.allowed(a, st) {
				extra[a] = true
			}
		}
	}
	acc.Extra = sortedKeys(extra)
	return acc
}

// refuseAWS takes an action, its statement and the S3 destination, and gives back why the action is on the must-not list, empty when it isnt
func refuseAWS(action string, st *snapshotv1alpha1.PolicyStatement, s3 S3Allow) string {
	_, verb, _ := strings.Cut(action, ":")
	// checking each list in turn
	switch {
	case strings.Contains(action, "*") || strings.Contains(action, "?"):
		return "a wildcard"
	case slices.ContainsFunc(dataAWS, func(p string) bool { return matches(action, p) }):
		return "which reads a secret value or data"
	case s3.allowed(action, st):
		return ""
	case !slices.ContainsFunc(readVerbsAWS, func(v string) bool { return strings.HasPrefix(verb, v) }):
		return "which writes, deletes or grants access"
	}
	return ""
}

// broadAzure are built-in Azure roles refused by name
var broadAzure = []string{"Owner", "Contributor", "Reader", "User Access Administrator", "Role Based Access Control Administrator"}

// CheckAzure takes the role assignments of the agent's own managed identity and its client ID, and checks each role
func CheckAzure(assignments []*snapshotv1alpha1.RoleAssignment, clientID string) Access {
	acc := Access{Unchecked: "assignments made in other subscriptions or at management group scope aren't visible to this check"}
	extra := map[string]bool{}
	reads := azureinventory.Reads()
	// going through the assignments
	for _, ra := range assignments {
		remove := fmt.Sprintf("remove it with az role assignment delete --assignee %s --role %q --scope %s", clientID, ra.Role, ra.Scope)
		// checking if its a broad built-in role, refused by name
		if slices.Contains(broadAzure, ra.Role) {
			acc.Refused = append(acc.Refused, fmt.Sprintf("the identity has the role %s at %s; %s", ra.Role, ra.Scope, remove))
			continue
		}
		// checking if the role reads data, any data action is
		if len(ra.DataActions) > 0 {
			acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s at %s has data actions %s, which read or write data; %s", ra.Role, ra.Scope, strings.Join(ra.DataActions, ", "), remove))
			continue
		}
		// going through the role's actions
		for _, a := range ra.Actions {
			// checking if the action is a wildcard, or anything but a read, like a write, a delete or an action such as listKeys
			switch {
			case strings.Contains(a, "*"):
				acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s at %s allows %s, a wildcard; %s", ra.Role, ra.Scope, a, remove))
			case !strings.HasSuffix(strings.ToLower(a), "/read"):
				acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s at %s allows %s, which writes, deletes, lists keys or grants access; %s", ra.Role, ra.Scope, a, remove))
			case !slices.ContainsFunc(reads, func(r string) bool { return strings.EqualFold(r, a) }):
				extra[a] = true
			}
		}
	}
	acc.Extra = sortedKeys(extra)
	return acc
}

// broadGCP are basic Google Cloud roles refused by name
var broadGCP = []string{"roles/owner", "roles/editor", "roles/viewer"}

// dataGCP are Google Cloud get permissions that return a value or data, refused like a write
var dataGCP = []string{"storage.objects.get", "run.services.get", "run.revisions.get", "cloudfunctions.functions.get", "secretmanager.versions.get"}

// readVerbsGCP end every Google Cloud permission that only reads metadata
var readVerbsGCP = []string{"get", "list", "getIamPolicy"}

// CheckGCP takes the roles bound to the agent's own principal or Google service account, each with its permissions when read, and the member to name in the fix
// a role whose permissions couldnt be read is named as unchecked
func CheckGCP(bound []string, perms map[string][]string, project, member string) Access {
	acc := Access{}
	extra := map[string]bool{}
	reads := gcpinventory.Reads()
	var unread []string
	// going through the roles, in order
	for _, role := range slices.Sorted(slices.Values(bound)) {
		remove := fmt.Sprintf("remove it with gcloud projects remove-iam-policy-binding %s --member=%s --role=%s", project, member, role)
		// checking if its a basic role, refused by name
		if slices.Contains(broadGCP, role) {
			acc.Refused = append(acc.Refused, fmt.Sprintf("the identity has the basic role %s; %s", role, remove))
			continue
		}
		ps, ok := perms[role]
		// checking if the role's permissions were read, if not it's named as unchecked
		if !ok {
			unread = append(unread, role)
			continue
		}
		// going through the role's permissions
		for _, p := range ps {
			verb := p[strings.LastIndex(p, ".")+1:]
			switch {
			case strings.Contains(p, "*"):
				acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s grants %s, a wildcard; %s", role, p, remove))
			case slices.Contains(dataGCP, p):
				acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s grants %s, which reads a value or data; %s", role, p, remove))
			case !slices.Contains(readVerbsGCP, verb):
				acc.Refused = append(acc.Refused, fmt.Sprintf("the role %s grants %s, which writes, deletes, reads data or grants access; %s", role, p, remove))
			case !slices.Contains(reads, p):
				extra[p] = true
			}
		}
	}
	// checking if any role went unread, if so the gap is named
	if len(unread) > 0 {
		acc.Unchecked = "the permissions of " + strings.Join(unread, ", ") + " couldn't be read, so they weren't checked"
	}
	acc.Extra = sortedKeys(extra)
	return acc
}

// sortedKeys gives back a set's keys, sorted
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
