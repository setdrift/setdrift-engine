// the speed budget, the redactor on a synthetic cluster of about 50 MB, ConfigMaps of config files and dashboards, and Deployments with env and args
// the agent has 10 seconds for it at 500m CPU, so on one full core it gets 5, scripts/redact-gate.sh runs it with GOMAXPROCS=1

package redact_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/testguard"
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

// check that the redactor gets through a synthetic cluster of about 50 MB within the budget SETDRIFT_SPEED_BUDGET gives, in seconds
// it runs only when SETDRIFT_SPEED_BUDGET is set, the time depends on the machine
// a try counts the CPU time the process used, which other work on a busy machine doesnt add to, and wall-clock time only where theres no CPU time to go by, invoking testguard.CPU, its defined in internal/testguard
// run on one core, as the gate runs it, the CPU time is the time one core takes, so the budget means what it did
// the redactor gets three tries, each on a fresh copy of the cluster, and the fastest counts, one try within the budget shows the redactor can do it, a slower redactor misses it on every try
func TestSpeedBudget(t *testing.T) {
	budget := os.Getenv("SETDRIFT_SPEED_BUDGET")
	// checking if a budget was given, if not the test is skipped
	if budget == "" {
		t.Skip("SETDRIFT_SPEED_BUDGET not set, run scripts/redact-gate.sh")
	}
	seconds, err := strconv.ParseFloat(budget, 64)
	if err != nil {
		t.Fatal(err)
	}
	best := time.Duration(math.MaxInt64)
	for try := range 3 {
		objs, total := syntheticCluster(50 << 20)
		runtime.GC()
		start, cpu := time.Now(), testguard.CPU()
		// invoking Process on all of them at once, as the pipeline does, its defined in redact.go
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), objs); err != nil {
			t.Fatal(err)
		}
		wall, took := time.Since(start), testguard.CPU()-cpu
		// checking if theres CPU time to go by, if not its wall-clock time
		if took <= 0 {
			took = wall
		}
		best = min(best, took)
		t.Logf("speed, try %d: %d objects, %.1f MB of values in %.2fs of CPU, %.2fs of wall-clock time (%.1f MB/s)", try+1, len(objs), float64(total)/(1<<20), took.Seconds(), wall.Seconds(), float64(total)/(1<<20)/took.Seconds())
		// checking if anything was redacted, the synthetic cluster holds no secret
		for _, o := range objs {
			if len(o.Redactions) > 0 {
				t.Errorf("%s was redacted, the synthetic cluster holds no secret", o.GetName())
			}
		}
		// checking if this try was within the budget, if so theres no need for another
		if took.Seconds() <= seconds {
			break
		}
	}
	// checking if the fastest try took longer than the budget
	if best.Seconds() > seconds {
		t.Errorf("the fastest of three tries took %.2fs, budget %.2fs", best.Seconds(), seconds)
	}
}

// check that a webhook URL whose path is dense with equals signs, dots, separators, escaped slashes or URLs, a.= or A=b. over and over, is judged in linear time
// each shape is tried on a hooks host and on a Make host, whose lower-case tokens are judged too
// judging what follows every equals sign took 11 seconds on 30 KB of a.=, a fixed budget flakes on a slow machine, so the test compares two lengths
// a path 8 times longer takes about 8 times as long in linear time and 64 times in quadratic time, so a ratio over 24 fails, between the two
func TestHookPathDense(t *testing.T) {
	const small, large, maxRatio, maxLarge = 1_250, 10_000, 24.0, 10 * time.Second
	// judge times judging a path of n units, the fastest of runs, the fastest is the least disturbed by the machine
	judge := func(host, unit string, n, runs int) time.Duration {
		v := host + strings.Repeat(unit, n)
		best := time.Duration(math.MaxInt64)
		// going through the runs
		for range runs {
			runtime.GC()
			start := time.Now()
			redact.CredentialKind(v)
			redact.FieldValue("data.url", v)
			best = min(best, time.Since(start))
		}
		return best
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
		base := max(judge(host, unit, small, 5), time.Microsecond)
		var took time.Duration
		var ratio float64
		// timing the long path up to 3 times, stopping once its fast enough, a slower run only adds noise
		for range 3 {
			took = judge(host, unit, large, 1)
			ratio = float64(took) / float64(base)
			// checking if it took longer than the cap, if so a second run would take as long
			if took > maxLarge || ratio <= maxRatio {
				break
			}
		}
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
