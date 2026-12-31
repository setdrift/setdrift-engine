// tests the agent's check of the chart's tokens and exec admission policies, and the finding it gives when they're missing, changed or off

package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// accessObjects gives back the chart's two policies and bindings for setdrift-agent, as the chart makes them
func accessObjects() (ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	fail := admissionregistrationv1.Fail
	for _, n := range AccessPolicyNames("setdrift-agent") {
		ps = append(ps, &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: n},
			Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{FailurePolicy: &fail}})
		bs = append(bs, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: n},
			Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: n, ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}}})
	}
	return ps, bs
}

// check that the policies as the chart makes them pass, and each way one goes wrong is named: a policy or binding gone, a policy that fails open,
// a binding that only warns or names another policy, and the chart saying it made none
func TestCheckAccessPolicies(t *testing.T) {
	ignore := admissionregistrationv1.Ignore
	cases := []struct {
		name string
		edit func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding)
		on   bool
		want string
	}{
		{"as the chart makes them", nil, true, ""},
		{"the exec policy gone", func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			return ps[:1], bs
		}, true, "the admission policy setdrift-agent-exec is missing"},
		{"the tokens binding gone", func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			return ps, bs[1:]
		}, true, "its binding setdrift-agent-tokens is missing"},
		{"the tokens policy failing open", func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			ps[0].Spec.FailurePolicy = &ignore
			return ps, bs
		}, true, "setdrift-agent-tokens no longer fails closed"},
		{"the exec binding only warning", func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			bs[1].Spec.ValidationActions = []admissionregistrationv1.ValidationAction{admissionregistrationv1.Warn}
			return ps, bs
		}, true, "its binding setdrift-agent-exec no longer denies"},
		{"the exec binding naming another policy", func(ps []*admissionregistrationv1.ValidatingAdmissionPolicy, bs []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) ([]*admissionregistrationv1.ValidatingAdmissionPolicy, []*admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			bs[1].Spec.PolicyName = "allow-all"
			return ps, bs
		}, true, "its binding setdrift-agent-exec no longer denies"},
		{"the chart made none", nil, false, ErrAccessPoliciesOff.Error()},
	}
	for _, c := range cases {
		ps, bs := accessObjects()
		if c.edit != nil {
			ps, bs = c.edit(ps, bs)
		}
		cs := fake.NewClientset()
		for _, p := range ps {
			if _, err := cs.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		for _, b := range bs {
			if _, err := cs.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(context.Background(), b, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		err := CheckAccessPolicies(context.Background(), cs.AdmissionregistrationV1(), "setdrift-agent", c.on)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		if !c.on && !errors.Is(err, ErrAccessPoliciesOff) {
			t.Errorf("%s: %v isn't ErrAccessPoliciesOff", c.name, err)
		}
	}
}

// check that a missing policy is an ACCESS_POLICY_MISSING error naming both policies and the kubelet path they don't cover, policies turned off a warning,
// and a passing check none
func TestAccessFinding(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.accessFinding(s, unreadState{access: "the admission policy setdrift-agent-exec is missing"})
	f := findingsWith(s, snapshot.AccessPolicyMissing)
	if len(f) != 1 || f[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_ERROR || !slices.Equal(f[0].GetNames(), []string{"setdrift-agent-tokens", "setdrift-agent-exec"}) {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, f[0].GetMessage(), "setdrift-agent-exec is missing", "helm upgrade", "nodes/proxy")
	s = &snapshotv1alpha1.Snapshot{}
	a.accessFinding(s, unreadState{access: ErrAccessPoliciesOff.Error(), accessOff: true})
	if f := findingsWith(s, snapshot.AccessPolicyMissing); len(f) != 1 || f[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_WARNING {
		t.Fatalf("findings with the policies off %v", s.GetFindings())
	}
	s = &snapshotv1alpha1.Snapshot{}
	a.accessFinding(s, unreadState{})
	if len(s.GetFindings()) != 0 {
		t.Errorf("a passing check added %v", s.GetFindings())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
