// tests removing what Istio's sidecar injection added to bare Pods, and that what someone sent stays

package normalize

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// istioPod gives back a Pod as Istio's injector leaves it, in the older layout with istio-proxy among the containers, with the given managedFields json, empty for none
func istioPod(managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop"` + managed + `,
	  "labels":{"app":"api","security.istio.io/tlsMode":"istio","service.istio.io/canonical-name":"api","service.istio.io/canonical-revision":"latest"},
	  "annotations":{"istio.io/rev":"default","kubectl.kubernetes.io/default-container":"api","kubectl.kubernetes.io/default-logs-container":"api",
	    "prometheus.io/path":"/stats/prometheus","prometheus.io/port":"15020","prometheus.io/scrape":"true",
	    "sidecar.istio.io/status":"{\"initContainers\":[\"istio-init\"],\"containers\":[\"istio-proxy\"],\"volumes\":[\"istio-envoy\"],\"imagePullSecrets\":[\"istio-pull\"],\"revision\":\"default\"}"}},
	  "spec":{
	    "initContainers":[{"name":"istio-init","image":"docker.io/istio/proxyv2:1.32.2"}],
	    "containers":[
	      {"name":"api","image":"ghcr.io/acme/shop-api:1.0",
	        "readinessProbe":{"httpGet":{"path":"/app-health/api/readyz","port":15020,"scheme":"HTTP"},"periodSeconds":5},
	        "livenessProbe":{"httpGet":{"path":"/healthz","port":15020}}},
	      {"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","env":[
	        {"name":"ISTIO_KUBE_APP_PROBERS","value":"{\"/app-health/api/readyz\":{\"grpc\":{\"port\":9000,\"service\":null},\"timeoutSeconds\":1}}"}]}],
	    "volumes":[{"name":"istio-envoy","emptyDir":{"medium":"Memory"}},{"name":"data","emptyDir":{}}],
	    "imagePullSecrets":[{"name":"istio-pull"},{"name":"shop-pull"}]}}`
}

// check that what Istio's injector added to a bare Pod is removed, from files without managedFields, with the app's rewritten probe put back
func TestIstioSidecarRemoved(t *testing.T) {
	o := parse(t, istioPod(""))
	got := run(t, o)
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"labels":{"app":"api"},"name":"api","namespace":"shop"},` +
		`"spec":{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","livenessProbe":{"httpGet":{"path":"/healthz","port":15020}},` +
		`"name":"api","readinessProbe":{"grpc":{"port":9000,"service":null},"periodSeconds":5}}],` +
		`"imagePullSecrets":[{"name":"shop-pull"}],"volumes":[{"emptyDir":{},"name":"data"}]}}`
	// checking if only what the Pod was sent with is left, the probe on a path the injector didnt record stays as it is
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if a finding says what was left out
	if len(o.Findings) != 1 || o.Findings[0].Code != IstioSidecarRemoved {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that what a field manager owns stays, even when the status annotation lists it, and that without the injector's own status annotation nothing is removed
func TestIstioSidecarOwnedKept(t *testing.T) {
	// the user sent istio-proxy, the volume and istio.io/rev, the injector added the rest
	owned := parse(t, istioPod(`,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:istio.io/rev":{}},"f:labels":{"f:app":{}}},
	  "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{}},"k:{\"name\":\"istio-proxy\"}":{".":{},"f:name":{},"f:image":{}}},
	    "f:volumes":{"k:{\"name\":\"istio-envoy\"}":{".":{},"f:name":{}}}}}}]`))
	// the injector records the istio-proxy the user sent in proxy.istio.io/overrides, and reads it back when it injects again,
	// the Pod's istio-proxy is the merged one by then, so the record is the only copy of what the user sent and stays
	ann := owned.GetAnnotations()
	ann["proxy.istio.io/overrides"] = `{"containers":[{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2"}]}`
	owned.SetAnnotations(ann)
	got := run(t, owned)
	containers := items(got, "spec", "containers")
	// checking if the container and volume the user sent stayed, while the injector's init container went
	if len(containers) != 2 || containers[1]["name"] != "istio-proxy" || len(items(got, "spec", "volumes")) != 2 || len(items(got, "spec", "initContainers")) != 0 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	// checking if the annotation the user sent, the overrides record and the status annotation stayed, and the injector's went, it adds them back since it injects a Pod with a sidecar again,
	// with the status annotation it takes the Pod as injected before and merges its probes into the sidecar's env instead of adding a second ISTIO_KUBE_APP_PROBERS
	if a := owned.GetAnnotations(); len(a) != 3 || a["istio.io/rev"] != "default" || a["proxy.istio.io/overrides"] == "" || a[IstioStatusAnnotation] == "" {
		t.Errorf("annotations %v", a)
	}

	cases := map[string]string{
		// someone applied the Pod with the status annotation already set, so its theirs
		"status annotation owned": `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{"f:sidecar.istio.io/status":{}}}}}]`,
		// an unreadable entry might own anything
		"unreadable entry": `,"managedFields":[{"manager":"x","operation":"Update","fieldsType":"FieldsV1","fieldsV1":{"not a path":{}}}]`,
	}
	for name, managed := range cases {
		o := parse(t, istioPod(managed))
		run(t, o)
		// checking if the containers stayed
		if n := len(items(o.Object, "spec", "containers")); n != 2 {
			t.Errorf("%s: %d containers left", name, n)
		}
	}

	// a container named istio-proxy in a Pod Istio never injected
	plain := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"proxy","namespace":"shop"},
	  "spec":{"containers":[{"name":"istio-proxy","image":"ghcr.io/acme/shop-proxy:1.0"}]}}`)
	run(t, plain)
	// checking if it stayed
	if c := items(plain.Object, "spec", "containers"); len(c) != 1 || c[0]["name"] != "istio-proxy" {
		t.Errorf("containers %v", c)
	}

	// a status annotation that doesnt parse is no evidence
	bad := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop","annotations":{"sidecar.istio.io/status":"injected"}},
	  "spec":{"containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"},{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2"}]}}`)
	run(t, bad)
	// checking if both containers stayed
	if n := len(items(bad.Object, "spec", "containers")); n != 2 {
		t.Errorf("unparsed status: %d containers left", n)
	}
}

// check that a volume the injector listed stays while a container left mounts it, the injector merges its volumes into the Pod by name when it runs again
func TestIstioMountedVolumeKept(t *testing.T) {
	// the user sent istio-proxy, which mounts istio-envoy, the injector added the rest
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	    "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{}},"k:{\"name\":\"istio-proxy\"}":{".":{},"f:name":{},"f:image":{}}}}}}],
	  "annotations":{"sidecar.istio.io/status":"{\"initContainers\":[\"istio-init\"],\"containers\":[\"istio-proxy\"],\"volumes\":[\"istio-envoy\",\"istio-data\"]}"}},
	  "spec":{"initContainers":[{"name":"istio-init","image":"docker.io/istio/proxyv2:1.32.2"}],
	    "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"},
	      {"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","volumeMounts":[{"name":"istio-envoy","mountPath":"/etc/istio/proxy"}]}],
	    "volumes":[{"name":"istio-envoy","emptyDir":{"medium":"Memory"}},{"name":"istio-data","emptyDir":{}}]}}`)
	got := run(t, o)
	spec, _ := got["spec"].(map[string]any)
	// checking if the mounted volume stayed and the other went, invoking volumeNames which is defined in vault_test.go
	if vols := volumeNames(spec); vols != "istio-envoy" {
		t.Errorf("volumes %v", vols)
	}
	// checking if every mount left names a volume the Pod has, invoking danglingMounts which is defined in vault_test.go
	if d := danglingMounts(spec); len(d) != 0 {
		t.Errorf("mounts without a volume %v", d)
	}
}

// check that the traffic annotations Istio's injector writes with istio-cni go when no one sent them, and stay when someone did
func TestIstioCNIAnnotations(t *testing.T) {
	// cniPod gives back a Pod as the injector leaves it with istio-cni, the user's own excludeOutboundPorts set, with the given managedFields json
	cniPod := func(managed string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"checkout","namespace":"shop"` + managed + `,
		  "annotations":{"istio.io/rev":"default","sidecar.istio.io/interceptionMode":"REDIRECT",
		    "traffic.sidecar.istio.io/includeOutboundIPRanges":"*","traffic.sidecar.istio.io/includeInboundPorts":"*",
		    "traffic.sidecar.istio.io/excludeInboundPorts":"15020","traffic.sidecar.istio.io/excludeOutboundPorts":"5432",
		    "sidecar.istio.io/status":"{\"initContainers\":[\"istio-validation\",\"istio-proxy\"],\"containers\":null,\"volumes\":null,\"imagePullSecrets\":null}"}},
		  "spec":{"initContainers":[{"name":"istio-validation","image":"docker.io/istio/proxyv2:1.32.2"},
		    {"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","restartPolicy":"Always"}],
		  "containers":[{"name":"checkout","image":"ghcr.io/acme/shop-checkout:1.0"}]}}`
	}
	// entry gives back a managedFields entry owning the given fieldsV1
	entry := func(fields string) string {
		return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":` + fields + `}]`
	}
	cases := map[string]struct {
		managed string
		want    string
		inits   int
	}{
		// the injector wrote every one, so all go with the sidecar
		"none sent": {"", "", 0},
		// the user set the port to leave out, the injector wrote it back with the same value, so it stays and the rest go
		"one sent": {entry(`{"f:metadata":{"f:annotations":{"f:traffic.sidecar.istio.io/excludeOutboundPorts":{}}}}`),
			"traffic.sidecar.istio.io/excludeOutboundPorts=5432", 0},
		// the user sent the status annotation, so nothing proves the injector added any of it and the whole set stays
		"status sent": {entry(`{"f:metadata":{"f:annotations":{"f:sidecar.istio.io/status":{}}}}`),
			"istio.io/rev=default,sidecar.istio.io/interceptionMode=REDIRECT,sidecar.istio.io/status=,traffic.sidecar.istio.io/excludeInboundPorts=15020," +
				"traffic.sidecar.istio.io/excludeOutboundPorts=5432,traffic.sidecar.istio.io/includeInboundPorts=*,traffic.sidecar.istio.io/includeOutboundIPRanges=*", 2},
	}
	for name, c := range cases {
		o := parse(t, cniPod(c.managed))
		run(t, o)
		var got []string
		for k, v := range o.GetAnnotations() {
			// the status annotation's value is left out, its json is long
			if k == "sidecar.istio.io/status" {
				v = ""
			}
			got = append(got, k+"="+v)
		}
		sort.Strings(got)
		// checking if only the annotations someone sent are left
		if s := strings.Join(got, ","); s != c.want {
			t.Errorf("%s: annotations %s, want %s", name, s, c.want)
		}
		// checking if istio-validation went with the sidecar, or stayed with the whole set
		if n := len(items(o.Object, "spec", "initContainers")); n != c.inits {
			t.Errorf("%s: %d init containers left, want %d", name, n, c.inits)
		}
	}
}

// check that the scrape annotations the app set come back from the copy Istio keeps, and one the app didnt set goes
func TestIstioScrapeAnnotationsRestored(t *testing.T) {
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"prometheus.io/path":"/stats/prometheus","prometheus.io/port":"15020","prometheus.io/scrape":"true",
	    "sidecar.istio.io/status":"{\"initContainers\":[\"istio-proxy\"],\"containers\":null,\"volumes\":null,\"imagePullSecrets\":null}"}},
	  "spec":{"initContainers":[{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","restartPolicy":"Always","env":[
	    {"name":"ISTIO_PROMETHEUS_ANNOTATIONS","value":"{\"scrape\":\"true\",\"path\":\"\",\"port\":\"9090\"}"}]}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"}]}}`)
	run(t, o)
	// checking if the app's port and scrape came back and the injector's path went
	if a := o.GetAnnotations(); len(a) != 2 || a["prometheus.io/port"] != "9090" || a["prometheus.io/scrape"] != "true" {
		t.Errorf("annotations %v", a)
	}
}

// check that a rewritten probe sent with a named port gets the name back, from the client-side apply's last-applied annotation,
// while a rewritten probe sent with the number, a name the container has no port for, and a probe the injector didnt rewrite keep their numbers
func TestIstioProbePortNamed(t *testing.T) {
	o := namedProbePod(t)
	got := run(t, o)
	checkNamedProbes(t, got)
}

// check the order an export runs in, the redactor keeps the probe port names and removes the annotation, then the normalizer puts the name back
func TestIstioProbePortNamedAfterRedact(t *testing.T) {
	o := namedProbePod(t)
	// invoking Process on the redactor first, as the export does, its defined in pkg/redact/redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	// checking if the annotation is gone and only the names were kept
	if _, ok := o.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"]; ok || o.ProbePortNames["api/startupProbe"] != "http" {
		t.Fatalf("annotations %v, names %v", o.GetAnnotations(), o.ProbePortNames)
	}
	got := run(t, o)
	checkNamedProbes(t, got)
}

// namedProbePod gives back a Pod a client-side apply sent with a named startup port, a numbered readiness port and a liveness name the container has no port for,
// as Istio's injector leaves it, its probes pointed at the agent
func namedProbePod(t *testing.T) *resource.Object {
	t.Helper()
	last := `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop"},"spec":{"containers":[{"name":"api","ports":[{"name":"http","containerPort":8080}],` +
		`"readinessProbe":{"httpGet":{"path":"/ready","port":8080}},"livenessProbe":{"tcpSocket":{"port":"admin"}},"startupProbe":{"httpGet":{"path":"/ready","port":"http"}}}]}}`
	lastJSON, _ := json.Marshal(last)
	probers, _ := json.Marshal(`{"/app-health/api/readyz":{"httpGet":{"path":"/ready","port":8080,"scheme":"HTTP"}},` +
		`"/app-health/api/livez":{"tcpSocket":{"port":9090}},"/app-health/api/startupz":{"httpGet":{"path":"/ready","port":8080,"scheme":"HTTP"}}}`)
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"kubectl.kubernetes.io/last-applied-configuration":`+string(lastJSON)+`,
	    "sidecar.istio.io/status":"{\"initContainers\":[\"istio-proxy\"],\"containers\":null,\"volumes\":null,\"imagePullSecrets\":null}"}},
	  "spec":{"initContainers":[{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","restartPolicy":"Always","env":[
	    {"name":"ISTIO_KUBE_APP_PROBERS","value":`+string(probers)+`}]}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0","ports":[{"name":"http","containerPort":8080,"protocol":"TCP"}],
	    "readinessProbe":{"httpGet":{"path":"/app-health/api/readyz","port":15020,"scheme":"HTTP"}},
	    "livenessProbe":{"httpGet":{"path":"/app-health/api/livez","port":15020,"scheme":"HTTP"}},
	    "startupProbe":{"httpGet":{"path":"/app-health/api/startupz","port":15020,"scheme":"HTTP"}}}]}}`)
	return o
}

// checkNamedProbes checks the Pod from namedProbePod has its probes back with the port as it was sent, where the name stands for the same port
func checkNamedProbes(t *testing.T, got map[string]any) {
	t.Helper()
	c := items(got, "spec", "containers")
	// checking if the Pod still has its container
	if len(c) != 1 {
		t.Fatalf("containers %v", c)
	}
	want := map[string]string{
		"readinessProbe": `{"httpGet":{"path":"/ready","port":8080}}`,
		"livenessProbe":  `{"tcpSocket":{"port":9090}}`,
		"startupProbe":   `{"httpGet":{"path":"/ready","port":"http"}}`,
	}
	// checking if each probe is back with the port as it was sent, where the name stands for the same port
	for kind, w := range want {
		if s := jsonOf(c[0][kind]); s != w {
			t.Errorf("%s got  %s\nwant %s", kind, s, w)
		}
	}
}

// check that the port names the redactor kept are used, and that a probe the injector didnt rewrite keeps its number even when a name was sent
func TestIstioProbePortNamedKept(t *testing.T) {
	o := parse(t, istioPod(""))
	o.ProbePortNames = map[string]string{"api/readinessProbe": "grpc", "api/livenessProbe": "http"}
	spec, _ := o.Object["spec"].(map[string]any)
	c := items(spec, "containers")[0]
	c["ports"] = []any{map[string]any{"name": "grpc", "containerPort": int64(9000)}, map[string]any{"name": "http", "containerPort": int64(15020)}}
	got := run(t, o)
	api := items(got, "spec", "containers")[0]
	// checking if the grpc action keeps its number, grpc takes no name, and the probe the injector didnt rewrite is left as it was
	if s := jsonOf(api["readinessProbe"]); s != `{"grpc":{"port":9000,"service":null},"periodSeconds":5}` {
		t.Errorf("readinessProbe %s", s)
	}
	if s := jsonOf(api["livenessProbe"]); s != `{"httpGet":{"path":"/healthz","port":15020}}` {
		t.Errorf("livenessProbe %s", s)
	}
}

// the managedFields entry a Pod made each way has, as kind shows them with Istio 1.32.2, owning the app container with its ports and probes and none of what the injector added
// kubectl create and Helm 3 write with Update, which owns the defaults the API server set too, server-side apply and Helm 4 with Apply, which owns only what was sent,
// none leaves a last-applied annotation, and neither shape records a port's value, so nothing in them tells a name from a number
var probeManagers = map[string]string{
	"kubectl create":    `{"manager":"kubectl-create","operation":"Update"` + updateOwned,
	"server-side apply": `{"manager":"kubectl","operation":"Apply"` + applyOwned,
	"helm 4":            `{"manager":"helm","operation":"Apply"` + applyOwned,
	"helm 3":            `{"manager":"helm","operation":"Update"` + updateOwned,
}

// updateOwned and applyOwned are the fieldsV1 an Update and an Apply own in a Pod made with named port probes
const (
	updateOwned = `,"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{".":{},"f:app":{}}},"f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{
  ".":{},"f:image":{},"f:name":{},"f:ports":{".":{},"k:{\"containerPort\":8080,\"protocol\":\"TCP\"}":{".":{},"f:containerPort":{},"f:name":{},"f:protocol":{}}},
  "f:readinessProbe":{".":{},"f:failureThreshold":{},"f:httpGet":{".":{},"f:path":{},"f:port":{},"f:scheme":{}},"f:periodSeconds":{},"f:successThreshold":{},"f:timeoutSeconds":{}},
  "f:livenessProbe":{".":{},"f:failureThreshold":{},"f:periodSeconds":{},"f:successThreshold":{},"f:tcpSocket":{".":{},"f:port":{}},"f:timeoutSeconds":{}}}},
  "f:dnsPolicy":{},"f:enableServiceLinks":{},"f:restartPolicy":{},"f:schedulerName":{},"f:securityContext":{},"f:terminationGracePeriodSeconds":{}}}}`
	applyOwned = `,"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{"f:app":{}}},"f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{
  ".":{},"f:image":{},"f:name":{},"f:ports":{"k:{\"containerPort\":8080,\"protocol\":\"TCP\"}":{".":{},"f:containerPort":{},"f:name":{}}},
  "f:readinessProbe":{"f:httpGet":{"f:path":{},"f:port":{}}},"f:livenessProbe":{"f:tcpSocket":{"f:port":{}}}}}}}}`
)

// unrecordedProbePod gives back a Pod made with the given managedFields entry, its ports json, and a readiness httpGet and liveness tcpSocket the injector rewrote from port 8080,
// as Istio's injector leaves it, with no last-applied annotation
func unrecordedProbePod(t *testing.T, manager, ports string) *resource.Object {
	t.Helper()
	probers, _ := json.Marshal(`{"/app-health/api/readyz":{"httpGet":{"path":"/ready","port":8080,"scheme":"HTTP"}},"/app-health/api/livez":{"tcpSocket":{"port":8080}}}`)
	managed := ""
	if manager != "" {
		managed = `,"managedFields":[` + manager + `]`
	}
	return parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop","labels":{"app":"api"}`+managed+`,
	  "annotations":{"sidecar.istio.io/status":"{\"initContainers\":[\"istio-proxy\"],\"containers\":null,\"volumes\":null,\"imagePullSecrets\":null}"}},
	  "spec":{"initContainers":[{"name":"istio-proxy","image":"docker.io/istio/proxyv2:1.32.2","restartPolicy":"Always","env":[
	    {"name":"ISTIO_KUBE_APP_PROBERS","value":`+string(probers)+`}]}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0","ports":`+ports+`,
	    "readinessProbe":{"httpGet":{"path":"/app-health/api/readyz","port":15020,"scheme":"HTTP"}},
	    "livenessProbe":{"httpGet":{"path":"/app-health/api/livez","port":15020,"scheme":"HTTP"}}}]}}`)
}

// probePorts gives back the readiness and liveness probes of the Pod's first container as json
func probePorts(got map[string]any) string {
	c := items(got, "spec", "containers")[0]
	return jsonOf([]any{c["readinessProbe"], c["livenessProbe"]})
}

// check that a rewritten probe on a Pod no client-side apply made, so with no record of the name it was sent with,
// gets the name of the container's one port with that number, for each way such a Pod is made
func TestIstioProbePortNamedUnrecorded(t *testing.T) {
	const want = `[{"httpGet":{"path":"/ready","port":"http"}},{"tcpSocket":{"port":"http"}}]`
	for how, manager := range probeManagers {
		t.Run(how, func(t *testing.T) {
			o := unrecordedProbePod(t, manager, `[{"name":"http","containerPort":8080,"protocol":"TCP"}]`)
			got := run(t, o)
			// checking if the injection went and both probes are back with the port's name
			if s := probePorts(got); s != want || len(items(got, "spec", "initContainers")) != 0 {
				t.Errorf("got  %s\nwant %s", s, want)
			}
		})
	}
}

// check that with no record a rewritten probe keeps its number when no single named port has it, two named ports share it, none has it, or the only one with it has no name,
// while an unnamed port beside the named one doesnt stand in the way
func TestIstioProbePortUnrecordedAmbiguous(t *testing.T) {
	const number = `[{"httpGet":{"path":"/ready","port":8080}},{"tcpSocket":{"port":8080}}]`
	cases := map[string]struct{ ports, want string }{
		"two names, one number": {`[{"name":"http","containerPort":8080,"protocol":"TCP"},{"name":"http-udp","containerPort":8080,"protocol":"UDP"}]`, number},
		"another number":        {`[{"name":"http","containerPort":9090}]`, number},
		"unnamed only":          {`[{"containerPort":8080}]`, number},
		"no ports":              {`null`, number},
		"unnamed beside named":  {`[{"containerPort":8080,"protocol":"UDP"},{"name":"http","containerPort":8080}]`, `[{"httpGet":{"path":"/ready","port":"http"}},{"tcpSocket":{"port":"http"}}]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := run(t, unrecordedProbePod(t, probeManagers["kubectl create"], tc.ports))
			// checking if the probes have the name only when one named port has the number
			if s := probePorts(got); s != tc.want {
				t.Errorf("got  %s\nwant %s", s, tc.want)
			}
		})
	}
}

// check that a client-side apply's record wins over the container's ports, a probe it shows was sent with the number keeps it, even with no names at all in the record
func TestIstioProbePortRecordedNumber(t *testing.T) {
	o := unrecordedProbePod(t, "", `[{"name":"http","containerPort":8080}]`)
	ann := o.GetAnnotations()
	ann["kubectl.kubernetes.io/last-applied-configuration"] = `{"apiVersion":"v1","kind":"Pod","spec":{"containers":[{"name":"api",` +
		`"readinessProbe":{"httpGet":{"path":"/ready","port":8080}},"livenessProbe":{"tcpSocket":{"port":8080}}}]}}`
	o.SetAnnotations(ann)
	// invoking Process on the redactor first, as the export does, its defined in pkg/redact/redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	// checking if the redactor kept an empty record, not none
	if o.ProbePortNames == nil || len(o.ProbePortNames) != 0 {
		t.Fatalf("names %v, want an empty record", o.ProbePortNames)
	}
	if s := probePorts(run(t, o)); s != `[{"httpGet":{"path":"/ready","port":8080}},{"tcpSocket":{"port":8080}}]` {
		t.Errorf("probes %s", s)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
