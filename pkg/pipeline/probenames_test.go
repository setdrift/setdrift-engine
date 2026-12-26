// tests that a Pod's probe Istio's injector rewrote is stored in the snapshot with its port's name, so an export from the stored snapshot has it too

package pipeline_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// injectedPod gives back a Pod with its probe on port 8080, as Istio's injector leaves it, made by kubectl create, or by a client-side apply with the last-applied json when its not empty
func injectedPod(t *testing.T, name, last string) *resource.Object {
	t.Helper()
	probers, _ := json.Marshal(`{"/app-health/api/readyz":{"httpGet":{"path":"/ready","port":8080,"scheme":"HTTP"}}}`)
	ann := `"sidecar.istio.io/status":"{\"initContainers\":[\"istio-proxy\"],\"containers\":null,\"volumes\":null,\"imagePullSecrets\":null}"`
	manager := "kubectl-create"
	// checking if the Pod was sent with a client-side apply, if so it carries the annotation and the apply's manager
	if last != "" {
		manager = "kubectl-client-side-apply"
		b, _ := json.Marshal(last)
		ann += `,"kubectl.kubernetes.io/last-applied-configuration":` + string(b)
	}
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"`+name+`","namespace":"shop","annotations":{`+ann+`},
	  "managedFields":[{"manager":"`+manager+`","operation":"Update","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{},"f:image":{},"f:readinessProbe":{".":{},"f:httpGet":{".":{},"f:path":{},"f:port":{}}}}}}}}]},
	  "spec":{"initContainers":[{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","restartPolicy":"Always","env":[{"name":"ISTIO_KUBE_APP_PROBERS","value":`+string(probers)+`}]}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0","ports":[{"name":"http","containerPort":8080}],
	    "readinessProbe":{"httpGet":{"path":"/app-health/api/readyz","port":15020,"scheme":"HTTP"}}}]}}`), &u.Object); err != nil {
		t.Fatal(err)
	}
	return resource.New(u)
}

// check that a stored snapshot holds the name for a Pod with no record of it, the container's one port of that number, and the number for a Pod a client-side apply sent with the number
func TestStoredProbePortNames(t *testing.T) {
	last := `{"apiVersion":"v1","kind":"Pod","spec":{"containers":[{"name":"api","readinessProbe":{"httpGet":{"path":"/ready","port":8080}}}]}}`
	res := &collect.Result{Objects: []*resource.Object{injectedPod(t, "created", ""), injectedPod(t, "applied", last)}}
	// invoking pipeline.New and Run on the Pods, theyre defined in pkg/pipeline/pipeline.go
	live, err := pipeline.New(fixed{res}).Run(context.Background(), snapshot.Meta{ID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	// storing the snapshot and reading it back, as a kept snapshot is
	b, err := snapshot.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := snapshot.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"created": `"port":"http"`, "applied": `"port":8080`}
	// going through the stored Pods to check each probe's port
	for _, r := range stored.GetResources() {
		w, ok := want[r.GetName()]
		// checking if its one of the Pods
		if !ok {
			continue
		}
		delete(want, r.GetName())
		// checking if the injection is gone and the probe has its port as wanted
		if m := r.GetManifestJson(); !strings.Contains(m, `"readinessProbe":{"httpGet":{"path":"/ready",`+w+`}}`) || strings.Contains(m, "istio-proxy") || strings.Contains(m, "last-applied") {
			t.Errorf("%s stored as %s, want %s", r.GetName(), m, w)
		}
	}
	// checking if both Pods were stored
	if len(want) != 0 {
		t.Errorf("not stored %v", want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
