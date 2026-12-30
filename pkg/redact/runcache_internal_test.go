// checks the cache of judged words and pieces is one run's: dropped when the run ends, never over its cap, even with goroutines racing for the last slot,
// never changing a verdict whatever was judged before it in the run, and small enough for the agent's memory request
// every token is made when the test runs, so no secret scanner flags this file

package redact

import (
	"context"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// runCM redacts a ConfigMap of one key and gives back what came of it, the paths redacted and whether the value changed, never the value
func runCM(t testing.TB, key, value string) string {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "api", "namespace": "shop"},
		"data": map[string]any{key: value}}}
	o := resource.New(u)
	if _, _, err := (SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range o.Redactions {
		paths = append(paths, r.Path)
	}
	got, _ := o.Object["data"].(map[string]any)[key].(string)
	return fmt.Sprintf("%v changed=%v len=%d", paths, got != value, len(got))
}

// check that the cache lives while a run is going, runs at once share it, and its dropped when the last ends, so the agent holds none between snapshots
func TestRunCacheDropped(t *testing.T) {
	if cache.Load() != nil {
		t.Fatal("a cache is held with no run going")
	}
	end := BeginRun()
	c := cache.Load()
	if c == nil {
		t.Fatal("no cache in a run")
	}
	keepPlainWord("orders")
	inner := BeginRun()
	if cache.Load() != c || !plainWord("orders") {
		t.Error("a run started inside another doesnt share its cache")
	}
	inner()
	inner()
	if cache.Load() != c {
		t.Error("ending an inner run twice dropped the outer run's cache")
	}
	end()
	if cache.Load() != nil || plainWord("orders") {
		t.Error("the cache is kept after the last run ended")
	}
	// redaction outside a run keeps nothing
	keepPlainWord("orders")
	keepFillerPiece("orders")
	if plainWord("orders") || fillerPiece("orders") {
		t.Error("a word is kept with no run going")
	}
	runCM(t, "config", "orders: shipped")
	if cache.Load() != nil {
		t.Error("Process left its cache behind")
	}
}

// check that goroutines racing to add words never take the set past maxPlainWords, and words past maxPlainWord are never kept
func TestRunCacheBounded(t *testing.T) {
	var s judgedSet
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range maxPlainWords {
				s.add(fmt.Sprintf("g%02d-%06d", g, i))
			}
		})
	}
	wg.Wait()
	n := 0
	s.m.Range(func(any, any) bool { n++; return true })
	if n != maxPlainWords || s.n.Load() != maxPlainWords {
		t.Errorf("the set holds %d words and counts %d, its cap is %d", n, s.n.Load(), maxPlainWords)
	}
	var long judgedSet
	long.add(strings.Repeat("w", maxPlainWord+1))
	if long.n.Load() != 0 {
		t.Error("a word past maxPlainWord is kept")
	}
	// adding a word already there takes no slot
	var again judgedSet
	for range 3 {
		again.add("orders")
	}
	if again.n.Load() != 1 {
		t.Errorf("one word counts %d", again.n.Load())
	}
}

// maxRunCacheMiB is the most a full cache may hold, a fraction of the agent's 32Mi memory request
const maxRunCacheMiB = 8

// check that a run's cache full of the longest words it keeps holds under maxRunCacheMiB, and none of it once the run ends
func TestRunCacheMemory(t *testing.T) {
	runtime.GC()
	var before, full, after runtime.MemStats
	runtime.ReadMemStats(&before)
	end := BeginRun()
	for i := range maxPlainWords + 10 {
		keepPlainWord(fmt.Sprintf("%08d", i) + strings.Repeat("w", maxPlainWord-8))
		keepFillerPiece(fmt.Sprintf("P%07d", i) + strings.Repeat("x", maxPlainWord-8))
	}
	runtime.GC()
	runtime.ReadMemStats(&full)
	end()
	runtime.GC()
	runtime.ReadMemStats(&after)
	held := float64(int64(full.HeapAlloc)-int64(before.HeapAlloc)) / (1 << 20)
	left := float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / (1 << 20)
	t.Logf("a full cache holds %.1f MiB, %.1f MiB after the run", held, left)
	if held > maxRunCacheMiB {
		t.Errorf("a full cache holds %.1f MiB, over %d", held, maxRunCacheMiB)
	}
	if left > 1 {
		t.Errorf("%.1f MiB is held after the run ended", left)
	}
}

// cacheValues are config files that share words, some holding a token, made with tokens from r
func cacheValues(r *rand.Rand) [][2]string {
	tok := func() string { return randomToken(r, 28) }
	a, b, c := tok(), tok(), tok()
	pw := base64.StdEncoding.EncodeToString([]byte(randomToken(r, 14)))
	return [][2]string{
		{"a: " + a + "\nb: shop\nc: d", "a: " + a + "\nb: shop\nc: d"},
		{"x = abcd\ny = " + b[:16] + "\nz = " + b[16:], "y = " + b[:16] + "\nz = " + b[16:] + "\nw = 1"},
		{"token " + c + " here\nok", "the token is " + c + "\nfine"},
		{"--password=" + pw + "\nk: v", "args: --password=" + pw + " --x\nk: v"},
		{"key: " + strings.ToUpper(a[:8]) + " " + a[8:12] + " " + a[12:20] + " " + a[20:] + "\nn: 1", "key: " + strings.ToUpper(a[:8]) + " " + a[8:12] + " " + a[12:20] + " " + a[20:] + "\nn: 2"},
	}
}

// FuzzCacheOrder checks that what a run judged before never changes its verdict on a value: b judged cold, and after a in the same run, twice
func FuzzCacheOrder(f *testing.F) {
	for _, s := range cacheValues(rand.New(rand.NewPCG(3, 4))) {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		cold := runCM(t, "config", b)
		end := BeginRun()
		runCM(t, "config", a)
		runCM(t, "note", a)
		warm, again := runCM(t, "config", b), runCM(t, "config", b)
		end()
		if cold != warm || cold != again {
			t.Fatalf("the verdict on b depends on what was judged before it: cold %s, after a %s, then %s", cold, warm, again)
		}
	})
}

// check that values judged at once by goroutines sharing one run's cache, under -race, each get the verdict a cold run of each alone gives
func TestCacheConcurrent(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	var vals []string
	for _, s := range cacheValues(r) {
		vals = append(vals, s[0], s[1])
	}
	svcs := []string{"orders", "cart", "payments", "shipping"}
	for i := range 160 {
		svc := svcs[i%4]
		var b strings.Builder
		fmt.Fprintf(&b, "[server]\nroot_url = https://%s-%d.shop.acme.example.com\nhost = %s-db-%d.shop.svc.cluster.local:5432\nfeature = publicDashboards,%sV%d\n", svc, i, svc, i%7, svc, i%9)
		fmt.Fprintf(&b, "spring.kafka.consumer.group-id=%s-consumers\nshop.client.%s-%d.url=http://%s-%d.shop.svc.cluster.local:8080/api/v%d\n", svc, svc, i, svc, i, 1+i%3)
		if i%5 == 0 {
			fmt.Fprintf(&b, "note = %s\n", randomToken(r, 28))
		}
		if i%7 == 0 {
			fmt.Fprintf(&b, "extra = the value %s here\n", randomToken(r, 26))
		}
		vals = append(vals, b.String())
	}
	want := make([]string, len(vals))
	redacted := 0
	for i, v := range vals {
		if want[i] = runCM(t, "settings.ini", v); !strings.HasPrefix(want[i], "[]") {
			redacted++
		}
	}
	if redacted == 0 {
		t.Fatal("no value was redacted, the check checks nothing")
	}
	end := BeginRun()
	defer end()
	var wg sync.WaitGroup
	errs := make(chan string, len(vals)*8)
	for g := range 8 {
		wg.Go(func() {
			for k := range vals {
				i := (k*7 + g*13) % len(vals)
				if got := runCM(t, "settings.ini", vals[i]); got != want[i] {
					errs <- fmt.Sprintf("value %d: %s in the shared run, %s alone", i, got, want[i])
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
