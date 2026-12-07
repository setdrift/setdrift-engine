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
	Statement json.RawMessage `json:"Statement"`
}

// statement is one statement of a policy as IAM writes it
type statement struct {
	Effect      string          `json:"Effect"`
	Action      any             `json:"Action"`
	NotAction   any             `json:"NotAction"`
	Resource    any             `json:"Resource"`
	NotResource any             `json:"NotResource"`
	Condition   json.RawMessage `json:"Condition"`
}

// rolePolicies reads the policies attached to the role and its inline ones into role's statements, each managed policy's document read once across roles
func rolePolicies(ctx context.Context, c IAM, name string, role *snapshotv1alpha1.IamRole, docs map[string][]*snapshotv1alpha1.PolicyStatement, fail func(string, error)) {
	// the attached managed policies, page by page
	var marker *string
	for {
		out, err := c.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(name), Marker: marker})
		if err != nil {
			fail("policies attached to IAM role "+name, err)
			break
		}
		for _, p := range out.AttachedPolicies {
			arn := aws.ToString(p.PolicyArn)
			// checking if the policy isnt read yet, if so its default version is
			if _, ok := docs[arn]; !ok {
				docs[arn] = managedPolicy(ctx, c, arn, aws.ToString(p.PolicyName), fail)
			}
			role.Statements = append(role.Statements, docs[arn]...)
		}
		// checking if theres another page
		if !out.IsTruncated {
			break
		}
		marker = out.Marker
	}
	// the inline policies, page by page
	marker = nil
	for {
		out, err := c.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: aws.String(name), Marker: marker})
		if err != nil {
			fail("inline policies of IAM role "+name, err)
			break
		}
		for _, pn := range out.PolicyNames {
			got, err := c.GetRolePolicy(ctx, &iam.GetRolePolicyInput{RoleName: aws.String(name), PolicyName: aws.String(pn)})
			if err != nil {
				fail("inline policy "+pn+" of IAM role "+name, err)
				continue
			}
			sts, err := parsePolicy(aws.ToString(got.PolicyDocument), pn)
			if err != nil {
				fail("inline policy "+pn+" of IAM role "+name, err)
			}
			role.Statements = append(role.Statements, sts...)
		}
		// checking if theres another page
		if !out.IsTruncated {
			break
		}
		marker = out.Marker
	}
}

// managedPolicy reads a managed policy's default version and gives back its statements, none when it cant be read
func managedPolicy(ctx context.Context, c IAM, arn, name string, fail func(string, error)) []*snapshotv1alpha1.PolicyStatement {
	p, err := c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(arn)})
	if err != nil {
		fail("policy "+name, err)
		return nil
	}
	v, err := c.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{PolicyArn: aws.String(arn), VersionId: p.Policy.DefaultVersionId})
	if err != nil {
		fail("policy "+name, err)
		return nil
	}
	sts, err := parsePolicy(aws.ToString(v.PolicyVersion.Document), name)
	if err != nil {
		fail("policy "+name, err)
	}
	return sts
}

// parsePolicy takes a policy document, URL-encoded JSON as IAM gives it back, and gives back its statements, each naming the policy
func parsePolicy(doc, name string) ([]*snapshotv1alpha1.PolicyStatement, error) {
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
		var one statement
		if err := json.Unmarshal(pd.Statement, &one); err != nil {
			return nil, err
		}
		list = []statement{one}
	}
	var out []*snapshotv1alpha1.PolicyStatement
	for _, st := range list {
		ps := &snapshotv1alpha1.PolicyStatement{Effect: st.Effect, Actions: sorted(strs(st.Action)), NotActions: sorted(strs(st.NotAction)),
			Resources: sorted(strs(st.Resource)), NotResources: sorted(strs(st.NotResource)), Policy: name}
		// checking if the statement has a condition, if so its kept as compact JSON so the report can say it applies only sometimes
		if len(st.Condition) > 0 && string(st.Condition) != "null" {
			var v any
			// the error is ignored since the condition was just read from valid JSON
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
