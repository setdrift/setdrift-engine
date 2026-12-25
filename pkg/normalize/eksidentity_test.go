// tests removing what the EKS Pod Identity webhook added to bare Pods for IRSA and EKS Pod Identity, and that what someone sent stays

package normalize

import (
	"context"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// the role the shop's ServiceAccount is bound to, in the documentation account
const shopRole = "arn:aws:iam::111122223333:role/shop-api"

// shopSA gives back the api ServiceAccount, bound to role for IRSA when its not empty
func shopSA(role string) string {
	ann := ""
	// checking if a role is given, if so the IRSA annotation names it
	if role != "" {
		ann = `,"annotations":{"eks.amazonaws.com/role-arn":"` + role + `"}`
	}
	return `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"api","namespace":"shop"` + ann + `}}`
}

// sentFields are the fields kubectl create sent for the api Pod, its own env var, mount and volume
const sentFields = `"f:spec":{"f:serviceAccountName":{},"f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}},
  "f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"LOG_LEVEL\"}":{".":{},"f:name":{},"f:value":{}}},
  "f:volumeMounts":{"k:{\"mountPath\":\"/data\"}":{".":{},"f:name":{},"f:mountPath":{}}}}}}`

// managed gives back a managedFields entry of kubectl create owning sentFields and the extra fields given, empty for none
func managed(extra string) string {
	fields := sentFields
	// checking if more fields are owned, if so they join the spec's
	if extra != "" {
		fields = `"f:metadata":` + extra + `,` + fields
	}
	return `,"managedFields":[{"manager":"kubectl-create","operation":"Update","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{` + fields + `}}]`
}

// irsaPod gives back the api Pod as the webhook leaves it for IRSA, with the managedFields json given, empty for none
func irsaPod(mf string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop"` + mf + `},
	  "spec":{"serviceAccountName":"api",
	    "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0",
	      "env":[{"name":"LOG_LEVEL","value":"info"},{"name":"AWS_STS_REGIONAL_ENDPOINTS","value":"regional"},
	        {"name":"AWS_DEFAULT_REGION","value":"us-east-2"},{"name":"AWS_REGION","value":"us-east-2"},
	        {"name":"AWS_ROLE_ARN","value":"` + shopRole + `"},
	        {"name":"AWS_WEB_IDENTITY_TOKEN_FILE","value":"/var/run/secrets/eks.amazonaws.com/serviceaccount/token"}],
	      "volumeMounts":[{"name":"data","mountPath":"/data"},
	        {"name":"aws-iam-token","mountPath":"/var/run/secrets/eks.amazonaws.com/serviceaccount","readOnly":true}]}],
	    "volumes":[{"name":"aws-iam-token","projected":{"defaultMode":420,"sources":[{"serviceAccountToken":{"audience":"sts.amazonaws.com","expirationSeconds":86400,"path":"token"}}]}},
	      {"name":"data","emptyDir":{}}]}}`
}

// podIdentityPod gives back the api Pod as the webhook leaves it for EKS Pod Identity, with the managedFields json given and the token's audience
func podIdentityPod(mf, audience string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop","labels":{"app":"api","eks.amazonaws.com/pod-identity":"enabled"}` + mf + `},
	  "spec":{"serviceAccountName":"api",
	    "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0",
	      "env":[{"name":"LOG_LEVEL","value":"info"},{"name":"AWS_STS_REGIONAL_ENDPOINTS","value":"regional"},
	        {"name":"AWS_DEFAULT_REGION","value":"us-east-2"},{"name":"AWS_REGION","value":"us-east-2"},
	        {"name":"AWS_CONTAINER_CREDENTIALS_FULL_URI","value":"http://169.254.170.23/v1/credentials"},
	        {"name":"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE","value":"/var/run/secrets/pods.eks.amazonaws.com/serviceaccount/eks-pod-identity-token"},
	        {"name":"SPIFFE_ENDPOINT_SOCKET","value":"unix:///var/run/secrets/pods.eks.amazonaws.com/workloadidentity/agent.sock"}],
	      "volumeMounts":[{"name":"data","mountPath":"/data"},
	        {"name":"eks-pod-identity-token","mountPath":"/var/run/secrets/pods.eks.amazonaws.com/serviceaccount","readOnly":true},
	        {"name":"eks-workload-identity-socket","mountPath":"/var/run/secrets/pods.eks.amazonaws.com/workloadidentity","readOnly":true}]}],
	    "volumes":[{"name":"eks-pod-identity-token","projected":{"defaultMode":420,"sources":[{"serviceAccountToken":{"audience":"` + audience + `","expirationSeconds":80406,"path":"eks-pod-identity-token"}}]}},
	      {"name":"data","emptyDir":{}},{"name":"eks-workload-identity-socket","csi":{"driver":"spiffe.csi.eks.amazonaws.com","readOnly":true}}]}}`
}

// sentSpec is the api Pod's spec as kubectl create sent it
const sentSpec = `{"containers":[{"env":[{"name":"LOG_LEVEL","value":"info"}],"image":"ghcr.io/acme/shop-api:1.0","name":"api",` +
	`"volumeMounts":[{"mountPath":"/data","name":"data"}]}],"serviceAccountName":"api","volumes":[{"emptyDir":{},"name":"data"}]}`

// runAll normalizes the objects together with the default Normalizer, so a Pod sees its ServiceAccount, and gives back the first one
func runAll(t *testing.T, docs ...string) *resource.Object {
	t.Helper()
	objs := make([]*resource.Object, len(docs))
	// parsing each object
	for i, d := range docs {
		objs[i] = parse(t, d)
	}
	// invoking Process on the objects, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), objs); err != nil {
		t.Fatal(err)
	}
	return objs[0]
}

// codes gives back the codes of the object's findings
func codes(o *resource.Object) string {
	var out []string
	for _, f := range o.Findings {
		out = append(out, f.Code)
	}
	return strings.Join(out, ",")
}

// check that what the webhook added for IRSA is removed when the ServiceAccount names the role, and only what kubectl create sent stays
func TestIRSARemoved(t *testing.T) {
	o := runAll(t, irsaPod(managed("")), shopSA(shopRole))
	// checking if only what the Pod was sent with is left
	if s := jsonOf(o.Object["spec"]); s != sentSpec {
		t.Errorf("got  %s\nwant %s", s, sentSpec)
	}
	// checking if a finding says what was left out
	if c := codes(o); c != EKSIdentityRemoved {
		t.Errorf("findings %v", o.Findings)
	}
	// checking if the finding counts the five env vars
	if msg := o.Findings[0].Message; !strings.Contains(msg, "IRSA (5 env vars, 1 volume and their mounts)") {
		t.Errorf("message %q", msg)
	}
}

// check that IRSA injection stays without the evidence, an unbound or missing ServiceAccount, another role, no managedFields, or a different token volume
func TestIRSAKept(t *testing.T) {
	cases := map[string][]string{
		// the ServiceAccount isnt in the export, so its binding cant be known
		"no service account": {irsaPod(managed(""))},
		// the ServiceAccount names no role
		"unbound": {irsaPod(managed("")), shopSA("")},
		// AWS_ROLE_ARN names another role than the ServiceAccount, so someone set it
		"other role": {irsaPod(managed("")), shopSA("arn:aws:iam::111122223333:role/shop-worker")},
		// from files without managedFields theres no telling the user didnt set it all by hand
		"no managedFields": {irsaPod(""), shopSA(shopRole)},
		// the token volume asks another audience than the ServiceAccount, so the webhook didnt write it
		"other audience": {strings.Replace(irsaPod(managed("")), "sts.amazonaws.com", "sts.example.com", 1), shopSA(shopRole)},
	}
	for name, docs := range cases {
		o := runAll(t, docs...)
		// checking if the env, mounts and volumes are all still there
		if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 6 || len(items(c, "volumeMounts")) != 2 || len(items(o.Object, "spec", "volumes")) != 2 {
			t.Errorf("%s: spec %s", name, jsonOf(o.Object["spec"]))
		}
		// checking if theres no finding
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}
}

// check that a user who set the IRSA env vars and mount by hand keeps them, and that AWS_REGION they sent stays while the webhook's go
func TestIRSAOwnedKept(t *testing.T) {
	// the user sent AWS_ROLE_ARN, the token file and the mount, as AWS documents for clusters without the webhook
	byHand := strings.Replace(managed(""), `"f:env":{`, `"f:env":{"k:{\"name\":\"AWS_ROLE_ARN\"}":{".":{},"f:name":{},"f:value":{}},"k:{\"name\":\"AWS_WEB_IDENTITY_TOKEN_FILE\"}":{".":{},"f:name":{},"f:value":{}},`, 1)
	byHand = strings.Replace(byHand, `"f:volumeMounts":{`, `"f:volumeMounts":{"k:{\"mountPath\":\"/var/run/secrets/eks.amazonaws.com/serviceaccount\"}":{".":{},"f:name":{},"f:mountPath":{}},`, 1)
	o := runAll(t, irsaPod(byHand), shopSA(shopRole))
	// checking if nothing was removed, the mount is the user's so the webhook added nothing to the container that can be told apart
	if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 6 || len(items(c, "volumeMounts")) != 2 || len(items(o.Object, "spec", "volumes")) != 2 {
		t.Errorf("spec %s", jsonOf(o.Object["spec"]))
	}

	// the user sent AWS_REGION, the webhook added the rest
	region := strings.Replace(managed(""), `"f:env":{`, `"f:env":{"k:{\"name\":\"AWS_REGION\"}":{".":{},"f:name":{},"f:value":{}},`, 1)
	o = runAll(t, irsaPod(region), shopSA(shopRole))
	env := items(items(o.Object, "spec", "containers")[0], "env")
	// checking if LOG_LEVEL and AWS_REGION are all thats left
	if len(env) != 2 || env[1]["name"] != "AWS_REGION" {
		t.Errorf("env %s", jsonOf(env))
	}
}

// check that the volume stays while a container the user sent still mounts it, so the Pod stays valid
func TestIRSAVolumeKeptWhileMounted(t *testing.T) {
	pod := strings.Replace(irsaPod(managed("")), `"containers":[`, `"initContainers":[{"name":"migrate","image":"ghcr.io/acme/shop-migrate:1.0",`+
		`"volumeMounts":[{"name":"aws-iam-token","mountPath":"/token"}]}],"containers":[`, 1)
	// the init container and its mount are the user's
	mf := strings.Replace(managed(""), `"f:containers":`, `"f:initContainers":{"k:{\"name\":\"migrate\"}":{".":{},"f:name":{},"f:image":{},"f:volumeMounts":{"k:{\"mountPath\":\"/token\"}":{".":{},"f:name":{},"f:mountPath":{}}}}},"f:containers":`, 1)
	o := runAll(t, strings.Replace(pod, managed(""), mf, 1), shopSA(shopRole))
	// checking if the app container lost the injection but the volume stayed for the init container's mount
	if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 1 || len(items(o.Object, "spec", "volumes")) != 2 {
		t.Errorf("spec %s", jsonOf(o.Object["spec"]))
	}
}

// check that what the webhook added for EKS Pod Identity is removed, its label, env vars, token volume and the workload identity socket
func TestPodIdentityRemoved(t *testing.T) {
	o := runAll(t, podIdentityPod(managed(`{"f:labels":{"f:app":{}}}`), "pods.eks.amazonaws.com"))
	// checking if only what the Pod was sent with is left
	if s := jsonOf(o.Object["spec"]); s != sentSpec {
		t.Errorf("got  %s\nwant %s", s, sentSpec)
	}
	// checking if the webhook's label went and the app's stayed
	if l := o.GetLabels(); len(l) != 1 || l["app"] != "api" {
		t.Errorf("labels %v", l)
	}
	// checking if a finding names both
	if c := codes(o); c != EKSIdentityRemoved || !strings.Contains(o.Findings[0].Message, "EKS Pod Identity and workload identity (6 env vars, 2 volumes") {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that Pod Identity injection stays without the evidence, the label someone sent, no managedFields, or a token volume the webhook didnt write
func TestPodIdentityKept(t *testing.T) {
	cases := map[string]string{
		// someone applied the Pod with the label already set
		"label owned": podIdentityPod(managed(`{"f:labels":{"f:app":{},"f:eks.amazonaws.com/pod-identity":{}}}`), "pods.eks.amazonaws.com"),
		// from files without managedFields theres no telling the user didnt set it all by hand
		"no managedFields": podIdentityPod("", "pods.eks.amazonaws.com"),
		// another audience than the Pod Identity Agent's
		"other audience": podIdentityPod(managed(`{"f:labels":{"f:app":{}}}`), "sts.amazonaws.com"),
	}
	for name, pod := range cases {
		o := runAll(t, pod)
		// checking if the env, mounts and volumes are all still there
		if c := items(o.Object, "spec", "containers")[0]; len(items(c, "env")) != 7 || len(items(c, "volumeMounts")) != 3 || len(items(o.Object, "spec", "volumes")) != 3 {
			t.Errorf("%s: spec %s", name, jsonOf(o.Object["spec"]))
		}
		// checking if theres no finding
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}
}

// check that a Windows Pod's token file, under C: with backslashes, counts as the webhook's
func TestIRSAWindowsPath(t *testing.T) {
	pod := strings.Replace(irsaPod(managed("")), `"/var/run/secrets/eks.amazonaws.com/serviceaccount/token"`, `"C:\\var\\run\\secrets\\eks.amazonaws.com\\serviceaccount\\token"`, 1)
	o := runAll(t, pod, shopSA(shopRole))
	// checking if only what the Pod was sent with is left
	if s := jsonOf(o.Object["spec"]); s != sentSpec {
		t.Errorf("got  %s\nwant %s", s, sentSpec)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
