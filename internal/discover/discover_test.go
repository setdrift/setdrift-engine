// tests discovery against a fake API server, in both its aggregated and legacy forms, and compares the results with client-go's

package discover

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

// fakeVersion is one version of a fake group, with its resources, the groups below list their versions preferred first
type fakeVersion struct {
	// the version, like v1
	version string
	// the resources served at this version, subresources named resource/subresource
	resources []metav1.APIResource
	// set for an aggregated API server thats unavailable
	down bool
}

// fakeGroup is one API group of the fake cluster, with its versions preferred first
type fakeGroup struct {
	// the group's name, "" for the core group
	name string
	// the group's versions, preferred first
	versions []fakeVersion
}

// res builds one API resource for the fake cluster, its singular name the lowercased kind
func res(name, kind string, namespaced bool, verbs ...string) metav1.APIResource {
	return metav1.APIResource{Name: name, SingularName: strings.ToLower(kind), Kind: kind, Namespaced: namespaced, Verbs: verbs}
}

// cluster is the fake cluster's APIs, with a group missing a resource in its preferred version and a group thats down
var cluster = []fakeGroup{
	{"", []fakeVersion{{version: "v1", resources: []metav1.APIResource{
		res("pods", "Pod", true, "get", "list"), {Name: "pods/log", Kind: "Pod", Namespaced: true, Verbs: []string{"get"}},
		res("namespaces", "Namespace", false, "get", "list"), res("bindings", "Binding", true, "create")}}}},
	{"apps", []fakeVersion{{version: "v1", resources: []metav1.APIResource{res("deployments", "Deployment", true, "get", "list")}}}},
	// a group whose preferred version lacks a resource an older version serves
	{"example.com", []fakeVersion{
		{version: "v2", resources: []metav1.APIResource{res("widgets", "Widget", true, "get", "list")}},
		{version: "v1", resources: []metav1.APIResource{res("widgets", "Widget", true, "get", "list"), res("gadgets", "Gadget", false, "get", "list")}},
	}},
	{"metrics.k8s.io", []fakeVersion{{version: "v1beta1", down: true, resources: []metav1.APIResource{res("pods", "PodMetrics", true, "get", "list")}}}},
}

// server serves the given groups with aggregated discovery or the legacy documents, and gives back a rest config pointing at it
func server(t *testing.T, aggregated bool, groups []fakeGroup) *rest.Config {
	t.Helper()
	// joins a group and version the way the API paths name them
	gv := func(g, v string) string { return schema.GroupVersion{Group: g, Version: v}.String() }
	// writes v as JSON with the given Content-Type
	write := func(w http.ResponseWriter, contentType string, v any) {
		w.Header().Set("Content-Type", contentType)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	// serving a fixed version at /version
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		write(w, "application/json", map[string]string{"gitVersion": "v1.37.0", "major": "1", "minor": "37"})
	})
	const v2 = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
	// serving /api, the core group
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		// checking if the server is aggregated and the client asked for it, if so it gets the aggregated document
		if aggregated && strings.Contains(r.Header.Get("Accept"), "as=APIGroupDiscoveryList") {
			write(w, v2, aggregatedDoc(groups, true))
			return
		}
		write(w, "application/json", metav1.APIVersions{Versions: []string{"v1"}})
	})
	// serving /apis, the named groups
	mux.HandleFunc("/apis", func(w http.ResponseWriter, r *http.Request) {
		// checking if the server is aggregated and the client asked for it, if so it gets the aggregated document
		if aggregated && strings.Contains(r.Header.Get("Accept"), "as=APIGroupDiscoveryList") {
			write(w, v2, aggregatedDoc(groups, false))
			return
		}
		// building the legacy group list, the core group left out since /api serves it
		l := metav1.APIGroupList{}
		for _, g := range groups {
			if g.name == "" {
				continue
			}
			ag := metav1.APIGroup{Name: g.name}
			for _, v := range g.versions {
				ag.Versions = append(ag.Versions, metav1.GroupVersionForDiscovery{GroupVersion: gv(g.name, v.version), Version: v.version})
			}
			ag.PreferredVersion = ag.Versions[0]
			l.Groups = append(l.Groups, ag)
		}
		write(w, "application/json", l)
	})
	// serving each group version's resources at its own path, the legacy way
	for _, g := range groups {
		for _, v := range g.versions {
			path := "/apis/" + gv(g.name, v.version)
			// checking if this is the core group, if so its path is under /api
			if g.name == "" {
				path = "/api/" + v.version
			}
			mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
				// checking if the version is down, if so it answers 503 like an unavailable aggregated API server
				if v.down {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"service unavailable","reason":"ServiceUnavailable","code":503}`))
					return
				}
				write(w, "application/json", metav1.APIResourceList{GroupVersion: gv(g.name, v.version), APIResources: v.resources})
			})
		}
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return &rest.Config{Host: s.URL}
}

// aggregatedDoc builds the aggregated discovery document of /api, the core group, or of /apis
func aggregatedDoc(groups []fakeGroup, core bool) map[string]any {
	var items []any
	for _, g := range groups {
		// checking if the group belongs to the other document, if so its skipped
		if (g.name == "") != core {
			continue
		}
		var versions []any
		for _, v := range g.versions {
			var rs []any
			for _, r := range v.resources {
				// checking if this is a subresource, if so its listed under its resource below
				if strings.Contains(r.Name, "/") {
					continue
				}
				scope := "Cluster"
				if r.Namespaced {
					scope = "Namespaced"
				}
				// collecting the resource's subresources
				var subs []any
				for _, s := range v.resources {
					if base, sub, ok := strings.Cut(s.Name, "/"); ok && base == r.Name {
						subs = append(subs, map[string]any{"subresource": sub, "verbs": s.Verbs,
							"responseKind": map[string]string{"group": g.name, "version": v.version, "kind": s.Kind}})
					}
				}
				rs = append(rs, map[string]any{"resource": r.Name, "singularResource": r.SingularName, "scope": scope, "verbs": r.Verbs,
					"responseKind": map[string]string{"group": g.name, "version": v.version, "kind": r.Kind}, "subresources": subs})
			}
			fresh := "Current"
			// checking if the version is down, if so its marked stale with no resources
			if v.down {
				fresh, rs = "Stale", nil
			}
			versions = append(versions, map[string]any{"version": v.version, "resources": rs, "freshness": fresh})
		}
		items = append(items, map[string]any{"metadata": map[string]string{"name": g.name}, "versions": versions})
	}
	return map[string]any{"kind": "APIGroupDiscoveryList", "apiVersion": "apidiscovery.k8s.io/v2", "items": items}
}

// flat lists each resource as its group version, name, kind, scope and verbs, sorted, so two results can be compared
func flat(lists []*metav1.APIResourceList) []string {
	var out []string
	for _, l := range lists {
		for _, r := range l.APIResources {
			out = append(out, strings.Join([]string{l.GroupVersion, r.Name, r.Kind, map[bool]string{true: "ns", false: "cluster"}[r.Namespaced], strings.Join(r.Verbs, ",")}, " "))
		}
	}
	slices.Sort(out)
	return out
}

// check that PreferredResources gives what client-go's ServerPreferredResources gives, from aggregated and legacy discovery, with a group version thats down
func TestPreferredResourcesMatchesClientGo(t *testing.T) {
	for _, aggregated := range []bool{true, false} {
		cfg := server(t, aggregated, cluster)
		// reading the resources with client-go first, as the expected result
		dc, err := discovery.NewDiscoveryClientForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		want, wantErr := discovery.ServerPreferredResources(dc)
		if !discovery.IsGroupDiscoveryFailedError(wantErr) {
			t.Fatalf("client-go (aggregated %v): %v, want a group discovery failure", aggregated, wantErr)
		}
		c, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// invoking PreferredResources, its defined in preferred.go
		got, err := PreferredResources(context.Background(), c)
		// checking if the error isnt partial or doesnt name the group version thats down
		if !IsPartial(err) || !strings.Contains(err.Error(), "metrics.k8s.io/v1beta1") {
			t.Errorf("aggregated %v: error %v, want a partial one naming metrics.k8s.io/v1beta1", aggregated, err)
		}
		// checking if client-go found too few resources for the test to mean anything, or the results differ
		if g, w := flat(got), flat(want); len(w) < 6 || !slices.Equal(g, w) {
			t.Errorf("aggregated %v:\n got %q\nwant %q", aggregated, g, w)
		}
	}
}

// check that the server version and the groups with their preferred versions are read, from aggregated and legacy discovery
func TestServerVersionAndGroups(t *testing.T) {
	for _, aggregated := range []bool{true, false} {
		c, err := New(server(t, aggregated, cluster))
		if err != nil {
			t.Fatal(err)
		}
		v, err := c.ServerVersionWithContext(context.Background())
		if err != nil || v.GitVersion != "v1.37.0" {
			t.Errorf("version %v, %v", v, err)
		}
		gl, err := c.ServerGroupsWithContext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// naming each group with its preferred version, like apps@v1
		var names []string
		for _, g := range gl.Groups {
			names = append(names, g.Name+"@"+g.PreferredVersion.Version)
		}
		if want := []string{"@v1", "apps@v1", "example.com@v2", "metrics.k8s.io@v1beta1"}; !slices.Equal(names, want) {
			t.Errorf("aggregated %v: groups %v, want %v", aggregated, names, want)
		}
	}
}

// check that Invalidate makes the client read the groups again, so a group added after the first read is found
func TestInvalidate(t *testing.T) {
	var mu sync.Mutex
	groups := cluster[:2]
	const v2 = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
	mux := http.NewServeMux()
	// serving the aggregated documents of whatever groups there are now
	for path, core := range map[string]bool{"/api": true, "/apis": false} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			doc := aggregatedDoc(groups, core)
			mu.Unlock()
			w.Header().Set("Content-Type", v2)
			_ = json.NewEncoder(w).Encode(doc)
		})
	}
	s := httptest.NewServer(mux)
	defer s.Close()
	c, err := New(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	// has tells if the resources read now include widgets, which the third group adds
	has := func() bool {
		lists, err := PreferredResources(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(flat(lists), func(r string) bool { return strings.Contains(r, "widgets") })
	}
	if has() {
		t.Fatal("widgets found before their group was added")
	}
	mu.Lock()
	groups = cluster[:3]
	mu.Unlock()
	if has() {
		t.Fatal("the cached groups were not kept")
	}
	c.Invalidate()
	if !has() {
		t.Fatal("a group added after the first read was not found after Invalidate")
	}
}

// check that Invalidate makes the client read the server version again, so a control plane upgraded after the first read is seen
func TestInvalidateServerVersion(t *testing.T) {
	var mu sync.Mutex
	minor := "30"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"major": "1", "minor": minor})
	}))
	defer s.Close()
	c, err := New(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	// read gives back the minor version the client reads now
	read := func() string {
		v, err := c.ServerVersionWithContext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return v.Minor
	}
	if got := read(); got != "30" {
		t.Fatalf("minor = %s, want 30", got)
	}
	mu.Lock()
	minor = "31"
	mu.Unlock()
	if got := read(); got != "30" {
		t.Fatalf("minor = %s, want the kept 30", got)
	}
	c.Invalidate()
	if got := read(); got != "31" {
		t.Errorf("minor = %s after Invalidate, want 31", got)
	}
}

// check that the mapper maps kinds in every served version, defaulting to the preferred one, as client-go's discovery rest mapper does
func TestRESTMapper(t *testing.T) {
	for _, aggregated := range []bool{true, false} {
		c, err := New(server(t, aggregated, cluster))
		if err != nil {
			t.Fatal(err)
		}
		m, err := RESTMapper(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		// each case is a kind, the version asked for or "" for the preferred one, and the resource and scope it should map to
		for _, tc := range []struct {
			gk       schema.GroupKind
			version  string
			resource string
			scope    meta.RESTScopeName
		}{
			{schema.GroupKind{Kind: "Pod"}, "v1", "v1/pods", meta.RESTScopeNameNamespace},
			{schema.GroupKind{Kind: "Namespace"}, "", "v1/namespaces", meta.RESTScopeNameRoot},
			{schema.GroupKind{Group: "apps", Kind: "Deployment"}, "v1", "apps/v1/deployments", meta.RESTScopeNameNamespace},
			{schema.GroupKind{Group: "example.com", Kind: "Widget"}, "", "example.com/v2/widgets", meta.RESTScopeNameNamespace},
			{schema.GroupKind{Group: "example.com", Kind: "Widget"}, "v1", "example.com/v1/widgets", meta.RESTScopeNameNamespace},
			{schema.GroupKind{Group: "example.com", Kind: "Gadget"}, "", "example.com/v1/gadgets", meta.RESTScopeNameRoot},
		} {
			var versions []string
			if tc.version != "" {
				versions = []string{tc.version}
			}
			mp, err := m.RESTMapping(tc.gk, versions...)
			if err != nil {
				t.Errorf("aggregated %v: %v %s: %v", aggregated, tc.gk, tc.version, err)
				continue
			}
			if got := mp.Resource.GroupVersion().String() + "/" + mp.Resource.Resource; got != tc.resource || mp.Scope.Name() != tc.scope {
				t.Errorf("aggregated %v: %v %s maps to %s (%s), want %s (%s)", aggregated, tc.gk, tc.version, got, mp.Scope.Name(), tc.resource, tc.scope)
			}
		}
		// checking that a version the server doesnt serve gives a no match error
		if _, err := m.RESTMapping(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "v1beta9"); !meta.IsNoMatchError(err) {
			t.Errorf("an unserved version: %v, want no match", err)
		}
	}
}

// check that an API server's 401 arrives as a typed error, which the cli explains
func TestErrorsAreTyped(t *testing.T) {
	// serving a 401 to every request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
	}))
	defer s.Close()
	c, err := New(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ServerVersionWithContext(context.Background())
	// checking if the error carries the 401 as a status
	var status interface{ Status() metav1.Status }
	if !errors.As(err, &status) || status.Status().Code != http.StatusUnauthorized {
		t.Errorf("error %T %v, want a 401 status error", err, err)
	}
}

// check that a server listing no API groups at all gets a readable error, not a broken one
func TestRESTMapperNoGroups(t *testing.T) {
	c, err := New(server(t, true, nil))
	if err != nil {
		t.Fatal(err)
	}
	_, err = RESTMapper(context.Background(), c)
	if err == nil || err.Error() != "discovering API resources: the API server lists no API groups" {
		t.Errorf("error %v", err)
	}
}

// check that the API server's time is read from its responses' Date header, not this machine's clock
func TestServerTime(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", "Fri, 25 Dec 2026 14:00:00 GMT")
		_ = json.NewEncoder(w).Encode(map[string]string{"gitVersion": "v1.36.0"})
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	c, err := New(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.ServerTime(); ok {
		t.Error("server time known before any response")
	}
	if _, err := c.ServerVersionWithContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.ServerTime(); !ok || !got.Equal(time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("server time %v %v, want the Date header's 2026-12-25 14:00 UTC", got, ok)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
