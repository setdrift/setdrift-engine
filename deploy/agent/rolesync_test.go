// tests what the chart renders with the role syncer, rbac.syncRoles, the default: both roles and their bindings, the syncer's ServiceAccount, role,
// CronJob, NetworkPolicy and uninstall hook, the admission policy, and that rbac.syncRoles=false renders none of them

package agent

import (
	"bytes"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"

	agentpkg "setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/internal/rolesync"
)

// rendered is every object one render gives, by kind and name
type rendered map[string][]byte

// renderAll renders the whole chart as the release acme in shop, giving back each object by kind/name, or helm's output when it fails
func renderAll(t *testing.T, sets ...string) (rendered, string) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	args := []string{"template", "acme", "../../charts/setdrift-agent", "--namespace", "shop", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command("helm", args...).CombinedOutput()
	if err != nil {
		return nil, string(out)
	}
	objs := rendered{}
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var meta struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Kind != "" {
			objs[meta.Kind+"/"+meta.Metadata.Name] = doc
		}
	}
	return objs, ""
}

// get reads one rendered object into obj, failing the test when it isn't there
func (r rendered) get(t *testing.T, key string, obj any) {
	t.Helper()
	doc, ok := r[key]
	if !ok {
		t.Fatalf("the chart didn't render %s", key)
	}
	if err := yaml.UnmarshalStrict(doc, obj); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
}

// acme are the names of the release the tests render
var acme = rolesync.Names{Release: "acme", Namespace: "shop"}

// check that the agent's role names every resource, grants only reads and no Secrets, and that the chart binds the syncer's role without rendering it
func TestSyncRoles(t *testing.T) {
	objs, out := renderAll(t)
	if objs == nil {
		t.Fatalf("helm template failed without a cluster, which the role syncer needs none of:\n%s", out)
	}
	var role rbacv1.ClusterRole
	objs.get(t, "ClusterRole/acme", &role)
	for _, r := range role.Rules {
		if !slices.Equal(r.Verbs, []string{"get", "list", "watch"}) || len(r.NonResourceURLs) > 0 {
			t.Errorf("the agent's role grants %+v", r)
		}
		for _, g := range r.APIGroups {
			if g == "*" || rolesync.RefuseGroup(g) != "" && g != "" && !rolesync.Builtin(g) {
				t.Errorf("the agent's role grants the group %q", g)
			}
		}
		for _, res := range r.Resources {
			if rolesync.RefuseResource(res) != "" {
				t.Errorf("the agent's role grants %q in %v", res, r.APIGroups)
			}
		}
	}
	if _, ok := objs["ClusterRole/acme-crds"]; ok {
		t.Error("the chart renders the syncer's role, so Helm and Argo CD would fight the syncer over it")
	}
	for _, b := range []struct{ name, role, sa string }{{"acme", "acme", "acme"}, {"acme-crds", "acme-crds", "acme"}, {"acme-roles", "acme-roles", "acme-roles"}} {
		var crb rbacv1.ClusterRoleBinding
		objs.get(t, "ClusterRoleBinding/"+b.name, &crb)
		if crb.RoleRef.Kind != "ClusterRole" || crb.RoleRef.Name != b.role || len(crb.Subjects) != 1 ||
			crb.Subjects[0] != (rbacv1.Subject{Kind: "ServiceAccount", Name: b.sa, Namespace: "shop"}) {
			t.Errorf("the binding %s is %+v, want ClusterRole %s to ServiceAccount shop/%s", b.name, crb, b.role, b.sa)
		}
	}
}

// check that the resources the chart's role names are the ones the role syncer takes for the built-in types the agent reads, rolesync.CoreResources and
// rolesync.BuiltinResources, so a CRD's subtree is only ever taken for a type the role really reads
func TestBuiltinResources(t *testing.T) {
	objs, out := renderAll(t)
	if objs == nil {
		t.Fatal(out)
	}
	var role rbacv1.ClusterRole
	objs.get(t, "ClusterRole/acme", &role)
	got := map[string][]string{}
	for _, r := range role.Rules {
		for _, g := range r.APIGroups {
			got[g] = append(got[g], r.Resources...)
		}
	}
	want := map[string][]string{"": rolesync.CoreResources}
	for g, rs := range rolesync.BuiltinResources {
		want[g] = rs
	}
	if len(got) != len(want) {
		t.Errorf("the chart's role names the groups %v, rolesync %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	for g, rs := range want {
		if !slices.Equal(slices.Sorted(slices.Values(got[g])), slices.Sorted(slices.Values(rs))) {
			t.Errorf("in %q the chart's role names %v, rolesync %v", g, got[g], rs)
		}
	}
}

// check that the syncer's ServiceAccount reads only definitions, gets the policy by name, and writes only its role by name, never admission policies
func TestSyncerRole(t *testing.T) {
	objs, out := renderAll(t)
	if objs == nil {
		t.Fatal(out)
	}
	var sa corev1.ServiceAccount
	objs.get(t, "ServiceAccount/acme-roles", &sa)
	var role rbacv1.ClusterRole
	objs.get(t, "ClusterRole/acme-roles", &role)
	// the rules the admission policy pins the role to, so the chart and the policy never drift
	want := rolesync.SyncerRules(rolesync.Names{Release: "acme", Namespace: "setdrift"})
	if len(role.Rules) != len(want) {
		t.Fatalf("the syncer's role is %+v", role.Rules)
	}
	for i := range want {
		r := role.Rules[i]
		if !slices.Equal(r.APIGroups, want[i].APIGroups) || !slices.Equal(r.Resources, want[i].Resources) ||
			!slices.Equal(r.ResourceNames, want[i].ResourceNames) || !slices.Equal(r.Verbs, want[i].Verbs) {
			t.Errorf("the syncer's rule %d is %+v, want %+v", i, r, want[i])
		}
	}
}

// check the CronJob runs the agent's image as the syncer, hourly one at a time, with the values it reads, a hook runs it on install and upgrade, and one removes the role
func TestSyncerCronJob(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	objs, out := renderAll(t, "image.digest="+digest, "rbac.extraApiResources[0].group=usage.acme.example.com", "rbac.extraApiResources[0].resource=usages",
		"rbac.extraApiResources[1].group=metrics.acme.example.com", "rbac.extraApiResources[1].resource=samples", "rbac.customResourceGroups=false", "networkPolicy.apiServer.cidrs={10.0.0.1/32}")
	if objs == nil {
		t.Fatal(out)
	}
	var cj batchv1.CronJob
	objs.get(t, "CronJob/acme-roles", &cj)
	if cj.Spec.Schedule != "55 * * * *" || cj.Spec.ConcurrencyPolicy != batchv1.ForbidConcurrent || cj.Spec.TimeZone == nil || *cj.Spec.TimeZone != "Etc/UTC" {
		t.Errorf("the CronJob runs %q with %s", cj.Spec.Schedule, cj.Spec.ConcurrencyPolicy)
	}
	var now batchv1.Job
	objs.get(t, "Job/acme-roles-now", &now)
	if now.Annotations["helm.sh/hook"] != "post-install,post-upgrade,post-rollback" || !slices.Equal(now.Spec.Template.Spec.Containers[0].Args, cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args) ||
		now.Spec.Template.Spec.ServiceAccountName != "acme-roles" || now.Labels["app.kubernetes.io/name"] != "setdrift-role-syncer" || now.Labels["app.kubernetes.io/instance"] != "acme" {
		t.Errorf("the install and upgrade run is %+v", now)
	}
	pod := cj.Spec.JobTemplate.Spec.Template.Spec
	c := pod.Containers[0]
	if pod.ServiceAccountName != "acme-roles" || c.Image != "ghcr.io/setdrift/agent@"+digest {
		t.Errorf("the CronJob runs %s as %s, want the agent's image by digest as acme-roles", c.Image, pod.ServiceAccountName)
	}
	wantArgs := []string{"sync-roles", "--release=acme", "--custom-resource-groups=false", "--extra-api-resources=metrics.acme.example.com/samples,usage.acme.example.com/usages"}
	if !slices.Equal(c.Args, wantArgs) {
		t.Errorf("the CronJob's args are %v, want %v", c.Args, wantArgs)
	}
	if c.SecurityContext == nil || c.SecurityContext.ReadOnlyRootFilesystem == nil || !*c.SecurityContext.ReadOnlyRootFilesystem ||
		c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation {
		t.Error("the syncer's container can write its filesystem or escalate")
	}
	var dep struct {
		Spec struct {
			Template struct {
				Spec corev1.PodSpec
			}
		}
	}
	if err := yaml.Unmarshal(objs["Deployment/acme"], &dep); err != nil || dep.Spec.Template.Spec.Containers[0].Image != c.Image {
		t.Errorf("the syncer and the agent run different images: %v", err)
	}
	var hook batchv1.Job
	objs.get(t, "Job/acme-roles-remove", &hook)
	if hook.Annotations["helm.sh/hook"] != "pre-delete" || !slices.Contains(hook.Spec.Template.Spec.Containers[0].Args, "--remove") ||
		hook.Spec.Template.Spec.ServiceAccountName != "acme-roles" || hook.Spec.Template.Spec.Containers[0].Image != c.Image {
		t.Errorf("the uninstall hook is %+v", hook)
	}
	// the syncer cleans up after itself: the CronJob keeps one run that passed and one that failed, and every Job, by hand or a hook, goes after it ends
	one := func(p *int32) bool { return p != nil && *p == 1 }
	if !one(cj.Spec.SuccessfulJobsHistoryLimit) || !one(cj.Spec.FailedJobsHistoryLimit) || !one(cj.Spec.JobTemplate.Spec.BackoffLimit) {
		t.Errorf("the CronJob keeps %v passed and %v failed runs, each retried %v times, want 1, 1 and 1",
			cj.Spec.SuccessfulJobsHistoryLimit, cj.Spec.FailedJobsHistoryLimit, cj.Spec.JobTemplate.Spec.BackoffLimit)
	}
	for name, ttl := range map[string]*int32{"the CronJob's runs": cj.Spec.JobTemplate.Spec.TTLSecondsAfterFinished, "the install run": now.Spec.TTLSecondsAfterFinished,
		"the uninstall hook": hook.Spec.TTLSecondsAfterFinished} {
		if ttl == nil || *ttl <= 0 || *ttl > 86400 {
			t.Errorf("%s stay %v seconds after they end, want at most a day", name, ttl)
		}
	}
	for _, j := range []batchv1.Job{now, hook} {
		if !strings.Contains(j.Annotations["helm.sh/hook-delete-policy"], "hook-succeeded") || !strings.Contains(j.Annotations["helm.sh/hook-delete-policy"], "before-hook-creation") {
			t.Errorf("Helm leaves the hook %s behind: %q", j.Name, j.Annotations["helm.sh/hook-delete-policy"])
		}
	}
	var np networkingv1.NetworkPolicy
	objs.get(t, "NetworkPolicy/acme-roles", &np)
	if len(np.Spec.Ingress) != 0 || len(np.Spec.Egress) != 1 || len(np.Spec.Egress[0].To) != 1 || np.Spec.Egress[0].To[0].IPBlock == nil ||
		np.Spec.Egress[0].To[0].IPBlock.CIDR != "10.0.0.1/32" {
		t.Errorf("the syncer's NetworkPolicy allows more than the API server: %+v", np.Spec)
	}
	if np.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != cj.Spec.JobTemplate.Spec.Template.Labels["app.kubernetes.io/name"] ||
		np.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != hook.Spec.Template.Labels["app.kubernetes.io/name"] {
		t.Error("the NetworkPolicy doesn't select the syncer's and the hook's pods")
	}
	if np.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] == "setdrift-agent" {
		t.Error("the syncer's NetworkPolicy selects the agent's pod too")
	}
}

// check that the admission policy the chart installs is the one the syncer and the agent check, for any release and namespace
func TestSyncPolicy(t *testing.T) {
	for _, n := range []rolesync.Names{acme, {Release: "setdrift-agent", Namespace: "setdrift"}, {Release: strings.Repeat("a", 53), Namespace: "shop"}} {
		args := []string{"template", n.Release, "../../charts/setdrift-agent", "--namespace", n.Namespace, "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
			"--show-only", "templates/rolesync-policy.yaml"}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, out)
		}
		docs := bytes.Split(out, []byte("\n---"))
		var p admissionregistrationv1.ValidatingAdmissionPolicy
		var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
		for _, doc := range docs {
			var meta struct{ Kind string }
			_ = yaml.Unmarshal(doc, &meta)
			switch meta.Kind {
			case "ValidatingAdmissionPolicy":
				err = yaml.UnmarshalStrict(doc, &p)
			case "ValidatingAdmissionPolicyBinding":
				err = yaml.UnmarshalStrict(doc, &b)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if p.Name != n.Policy() || b.Name != n.Policy() {
			t.Fatalf("the policy is named %q and its binding %q, want %q", p.Name, b.Name, n.Policy())
		}
		if err := rolesync.CheckPolicy(n, &p, &b); err != nil {
			t.Errorf("release %s in %s: the chart's policy isn't the one the syncer checks: %v", n.Release, n.Namespace, err)
		}
	}
}

// check that rbac.syncRoles=false is today's install-time lookup, with no syncer, second role or policy, and that rbac.create=false renders none either
func TestSyncRolesOff(t *testing.T) {
	for _, sets := range [][]string{{"rbac.syncRoles=false", "rbac.renderedGroupsOnly=true"}, {"rbac.create=false"}} {
		objs, out := renderAll(t, sets...)
		if objs == nil {
			t.Fatal(out)
		}
		for key := range objs {
			// the tokens and exec policies are the chart's whether or not the syncer is on
			if (strings.HasPrefix(key, "ValidatingAdmissionPolicy") && strings.HasSuffix(key, "/acme-rbac")) || strings.HasSuffix(key, "/acme-roles") || strings.HasSuffix(key, "/acme-crds") ||
				strings.HasPrefix(key, "CronJob/") || strings.HasPrefix(key, "Job/") {
				t.Errorf("with %v the chart renders %s", sets, key)
			}
		}
	}
	objs, _ := renderAll(t, "rbac.syncRoles=false", "rbac.renderedGroupsOnly=true")
	var role rbacv1.ClusterRole
	objs.get(t, "ClusterRole/acme", &role)
	// the core rule, each built-in group's, then each of rbac.renderedGroups', every one naming its resources
	if i := slices.IndexFunc(role.Rules, func(r rbacv1.PolicyRule) bool { return slices.Equal(r.APIGroups, []string{"cert-manager.io"}) }); i < 0 ||
		!slices.Equal(role.Rules[i].Resources, []string{"certificaterequests", "certificates", "clusterissuers", "issuers"}) ||
		slices.ContainsFunc(role.Rules, func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, "*") || len(r.APIGroups) != 1 }) {
		t.Errorf("rbac.syncRoles=false isn't the install-time role: %+v", role.Rules)
	}
	// the core rule comes first and is rolesync.CoreResources, as the policy reads it; this role has no wildcard, the policy's wildcard shape is only an older chart's role during a rollback
	if r := role.Rules[0]; !slices.Equal(r.APIGroups, []string{""}) || !slices.Equal(r.Resources, rolesync.CoreResources) || !slices.Equal(r.Verbs, []string{"get", "list", "watch"}) {
		t.Errorf("the chart's core rule isn't rolesync.CoreResources: %+v", r)
	}
	// and without a cluster, the fallback still fails rather than read only the common groups
	if objs, _ := renderAll(t, "rbac.syncRoles=false"); objs != nil {
		t.Error("rbac.syncRoles=false rendered without a cluster or rbac.extraApiResources")
	}
	// rbac.extraApiResources adds its resources named, in a rule of their own, never "*"
	objs, out := renderAll(t, "rbac.syncRoles=false", "rbac.renderedGroupsOnly=true", "rbac.extraApiResources[0].group=usage.acme.example.com", "rbac.extraApiResources[0].resource=pods",
		"rbac.extraApiResources[1].group=usage.acme.example.com", "rbac.extraApiResources[1].resource=reports")
	if objs == nil {
		t.Fatal(out)
	}
	role = rbacv1.ClusterRole{}
	objs.get(t, "ClusterRole/acme", &role)
	last := role.Rules[len(role.Rules)-1]
	if !slices.Equal(last.APIGroups, []string{"usage.acme.example.com"}) || !slices.Equal(last.Resources, []string{"pods", "reports"}) ||
		!slices.Equal(last.Verbs, []string{"get", "list", "watch"}) {
		t.Errorf("rbac.extraApiResources with rbac.syncRoles=false gave %+v", role.Rules)
	}
}

// check that the chart refuses each rbac.extraApiResources item the policy would, so a bad opt-in fails at install rather than in every sync, in both modes
func TestSyncRefusesExtraResources(t *testing.T) {
	item := func(g, r string) []string {
		return []string{"rbac.extraApiResources[0].group=" + g, "rbac.extraApiResources[0].resource=" + r}
	}
	for _, c := range []struct {
		sets []string
		want string
	}{
		{item("", "configmaps"), "can't name the core group"},
		{item("*", "pods"), `can't name the group "*"`},
		{item("usage.acme.example.com", "*"), "can't name every resource of usage.acme.example.com"},
		{item("subresources.kubevirt.io", "virtualmachineinstances/console"), "can't name the subresource"},
		{item("vault.acme.example.com", "secrets"), "can't name secrets"},
		{item("vault.acme.example.com", "Secrets"), "can't name secrets"},
		{item("aks.clusterconfig.azure.com", "things"), "can't name aks.clusterconfig.azure.com"},
		{item("Extensions.AKS.ClusterConfig.Azure.com.", "things"), "the agent never reads aks.clusterconfig.azure.com"},
		{item("clusterconfig.azure.com", "fluxconfigs"), "can't name clusterconfig.azure.com"},
		{item("tap.linkerd.io", "taps"), "can't name tap.linkerd.io"},
		{item("Shop_Acme.example.com", "carts"), "isn't an API group"},
		{item("usage.acme.example.com", "Pods"), "isn't a resource"},
		{[]string{"rbac.extraApiResources={usage.acme.example.com}"}, "takes one {group, resource} per item"},
		{item("metrics.k8s.io", "pods"), "a group the API server serves itself"},
		{item("Storage.K8s.io.", "storageclasses"), "a group the API server serves itself"},
		{item("acme", "things"), "a group the API server serves itself, or one without a dot"},
	} {
		for _, mode := range [][]string{nil, {"rbac.syncRoles=false", "rbac.renderedGroupsOnly=true"}} {
			objs, out := renderAll(t, append(slices.Clone(c.sets), mode...)...)
			if objs != nil {
				t.Errorf("%v %v rendered", c.sets, mode)
			} else if !strings.Contains(out, c.want) {
				t.Errorf("%v %v failed for another reason:\n%s", c.sets, mode, out)
			}
		}
	}
}

// check that rbac.extraApiGroups, which granted whole groups, fails with the rbac.extraApiResources list to use instead, never converted quietly,
// naming a CRD's plurals when the cluster has its CRDs and kubectl api-resources when it doesn't
func TestSyncExtraGroupsGone(t *testing.T) {
	objs, out := renderAll(t, "rbac.extraApiGroups={usage.acme.example.com}")
	if objs != nil {
		t.Fatal("rbac.extraApiGroups rendered")
	}
	for _, want := range []string{"rbac.extraApiGroups is gone", `--set-json 'rbac.extraApiGroups=null' --set-json 'rbac.extraApiResources=[{"group":"usage.acme.example.com","resource":"RESOURCE"}]'`,
		"kubectl api-resources --api-group=usage.acme.example.com -o name"} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure doesn't say %q:\n%s", want, out)
		}
	}
	values := writeValues(t, "fakeLookup:\n  kubeSystem:\n    metadata:\n      name: kube-system\n  crds:\n    items:\n      - spec:\n          group: shop.acme.example.com\n          names:\n            plural: carts\n"+
		"      - spec:\n          group: shop.acme.example.com\n          names:\n            plural: orders\n  apiServices:\n    items: []\nrbac:\n  extraApiGroups: [shop.acme.example.com]\n")
	_, out = helmRBAC(t, withLookups(t), values)
	if want := `'rbac.extraApiResources=[{"group":"shop.acme.example.com","resource":"carts"},{"group":"shop.acme.example.com","resource":"orders"}]'`; !strings.Contains(out, want) {
		t.Errorf("with the CRDs there the failure doesn't say %q:\n%s", want, out)
	}
	// an empty list, as an older chart's defaults kept by --reuse-values hold, is no opt-in and renders
	if objs, out := renderAll(t, "rbac.extraApiGroups=null"); objs == nil {
		t.Errorf("no rbac.extraApiGroups failed:\n%s", out)
	}
}

// check that the syncer's minute is 5 minutes before the cluster's hourly timer snapshot, which the agent places by the kube-system namespace's UID,
// worked out the same as the agent does, and that rbac.syncMinute sets it, a bad one fails, and the agent is told it
func TestSyncMinute(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	render := func(chart string, sets ...string) (string, string) {
		args := []string{"template", "acme", chart, "--namespace", "shop", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots", "--show-only", "templates/rolesync.yaml"}
		for _, s := range sets {
			args = append(args, "--set", s)
		}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			return "", string(out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "schedule: "); ok {
				return strings.Trim(v, `"`), ""
			}
		}
		return "", string(out)
	}
	chart := withLookups(t)
	for _, c := range []struct {
		uid, interval string
	}{{"6f1c2a3e-1d4b-4c5e-9f00-acme00000001", "1h"}, {"0b7d9e11-2f3a-4b5c-8d6e-acme00000002", "1h"}, {"0b7d9e11-2f3a-4b5c-8d6e-acme00000002", "30m"}, {"a1", "1h30m"}} {
		every, _ := time.ParseDuration(c.interval)
		offset := agentpkg.IdentityOffset(c.uid, every)
		want := fmt.Sprintf("%d * * * *", (int(offset/time.Minute)%60+55)%60)
		got, out := render(chart, "fakeLookup.kubeSystem.metadata.name=kube-system", "fakeLookup.kubeSystem.metadata.uid="+c.uid, "capture.interval="+c.interval)
		if got != want {
			t.Errorf("for %s and %s the schedule is %q, want %q, the agent's offset %v less 5 minutes\n%s", c.uid, c.interval, got, want, offset, out)
		}
	}
	if got, out := render(chart, "fakeLookup.kubeSystem.metadata.name=kube-system", "fakeLookup.kubeSystem.metadata.uid=x", "rbac.syncMinute=7"); got != "7 * * * *" {
		t.Errorf("rbac.syncMinute=7 gave %q\n%s", got, out)
	}
	for _, bad := range []string{"60", "-1", "1.5", "soon"} {
		if got, out := render(chart, "rbac.syncMinute="+bad); got != "" || !strings.Contains(out, "a whole number from 0 to 59") {
			t.Errorf("rbac.syncMinute=%s gave %q\n%s", bad, got, out)
		}
	}
	// an interval Go parses but the chart can't work out, like 1.5h, fails the render rather than fall back to a minute that misses the snapshot, unless rbac.syncMinute is set
	for _, odd := range []string{"1.5h", "90m0.5s", "3600000ms"} {
		if got, out := render(chart, "fakeLookup.kubeSystem.metadata.name=kube-system", "fakeLookup.kubeSystem.metadata.uid=x", "capture.interval="+odd); got != "" ||
			!strings.Contains(out, "isn't written in whole hours, minutes and seconds") {
			t.Errorf("capture.interval=%s gave %q\n%s", odd, got, out)
		}
		if got, out := render(chart, "fakeLookup.kubeSystem.metadata.name=kube-system", "fakeLookup.kubeSystem.metadata.uid=x", "capture.interval="+odd, "rbac.syncMinute=9"); got != "9 * * * *" {
			t.Errorf("capture.interval=%s with rbac.syncMinute=9 gave %q\n%s", odd, got, out)
		}
	}
	objs, out := renderAll(t, "rbac.syncMinute=12")
	if objs == nil {
		t.Fatal(out)
	}
	if !strings.Contains(string(objs["Deployment/acme"]), "name: ROLE_SYNC_MINUTE\n              value: \"12\"") {
		t.Error("the agent isn't told the syncer's minute")
	}
}

// check that the chart refuses a namespace other workloads share, since the policy refuses every binding to the group of all its ServiceAccounts
func TestSyncDedicatedNamespace(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	for _, ns := range []string{"kube-system", "default", "kube-public", "kube-node-lease"} {
		out, err := exec.Command("helm", "template", "acme", "../../charts/setdrift-agent", "--namespace", ns, "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "dedicated namespace") {
			t.Errorf("the chart rendered in %s:\n%s", ns, out)
		}
		if out, err := exec.Command("helm", "template", "acme", "../../charts/setdrift-agent", "--namespace", ns, "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
			"--set", "rbac.syncRoles=false", "--set", "rbac.renderedGroupsOnly=true").CombinedOutput(); err != nil {
			t.Errorf("without the syncer the chart failed in %s:\n%s", ns, out)
		}
	}
}

// check that a release name up to Helm's 53 characters renders every object within Kubernetes' name limits, the CronJob within 52 so its Jobs' names fit,
// that two long names that start the same get CronJobs of their own, and that the syncer's and agent's messages name the CronJob the chart renders
func TestSyncLongRelease(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	cronJobs := map[string]string{}
	for _, release := range []string{strings.Repeat("a", 46), strings.Repeat("a", 47), strings.Repeat("a", 52) + "b", strings.Repeat("a", 52) + "c", strings.Repeat("a", 36) + "-" + strings.Repeat("b", 16)} {
		out, err := exec.Command("helm", "template", release, "../../charts/setdrift-agent", "--namespace", "shop", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
			"--set", "networkPolicy.enabled=true").CombinedOutput()
		if err != nil {
			t.Fatalf("release %s (%d characters) didn't render:\n%s", release, len(release), out)
		}
		var cronJob string
		for _, doc := range bytes.Split(out, []byte("\n---")) {
			var meta struct {
				Kind     string
				Metadata struct{ Name string }
			}
			if err := yaml.Unmarshal(doc, &meta); err != nil {
				t.Fatal(err)
			}
			limit := 63
			switch meta.Kind {
			case "":
				continue
			case "CronJob":
				limit, cronJob = 52, meta.Metadata.Name
			}
			if len(meta.Metadata.Name) > limit {
				t.Errorf("release %s: %s %s is %d characters, past %d", release, meta.Kind, meta.Metadata.Name, len(meta.Metadata.Name), limit)
			}
		}
		n := rolesync.Names{Release: release, Namespace: "shop"}
		if cronJob != n.CronJob() {
			t.Errorf("release %s: the chart's CronJob is %s, the syncer's messages name %s", release, cronJob, n.CronJob())
		}
		if len(n.ManualJob()) > 63 {
			t.Errorf("release %s: the manual Job's name %s is past 63", release, n.ManualJob())
		}
		if other, ok := cronJobs[cronJob]; ok {
			t.Errorf("releases %s and %s both name the CronJob %s", other, release, cronJob)
		}
		cronJobs[cronJob] = release
	}
	if got := (rolesync.Names{Release: strings.Repeat("a", 46)}).CronJob(); got != strings.Repeat("a", 46)+"-roles" {
		t.Errorf("a 46-character release's CronJob is %s, not its name and -roles", got)
	}
}

// check that the chart refuses a Kubernetes older than 1.30, which has no ValidatingAdmissionPolicy v1
func TestSyncKubeVersion(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	out, err := exec.Command("helm", "template", "acme", "../../charts/setdrift-agent", "--kube-version", "1.29.9",
		"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots").CombinedOutput()
	if err == nil || !strings.Contains(string(out), ">=1.30") {
		t.Errorf("the chart rendered for Kubernetes 1.29:\n%s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
