// tests a kept cloud identity against what each cloud's webhook gives a Pod, the expected results taken from the webhooks' sources, not from SetDrift's tables

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// runsAs is a Deployment in shop running as the ServiceAccount sa, with Pod annotations ann, a YAML flow map, and the containers named
func runsAs(sa, ann string, containers ...string) string {
	var cs []string
	for _, c := range containers {
		cs = append(cs, fmt.Sprintf("{name: %s, image: nginx}", c))
	}
	return fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: %s, namespace: shop}\nspec: {template: {metadata: {annotations: %s}, spec: {serviceAccountName: %s, containers: [%s]}}}",
		sa, ann, sa, strings.Join(cs, ", "))
}

// keptOf gives back the identity a translation keeps for a ServiceAccount, ok false when it keeps none
func keptOf(r *Result, ns, sa string) (Identity, bool) {
	for _, id := range r.Identities {
		if id.Namespace == ns && id.ServiceAccount == sa {
			return id, true
		}
	}
	return Identity{}, false
}

// envAdded gives back the value a patch adds for an env var, in any container, and whether it adds it
func envAdded(p *Patch, name string) (string, bool) {
	for _, op := range p.Ops {
		// a whole env list, or one variable appended
		vs, _ := op.Value.([]any)
		if m, ok := op.Value.(map[string]any); ok {
			vs = []any{m}
		}
		for _, v := range vs {
			if m, ok := v.(map[string]any); ok && m["name"] == name {
				return fmt.Sprint(m["value"]), true
			}
		}
	}
	return "", false
}

// tokenSource gives back the projected token a patch adds, its audience and expiration
func tokenSource(t *testing.T, p *Patch) map[string]any {
	t.Helper()
	for _, op := range p.Ops {
		vs, _ := op.Value.([]any)
		if m, ok := op.Value.(map[string]any); ok {
			vs = []any{m}
		}
		for _, v := range vs {
			if m, ok := v.(map[string]any); ok && m["name"] == federationToken {
				if pr, ok := m["projected"].(map[string]any); ok {
					return pr["sources"].([]any)[0].(map[string]any)["serviceAccountToken"].(map[string]any)
				}
			}
		}
	}
	t.Fatalf("no token volume: %+v", p.Ops)
	return nil
}

// touched tells if a patch adds anything to the container at index i
func touched(p *Patch, i int) bool {
	at := fmt.Sprintf("/spec/template/spec/containers/%d/", i)
	return slices.ContainsFunc(p.Ops, func(o Op) bool { return strings.HasPrefix(o.Path, at) })
}

// pod identity statements, a role allowed to read a bucket
var s3Read = []identity.Statement{{Effect: "Allow", Actions: []string{"s3:GetObject"}, Resources: []string{"arn:aws:s3:::acme-orders/*"}, From: "orders"}}

// check that a ServiceAccount with an EKS Pod Identity association keeps the association's role, the one its Pods run as, and that one with only an association gets the decision an annotated one gets
// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/handler/handler.go:450-475, "Container credentials method takes precedence" over the IRSA role-arn annotation
func TestPodIdentityWins(t *testing.T) {
	web := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: web, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/web-irsa'}}"
	api := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: api, namespace: shop}"
	src := Source{CloudRead: true, Identities: []identity.Report{
		{ServiceAccount: "shop/web", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/web-pod-identity", Statements: s3Read, Via: identity.PodIdentity},
		{ServiceAccount: "shop/api", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/api-pod-identity", Statements: s3Read, Via: identity.PodIdentity},
	}}
	r := translateObjs(t, platform.EKS, platform.AKS, nil, src, web, api, runsAs("web", "{}", "app"), runsAs("api", "{}", "app"))
	d := decisionFor(r, "identity/shop/web")
	if d == nil || !strings.Contains(d.What, "web-pod-identity") || !strings.Contains(d.What, "Pod Identity") {
		t.Fatalf("web: %+v", r.Decisions)
	}
	if id, ok := keptOf(r, "shop", "web"); !ok || id.ID != "arn:aws:iam::111122223333:role/web-pod-identity" {
		t.Errorf("web keeps %+v", id)
	}
	if v, _ := envAdded(patchFor(r, "Deployment", "web"), "AWS_ROLE_ARN"); v != "arn:aws:iam::111122223333:role/web-pod-identity" {
		t.Errorf("web runs as %q", v)
	}
	d = decisionFor(r, "identity/shop/api")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) || !strings.Contains(d.What, "api-pod-identity") {
		t.Fatalf("api: %+v", r.Decisions)
	}
	if id, ok := keptOf(r, "shop", "api"); !ok || id.ID != "arn:aws:iam::111122223333:role/api-pod-identity" {
		t.Errorf("api keeps %+v", id)
	}
	// an older export's reports don't say how, but an AWS report is made only from an annotation or an association, so one naming a role the annotation doesn't is the association's
	for i := range src.Identities {
		src.Identities[i].Via = ""
	}
	src.Identities = append(src.Identities, identity.Report{ServiceAccount: "shop/web", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/web-irsa", Statements: s3Read})
	r = translateObjs(t, platform.EKS, platform.AKS, nil, src, web, api, runsAs("web", "{}", "app"), runsAs("api", "{}", "app"))
	for sa, want := range map[string]string{"web": "web-pod-identity", "api": "api-pod-identity"} {
		if id, ok := keptOf(r, "shop", sa); !ok || !strings.HasSuffix(id.ID, want) {
			t.Errorf("older export, %s keeps %+v", sa, id)
		}
	}
}

// check that an EKS export taken without --cloud asks about a ServiceAccount with no role in every mode, since a Pod Identity association can't be seen in it
// and asks nothing where the source's components are known and its Pod Identity agent didn't run, as no association gives a Pod credentials without it
// https://docs.aws.amazon.com/eks/latest/userguide/pod-id-agent-setup.html read 2026-12-29: Pods get association credentials from the EKS Pod Identity Agent
func TestPodIdentityUnseen(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop}"
	dep := runsAs("orders", "{}", "app")
	for _, mode := range []string{ModeMatch, ModeTargetDefaults, ModeSourceFloor} {
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: mode}, sa, dep)
		if d := decisionFor(r, "identity-trace/shop/orders"); d == nil || !strings.Contains(d.What, "Pod Identity") {
			t.Errorf("%s: %+v", mode, r.Decisions)
		}
	}
	agent := Source{ComponentsKnown: true, Components: []string{"eks-pod-identity-agent"}}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, agent, sa, dep); decisionFor(r, "identity-trace/shop/orders") == nil {
		t.Errorf("agent ran: %+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{ComponentsKnown: true}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("no agent: %+v", r.Decisions)
	}
	// an annotated one is told that an association it can't see would win over its annotation
	ann := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/orders'}}"
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, ann, dep)
	if d := decisionFor(r, "identity/shop/orders"); d == nil || !strings.Contains(d.What, "Pod Identity") || !strings.Contains(d.What, "--cloud") {
		t.Errorf("annotated: %+v", r.Decisions)
	}
}

// check that a role GKE grants a ServiceAccount's principal directly, which --cloud read, is a decision, the target can't be that principal
// https://cloud.google.com/kubernetes-engine/docs/concepts/workload-identity read 2026-12-29: IAM allow policies can name a Kubernetes ServiceAccount's principal directly, with no Google service account
func TestGKEDirectGrant(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop}"
	src := Source{CloudRead: true, Identities: []identity.Report{{ServiceAccount: "shop/orders", Cloud: capability.GCP, Identity: "direct",
		Statements: []identity.Statement{{Effect: "Allow", Actions: []string{"storage.objects.get"}, Resources: []string{"projects/acme"}, From: "roles/storage.objectViewer"}}}}}
	r := translateObjs(t, platform.GKE, platform.EKS, nil, src, sa, runsAs("orders", "{}", "app"))
	if d := decisionFor(r, "identity-trace/shop/orders"); d == nil || !strings.Contains(d.What, "roles/storage.objectViewer") {
		t.Fatalf("%+v", r.Decisions)
	}
}

// check that a kept IRSA identity's token and environment are what the webhook gives for its ServiceAccount's and Pod's annotations
// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/cache/cache.go:233-258 reads audience, sts-regional-endpoints (ParseBool) and token-expiration on the ServiceAccount,
// pkg/handler/handler.go:294-310 has the Pod's token-expiration win and skip-containers (CSV, lines 155-171) leave those containers alone, pkg/validation.go:68-73 raises an expiration under 600 to 600
func TestIRSATokenShape(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/orders', eks.amazonaws.com/audience: acme-sts, eks.amazonaws.com/token-expiration: '3600', eks.amazonaws.com/sts-regional-endpoints: 'false'}}"
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, sa, runsAs("orders", "{eks.amazonaws.com/skip-containers: sidecar}", "app", "sidecar"))
	p := patchFor(r, "Deployment", "orders")
	tok := tokenSource(t, p)
	if tok["audience"] != "acme-sts" || fmt.Sprint(tok["expirationSeconds"]) != "3600" {
		t.Errorf("token %+v", tok)
	}
	if _, ok := envAdded(p, "AWS_STS_REGIONAL_ENDPOINTS"); ok {
		t.Errorf("regional STS added though the ServiceAccount turns it off")
	}
	if !touched(p, 0) || touched(p, 1) {
		t.Errorf("skip-containers: %+v", p.Ops)
	}
	// the Pod's expiration wins, raised to the webhook's floor
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, sa, runsAs("orders", "{eks.amazonaws.com/token-expiration: '300'}", "app"))
	if tok := tokenSource(t, patchFor(r, "Deployment", "orders")); fmt.Sprint(tok["expirationSeconds"]) != "600" {
		t.Errorf("Pod expiration: %+v", tok)
	}
}

// check that a kept Azure identity's token is what Azure Workload Identity's webhook gives, and that its cloud is said
// Azure/azure-workload-identity@v1.6.3 pkg/webhook/webhook.go:384-395 reads skip-containers split on ;, lines 399-424 the token expiration on the Pod then the ServiceAccount, 3600 by default (consts.go:24-29)
// and lines 578-590 take AZURE_AUTHORITY_HOST from the webhook's configured cloud, which the export doesn't show
func TestAzureTokenShape(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {azure.workload.identity/client-id: 00000000-0000-0000-0000-000000000001, azure.workload.identity/tenant-id: 11111111-1111-1111-1111-111111111111}}"
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, sa, runsAs("orders", "{azure.workload.identity/skip-containers: 'sidecar; logger'}", "app", "sidecar", "logger"))
	p := patchFor(r, "Deployment", "orders")
	if tok := tokenSource(t, p); fmt.Sprint(tok["expirationSeconds"]) != "3600" {
		t.Errorf("default expiration: %+v", tok)
	}
	if !touched(p, 0) || touched(p, 1) || touched(p, 2) {
		t.Errorf("skip-containers: %+v", p.Ops)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool {
		return strings.Contains(n, "AZURE_AUTHORITY_HOST") && strings.Contains(n, "sovereign")
	}) {
		t.Errorf("authority host isn't said: %q", r.Notes)
	}
	withExp := strings.Replace(sa, "annotations: {", "annotations: {azure.workload.identity/service-account-token-expiration: '7200', ", 1)
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, withExp, runsAs("orders", "{}", "app"))
	if tok := tokenSource(t, patchFor(r, "Deployment", "orders")); fmt.Sprint(tok["expirationSeconds"]) != "7200" {
		t.Errorf("ServiceAccount expiration: %+v", tok)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
