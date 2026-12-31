// runs one sync, checks the admission policy is in force, reads the CRDs, APIServices and discovery, and applies the role, or removes the role on uninstall

package rolesync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	rbacv1ac "k8s.io/client-go/applyconfigurations/rbac/v1"
	"k8s.io/client-go/dynamic"
	admissionv1client "k8s.io/client-go/kubernetes/typed/admissionregistration/v1"
	batchv1client "k8s.io/client-go/kubernetes/typed/batch/v1"
	rbacv1client "k8s.io/client-go/kubernetes/typed/rbac/v1"
	"k8s.io/client-go/rest"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// the definitions the syncer lists, CRDs and APIServices, never a custom resource
var (
	crdsGVR        = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	apiServicesGVR = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
)

// Syncer holds the clients one sync needs, cmd/agent fills it from its flags
type Syncer struct {
	// the release's names
	Names Names
	// CRDGroups is rbac.customResourceGroups, false writes only Extra
	CRDGroups bool
	// Extra is rbac.extraApiResources
	Extra []Resource
	// gets the policy and its binding, by name
	Admission admissionv1client.AdmissionregistrationV1Interface
	// applies and deletes the syncer's ClusterRole, by name
	RBAC rbacv1client.RbacV1Interface
	// lists the CRDs and APIServices
	Dynamic dynamic.Interface
	// reads /openapi/v3 for the built-in types a CRD's subtree may be a subset of, nil checks every CRD strictly
	OpenAPI rest.Interface
	Log     *slog.Logger
}

// Policy gets the admission policy and its binding and checks they're the chart's, the agent runs the same check before every snapshot
func (s *Syncer) Policy(ctx context.Context) error {
	return Check(ctx, s.Admission, s.Names)
}

// Check gets the policy and its binding by name and runs CheckPolicy on them, a get that fails for any reason but not found is its own error
func Check(ctx context.Context, c admissionv1client.AdmissionregistrationV1Interface, n Names) error {
	p, err := c.ValidatingAdmissionPolicies().Get(ctx, n.Policy(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		p, err = nil, nil
	}
	if err != nil {
		return fmt.Errorf("reading the admission policy %s: %w", n.Policy(), err)
	}
	b, err := c.ValidatingAdmissionPolicyBindings().Get(ctx, n.Policy(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		b, err = nil, nil
	}
	if err != nil {
		return fmt.Errorf("reading the admission policy binding %s: %w", n.Policy(), err)
	}
	return CheckPolicy(n, p, b)
}

// Run syncs once: it writes nothing unless the policy is in force, then applies one rule per group in a single write, so a removed CRD's rule goes too
// it gives back the skips, which aren't errors, and an error when it wrote nothing
func (s *Syncer) Run(ctx context.Context) ([]Skip, error) {
	if err := s.Names.Validate(); err != nil {
		return nil, err
	}
	// checking the policy and its binding first, without them the role is bounded by nothing
	if err := s.Policy(ctx); err != nil {
		return nil, fmt.Errorf("writing nothing: %w", err)
	}
	// invoking enforced to prove the API server enforces the policy, not only that it's there, its defined below
	if err := s.enforced(ctx); err != nil {
		return nil, fmt.Errorf("writing nothing: %w", err)
	}
	// invoking reclaim to take the role back from anyone else who wrote it, its defined below
	if err := s.reclaim(ctx); err != nil {
		return nil, err
	}
	in := Input{CRDGroups: s.CRDGroups, Extra: s.Extra}
	// the built-in types a CRD's subtree may be a subset of, from the API server; without them every CRD gets the strict check, which grants less, never more
	var builtins *Builtins
	if s.OpenAPI != nil {
		var err error
		if builtins, err = LoadBuiltins(ctx, s.OpenAPI); err != nil {
			s.Log.Warn("checking every CRD strictly, since the built-in types couldn't be read", "error", redact.Scrub(err))
		}
	}
	// invoking crds for the CRDs' groups and plurals, its defined below
	var err error
	if in.CRDs, err = s.crds(ctx, builtins); err != nil {
		return nil, err
	}
	// invoking aggregated for the groups an aggregated API serves, its defined below
	if in.Aggregated, err = s.aggregated(ctx); err != nil {
		return nil, err
	}
	rules, skips := Rules(in)
	for _, sk := range skips {
		s.Log.Warn("group left out of the role", "role", s.Names.CRDRole(), "skip", sk.String())
	}
	ac := rbacv1ac.ClusterRole(s.Names.CRDRole()).WithLabels(map[string]string{
		"app.kubernetes.io/name":       "setdrift-agent",
		"app.kubernetes.io/instance":   s.Names.Release,
		"app.kubernetes.io/managed-by": FieldManager,
	})
	// owned by the chart's binding to it, so the garbage collector deletes the role when Helm or Argo CD removes the binding: on uninstall,
	// a rollback or upgrade to a chart without the syncer, or rbac.syncRoles=false, none of which run this chart's hooks
	if b, err := s.RBAC.ClusterRoleBindings().Get(ctx, s.Names.CRDRole(), metav1.GetOptions{}); err == nil {
		// a binding made again has a new UID, and the role still owned by the old one goes to the garbage collector, so it's written now with the new owner
		if old, err := s.RBAC.ClusterRoles().Get(ctx, s.Names.CRDRole(), metav1.GetOptions{}); err == nil && len(old.OwnerReferences) == 1 && old.OwnerReferences[0].UID != b.UID {
			s.Log.Warn("the role's owner is an earlier binding, writing it with the binding made since", "role", s.Names.CRDRole(), "binding", b.Name)
		}
		ac.WithOwnerReferences(metav1ac.OwnerReference().WithAPIVersion("rbac.authorization.k8s.io/v1").WithKind("ClusterRoleBinding").WithName(b.Name).WithUID(b.UID))
	} else if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("reading the ClusterRoleBinding %s, the role's owner: %w", s.Names.CRDRole(), err)
	}
	// an empty list still goes, so the last group's rule is removed when its CRD is
	ac.Rules = []rbacv1ac.PolicyRuleApplyConfiguration{}
	for _, r := range rules {
		ac.WithRules(rbacv1ac.PolicyRule().WithAPIGroups(r.APIGroups...).WithResources(r.Resources...).WithVerbs(r.Verbs...))
	}
	role, err := s.RBAC.ClusterRoles().Apply(ctx, ac, metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	if err != nil {
		return skips, fmt.Errorf("applying the ClusterRole %s: %w", s.Names.CRDRole(), err)
	}
	groups := make([]string, 0, len(rules))
	for _, r := range role.Rules {
		groups = append(groups, r.APIGroups...)
	}
	s.Log.Info("role synced", "role", s.Names.CRDRole(), "groups", len(groups), "skipped", len(skips), "names", strings.Join(groups, ","))
	return skips, nil
}

// enforced asks the API server for a dry run of the one write the policy must always refuse, a read of Secrets into the role
// a policy that's there but not enforced, as while the API server is still loading a new one or with its admission plugin off, lets it through
// the dry run writes nothing either way
func (s *Syncer) enforced(ctx context.Context) error {
	probe := rbacv1ac.ClusterRole(s.Names.CRDRole()).WithRules(rbacv1ac.PolicyRule().WithAPIGroups("").WithResources("secrets").WithVerbs("get"))
	// a policy just installed takes the API server a few seconds to load, so a dry run it takes is tried again for up to a minute before the sync stops
	for try := 1; ; try++ {
		_, err := s.RBAC.ClusterRoles().Apply(ctx, probe, metav1.ApplyOptions{FieldManager: FieldManager, Force: true, DryRun: []string{metav1.DryRunAll}})
		switch {
		// a denial by the policy names it in the API server's message
		case apierrors.IsForbidden(err) && deniedBy(err, s.Names.Policy()):
			return nil
		case err != nil:
			return fmt.Errorf("checking the policy %s is enforced: %w", s.Names.Policy(), err)
		case try >= enforceTries:
			return fmt.Errorf("%w: the API server took a dry run granting Secrets to %s, so the policy %s isn't enforced", ErrPolicy, s.Names.CRDRole(), s.Names.Policy())
		}
		s.Log.Info("the policy isn't enforced yet, trying again", "policy", s.Names.Policy(), "try", try)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(enforceWait):
		}
	}
}

// enforceTries and enforceWait pace the check that the policy is enforced
var (
	enforceTries = 12
	enforceWait  = 5 * time.Second
)

// reclaim deletes the role when anyone but the syncer wrote it, like a role made under its name before the chart was installed, or edited by hand,
// so the apply that follows makes it again from the CRDs alone, without a field the syncer doesn't set, like an aggregation rule
func (s *Syncer) reclaim(ctx context.Context) error {
	role, err := s.RBAC.ClusterRoles().Get(ctx, s.Names.CRDRole(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the ClusterRole %s: %w", s.Names.CRDRole(), err)
	}
	if Foreign(s.Names, role) == "" {
		return nil
	}
	s.Log.Warn("the role was written by someone besides the syncer, making it again", "role", s.Names.CRDRole(), "why", Foreign(s.Names, role))
	// a finalizer would hold the role, rules and all, once deleted, so it's taken off first, an update the policy lets through since it only removes
	if len(role.Finalizers) > 0 {
		freed := role.DeepCopy()
		freed.Finalizers = nil
		if _, err := s.RBAC.ClusterRoles().Update(ctx, freed, metav1.UpdateOptions{FieldManager: FieldManager}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("taking the finalizers off the ClusterRole %s someone else wrote: %w", s.Names.CRDRole(), err)
		}
	}
	if role.DeletionTimestamp == nil {
		if err := s.RBAC.ClusterRoles().Delete(ctx, s.Names.CRDRole(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &role.UID}}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting the ClusterRole %s someone else wrote: %w", s.Names.CRDRole(), err)
		}
	}
	// waiting for it to go, so the apply makes a new one rather than meet the old one being deleted
	for range 20 {
		if _, err := s.RBAC.ClusterRoles().Get(ctx, s.Names.CRDRole(), metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("the ClusterRole %s someone else wrote is still there after it was deleted", s.Names.CRDRole())
}

// Foreign tells why the syncer's role isn't only the syncer's, empty when it is: it's being deleted, or holds an aggregation rule, a finalizer, an owner but the chart's binding,
// a label or annotation outside app.kubernetes.io/, a field another manager wrote, or a rule the policy refuses, as one written while the policy was missing could;
// a label is how the built-in view, edit and admin roles aggregate others, rbac.authorization.k8s.io/aggregate-to-view: "true" would hand this role's reads to every holder of view
// the syncer makes such a role again, and the agent reports it until then
func Foreign(n Names, role *rbacv1.ClusterRole) string {
	if role == nil {
		return ""
	}
	switch {
	case role.DeletionTimestamp != nil:
		return "it's being deleted" + finalizersOf(role)
	case role.AggregationRule != nil:
		return "it has an aggregation rule"
	case len(role.Finalizers) > 0:
		return "it has finalizers" + finalizersOf(role)
	case len(role.OwnerReferences) > 1 || len(role.OwnerReferences) == 1 && (role.OwnerReferences[0].Kind != "ClusterRoleBinding" || role.OwnerReferences[0].Name != n.CRDRole()):
		return "it has an owner besides the chart's binding to it"
	}
	for _, k := range sortedKeys(role.Labels) {
		if !strings.HasPrefix(k, "app.kubernetes.io/") {
			return "it has the label " + k + ", which the syncer never sets"
		}
	}
	for _, k := range sortedKeys(role.Annotations) {
		if !strings.HasPrefix(k, "app.kubernetes.io/") {
			return "it has the annotation " + k + ", which the syncer never sets"
		}
	}
	for _, m := range role.ManagedFields {
		if m.Manager != FieldManager {
			return "the field manager " + m.Manager + " wrote it"
		}
	}
	for _, r := range role.Rules {
		if reason := refuseRule(r); reason != "" {
			return "it holds a rule the admission policy refuses: " + reason
		}
	}
	return ""
}

// finalizersOf names a role's finalizers
func finalizersOf(role *rbacv1.ClusterRole) string {
	if len(role.Finalizers) == 0 {
		return ""
	}
	return ", held by " + strings.Join(role.Finalizers, ", ")
}

// refuseRule tells why the policy would refuse a rule in the syncer's role, empty when it takes it
func refuseRule(r rbacv1.PolicyRule) string {
	if len(r.NonResourceURLs) > 0 {
		return "a URL"
	}
	for _, v := range r.Verbs {
		if !slices.Contains(readVerbs, v) {
			return "the verb " + v
		}
	}
	for _, g := range r.APIGroups {
		if reason := RefuseGroup(g); reason != "" {
			return g + ", " + reason
		}
	}
	for _, res := range r.Resources {
		if reason := RefuseResource(res); reason != "" {
			return res + ", " + reason
		}
	}
	if len(r.ResourceNames) > 0 {
		return "resource names"
	}
	return ""
}

// Remove deletes the syncer's role, the chart's pre-delete hook runs it, a role already gone is no error
func (s *Syncer) Remove(ctx context.Context) error {
	err := s.RBAC.ClusterRoles().Delete(ctx, s.Names.CRDRole(), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the ClusterRole %s: %w", s.Names.CRDRole(), err)
	}
	s.Log.Info("role removed", "role", s.Names.CRDRole())
	return nil
}

// crds lists the CRDs and gives back each one's group, plural, whether a version is served, and why CheckCRD doesn't grant it with builtins
func (s *Syncer) crds(ctx context.Context, builtins *Builtins) ([]CRD, error) {
	list, err := s.Dynamic.Resource(crdsGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing CRDs: %w", err)
	}
	out := make([]CRD, 0, len(list.Items))
	for _, item := range list.Items {
		group, _, _ := unstructured.NestedString(item.Object, "spec", "group")
		plural, _, _ := unstructured.NestedString(item.Object, "spec", "names", "plural")
		versions, _, _ := unstructured.NestedSlice(item.Object, "spec", "versions")
		served := slices.ContainsFunc(versions, func(v any) bool {
			m, _ := v.(map[string]any)
			b, _ := m["served"].(bool)
			return b
		})
		// invoking CheckCRD for why it isn't granted on its own, its defined in crdcheck.go
		out = append(out, CRD{Group: group, Plural: plural, Served: served, Reason: CheckCRD(item.Object, builtins)})
	}
	return out, nil
}

// aggregated lists the APIServices and gives back each group one hands to a Service, with the Service
func (s *Syncer) aggregated(ctx context.Context) (map[string]string, error) {
	list, err := s.Dynamic.Resource(apiServicesGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing APIServices: %w", err)
	}
	out := map[string]string{}
	for _, item := range list.Items {
		group, _, _ := unstructured.NestedString(item.Object, "spec", "group")
		ns, _, _ := unstructured.NestedString(item.Object, "spec", "service", "namespace")
		name, found, _ := unstructured.NestedString(item.Object, "spec", "service", "name")
		if group != "" && found {
			out[group] = "the Service " + ns + "/" + name
		}
	}
	return out, nil
}

// RunsSelector is the label selector of the syncer's Jobs, the CronJob's job template's labels
func (n Names) RunsSelector() string {
	return "app.kubernetes.io/name=setdrift-role-syncer,app.kubernetes.io/instance=" + n.Release
}

// CheckSyncer tells if the syncer is keeping its role, the agent runs it before every snapshot beside Check:
// its role must be only the syncer's, as Foreign tells, and its last two finished runs can't both have failed, as a run refused by the policy every time does
// a role not made yet, or Jobs it can't list, are no failure, the UNREAD_GROUPS finding covers a role that's late
func CheckSyncer(ctx context.Context, rbac rbacv1client.RbacV1Interface, batch batchv1client.BatchV1Interface, n Names) error {
	role, err := rbac.ClusterRoles().Get(ctx, n.CRDRole(), metav1.GetOptions{})
	if err == nil {
		if why := Foreign(n, role); why != "" {
			return fmt.Errorf("the ClusterRole %s isn't only the role syncer's, %s; the syncer deletes and makes it again on its next run, and if it can't, delete it with kubectl delete clusterrole %s", n.CRDRole(), why, n.CRDRole())
		}
	}
	// the chart's binding to the role is its owner: one made again, as helm upgrade --force or Argo CD's Replace=true do, has a new UID,
	// so the garbage collector deletes the role, and the agent reads no CRD until the syncer's next run writes it with the new owner
	if b, berr := rbac.ClusterRoleBindings().Get(ctx, n.CRDRole(), metav1.GetOptions{}); berr == nil {
		switch {
		case apierrors.IsNotFound(err) && time.Since(b.CreationTimestamp.Time) > settleTime:
			return fmt.Errorf("the ClusterRole %s is missing, so the agent reads no CRD; the role syncer writes it again on its next run, "+
				"or at once with kubectl -n %s create job --from=cronjob/%s %s", n.CRDRole(), n.Namespace, n.CronJob(), n.ManualJob())
		case err == nil && len(role.OwnerReferences) == 1 && role.OwnerReferences[0].UID != b.UID:
			return fmt.Errorf("the ClusterRole %s is owned by an earlier ClusterRoleBinding %s, one made again since, so the garbage collector deletes the role; "+
				"the role syncer writes it again with the new owner on its next run, or at once with kubectl -n %s create job --from=cronjob/%s %s",
				n.CRDRole(), n.CRDRole(), n.Namespace, n.CronJob(), n.ManualJob())
		}
	}
	jobs, err := batch.Jobs(n.Namespace).List(ctx, metav1.ListOptions{LabelSelector: n.RunsSelector()})
	if err != nil {
		return nil
	}
	var finished []batchv1.Job
	for _, j := range jobs.Items {
		if jobDone(j) != "" {
			finished = append(finished, j)
		}
	}
	slices.SortFunc(finished, func(a, b batchv1.Job) int { return b.CreationTimestamp.Compare(a.CreationTimestamp.Time) })
	// each run's Job tries again once before it fails, so a failed Job is two failed tries in a row, not one blip, and the CronJob keeps only the last failed one
	if len(finished) > 0 && jobDone(finished[0]) == string(batchv1.JobFailed) {
		return fmt.Errorf("the role syncer's last run failed twice, as %s, so no new CRD is read; see why with kubectl -n %s logs job/%s",
			jobReason(finished[0]), n.Namespace, finished[0].Name)
	}
	return nil
}

// settleTime is how long after the chart makes the binding the role may be missing, while the install's own run writes it
const settleTime = 10 * time.Minute

// jobDone gives back Complete or Failed for a finished Job, empty for one still running
func jobDone(j batchv1.Job) string {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return string(c.Type)
		}
	}
	return ""
}

// jobReason gives back why a Job failed, by its Failed condition's reason
func jobReason(j batchv1.Job) string {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Reason != "" {
			return c.Reason
		}
	}
	return "failed"
}

// deniedBy tells if err is the API server's answer naming policy, as a ValidatingAdmissionPolicy's denial does
func deniedBy(err error, policy string) bool {
	var st apierrors.APIStatus
	return errors.As(err, &st) && strings.Contains(st.Status().Message, policy)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
