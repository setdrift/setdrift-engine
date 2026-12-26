// tests removing what the OpenTelemetry Operator added to bare Pods, and that what someone sent stays

package normalize

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// otelAppFields are the fields kubectl create sent for the app container, its name, image and the env vars named, SHOP_MODE when none are,
// plus the extra container fields and extra spec fields given
func otelAppFields(extra, spec string, env ...string) string {
	// checking if env vars are named, if not its the app's own
	if len(env) == 0 {
		env = []string{"SHOP_MODE"}
	}
	var items []string
	for _, e := range env {
		items = append(items, `"k:{\"name\":\"`+e+`\"}":{".":{},"f:name":{},"f:value":{}}`)
	}
	return `"f:spec":{` + spec + `"f:containers":{"k:{\"name\":\"app\"}":{".":{},"f:name":{},"f:image":{},` + extra +
		`"f:env":{` + strings.Join(items, ",") + `}}}}`
}

// otelManaged gives back a managedFields entry of kubectl create owning the fields given
func otelManaged(fields string) string {
	return `,"managedFields":[{"manager":"kubectl-create","operation":"Update","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{` + fields + `}}]`
}

// otelCommonEnv is the common env the operator adds for the Pod api's container app, as json list items
const otelCommonEnv = `{"name":"OTEL_NODE_IP","valueFrom":{"fieldRef":{"fieldPath":"status.hostIP"}}},
  {"name":"OTEL_POD_IP","valueFrom":{"fieldRef":{"fieldPath":"status.podIP"}}},
  {"name":"OTEL_SERVICE_NAME","value":"api"},
  {"name":"OTEL_EXPORTER_OTLP_ENDPOINT","value":"http://otel-collector.shop:4318"},
  {"name":"OTEL_RESOURCE_ATTRIBUTES_POD_NAME","valueFrom":{"fieldRef":{"fieldPath":"metadata.name"}}},
  {"name":"OTEL_RESOURCE_ATTRIBUTES_NODE_NAME","valueFrom":{"fieldRef":{"fieldPath":"spec.nodeName"}}}`

// otelAttrs is the resource attributes the operator writes for the Pod api's container app
const otelAttrs = `k8s.container.name=app,k8s.namespace.name=shop,k8s.node.name=$(OTEL_RESOURCE_ATTRIBUTES_NODE_NAME),` +
	`k8s.pod.name=$(OTEL_RESOURCE_ATTRIBUTES_POD_NAME),service.instance.id=shop.$(OTEL_RESOURCE_ATTRIBUTES_POD_NAME).app,service.namespace=shop,service.version=1.0`

// javaPod gives back the api Pod as the operator leaves it for Java, with the managedFields json and the JAVA_TOOL_OPTIONS and OTEL_RESOURCE_ATTRIBUTES values given
func javaPod(mf, javaOpts, attrs string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"instrumentation.opentelemetry.io/inject-java":"true"}` + mf + `},
	  "spec":{"initContainers":[{"name":"opentelemetry-auto-instrumentation-java","image":"ghcr.io/open-telemetry/autoinstrumentation-java:2.34.0",
	      "volumeMounts":[{"name":"opentelemetry-auto-instrumentation-java","mountPath":"/otel-auto-instrumentation-java"}]}],
	    "containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0",
	      "env":[` + otelCommonEnv + `,{"name":"SHOP_MODE","value":"live"},
	        {"name":"JAVA_TOOL_OPTIONS","value":"` + javaOpts + `"},
	        {"name":"OTEL_RESOURCE_ATTRIBUTES","value":"` + attrs + `"}],
	      "volumeMounts":[{"name":"opentelemetry-auto-instrumentation-java","mountPath":"/otel-auto-instrumentation-java-app"}]}],
	    "volumes":[{"name":"opentelemetry-auto-instrumentation-java","emptyDir":{"sizeLimit":"200Mi"}}]}}`
}

// otelAgent is the JAVA_TOOL_OPTIONS the operator writes for the container app
const otelAgent = " -javaagent:/otel-auto-instrumentation-java-app/javaagent.jar"

// otelSpec runs the OpenTelemetry rules on the Pod and gives back its spec as json and its finding codes
func otelSpec(t *testing.T, doc string) (string, []string, *resource.Object) {
	t.Helper()
	o := parse(t, doc)
	otelSidecar(o)
	otelInstrumentation(o, nil)
	b, err := json.Marshal(o.Object["spec"])
	// checking if the spec marshals
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, f := range o.Findings {
		codes = append(codes, f.Code)
	}
	return string(b), codes, o
}

// check that the Java set goes whole, and the init container and volume with it, when no one sent any of it
func TestOTelJava(t *testing.T) {
	spec, codes, _ := otelSpec(t, javaPod(otelManaged(otelAppFields("", "")), otelAgent, otelAttrs))
	want := `{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"ghcr.io/acme/shop-api:1.0","name":"app"}]}`
	// checking if only what kubectl sent is left
	if spec != want {
		t.Errorf("spec = %s\nwant %s", spec, want)
	}
	// checking if the finding is there
	if len(codes) != 1 || codes[0] != OTelInstrumentationRemoved {
		t.Errorf("codes = %v", codes)
	}
}

// check that a Pod without managedFields stays as it is, theres no telling what someone sent
func TestOTelNoManagedFields(t *testing.T) {
	doc := javaPod("", otelAgent, otelAttrs)
	spec, codes, _ := otelSpec(t, doc)
	// checking if nothing changed and theres no finding
	if !strings.Contains(spec, "opentelemetry-auto-instrumentation-java") || !strings.Contains(spec, "OTEL_POD_IP") || len(codes) != 0 {
		t.Errorf("spec = %s, codes = %v", spec, codes)
	}
}

// check that the set stays whole when the user sent the agent's mount, or JAVA_TOOL_OPTIONS isnt what the operator writes, or the Pod doesnt ask for Java
func TestOTelSetStays(t *testing.T) {
	for _, c := range []struct{ name, doc string }{
		{"mount sent", javaPod(otelManaged(otelAppFields(`"f:volumeMounts":{"k:{\"mountPath\":\"/otel-auto-instrumentation-java-app\"}":{".":{},"f:name":{},"f:mountPath":{}}},`, "")), otelAgent, otelAttrs)},
		{"other agent", javaPod(otelManaged(otelAppFields("", "")), " -javaagent:/opt/other.jar", otelAttrs)},
		{"not asked", strings.Replace(javaPod(otelManaged(otelAppFields("", "")), otelAgent, otelAttrs), `inject-java":"true"`, `inject-java":"false"`, 1)},
	} {
		spec, codes, _ := otelSpec(t, c.doc)
		// checking if the set and the init container stayed and theres no finding
		if !strings.Contains(spec, "OTEL_RESOURCE_ATTRIBUTES_POD_NAME") || !strings.Contains(spec, `"initContainers"`) || len(codes) != 0 {
			t.Errorf("%s: spec = %s, codes = %v", c.name, spec, codes)
		}
	}
}

// check that JAVA_TOOL_OPTIONS and OTEL_RESOURCE_ATTRIBUTES the user sent go back to the user's values, and an OTEL_* env var the user sent stays
func TestOTelUserEnv(t *testing.T) {
	owned := otelAppFields("", "", "SHOP_MODE", "JAVA_TOOL_OPTIONS", "OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES")
	doc := strings.Replace(javaPod(otelManaged(owned), "-Xmx64m"+otelAgent, "team=shop,"+otelAttrs), `{"name":"OTEL_SERVICE_NAME","value":"api"}`, `{"name":"OTEL_SERVICE_NAME","value":"shop-api"}`, 1)
	spec, _, o := otelSpec(t, doc)
	for _, want := range []string{`{"name":"JAVA_TOOL_OPTIONS","value":"-Xmx64m"}`, `{"name":"OTEL_RESOURCE_ATTRIBUTES","value":"team=shop"}`, `{"name":"OTEL_SERVICE_NAME","value":"shop-api"}`} {
		// checking if the user's value is there
		if !strings.Contains(spec, want) {
			t.Errorf("spec has no %s: %s", want, spec)
		}
	}
	// checking if the operator's other env vars went and the finding says some went back
	if strings.Contains(spec, "OTEL_POD_IP") || len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, "2 env vars the user set are back") {
		t.Errorf("spec = %s, findings = %v", spec, o.Findings)
	}
}

// check that when the operator's part of the resource attributes the user set cant be told apart, the value stays, and so do the env vars it points at
func TestOTelReferencedEnv(t *testing.T) {
	owned := otelAppFields("", "", "SHOP_MODE", "OTEL_RESOURCE_ATTRIBUTES")
	// the Instrumentation's own attribute sorts last in the operator's part, so no tail is the operator's alone
	attrs := "team=shop," + otelAttrs + ",zone=eu"
	spec, codes, _ := otelSpec(t, javaPod(otelManaged(owned), otelAgent, attrs))
	for _, want := range []string{attrs, "OTEL_RESOURCE_ATTRIBUTES_POD_NAME", "OTEL_RESOURCE_ATTRIBUTES_NODE_NAME"} {
		// checking if its still there
		if !strings.Contains(spec, want) {
			t.Errorf("spec has no %s: %s", want, spec)
		}
	}
	// checking if the rest of the set went
	if strings.Contains(spec, "OTEL_POD_IP") || strings.Contains(spec, "JAVA_TOOL_OPTIONS") || len(codes) != 1 {
		t.Errorf("spec = %s, codes = %v", spec, codes)
	}
}

// check where the operator's resource attributes start in a value the user set
func TestResourceAttrs(t *testing.T) {
	strip := resourceAttrs("app")
	for _, c := range []struct{ in, want string }{
		{"team=shop," + otelAttrs, "team=shop"},
		// the user set the namespace attribute, the operator didnt write it again
		{"team=shop,k8s.namespace.name=prod," + strings.Replace(otelAttrs, "k8s.namespace.name=shop,", "", 1), "team=shop,k8s.namespace.name=prod"},
		// an attribute from the Instrumentation in the tail, the value stays as it is
		{"team=shop,deployment.environment=prod," + otelAttrs, "team=shop,deployment.environment=prod"},
		{"team=shop,k8s.container.name=app,k8s.namespace.name=shop,region=eu,k8s.node.name=x", ""},
		// the user set the container's name, so the operator's tail starts after it
		{"team=shop," + strings.Replace(otelAttrs, "k8s.container.name=app", "k8s.container.name=worker", 1), "team=shop,k8s.container.name=worker"},
		{"team=shop", ""},
	} {
		got, ok := strip(c.in)
		// checking if it took off the right tail, or none
		if got != c.want || ok != (c.want != "") {
			t.Errorf("resourceAttrs(%q) = %q, %v, want %q", c.in, got, ok, c.want)
		}
	}
}

// check that PYTHONPATH the user set goes back to the user's value
func TestPythonPath(t *testing.T) {
	got, ok := pythonPath(otelPythonPrefix + ":/app/lib:" + otelPythonSuffix)
	// checking if the user's part is left
	if !ok || got != "/app/lib" {
		t.Errorf("pythonPath = %q, %v", got, ok)
	}
	// checking if a value the operator didnt write around is left alone
	if _, ok := pythonPath("/app/lib"); ok {
		t.Error("pythonPath took a value the operator didnt write")
	}
}

// check that the nginx mount the user sent under the config folder, which the operator took off, comes back from the clone init container
func TestOTelNginxCloneMount(t *testing.T) {
	fields := otelAppFields(`"f:volumeMounts":{"k:{\"mountPath\":\"/etc/nginx/conf.d\"}":{".":{},"f:name":{},"f:mountPath":{}}},`,
		`"f:volumes":{"k:{\"name\":\"site\"}":{".":{},"f:name":{},"f:configMap":{}}},`)
	doc := `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"instrumentation.opentelemetry.io/inject-nginx":"true"}` + otelManaged(fields) + `},
	  "spec":{"initContainers":[
	      {"name":"otel-agent-source-container-clone","image":"nginx:1.27","volumeMounts":[{"name":"site","mountPath":"/etc/nginx/conf.d"},
	        {"name":"otel-nginx-conf-dir","mountPath":"/opt/opentelemetry-webserver/source-conf"}]},
	      {"name":"otel-agent-attach-nginx","image":"ghcr.io/open-telemetry/autoinstrumentation-apache-httpd:1.0.4"}],
	    "containers":[{"name":"app","image":"nginx:1.27",
	      "env":[` + otelCommonEnv + `,{"name":"SHOP_MODE","value":"live"},{"name":"LD_LIBRARY_PATH","value":"/opt/opentelemetry-webserver/agent/sdk_lib/lib"},
	        {"name":"OTEL_RESOURCE_ATTRIBUTES","value":"` + otelAttrs + `"}],
	      "volumeMounts":[{"name":"otel-nginx-agent","mountPath":"/opt/opentelemetry-webserver/agent"},{"name":"otel-nginx-conf-dir","mountPath":"/etc/nginx"}]}],
	    "volumes":[{"name":"site","configMap":{"name":"site"}},{"name":"otel-nginx-conf-dir","emptyDir":{}},{"name":"otel-nginx-agent","emptyDir":{}}]}}`
	spec, codes, _ := otelSpec(t, doc)
	want := `{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"nginx:1.27","name":"app",` +
		`"volumeMounts":[{"mountPath":"/etc/nginx/conf.d","name":"site"}]}],"volumes":[{"configMap":{"name":"site"},"name":"site"}]}`
	// checking if the user's mount and volume are back and the rest went
	if spec != want || len(codes) != 1 {
		t.Errorf("spec = %s\nwant %s\ncodes = %v", spec, want, codes)
	}
}

// check that the collector sidecar goes with its label, and stays with it when someone sent the label
func TestOTelSidecar(t *testing.T) {
	doc := func(mf string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop","labels":{"sidecar.opentelemetry.io/injected":"shop.sidecar"},
		  "annotations":{"sidecar.opentelemetry.io/inject":"true"}` + mf + `},
		  "spec":{"initContainers":[{"name":"otc-container","image":"otel/opentelemetry-collector-k8s:0.165.0","restartPolicy":"Always",
		      "volumeMounts":[{"name":"otc-config","mountPath":"/conf"}]}],
		    "containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[{"name":"SHOP_MODE","value":"live"}]}],
		    "volumes":[{"name":"otc-config","configMap":{"name":"collector"}}]}}`
	}
	spec, codes, o := otelSpec(t, doc(otelManaged(otelAppFields("", ""))))
	want := `{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"ghcr.io/acme/shop-api:1.0","name":"app"}]}`
	// checking if the sidecar, its volume and the label went
	if spec != want || len(codes) != 1 || codes[0] != OTelSidecarRemoved || len(o.GetLabels()) != 0 {
		t.Errorf("spec = %s, codes = %v, labels = %v", spec, codes, o.GetLabels())
	}
	sent := otelManaged(`"f:metadata":{"f:labels":{"f:sidecar.opentelemetry.io/injected":{}}},` + otelAppFields("", ""))
	spec, codes, _ = otelSpec(t, doc(sent))
	// checking if a Pod sent with the label keeps its sidecar
	if !strings.Contains(spec, "otc-container") || len(codes) != 0 {
		t.Errorf("sent label: spec = %s, codes = %v", spec, codes)
	}
}

// nsPod gives back the api Pod as the operator leaves it for Java with no annotation of its own, or with the Java one set to own when its given
func nsPod(own string) string {
	ann := `"acme.example/owner":"shop"`
	// checking if the Pod sets its own Java annotation
	if own != "" {
		ann = `"instrumentation.opentelemetry.io/inject-java":"` + own + `"`
	}
	return strings.Replace(javaPod(otelManaged(otelAppFields("", "")), otelAgent, otelAttrs), `"instrumentation.opentelemetry.io/inject-java":"true"`, ann, 1)
}

// check that the Namespace's annotation asks for Java when the Pod sets none, the Pod's own value wins, false too, and a Namespace missing from the export asks for nothing
func TestOTelNamespaceAnnotation(t *testing.T) {
	java := map[string]string{"instrumentation.opentelemetry.io/inject-java": "true"}
	for _, c := range []struct {
		name, own  string
		namespaces map[string]map[string]string
		gone       bool
	}{
		{"namespace asks", "", map[string]map[string]string{"shop": java}, true},
		{"namespace names an Instrumentation", "", map[string]map[string]string{"shop": {"instrumentation.opentelemetry.io/inject-java": "shop/java"}}, true},
		{"pod says false", "false", map[string]map[string]string{"shop": java}, false},
		{"pod says true, namespace false", "true", map[string]map[string]string{"shop": {"instrumentation.opentelemetry.io/inject-java": "false"}}, true},
		{"namespace says false", "", map[string]map[string]string{"shop": {"instrumentation.opentelemetry.io/inject-java": "false"}}, false},
		{"namespace without the annotation", "", map[string]map[string]string{"shop": {}}, false},
		{"another namespace asks", "", map[string]map[string]string{"billing": java}, false},
		{"no namespace in the export", "", nil, false},
	} {
		o := parse(t, nsPod(c.own))
		otelInstrumentation(o, c.namespaces)
		b, _ := json.Marshal(o.Object["spec"])
		spec := string(b)
		// checking if the set went with a finding, or stayed whole without one
		if gone := !strings.Contains(spec, "OTEL_RESOURCE_ATTRIBUTES_POD_NAME") && !strings.Contains(spec, `"initContainers"`) && len(o.Findings) == 1; gone != c.gone {
			t.Errorf("%s: spec = %s, findings = %v", c.name, spec, o.Findings)
		}
	}
}

// check that the finding names the Namespace when its annotation asked, and both places when the Pod asked for another language itself
func TestOTelNamespaceFinding(t *testing.T) {
	java := map[string]map[string]string{"shop": {"instrumentation.opentelemetry.io/inject-java": "true"}}
	o := parse(t, nsPod(""))
	otelInstrumentation(o, java)
	// checking if the finding says the Namespace asked
	if len(o.Findings) != 1 || !strings.HasSuffix(o.Findings[0].Message, "created in Namespace shop with the instrumentation.opentelemetry.io/inject-java annotation") {
		t.Errorf("findings = %v", o.Findings)
	}
	// the Pod asks for Go itself, its agent a sidecar the operator added next to the Java set
	o = parse(t, strings.Replace(nsPod(""), `"acme.example/owner":"shop"`, `"instrumentation.opentelemetry.io/inject-go":"true"`, 1))
	spec := o.Object["spec"].(map[string]any)
	spec["containers"] = append(spec["containers"].([]any), map[string]any{"name": otelGoContainer, "image": "ghcr.io/open-telemetry/autoinstrumentation-go:0.23.0",
		"volumeMounts": []any{map[string]any{"name": otelGoVolume, "mountPath": otelGoVolumePath}}})
	spec["volumes"] = append(spec["volumes"].([]any), map[string]any{"name": otelGoVolume, "hostPath": map[string]any{"path": otelGoVolumePath}})
	otelInstrumentation(o, java)
	want := "created with its instrumentation.opentelemetry.io/inject-go annotation and in Namespace shop with the instrumentation.opentelemetry.io/inject-java annotation"
	// checking if the finding names both
	if len(o.Findings) != 1 || !strings.HasSuffix(o.Findings[0].Message, want) {
		t.Errorf("findings = %v", o.Findings)
	}
}

// check that Process reads the Namespace in the export, so a Pod its annotation asked for loses the set, and the Namespace keeps its annotation
func TestOTelNamespaceProcess(t *testing.T) {
	ns := parse(t, `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shop","annotations":{"instrumentation.opentelemetry.io/inject-java":"true"}}}`)
	pod := parse(t, nsPod(""))
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{pod, ns}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pod.Object["spec"])
	// checking if the set went and the Namespace kept its annotation
	if strings.Contains(string(b), "OTEL_RESOURCE_ATTRIBUTES_POD_NAME") || len(pod.Findings) != 1 || ns.GetAnnotations()["instrumentation.opentelemetry.io/inject-java"] != "true" {
		t.Errorf("spec = %s, findings = %v, namespace annotations = %v", b, pod.Findings, ns.GetAnnotations())
	}
}

// check what each pair of the Pod's and the Namespace's values asks for, and whose ask it is
func TestOTelRequest(t *testing.T) {
	const key = "instrumentation.opentelemetry.io/inject-java"
	for _, c := range []struct {
		pod, ns   string
		ask, inNS bool
	}{
		{"", "", false, true},
		{"", "true", true, true},
		{"", "FALSE", false, true},
		{"false", "true", false, false},
		{"true", "false", true, false},
		{"shop/java", "", true, false},
	} {
		ask, inNS := otelRequest(map[string]string{key: c.pod}, map[string]string{key: c.ns}, key)
		// checking if the ask and whose it is are right
		if ask != c.ask || (ask && inNS != c.inNS) {
			t.Errorf("otelRequest(%q, %q) = %v, %v", c.pod, c.ns, ask, inNS)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
