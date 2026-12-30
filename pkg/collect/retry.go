// tries again the types whose list failed, before the read gives up on them
// a type refused across the cluster is read in each namespace the credentials may list it in, as -n does
// a custom resource whose preferred version failed, like when its conversion webhook is down, is read at the version its CRD stores

package collect

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/internal/text"
)

// StorageVersionRead is the code of the finding on a custom resource type read at its CRD's storage version, as its preferred version failed
const StorageVersionRead = "LIST_STORAGE_VERSION"

// crdsGVR is how the dynamic client gets a CustomResourceDefinition, storageVersion reads one when the read didnt list them
var crdsGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// retryFailed takes the tasks and their results and lists again each type whose list failed, in place, when theres another way to read it
// a refusal across the cluster is tried per namespace, see perNamespace, any other failure of a custom resource is tried at its storage version, see storageVersion
func (c *ClusterCollector) retryFailed(ctx context.Context, res *Result, tasks []listTask, results []listResult) {
	var rules *namespaceRules
	// going through the results for the ones that failed
	for i := range results {
		err := results[i].err
		// checking if it was listed, if so theres nothing to try again
		if err == nil {
			continue
		}
		t := tasks[i]
		switch {
		// a refusal of a namespaced type across the cluster, on a read of the whole cluster, may be allowed in some namespaces
		case apierrors.IsForbidden(err) && t.info.namespaced && len(c.Namespaces) == 0 && !c.readable:
			// checking if the namespaces are known yet, if so theyre reused for every type
			if rules == nil {
				rules = &namespaceRules{names: listedNamespaces(tasks, results), allowed: map[string][]any{}, failed: map[string]bool{}}
			}
			// invoking perNamespace to list it in the namespaces that allow it, its defined below
			// the retry's error decides, so a timeout or a 5xx there is that failure, never a refusal, a Secrets one included
			if r, ok := c.perNamespace(ctx, t, rules, err); ok {
				results[i] = r
			}
		// any other failure, but a missing type, of a type outside the core group may be the preferred version alone, like a custom resource's conversion webhook thats down
		case !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) && t.info.gvr.Group != "":
			// invoking storageVersion to read it at the version its CRD stores, its defined below
			if r, v, ok := c.storageVersion(ctx, t, tasks, results); ok {
				res.warnError(StorageVersionRead, fmt.Sprintf("%s: read at %s, the version its CustomResourceDefinition stores, which needs no conversion, and the export writes it at %s, as reading it at its preferred version %s failed",
					t.info.gvr.GroupResource(), v, v, t.info.gvr.Version), err)
				t.info.gvr.Version = v
				results[i] = r
			}
		}
	}
}

// the limits on what a retry tries on a guess, in a namespace a rules review didnt answer for, so a cluster with thousands of namespaces and many refused types cant make it list each in each
const (
	// RetryStreak is how many refusals in a row, with no list allowed, stop a type being tried on a guess in more namespaces, and how many failed rules reviews in a row, with none answered, stop the reviews
	RetryStreak = 10
	// RetryBudget is how many lists on a guess the whole retry makes, across every type
	RetryBudget = 500
)

// namespaceRules holds the cluster's namespaces and, once asked, what the credentials may do in each, from a SelfSubjectRulesReview
type namespaceRules struct {
	// names are the namespaces the read listed
	names []string
	// allowed holds each namespace's resource rules, nil for one the review couldnt answer in full, asked once for all types
	allowed map[string][]any
	// failed holds each namespace whose review itself failed, a timeout, a 5xx or a refused connection, kept apart from an incomplete answer as it says nothing of the rules
	// and each one not asked, as the reviews stopped after RetryStreak failed in a row
	failed map[string]bool
	asked  bool
	// left is how many lists on a guess the retry has left, of RetryBudget
	left int
}

// retryGuard holds back the lists of one type a retry makes on a guess, paginate asks it before each namespace, see try and done
// a list in a namespace the rules review allowed is never held back, its what -n would list
type retryGuard struct {
	// rules holds the lists on a guess the whole retry has left
	rules *namespaceRules
	// guess are the namespaces of this type tried on a guess
	guess map[string]bool
	// streak is how many lists on a guess were refused in a row, since the last one allowed
	streak int
	// skipped are the namespaces held back, listed counts the namespaces listed
	skipped []string
	listed  int
}

// try tells if paginate lists the type in ns, false records ns as skipped, when its a guess and the type was refused RetryStreak times in a row or the retry has no lists left
func (g *retryGuard) try(ns string) bool {
	// checking if its a guess, if not its always listed
	if !g.guess[ns] {
		return true
	}
	// checking if the type was refused too often in a row, or the retry has no lists left, if so its held back
	if g.streak >= RetryStreak || g.rules.left <= 0 {
		g.skipped = append(g.skipped, ns)
		return false
	}
	g.rules.left--
	return true
}

// done takes a namespace paginate listed and its error, an allowed list ends a streak of refusals, a refused guess adds to it
func (g *retryGuard) done(ns string, err error) {
	switch {
	case err == nil:
		g.listed++
		g.streak = 0
	case g.guess[ns] && apierrors.IsForbidden(err):
		g.streak++
	}
}

// notTriedMessage takes a type and a retry's result, and gives back the LIST_NOT_TRIED message, naming the namespaces it wasnt tried in and the limits that held it back
func notTriedMessage(gr schema.GroupResource, r listResult) string {
	// invoking truncateList to cap the namespaces named, its defined in access.go
	return fmt.Sprintf("%s wasn't tried in %s: %s (the cluster refused it across namespaces, and the read stops trying a type namespace by namespace after %d refusals in a row, or %d tries in all, so it's not known whether they allow it)",
		gr, text.Plural(len(r.notTried), "namespace", "namespaces"), truncateList(r.notTried, 12), RetryStreak, RetryBudget)
}

// listedNamespaces takes the tasks and their results and gives back the names of the Namespaces the read listed, sorted
func listedNamespaces(tasks []listTask, results []listResult) []string {
	var names []string
	// going through the tasks for the core Namespace type
	for i, t := range tasks {
		if t.info.gvr.Group != "" || t.info.gvr.Resource != "namespaces" || results[i].err != nil {
			continue
		}
		objs := results[i].objects
		// checking if it was listed metadata-only, if so the stubs have the names
		if results[i].partial != nil {
			objs = results[i].partial.objects
		}
		// collecting each name
		for _, o := range objs {
			names = append(names, o.GetName())
		}
	}
	slices.Sort(names)
	return names
}

// perNamespace takes a namespaced type the cluster refused to list across namespaces and lists it in each namespace a rules review allows it in
// a namespace the review couldnt answer for is tried as well, the list then says, and the namespaces left are recorded as denied, so the type shows as unread there
// core Secrets are tried where a review answered in full and allows them, or where the review itself failed, as a failed review says nothing of the rules, so the list there says
// where the review answered incomplete theyre not tried, a view-only role like EKS's AmazonEKSViewPolicy refuses them everywhere and its webhook authorizer answers every review incomplete, so trying would only add a refusal per namespace to the audit log
// those namespaces are in denied and unknown both, so the finding says the cluster couldnt say, not that it refused
// ok is false when no namespace allows it and none is unknown, the type then stays refused, err is the list's refusal across the cluster
// when the lists fail, the result holds their error, a refusal in every namespace tried or the first other error, so a timeout is never read as a refusal
func (c *ClusterCollector) perNamespace(ctx context.Context, t listTask, rules *namespaceRules, err error) (listResult, bool) {
	// checking if the namespaces havent been asked about, if so invoking ask to ask about each once, its defined below
	if !rules.asked {
		c.ask(ctx, rules)
	}
	gr := t.info.gvr.GroupResource()
	var try, guess, denied, unknown []string
	// going through each namespace, trying the ones that allow listing the type, or that the review couldnt answer for
	for _, ns := range rules.names {
		rs, answered := rules.allowed[ns]
		// checking what the review said, invoking allowsList to read the rules, its defined below, and coreSecrets, its defined in cluster.go, as Secrets need the review's answer or its failure
		switch {
		case answered && allowsList(rs, gr):
			try = append(try, ns)
		case !answered && (rules.failed[ns] || !coreSecrets(t.info.gvr)):
			// a guess, as the review didnt say, its guard holds it back past the limits
			try = append(try, ns)
			guess = append(guess, ns)
		case answered:
			denied = append(denied, ns)
		default:
			// Secrets where the review answered incomplete, so its not known if they may be listed
			unknown = append(unknown, ns)
			denied = append(denied, ns)
		}
	}
	// checking if no namespace allows it, if so it stays failed, with the namespaces the cluster couldnt answer for when there are some
	if len(try) == 0 {
		if len(unknown) == 0 {
			return listResult{}, false
		}
		return listResult{err: err, denied: denied, unknown: unknown}, true
	}
	// listing it in those namespaces alone, the way -n reads them, readable so no list across is tried, with a guard on the guesses
	scoped := *c
	scoped.Namespaces = try
	scoped.readable = true
	g := &retryGuard{rules: rules, guess: map[string]bool{}}
	for _, ns := range guess {
		g.guess[ns] = true
	}
	scoped.guard = g
	// invoking listOne to list it, its defined in cluster.go
	r := scoped.listOne(ctx, t)
	// the namespaces the guard held back, once each, a list made again without a selector asks it twice
	slices.Sort(g.skipped)
	notTried := slices.Compact(g.skipped)
	tried := slices.DeleteFunc(slices.Clone(try), func(ns string) bool { return slices.Contains(notTried, ns) })
	// checking if it failed, if so its that error, a refusal in every namespace tried or the first other error, the way paginate gives it back
	if r.err != nil {
		// checking if it was refused in every namespace tried, if so the unknown and untried ones go with it, for the finding's wording
		if apierrors.IsForbidden(r.err) {
			return listResult{err: r.err, denied: slices.Concat(tried, denied), unknown: unknown, notTried: notTried}, true
		}
		return listResult{err: r.err}, true
	}
	// checking if the guard held back every namespace, if so it wasnt listed anywhere, and stays failed with the refusal across the cluster
	if g.listed == 0 {
		return listResult{err: err, denied: denied, unknown: unknown, notTried: notTried}, true
	}
	r.denied = append(r.denied, denied...)
	slices.Sort(r.denied)
	r.unknown = unknown
	r.notTried = notTried
	return r, true
}

// ask sends a SelfSubjectRulesReview for each namespace, up to 8 at once, and keeps the rules of each one the review answered in full
// the review is never refused, so it leaves no refusal in the audit log, and its one request per namespace for every type
// an incomplete answer, as a webhook authorizer like EKS's gives, leaves the namespace unanswered, perNamespace then tries it for any type but core Secrets
// a review that failed, a timeout, a 5xx or a refused connection, is recorded in failed, perNamespace then tries it for every type, core Secrets too, as the failure says nothing of the rules
// once RetryStreak reviews failed in a row with none answered, the rest arent sent and count as failed, so a review that fails everywhere costs RetryStreak requests and a few in flight, not one per namespace
func (c *ClusterCollector) ask(ctx context.Context, rules *namespaceRules) {
	rules.asked = true
	rules.left = RetryBudget
	got := make([][]any, len(rules.names))
	ok := make([]bool, len(rules.names))
	failed := make([]bool, len(rules.names))
	// failing counts the reviews failed in a row, answered tells if any was, under mu
	var mu sync.Mutex
	failing, answered := 0, false
	var g errgroup.Group
	g.SetLimit(8)
	// asking about each namespace in its own goroutine, each writes only its own slot
	for i, ns := range rules.names {
		g.Go(func() error {
			mu.Lock()
			stop := !answered && failing >= RetryStreak
			mu.Unlock()
			// checking if the reviews failed too often in a row with none answered, if so this one isnt sent and counts as failed
			if stop {
				failed[i] = true
				return nil
			}
			review := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "authorization.k8s.io/v1",
				"kind":       "SelfSubjectRulesReview",
				"spec":       map[string]any{"namespace": ns},
			}}
			out, err := c.Dynamic.Resource(rulesReviewGVR).Create(ctx, review, metav1.CreateOptions{})
			mu.Lock()
			// counting it, a failure adds to the ones in a row, an answer ends them
			if err != nil {
				failing++
			} else {
				failing, answered = 0, true
			}
			mu.Unlock()
			// checking if the review failed, if so the namespace is unanswered and recorded as failed, so it gets tried
			if err != nil {
				failed[i] = true
				return nil
			}
			// checking if the authorizer said its answer is incomplete, like a webhook authorizer does, if so the namespace gets tried
			if incomplete, _, _ := unstructured.NestedBool(out.Object, "status", "incomplete"); incomplete {
				return nil
			}
			got[i], _, _ = unstructured.NestedSlice(out.Object, "status", "resourceRules")
			ok[i] = true
			return nil
		})
	}
	_ = g.Wait() // the goroutines return no errors
	// keeping the answered ones, and the failed ones
	for i, ns := range rules.names {
		if ok[i] {
			rules.allowed[ns] = got[i]
		}
		if failed[i] {
			rules.failed[ns] = true
		}
	}
}

// allowsList takes a rules review's resource rules and tells if one allows listing gr, any object of it, not some named ones
func allowsList(rules []any, gr schema.GroupResource) bool {
	// going through each rule
	for _, r := range rules {
		m, _ := r.(map[string]any)
		verbs, _, _ := unstructured.NestedStringSlice(m, "verbs")
		groups, _, _ := unstructured.NestedStringSlice(m, "apiGroups")
		resources, _, _ := unstructured.NestedStringSlice(m, "resources")
		names, _, _ := unstructured.NestedStringSlice(m, "resourceNames")
		// checking if the rule allows list on the group and resource, for every name
		if len(names) == 0 && anyOf(verbs, "list") && anyOf(groups, gr.Group) && anyOf(resources, gr.Resource) {
			return true
		}
	}
	return false
}

// anyOf tells if list holds want or the * that means every value
func anyOf(list []string, want string) bool {
	return slices.Contains(list, want) || slices.Contains(list, "*")
}

// storageVersion takes a custom resource type whose list failed and lists it at the version its CRD stores, when thats another served version
// the CRD comes from the read when it listed CRDs in full, otherwise its fetched, credentials that cant get it leave the type failed
// it gives back the list and the version, ok false when theres no other version or it failed there too
func (c *ClusterCollector) storageVersion(ctx context.Context, t listTask, tasks []listTask, results []listResult) (listResult, string, bool) {
	gvr := t.info.gvr
	name := gvr.Resource + "." + gvr.Group
	var crd *unstructured.Unstructured
	// going through the tasks for the CRDs listed in full, the CRD may be among them
	for i, task := range tasks {
		if task.info.gvr.GroupResource() != crdsGVR.GroupResource() || results[i].err != nil {
			continue
		}
		// checking each CRD listed for this one
		for _, o := range results[i].objects {
			if o.GetName() == name {
				crd = o.Unstructured
			}
		}
	}
	// checking if it wasnt among them, if so its fetched
	if crd == nil {
		u, err := c.Dynamic.Resource(crdsGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return listResult{}, "", false
		}
		crd = u
	}
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	stored := ""
	// going through the CRD's versions for the one it stores, which must also be served
	for _, v := range versions {
		m, _ := v.(map[string]any)
		storage, _, _ := unstructured.NestedBool(m, "storage")
		served, _, _ := unstructured.NestedBool(m, "served")
		if n, _, _ := unstructured.NestedString(m, "name"); storage && served {
			stored = n
		}
	}
	// checking if theres no such version, or its the one that failed, if so theres nothing else to try
	if stored == "" || stored == gvr.Version {
		return listResult{}, "", false
	}
	// listing at that version, on a copy of the type, the list sets the version on each object
	info := *t.info
	info.gvr.Version = stored
	// invoking listOne to list it, its defined in cluster.go
	r := c.listOne(ctx, listTask{info: &info, metadataOnly: t.metadataOnly})
	if r.err != nil {
		return listResult{}, "", false
	}
	return r, stored, true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
