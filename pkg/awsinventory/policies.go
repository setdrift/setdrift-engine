// reads the permissions policies of the roles the cluster's ServiceAccounts use, their attached and inline policies, for the identity report

package awsinventory

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// policyDoc is a permissions policy, whose Statement, and each statement's actions and resources, can be one or a list
type policyDoc struct {
	// the statements, kept raw since its one statement or a list
	Statement json.RawMessage `json:"Statement"`
}

// statement is one statement of a policy as IAM writes it
type statement struct {
	// Allow or Deny
	Effect string `json:"Effect"`
	// the actions the statement covers, one or a list
	Action any `json:"Action"`
	// the actions the statement covers by leaving them out, one or a list
	NotAction any `json:"NotAction"`
	// the resources the statement covers, one or a list
	Resource any `json:"Resource"`
	// the resources the statement covers by leaving them out, one or a list
	NotResource any `json:"NotResource"`
	// when the statement applies, kept raw
	Condition json.RawMessage `json:"Condition"`
}

// rolePolicies takes a role's name and reads the policies attached to it and its inline ones into role's statements, for the identity report
// docs keeps each managed policy's statements, so a policy several roles share is read once
// a failed call goes to fail and the rest are still read
func rolePolicies(ctx context.Context, c IAM, name string, role *snapshotv1alpha1.IamRole, docs map[string][]*snapshotv1alpha1.PolicyStatement, fail func(string, error)) {
	// going over the attached managed policies, page by page
	var marker *string
	for {
		out, err := c.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(name), Marker: marker})
		// checking if the list failed, if so its recorded and the inline policies are still read
		if err != nil {
			fail("policies attached to IAM role "+name, err)
			break
		}
		// going over each attached policy on the page
		for _, p := range out.AttachedPolicies {
			arn := aws.ToString(p.PolicyArn)
			// checking if the policy isnt read yet, if so invoking managedPolicy to read its default version, its defined below
			if _, ok := docs[arn]; !ok {
				docs[arn] = managedPolicy(ctx, c, arn, aws.ToString(p.PolicyName), fail)
			}
			role.Statements = append(role.Statements, docs[arn]...)
		}
		// checking if the list wasnt truncated, if so the loop ends
		if !out.IsTruncated {
			break
		}
		marker = out.Marker
	}
	// going over the inline policies, page by page
	marker = nil
	for {
		out, err := c.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: aws.String(name), Marker: marker})
		// checking if the list failed, if so its recorded and rolePolicies stops
		if err != nil {
			fail("inline policies of IAM role "+name, err)
			break
		}
		// going over each inline policy on the page, reading its document
		for _, pn := range out.PolicyNames {
			got, err := c.GetRolePolicy(ctx, &iam.GetRolePolicyInput{RoleName: aws.String(name), PolicyName: aws.String(pn)})
			// checking if the read failed, if so its recorded and this policy skipped
			if err != nil {
				fail("inline policy "+pn+" of IAM role "+name, err)
				continue
			}
			// invoking parsePolicy to read the statements, its defined below
			sts, err := parsePolicy(aws.ToString(got.PolicyDocument), pn)
			// checking if the document didnt parse, if so its recorded
			if err != nil {
				fail("inline policy "+pn+" of IAM role "+name, err)
			}
			role.Statements = append(role.Statements, sts...)
		}
		// checking if the list wasnt truncated, if so the loop ends
		if !out.IsTruncated {
			break
		}
		marker = out.Marker
	}
}

// managedPolicy takes a managed policy's ARN and name, reads its default version and gives back its statements
// it gives back none when the policy cant be read, and records why with fail
func managedPolicy(ctx context.Context, c IAM, arn, name string, fail func(string, error)) []*snapshotv1alpha1.PolicyStatement {
	// reading the policy for which version is its default
	p, err := c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(arn)})
	// checking if the read failed, if so its recorded and theres no statement to give back
	if err != nil {
		fail("policy "+name, err)
		return nil
	}
	// reading the default version's document
	v, err := c.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{PolicyArn: aws.String(arn), VersionId: p.Policy.DefaultVersionId})
	// checking if the read failed, if so its recorded and theres no statement to give back
	if err != nil {
		fail("policy "+name, err)
		return nil
	}
	// invoking parsePolicy to read the statements, its defined below
	sts, err := parsePolicy(aws.ToString(v.PolicyVersion.Document), name)
	// checking if the document didnt parse, if so its recorded
	if err != nil {
		fail("policy "+name, err)
	}
	return sts
}

// parsePolicy takes a policy document, URL-encoded JSON as IAM gives it back, and gives back its statements, each naming the policy
func parsePolicy(doc, name string) ([]*snapshotv1alpha1.PolicyStatement, error) {
	// decoding the URL-encoding IAM wraps the JSON in
	raw, err := url.QueryUnescape(doc)
	if err != nil {
		return nil, err
	}
	var pd policyDoc
	if err := json.Unmarshal([]byte(raw), &pd); err != nil {
		return nil, err
	}
	var list []statement
	// checking if Statement is a list or a single statement, IAM takes both
	if err := json.Unmarshal(pd.Statement, &list); err != nil {
		// reading it as a single statement instead
		var one statement
		if err := json.Unmarshal(pd.Statement, &one); err != nil {
			return nil, err
		}
		list = []statement{one}
	}
	var out []*snapshotv1alpha1.PolicyStatement
	// turning each statement into the snapshot's form, invoking strs to read each one-or-a-list field, its defined in awsinventory.go
	for _, st := range list {
		ps := &snapshotv1alpha1.PolicyStatement{Effect: st.Effect, Actions: sorted(strs(st.Action)), NotActions: sorted(strs(st.NotAction)),
			Resources: sorted(strs(st.Resource)), NotResources: sorted(strs(st.NotResource)), Policy: name}
		// checking if the statement has a condition, if so its kept as compact JSON so the report can say it applies only sometimes
		if len(st.Condition) > 0 && string(st.Condition) != "null" {
			var v any
			// the error is ignored since the condition was already read as valid JSON
			_ = json.Unmarshal(st.Condition, &v)
			b, _ := json.Marshal(v)
			ps.Condition = string(b)
		}
		out = append(out, ps)
	}
	return out, nil
}

// sorted gives back s sorted, for statements that read the same however the policy listed them
func sorted(s []string) []string {
	sort.Strings(s)
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
