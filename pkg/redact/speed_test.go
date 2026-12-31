// the speed budget, the redactor on a synthetic cluster of about 50 MB, ConfigMaps of config files and dashboards, and Deployments with env and args,
// and on about 16 MB of ConfigMaps of small config files, each different, the shape the config file judge costs most on
// the agent has 10 seconds for it at 500m CPU, so on one full core it gets 5, scripts/redact-gate.sh runs it with GOMAXPROCS=1

package redact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/cputime"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// syntheticCluster makes objects that add up to about size bytes of string values, the shapes a real cluster has the most of
func syntheticCluster(size int) ([]*resource.Object, int) {
	var objs []*resource.Object
	total := 0
	// the text a ConfigMap of config files holds, an ini, a properties file and a dashboard, none with a secret
	ini := strings.Repeat("[server]\nhttp_port = 3000\nroot_url = https://grafana.shop.example.com\n[auth.generic_oauth]\nclient_secret = $__env{GF_OAUTH_SECRET}\nscopes = openid profile email\n", 20)
	props := strings.Repeat("spring.datasource.url=jdbc:postgresql://db.shop.svc:5432/shop\nspring.datasource.password=${DB_PASSWORD}\nlogging.level.root=info\n", 20)
	var dash strings.Builder
	dash.WriteString(`{"title":"shop","panels":[`)
	// adding panels until the dashboard is about 200 KB
	for i := 0; dash.Len() < 200_000; i++ {
		fmt.Fprintf(&dash, `{"id":%d,"type":"timeseries","title":"Requests %d","datasource":{"type":"prometheus","uid":"prom-%08x"},"targets":[{"expr":"sum(rate(http_requests_total{namespace=\"shop\",pod=~\"shop-api-.*\"}[5m])) by (code)","refId":"A"}]},`, i, i, i)
	}
	dash.WriteString(`{"id":0}]}`)
	// adding objects until the size is reached
	for i := 0; total < size; i++ {
		var obj map[string]any
		// checking which kind to add, a ConfigMap of config files, a dashboard, or a Deployment
		switch i % 3 {
		case 0:
			obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": fmt.Sprintf("shop-config-%d", i), "namespace": "shop"},
				"data": map[string]any{"grafana.ini": ini, "application.properties": props}}
			total += len(ini) + len(props)
		case 1:
			obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": fmt.Sprintf("shop-dashboard-%d", i), "namespace": "shop"},
				"data": map[string]any{"shop.json": dash.String()}}
			total += dash.Len()
		default:
			var env, args []any
			// adding env vars and args of the usual kinds
			for j := range 40 {
				env = append(env, map[string]any{"name": fmt.Sprintf("SHOP_SETTING_%d", j), "value": fmt.Sprintf("shop-api-%d.shop.svc.cluster.local:8080", j)})
				args = append(args, fmt.Sprintf("--setting-%d=value-%d", j, j))
				total += 80
			}
			obj = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": fmt.Sprintf("shop-api-%d", i), "namespace": "shop"},
				"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
					map[string]any{"name": "api", "image": "ghcr.io/acme/shop:1.0", "env": env, "args": args}}}}}}
		}
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: obj}))
	}
	return objs, total
}

// configMapCluster makes ConfigMaps of small config files that add up to about size bytes, an ini, a JSON file, an nginx.conf and a properties file in turn, none with a secret
// each is different, with its own service, hosts, ports and ids, as a real cluster's are, so the config file judge reads every word of every one, the shape it costs most on
func configMapCluster(size int) ([]*resource.Object, int) {
	r := rand.New(rand.NewPCG(7, 9))
	// hex makes n random hex digits, the same each run
	hex := func(n int) string {
		const a = "0123456789abcdef"
		b := make([]byte, n)
		for i := range b {
			b[i] = a[r.IntN(16)]
		}
		return string(b)
	}
	var objs []*resource.Object
	total := 0
	// adding ConfigMaps until the size is reached
	for i := 0; total < size; i++ {
		svc := []string{"orders", "cart", "payments", "shipping", "catalog", "search", "users", "invoices"}[i%8]
		var key, v string
		var b strings.Builder
		// checking which file to add
		switch i % 4 {
		case 0:
			key = "settings.ini"
			fmt.Fprintf(&b, "[server]\nhttp_port = %d\nroot_url = https://%s-%d.shop.acme.example.com\ndomain = %s.shop.acme.example.com\nenforce_domain = false\n", 3000+i%100, svc, i, svc)
			fmt.Fprintf(&b, "[database]\ntype = postgres\nhost = %s-db-%d.shop.svc.cluster.local:5432\nname = %s\nuser = %s_app\nssl_mode = require\nmax_open_conn = %d\n", svc, i%7, svc, svc, 10+i%40)
			fmt.Fprintf(&b, "[log]\nmode = console\nlevel = info\nfilters = rendering:debug\n[paths]\ndata = /var/lib/%s\nlogs = /var/log/%s\nplugins = /var/lib/%s/plugins\n", svc, svc, svc)
			// and a section for each data source
			for j := range 4 {
				fmt.Fprintf(&b, "[datasource.%s_%d]\nurl = http://%s-metrics-%d.monitoring.svc:9090\naccess = proxy\ntimeout = %d\nis_default = %v\n", svc, j, svc, j, 30+j*10, j == 0)
			}
			fmt.Fprintf(&b, "[analytics]\nreporting_enabled = false\ncheck_for_updates = true\n[security]\ncookie_secure = true\ncookie_samesite = lax\nallow_embedding = false\n[feature_toggles]\nenable = publicDashboards,%sV%d\n", svc, i%9)
		case 1:
			key = "config.json"
			fmt.Fprintf(&b, `{"service":"%s","version":"1.%d.%d","build":"%s","listen":{"host":"0.0.0.0","port":%d},"upstreams":[`, svc, i%20, i%13, hex(12), 8080+i%10)
			for j := range 6 {
				fmt.Fprintf(&b, `{"name":"%s-%d","url":"http://%s-%d.shop.svc.cluster.local:8080/api/v%d","timeoutMs":%d,"retries":%d},`, svc, j, svc, j, 1+j%3, 500+j*100, j%4)
			}
			fmt.Fprintf(&b, `{"name":"last","url":"http://last.shop.svc:80"}],"routes":[`)
			for j := range 6 {
				fmt.Fprintf(&b, `{"path":"/api/v%d/%s/{id}","methods":["GET","PUT"],"rateLimit":{"requestsPerMinute":%d,"burst":%d}},`, 1+j%3, svc, 600*(j+1), 20+j)
			}
			fmt.Fprintf(&b, `{"path":"/healthz"}],"features":{"checkoutV2":true,"newSearch":%v,"region":"us-east-%d"},"tracing":{"endpoint":"otel-collector.observability.svc:4317","sampleRate":0.%d},"requestId":"%s-%s-4%s-a%s-%s"}`,
				i%2 == 0, 1+i%2, i%10, hex(8), hex(4), hex(3), hex(3), hex(12))
		case 2:
			key = "nginx.conf"
			fmt.Fprintf(&b, "worker_processes auto;\nevents { worker_connections %d; }\nhttp {\n  include /etc/nginx/mime.types;\n  sendfile on;\n  keepalive_timeout 65;\n  upstream %s_backend {\n    server %s-0.%s.shop.svc.cluster.local:8080 max_fails=3;\n    server %s-1.%s.shop.svc.cluster.local:8080 max_fails=3;\n  }\n", 1024+i%512, svc, svc, svc, svc, svc)
			fmt.Fprintf(&b, "  server {\n    listen 80;\n    server_name %s.shop.acme.example.com;\n    location / {\n      proxy_pass http://%s_backend;\n      proxy_set_header Host $host;\n      proxy_set_header X-Real-IP $remote_addr;\n      proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n    }\n    location /static/ {\n      root /usr/share/nginx/html;\n      expires 30d;\n      add_header Cache-Control \"public\";\n    }\n    location = /healthz { return 200 'ok'; }\n  }\n", svc, svc)
			// and a server for each API version
			for j := range 3 {
				fmt.Fprintf(&b, "  server {\n    listen %d;\n    server_name api-v%d.%s.shop.acme.example.com;\n    location /api/v%d/ {\n      proxy_pass http://%s_backend/api/v%d/;\n      proxy_read_timeout %ds;\n      client_max_body_size %dm;\n    }\n  }\n", 8081+j, j+1, svc, j+1, svc, j+1, 30+j*30, 1+j*4)
			}
			b.WriteString("}\n")
		default:
			key = "application.properties"
			fmt.Fprintf(&b, "spring.application.name=%s\nserver.port=%d\nspring.datasource.url=jdbc:postgresql://%s-db.shop.svc:5432/%s\nspring.datasource.username=%s_app\nspring.datasource.hikari.maximum-pool-size=%d\n", svc, 8080+i%10, svc, svc, svc, 10+i%20)
			fmt.Fprintf(&b, "spring.jpa.hibernate.ddl-auto=validate\nspring.jpa.show-sql=false\nmanagement.endpoints.web.exposure.include=health,info,prometheus\nmanagement.endpoint.health.probes.enabled=true\nlogging.level.root=info\nlogging.level.com.acme.%s=debug\n", svc)
			fmt.Fprintf(&b, "spring.kafka.bootstrap-servers=kafka-%d.kafka.svc:9092\nspring.kafka.consumer.group-id=%s-consumers\nspring.redis.host=redis-master.%s.svc\nspring.redis.port=6379\nshop.feature.checkout-v2=true\nshop.cache.ttl=PT%dM\nshop.build.commit=%s\n", i%3, svc, svc, 5+i%55, hex(40))
			// and the settings of each client the service calls
			for j := range 6 {
				fmt.Fprintf(&b, "shop.client.%s-%d.url=http://%s-%d.shop.svc.cluster.local:8080/api/v%d\nshop.client.%s-%d.connect-timeout=%dms\nshop.client.%s-%d.read-timeout=%ds\nshop.client.%s-%d.retry.max-attempts=%d\n",
					svc, j, svc, j, 1+j%3, svc, j, 250*(1+j%4), svc, j, 5+j, svc, j, 1+j%5)
			}
		}
		v = b.String()
		total += len(v)
		obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": fmt.Sprintf("%s-config-%d", svc, i), "namespace": "shop"},
			"data": map[string]any{key: v}}
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: obj}))
	}
	return objs, total
}

// minConfigMapShare is the least share of the synthetic cluster's rate the ConfigMaps get, main gets about 0.39 of it and this judge about 0.35,
// and a config file judge that reads each word with every check, as it did at first, about 0.29
const minConfigMapShare = 0.32

// check that the redactor gets through about 16 MB of ConfigMaps of small config files within the budget SETDRIFT_CONFIGMAP_BUDGET gives, in seconds of CPU, the best of three rounds,
// and at least minConfigMapShare as fast, in MB a second, as through the same size of the synthetic cluster, so a cost only config files pay cant come back unseen
// it runs only when SETDRIFT_CONFIGMAP_BUDGET is set, the time depends on the machine
func TestSpeedConfigMaps(t *testing.T) {
	budget := os.Getenv("SETDRIFT_CONFIGMAP_BUDGET")
	// checking if a budget was given, if not the test is skipped
	if budget == "" {
		t.Skip("SETDRIFT_CONFIGMAP_BUDGET not set, run scripts/redact-gate.sh")
	}
	seconds, err := strconv.ParseFloat(budget, 64)
	if err != nil {
		t.Fatal(err)
	}
	// rate gives back how long Process takes on objs and how many MB a second that is, each Process its own run, so its cache of judged words starts empty, as on a first snapshot
	rate := func(objs []*resource.Object, total int) (time.Duration, float64) {
		start := cputime.Process()
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), objs); err != nil {
			t.Fatal(err)
		}
		took := cputime.Process() - start
		return took, float64(total) / (1 << 20) / took.Seconds()
	}
	// going through three rounds, each shape then the other, keeping the fastest of each, so a busy machine slows both alike
	var objs []*resource.Object
	var took time.Duration
	var total int
	mbs, base := 0.0, 0.0
	for round := range 3 {
		o, n := configMapCluster(16 << 20)
		d, r := rate(o, n)
		if round == 0 || d < took {
			objs, took, total = o, d, n
		}
		mbs = max(mbs, r)
		_, r = rate(syntheticCluster(16 << 20))
		base = max(base, r)
	}
	t.Logf("speed: %d ConfigMaps, %.1f MB of values in %.2fs of CPU at best (%.1f MB/s, the synthetic cluster %.1f MB/s, %.2f of it)", len(objs), float64(total)/(1<<20), took.Seconds(), mbs, base, mbs/base)
	// checking if it took longer than the budget, or was slower than minConfigMapShare of the synthetic cluster's rate
	if took.Seconds() > seconds {
		t.Errorf("took %.2fs of CPU, budget %.2fs", took.Seconds(), seconds)
	}
	if mbs < base*minConfigMapShare {
		t.Errorf("%.1f MB/s is under %.2f of the synthetic cluster's %.1f MB/s", mbs, minConfigMapShare, base)
	}
	// checking if anything was redacted, the ConfigMaps hold no secret
	for _, o := range objs {
		if len(o.Redactions) > 0 {
			t.Errorf("%s was redacted, the ConfigMaps hold no secret", o.GetName())
		}
	}
}

// speedReference is fixed work that uses no redact code, encoding each object to JSON and finding its long runs of letters and digits, the kind of reading the redactor does
// timed beside the redactor on the same core, it tells how fast that core is, so the budget holds on a slow runner and a fast one alike
var speedReference = regexp.MustCompile(`[A-Za-z0-9+/=_-]{16,}`)

// referenceWork runs speedReference over objs and gives back how many runs it found, so the work cant be optimized away
func referenceWork(t *testing.T, objs []*resource.Object) int {
	t.Helper()
	n := 0
	for _, o := range objs {
		b, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		n += len(speedReference.FindAllIndex(b, -1)) + bytes.Count(b, []byte(`"`))
	}
	return n
}

// check that the redactor gets through a synthetic cluster of about 50 MB within SETDRIFT_SPEED_BUDGET times the CPU the reference work takes on the same core
// it runs only when SETDRIFT_SPEED_BUDGET is set, scripts/redact-gate.sh runs it on one core
// one run in seconds of CPU took 3.3 to 7.7 s on CI runners for the same code, so the budget is a ratio to the reference, and each is the fastest of three rounds taken in turns, so a busy stretch slows both alike
func TestSpeedBudget(t *testing.T) {
	budget := os.Getenv("SETDRIFT_SPEED_BUDGET")
	// checking if a budget was given, if not the test is skipped
	if budget == "" {
		t.Skip("SETDRIFT_SPEED_BUDGET not set, run scripts/redact-gate.sh")
	}
	limit, err := strconv.ParseFloat(budget, 64)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := syntheticCluster(16 << 20)
	var objs []*resource.Object
	var total int
	took, base := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	for range 3 {
		o, n := syntheticCluster(50 << 20)
		runtime.GC()
		start := cputime.Process()
		// invoking Process on all of them at once, as the pipeline does, its defined in redact.go
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if d := cputime.Process() - start; d < took {
			objs, took, total = o, d, n
		}
		runtime.GC()
		start = cputime.Process()
		if referenceWork(t, ref) == 0 {
			t.Fatal("the reference work found nothing")
		}
		base = min(base, cputime.Process()-start)
	}
	ratio := took.Seconds() / base.Seconds()
	t.Logf("speed: %d objects, %.1f MB of values in %.2fs of CPU at best (%.1f MB/s), the reference work %.2fs, %.2f times it", len(objs), float64(total)/(1<<20), took.Seconds(), float64(total)/(1<<20)/took.Seconds(), base.Seconds(), ratio)
	// checking if it took longer than the budget, in times the reference work
	if ratio > limit {
		t.Errorf("took %.2f times the reference work's CPU, budget %.2f", ratio, limit)
	}
	// checking if anything was redacted, the synthetic cluster holds no secret
	for _, o := range objs {
		if len(o.Redactions) > 0 {
			t.Errorf("%s was redacted, the synthetic cluster holds no secret", o.GetName())
		}
	}
}

// check that a webhook URL whose path is dense with equals signs, dots, separators, escaped slashes or URLs, a.= or A=b. over and over, is judged in linear time
// each shape is tried on a hooks host and on a Make host, whose lower-case tokens are judged too
// judging what follows every equals sign took 11 seconds on 30 KB of a.=, a fixed budget flakes on a slow machine, so the test compares two lengths
// a path 8 times longer takes about 8 times as long in linear time and 64 times in quadratic time, so a ratio over 24 fails, between the two
func TestHookPathDense(t *testing.T) {
	redact.Heavy(t)
	const small, large, maxRatio, maxLarge = 1_250, 10_000, 24.0, 10 * time.Second
	// judge gives back judging a path of n units, timed by the CPU it takes, so a busy machine doesnt stretch it
	judge := func(host, unit string, n int) func() {
		v := host + strings.Repeat(unit, n)
		return func() {
			redact.CredentialKind(v)
			redact.FieldValue("data.url", v)
		}
	}
	// the shapes, each on a hooks host and a Make host
	var shapes [][2]string
	for _, unit := range []string{"a.=", ".j=", "aB9.=", "A=b.", "a;b=", "x&=.", "a,=", "a:b.", "x+=!", "*$@=", "=a=", "aB9=", "h://", "a\\/", "a:\\/\\/", "a.:b", "1:x.json", "1.x:y.json,", "x,hook.eu1.make.com/", ",hook.a.b.c.d.e.f.g.make.co", "aB3dE5fG7hJ9:", "aB3dE5fG7hJ9:\n", "a=hook.eu1.make.com/", "x/hook.eu1.make.com/notify ", "https:\\/\\/hooks.shop.example\\/notify ", "a=hoo\u212A.eu1.make.com/"} {
		for _, host := range []string{"https://hooks.shop.example/", "https://hook.eu1.make.com/"} {
			shapes = append(shapes, [2]string{host, unit})
		}
	}
	// going through the shapes
	for _, c := range shapes {
		host, unit := c[0], c[1]
		ratio, base, took := cputime.Growth(judge(host, unit, small), judge(host, unit, large), 5, maxRatio)
		t.Logf("%s%q: %d units %.1fms, %d units %.1fms, ratio %.1f", host, unit, small, base.Seconds()*1000, large, took.Seconds()*1000, ratio)
		// checking if it grew faster than linear or took longer than the cap
		if ratio > maxRatio {
			t.Errorf("a path of %q on %s took %.1f times as long at %d units as at %d, linear is about 8, the limit %.0f", unit, host, ratio, large, small, maxRatio)
		}
		if took > maxLarge {
			t.Errorf("a path of %d %q on %s took %.2fs, the cap is %s", large, unit, host, took.Seconds(), maxLarge)
		}
	}
}

// measures the redactor on a synthetic cluster of about 5 MB
func BenchmarkRedact(b *testing.B) {
	// running Process on a fresh copy each time, it changes objects in place
	for b.Loop() {
		b.StopTimer()
		objs, total := syntheticCluster(5 << 20)
		b.SetBytes(int64(total))
		b.StartTimer()
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), objs); err != nil {
			b.Fatal(err)
		}
	}
}

// measures the redactor on about 5 MB of ConfigMaps of small config files
func BenchmarkRedactConfigMaps(b *testing.B) {
	// running Process on a fresh copy each time, it changes objects in place
	for b.Loop() {
		b.StopTimer()
		objs, total := configMapCluster(5 << 20)
		b.SetBytes(int64(total))
		b.StartTimer()
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), objs); err != nil {
			b.Fatal(err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
