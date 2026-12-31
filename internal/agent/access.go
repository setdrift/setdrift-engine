// checks that the chart's tokens and exec admission policies are in force, the ones that keep SetDrift's credentials and pods to SetDrift

package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	admissionv1client "k8s.io/client-go/kubernetes/typed/admissionregistration/v1"
)

// ErrAccessPoliciesOff is what CheckAccessPolicies gives back when the chart didn't make the policies, by accessPolicies.enabled=false
var ErrAccessPoliciesOff = errors.New("the chart made no tokens or exec admission policy, accessPolicies.enabled is false")

// AccessPolicyNames are the chart's two policies for a release, each with a binding of the same name
func AccessPolicyNames(release string) []string {
	return []string{release + "-tokens", release + "-exec"}
}

// CheckAccessPolicies tells if each of the release's tokens and exec policies is there with failurePolicy Fail, and its binding names it and denies;
// on gives back ErrAccessPoliciesOff when the chart says it made none
func CheckAccessPolicies(ctx context.Context, c admissionv1client.AdmissionregistrationV1Interface, release string, on bool) error {
	if !on {
		return ErrAccessPoliciesOff
	}
	var missing []string
	for _, name := range AccessPolicyNames(release) {
		p, err := c.ValidatingAdmissionPolicies().Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			missing = append(missing, "the admission policy "+name+" is missing")
			continue
		case err != nil:
			return fmt.Errorf("reading the admission policy %s: %w", name, err)
		case p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionregistrationv1.Fail:
			missing = append(missing, "the admission policy "+name+" no longer fails closed")
		}
		b, err := c.ValidatingAdmissionPolicyBindings().Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			missing = append(missing, "its binding "+name+" is missing")
		case err != nil:
			return fmt.Errorf("reading the admission policy binding %s: %w", name, err)
		case b.Spec.PolicyName != name || !slices.Contains(b.Spec.ValidationActions, admissionregistrationv1.Deny):
			missing = append(missing, "its binding "+name+" no longer denies with it")
		}
	}
	if len(missing) > 0 {
		return errors.New(joinClauses(missing))
	}
	return nil
}

// joinClauses joins clauses with commas and a final and
func joinClauses(c []string) string {
	switch len(c) {
	case 1:
		return c[0]
	case 2:
		return c[0] + " and " + c[1]
	}
	out := ""
	for i, s := range c {
		if i == len(c)-1 {
			out += "and " + s
		} else {
			out += s + ", "
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
