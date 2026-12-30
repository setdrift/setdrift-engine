// verify's old to new for the network ranges: the source's, as the translation recorded them, against what this cluster has,
// read from the API's own Service address and the nodes' pod ranges, so the addresses the translation's README lists can be changed

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/translate"
)

var (
	servicesGVR = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	nodesGVR    = schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
)

// rangesCheck is the source's ranges against this cluster's, for people, it never fails a run
type rangesCheck struct {
	// Choice is the translation's, keep or assign
	Choice string `json:"choice"`
	// Services and Pods say what changed for each, Unread what couldn't be read here
	Services string   `json:"services,omitempty"`
	Pods     string   `json:"pods,omitempty"`
	Unread   []string `json:"unread,omitempty"`
}

// readRanges takes the translation's directory and gives back the ranges its translation.yaml recorded, nil when theres none
// a directory with no translation.yaml isnt a translation, so it has none, a file that cant be read or isnt YAML is an error
func readRanges(dir string) (*translate.StampRanges, error) {
	path := filepath.Join(dir, translate.StampFile)
	b, err := os.ReadFile(path) //#nosec G304 -- inside the export directory the user named
	// checking if theres no translation.yaml, if so theres nothing recorded
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st translate.Stamp
	// invoking redact.ParseError so yaml's message never quotes the file, its defined in pkg/redact/parse.go
	if err := yaml.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, redact.ParseError(err))
	}
	return st.Ranges, nil
}

// checkRanges takes the recorded ranges and the cluster, and compares them with this cluster's, nil when nothing was recorded
func checkRanges(ctx context.Context, dyn dynamic.Interface, sr *translate.StampRanges) *rangesCheck {
	if sr == nil {
		return nil
	}
	c := &rangesCheck{Choice: sr.Choice}
	// the API's own Service, default/kubernetes, has the first address of the Service range
	if svc, err := dyn.Resource(servicesGVR).Namespace("default").Get(ctx, "kubernetes", metav1.GetOptions{}); err != nil {
		c.Unread = append(c.Unread, "the Service range (reading default/kubernetes: "+hideRequestURL(err).Error()+")")
	} else if ip, _, _ := unstructured.NestedString(svc.Object, "spec", "clusterIP"); ip != "" && len(sr.SourceServices) > 0 {
		c.Services = compare("Service", sr.SourceServices, []string{ip})
	}
	nodes, err := dyn.Resource(nodesGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		c.Unread = append(c.Unread, "the pod range (listing nodes: "+hideRequestURL(err).Error()+")")
		return c
	}
	var pods []string
	for _, n := range nodes.Items {
		cs, _, _ := unstructured.NestedStringSlice(n.Object, "spec", "podCIDRs")
		for _, p := range cs {
			if !slices.Contains(pods, p) {
				pods = append(pods, p)
			}
		}
	}
	switch {
	case len(sr.SourcePods) == 0:
	case len(pods) == 0:
		c.Pods = fmt.Sprintf("the source's pod range was %s; here pods take addresses from the node network, so every pod address changed", strings.Join(sr.SourcePods, ", "))
	default:
		c.Pods = compare("pod", sr.SourcePods, pods)
	}
	return c
}

// compare takes what a range was on the source and what this cluster uses, and says whether this cluster's is inside the source's
func compare(what string, source, here []string) string {
	var in []netip.Prefix
	for _, s := range source {
		if p, err := netip.ParsePrefix(s); err == nil {
			in = append(in, p.Masked())
		}
	}
	inside, read := true, 0
	for _, h := range here {
		p, err := netip.ParsePrefix(h)
		if err != nil {
			a, aerr := netip.ParseAddr(h)
			if aerr != nil {
				continue
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		read++
		inside = inside && slices.ContainsFunc(in, func(s netip.Prefix) bool { return s.Bits() <= p.Bits() && s.Contains(p.Addr()) })
	}
	// checking if none of this cluster's values read as an address or range, if so theres nothing to say it's inside
	if read == 0 {
		return fmt.Sprintf("the source's %s range was %s, and this cluster's (%s) doesn't read as an address or range: check the %s addresses the translation's README lists", what, strings.Join(source, ", "), strings.Join(here, ", "), what)
	}
	if inside {
		return fmt.Sprintf("the source's %s range was %s, and this cluster's (%s) is inside it: %s addresses stay in the same range", what, strings.Join(source, ", "), strings.Join(here, ", "), what)
	}
	return fmt.Sprintf("the source's %s range was %s, and this cluster's (%s) isn't: change the %s addresses the translation's README lists", what, strings.Join(source, ", "), strings.Join(here, ", "), what)
}

// printRanges takes the output and the check, and says what changed
func printRanges(w io.Writer, c *rangesCheck) {
	if c == nil {
		return
	}
	// checking if the translation's choice was read, if not the heading goes without it
	if c.Choice == "" {
		fmt.Fprintln(w, "\nNetwork ranges:")
	} else {
		fmt.Fprintf(w, "\nNetwork ranges (%s):\n", c.Choice)
	}
	for _, s := range []string{c.Services, c.Pods} {
		if s != "" {
			fmt.Fprintf(w, "  %s\n", s)
		}
	}
	for _, s := range c.Unread {
		fmt.Fprintf(w, "  couldn't read %s\n", s)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
