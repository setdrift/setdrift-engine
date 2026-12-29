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
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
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

// check that a ServiceAccount with an EKS Pod Identity association keeps the association's role, the one its Pods' containers run as, and that one with only an association gets the decision an annotated one gets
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
	// the annotation's role is still the one a Secrets Store CSI mount without usePodIdentity ran as, aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176 and 252-280
	// what reads the annotation itself ran as its role, a Secrets Store CSI mount without usePodIdentity and an External Secrets jwt store
	// aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176 and 252-280, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:56 and 292
	for _, w := range []string{"containers run as the association's role", "ran as arn:aws:iam::111122223333:role/web-irsa", "without usePodIdentity", "External Secrets store or generator naming this ServiceAccount", "identity-store/shop/web"} {
		if !strings.Contains(d.What, w) {
			t.Errorf("web lacks %q: %s", w, d.What)
		}
	}
	// with no store naming it, nothing more is asked
	if d := decisionFor(r, "identity-store/shop/web"); d != nil {
		t.Errorf("asked with no store: %+v", d)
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
	ann := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/orders'}}"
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
	// EKS Auto Mode runs the agent on its own nodes, not as a DaemonSet the profile sees
	// https://docs.aws.amazon.com/eks/latest/userguide/automode.html read 2026-12-29
	auto := Source{ComponentsKnown: true, Components: []string{"eks-auto-mode"}}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, auto, sa, dep); decisionFor(r, "identity-trace/shop/orders") == nil {
		t.Errorf("Auto Mode: %+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, auto, ann, dep); decisionFor(r, "identity/shop/orders") == nil || !strings.Contains(decisionFor(r, "identity/shop/orders").What, "Pod Identity") {
		t.Errorf("Auto Mode annotated: %+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{ComponentsKnown: true}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("no agent: %+v", r.Decisions)
	}
	// an annotated one is told that an association it can't see would win over its annotation
	ann = "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/orders'}}"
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
	// a Pod's annotation is read alone once set, the ServiceAccount's isn't a fallback for one that isn't a number, the webhook refuses that Pod
	// Azure/azure-workload-identity@v1.6.3 pkg/webhook/webhook.go:398-424
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, withExp, runsAs("orders", "{azure.workload.identity/service-account-token-expiration: soon}", "app"))
	if tok := tokenSource(t, patchFor(r, "Deployment", "orders")); fmt.Sprint(tok["expirationSeconds"]) != "3600" {
		t.Errorf("Pod expiration that isn't a number: %+v", tok)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, `"soon"`) && strings.Contains(n, "refused") }) {
		t.Errorf("refusal isn't said: %q", r.Notes)
	}
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, withExp, runsAs("orders", "{azure.workload.identity/service-account-token-expiration: '10800'}", "app"))
	if tok := tokenSource(t, patchFor(r, "Deployment", "orders")); fmt.Sprint(tok["expirationSeconds"]) != "10800" {
		t.Errorf("Pod expiration: %+v", tok)
	}
}

// check that RESTORE.md's trust for a kept IRSA role takes the audience the token carries, STS accepts a web identity token only when the OIDC provider lists its aud as a client ID and the trust's aud condition matches
// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/cache/cache.go:233-258 reads eks.amazonaws.com/audience into the token's audience
// https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_create_oidc.html read 2026-12-29: the provider's client IDs are the audiences it accepts
// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_iam-condition-keys.html read 2026-12-29: the aud condition key is the token's audience
func TestIRSATrustAudience(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ann, aud string }{
		{"", "sts.amazonaws.com"},
		{", eks.amazonaws.com/audience: acme-sts", "acme-sts"},
	} {
		sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/orders'" + tc.ann + "}}"
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, sa, runsAs("orders", "{}", "app"))
		id, ok := keptOf(r, "shop", "orders")
		if !ok {
			t.Fatalf("not kept: %+v", r.Identities)
		}
		steps := trustSteps(m, id)
		if !(strings.Contains(steps, "--client-id-list "+tc.aud) || strings.Contains(steps, "--client-id-list="+tc.aud)) || !strings.Contains(steps, `:aud": "`+tc.aud+`"`) {
			t.Errorf("%s:\n%s", tc.aud, steps)
		}
	}
}

// check that an association the export's snapshot holds decides the ServiceAccount's identity though no report names its role, and that one whose role --cloud couldn't describe is asked about, never the IRSA role kept in its place
// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/handler/handler.go:450-475: container credentials, Pod Identity's, take precedence over the IRSA annotation's web identity
func TestPodIdentityFromSnapshot(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/irsa'}}"
	dep := runsAs("orders", "{}", "app")
	// the association's role whose policies weren't read, so no report names it
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{PodIdentity: map[string]string{"shop/orders": "arn:aws:iam::111122223333:role/assoc"}}, sa, dep)
	if id, ok := keptOf(r, "shop", "orders"); !ok || id.ID != "arn:aws:iam::111122223333:role/assoc" {
		t.Errorf("kept %+v, %+v", id, r.Decisions)
	}
	// an association --cloud saw but couldn't describe
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{PodIdentity: map[string]string{"shop/orders": ""}}, sa, dep)
	if id, ok := keptOf(r, "shop", "orders"); ok {
		t.Errorf("kept %+v though the association's role isn't known", id)
	}
	if d := decisionFor(r, "identity-trace/shop/orders"); d == nil || !strings.Contains(d.What, "couldn't describe") {
		t.Errorf("not asked: %+v", r.Decisions)
	}
	if d := decisionFor(r, "identity/shop/orders"); d != nil {
		t.Errorf("the IRSA role is offered: %+v", d)
	}
	// ShapeOf reads the associations from the snapshot, a describe that failed left its role empty
	snap := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{
		{Namespace: "shop", ServiceAccount: "orders", RoleArn: "arn:aws:iam::111122223333:role/assoc"}, {Namespace: "shop", ServiceAccount: "web"}}}}}
	if got := ShapeOf(snap).PodIdentity; got["shop/orders"] != "arn:aws:iam::111122223333:role/assoc" || got["shop/web"] != "" || len(got) != 2 {
		t.Errorf("shape: %v", got)
	}
}

// check that a ServiceAccount with an association and another IRSA role, which an External Secrets AWS store authenticates as with jwt, is a decision with no default for that role
// External Secrets reads the role from the annotation alone, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:56 and 269-296, so keeping only the association's would break the store
func TestPodIdentityJWTStore(t *testing.T) {
	web := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: web, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/web-irsa'}}"
	store := "apiVersion: external-secrets.io/v1\nkind: SecretStore\nmetadata: {name: orders, namespace: shop}\nspec: {provider: {aws: {service: SecretsManager, region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}}}"
	cluster := "apiVersion: external-secrets.io/v1\nkind: ClusterSecretStore\nmetadata: {name: shared}\nspec: {provider: {aws: {service: SecretsManager, region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web, namespace: shop}}}}}}"
	src := Source{CloudRead: true, Identities: []identity.Report{
		{ServiceAccount: "shop/web", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/web-pod-identity", Statements: s3Read, Via: identity.PodIdentity},
	}}
	objs := []string{web, store, cluster, runsAs("web", "{}", "app")}
	r := translateObjs(t, platform.EKS, platform.AKS, nil, src, objs...)
	d := decisionFor(r, "identity-store/shop/web")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) || d.Default != "" {
		t.Fatalf("not asked: %+v", r.Decisions)
	}
	for _, w := range []string{"web-irsa", "SecretStore shop/orders", "ClusterSecretStore shared"} {
		if !strings.Contains(d.What, w) {
			t.Errorf("lacks %q: %s", w, d.What)
		}
	}
	roles := func(r *Result) []string {
		var out []string
		for _, id := range r.Identities {
			if id.Namespace == "shop" && id.ServiceAccount == "web" {
				out = append(out, id.ID)
			}
		}
		return out
	}
	// keep-source trusts both roles, and the Pods still run as the association's
	d.Choose = KeepSource
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, src, objs...)
	if got := roles(r); !slices.Equal(got, []string{"arn:aws:iam::111122223333:role/web-irsa", "arn:aws:iam::111122223333:role/web-pod-identity"}) {
		t.Errorf("keep-source keeps %q", got)
	}
	if v, _ := envAdded(patchFor(r, "Deployment", "web"), "AWS_ROLE_ARN"); v != "arn:aws:iam::111122223333:role/web-pod-identity" {
		t.Errorf("web runs as %q", v)
	}
	// RESTORE.md says the controller requests the stores' token and names the stores in the role's heading
	md := restore(r, RestoreInfo{})
	for _, w := range []string{"The External Secrets controller requests the ServiceAccount's token", "**shop/web**, for the External Secrets stores ClusterSecretStore shared, SecretStore shop/orders, keeps AWS IAM role `arn:aws:iam::111122223333:role/web-irsa`", "**shop/web** keeps AWS IAM role `arn:aws:iam::111122223333:role/web-pod-identity`"} {
		if !strings.Contains(md, w) {
			t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
		}
	}
	// leave-out takes the annotation off and keeps only the association's role
	d.Choose = LeaveOut
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, src, objs...)
	if got := roles(r); !slices.Equal(got, []string{"arn:aws:iam::111122223333:role/web-pod-identity"}) {
		t.Errorf("leave-out keeps %q", got)
	}
	if p := patchFor(r, "ServiceAccount", "web"); p == nil || opAt(p, "/metadata/annotations/eks.amazonaws.com~1role-arn") == nil {
		t.Errorf("leave-out: %+v", p)
	}
	// a store naming another ServiceAccount, or the same role on both, asks nothing
	other := strings.Replace(store, "name: web}", "name: api}", 1)
	if r := translateObjs(t, platform.EKS, platform.AKS, nil, src, web, other, runsAs("web", "{}", "app")); decisionFor(r, "identity-store/shop/web") != nil {
		t.Errorf("asked for another ServiceAccount's store")
	}
	same := strings.Replace(web, "web-irsa", "web-pod-identity", 1)
	if r := translateObjs(t, platform.EKS, platform.AKS, nil, src, same, store, runsAs("web", "{}", "app")); decisionFor(r, "identity-store/shop/web") != nil {
		t.Errorf("asked with one role")
	}
}

// check that a ClusterSecretStore whose jwt ServiceAccount has no namespace asks about the ServiceAccount of that name in every namespace, whatever the export shows using it
// it authenticates in the namespace of whatever uses it, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:278-281, and a user the export doesn't show must not drop the question
func TestPodIdentityJWTClusterStore(t *testing.T) {
	web := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: web, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/web-irsa'}}"
	cluster := "apiVersion: external-secrets.io/v1\nkind: ClusterSecretStore\nmetadata: {name: shared}\nspec: {provider: {aws: {service: SecretsManager, region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}}}"
	src := Source{CloudRead: true, Identities: []identity.Report{
		{ServiceAccount: "shop/web", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/web-pod-identity", Statements: s3Read, Via: identity.PodIdentity},
	}}
	ask := func(name string, objs ...string) *Decision {
		r := translateObjs(t, platform.EKS, platform.AKS, nil, src, append([]string{web, runsAs("web", "{}", "app")}, objs...)...)
		d := decisionFor(r, "identity-store/shop/web")
		if d == nil {
			t.Errorf("%s: not asked: %+v", name, r.Decisions)
		}
		return d
	}
	if d := ask("no user", cluster); d != nil && !strings.Contains(d.What, "the export shows nothing,") {
		t.Errorf("no user: %s", d.What)
	}
	es := "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata: {name: db, namespace: billing}\nspec: {secretStoreRef: {name: shared, kind: ClusterSecretStore}}"
	if d := ask("a user in another namespace", cluster, es); d != nil && strings.Contains(d.What, "ExternalSecret billing/db") {
		t.Errorf("a user of another namespace's ServiceAccount told: %s", d.What)
	}
	if d := ask("a user in its namespace", cluster, strings.Replace(es, "billing", "shop", 1)); d != nil && !strings.Contains(d.What, "ExternalSecret shop/db") {
		t.Errorf("users not told: %s", d.What)
	}
	// a ClusterExternalSecret selecting by kubernetes.io/metadata.name, which the export's Namespaces lose, and a PushSecret, still ask
	ns := "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop}"
	ces := "apiVersion: external-secrets.io/v1\nkind: ClusterExternalSecret\nmetadata: {name: db}\nspec: {namespaceSelectors: [{matchLabels: {kubernetes.io/metadata.name: shop}}], externalSecretSpec: {secretStoreRef: {name: shared, kind: ClusterSecretStore}}}"
	ask("a ClusterExternalSecret selecting by name", cluster, ns, ces)
	push := "apiVersion: external-secrets.io/v1alpha1\nkind: PushSecret\nmetadata: {name: db, namespace: shop}\nspec: {secretStoreRefs: [{labelSelector: {matchLabels: {team: shop}}, kind: ClusterSecretStore}]}"
	ask("a PushSecret by label selector", cluster, push)
	pushed := strings.Replace(push, "labelSelector: {matchLabels: {team: shop}}", "name: shared", 1)
	if d := ask("a PushSecret by name", cluster, pushed); d != nil && !strings.Contains(d.What, "PushSecret shop/db") {
		t.Errorf("PushSecret not told: %s", d.What)
	}
	// one naming another namespace for its ServiceAccount asks only there
	elsewhere := strings.Replace(cluster, "{name: web}", "{name: web, namespace: billing}", 1)
	if r := translateObjs(t, platform.EKS, platform.AKS, nil, src, web, elsewhere, runsAs("web", "{}", "app")); decisionFor(r, "identity-store/shop/web") != nil {
		t.Errorf("asked for a store naming another namespace")
	}
	// the AWS generators with jwt auth ask the same way, a namespaced one in its own namespace, a ClusterGenerator in every one
	ecr := "apiVersion: generators.external-secrets.io/v1alpha1\nkind: ECRAuthorizationToken\nmetadata: {name: ecr, namespace: shop}\nspec: {region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}"
	if d := ask("an ECRAuthorizationToken", ecr); d != nil && !strings.Contains(d.What, "generator ECRAuthorizationToken shop/ecr") {
		t.Errorf("generator not named: %s", d.What)
	}
	sts := "apiVersion: generators.external-secrets.io/v1alpha1\nkind: STSSessionToken\nmetadata: {name: sts, namespace: billing}\nspec: {region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}"
	if r := translateObjs(t, platform.EKS, platform.AKS, nil, src, web, sts, runsAs("web", "{}", "app")); decisionFor(r, "identity-store/shop/web") != nil {
		t.Errorf("asked for a generator in another namespace")
	}
	cg := "apiVersion: generators.external-secrets.io/v1alpha1\nkind: ClusterGenerator\nmetadata: {name: sts}\nspec: {kind: STSSessionToken, generator: {stsSessionTokenSpec: {region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}}}"
	ask("a ClusterGenerator", cg)
	// a generator's users are its generatorRefs, and a store's never lend to a generator of the same name
	gen := "apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata: {name: token, namespace: shop}\nspec: {dataFrom: [{sourceRef: {generatorRef: {apiVersion: generators.external-secrets.io/v1alpha1, kind: ClusterGenerator, name: sts}}}]}"
	if d := ask("a ClusterGenerator's user", cg, gen); d != nil && !strings.Contains(d.What, "ExternalSecret shop/token") {
		t.Errorf("generatorRef user not told: %s", d.What)
	}
	same := strings.Replace(cg, "name: sts}", "name: shared}", 1)
	if d := ask("a store user and a same-named generator", same, strings.Replace(es, "billing", "shop", 1)); d != nil && strings.Contains(d.What, "ExternalSecret shop/db") {
		t.Errorf("a store's user lent to a generator: %s", d.What)
	}
	// any External Secrets provider or generator naming the ServiceAccount asks, those that read its eks.amazonaws.com/role-arn and any shape SetDrift doesn't know
	for name, obj := range map[string]string{
		"a Vault iam SecretStore":    "apiVersion: external-secrets.io/v1\nkind: SecretStore\nmetadata: {name: vault, namespace: shop}\nspec: {provider: {vault: {server: 'https://vault.acme.example', auth: {iam: {jwt: {serviceAccountRef: {name: web}}}}}}}",
		"a VaultDynamicSecret":       "apiVersion: generators.external-secrets.io/v1alpha1\nkind: VaultDynamicSecret\nmetadata: {name: db, namespace: shop}\nspec: {path: aws/creds/shop, provider: {server: 'https://vault.acme.example', auth: {iam: {jwt: {serviceAccountRef: {name: web}}}}}}",
		"a ClusterGenerator vault":   "apiVersion: generators.external-secrets.io/v1alpha1\nkind: ClusterGenerator\nmetadata: {name: vault}\nspec: {kind: VaultDynamicSecret, generator: {vaultDynamicSecretSpec: {path: aws/creds/shop, provider: {auth: {iam: {jwt: {serviceAccountRef: {name: web}}}}}}}}",
		"an Akeyless store":          "apiVersion: external-secrets.io/v1\nkind: SecretStore\nmetadata: {name: akeyless, namespace: shop}\nspec: {provider: {akeyless: {akeylessGWApiURL: 'https://api.akeyless.io', authSecretRef: {serviceAccountRef: {name: web}}}}}",
		"an unknown future provider": "apiVersion: external-secrets.io/v2\nkind: SecretStore\nmetadata: {name: future, namespace: shop}\nspec: {provider: {acmecloud: {auth: {federated: [{workload: {serviceAccountRef: {name: web}}}]}}}}",
	} {
		ask(name, obj)
	}
}

// check that a store whose secret-store decision is equivalent, so it moves to the target's secret manager, asks nothing about its jwt ServiceAccount's role
func TestPodIdentityJWTStoreMoves(t *testing.T) {
	web := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: web, namespace: shop, annotations: {eks.amazonaws.com/role-arn: 'arn:aws:iam::111122223333:role/web-irsa'}}"
	store := "apiVersion: external-secrets.io/v1\nkind: SecretStore\nmetadata: {name: orders, namespace: shop}\nspec: {provider: {aws: {service: SecretsManager, region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}}}"
	src := Source{CloudRead: true, Identities: []identity.Report{
		{ServiceAccount: "shop/web", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/web-pod-identity", Statements: s3Read, Via: identity.PodIdentity},
	}}
	objs := []string{web, store, runsAs("web", "{}", "app")}
	r := translateObjs(t, platform.EKS, platform.AKS, nil, src, objs...)
	d := decisionFor(r, "secret-store/shop/orders")
	if d == nil || decisionFor(r, "identity-store/shop/web") == nil {
		t.Fatalf("not asked: %+v", r.Decisions)
	}
	d.Choose = Equivalent
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, src, objs...)
	if d := decisionFor(r, "identity-store/shop/web"); d != nil {
		t.Errorf("asked for a store that moves: %+v", d)
	}
	// a generator of the same name never reads the store's decision, so it still asks
	ecr := "apiVersion: generators.external-secrets.io/v1alpha1\nkind: ECRAuthorizationToken\nmetadata: {name: orders, namespace: shop}\nspec: {region: us-east-1, auth: {jwt: {serviceAccountRef: {name: web}}}}"
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, src, append(slices.Clone(objs), ecr)...)
	if d := decisionFor(r, "identity-store/shop/web"); d == nil || !strings.Contains(d.What, "ECRAuthorizationToken shop/orders") || strings.Contains(d.What, "SecretStore shop/orders") {
		t.Errorf("a same-named generator: %+v", d)
	}
	// the store changed since, so its decision is asked again and so is the role
	changed := strings.Replace(store, "us-east-1", "us-west-2", 1)
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, src, web, changed, runsAs("web", "{}", "app"))
	if decisionFor(r, "identity-store/shop/web") == nil {
		t.Errorf("not asked for a changed store")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
