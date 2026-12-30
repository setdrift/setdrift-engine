// tests two properties of a StorageClass translated to another cloud, over the input space read from the platform tables:
// under --mode source-floor the class written never gives less than the source's floor, the IOPS and throughput it sets or its baseline where it sets none, without a decision,
// and in every mode a class that kept its disks in several zones is written as one that does, or asked about, or listed as lost
// the space is every source platform, tier, provisioner, tier value and zone value, with each performance setting in each form a cloud accepts, to each other platform

package translate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// floorCase is one source class: its parameters as the class holds them, and the floor and zones the test knows it has
type floorCase struct {
	what   string
	from   platform.Distribution
	prov   string
	params map[string]any
	src    *capability.StorageTier
	// iops and thr are what the class sets, thr in the source's unit, zero for unset, and unread means a setting no driver reads as a number, so the floor isn't known
	iops, thr int
	unread    bool
	zoned     bool
}

// throughputForms gives back a throughput of v in the source tier's unit written each way the class can hold it, with the value a driver reads, and if it reads one at all
// GKE's take a Kubernetes quantity, where a bare number is bytes, the others a whole number in their unit
func throughputForms(pf *capability.Performance, v int) []struct {
	value any
	reads int
	ok    bool
} {
	type form = struct {
		value any
		reads int
		ok    bool
	}
	if pf.ThroughputUnit == "Mi" {
		return []form{
			{fmt.Sprintf("%dMi", v), v, true},
			{strconv.Itoa(v << 20), v, true},
			{fmt.Sprintf("%gGi", float64(v)/1024), v, true},
			{fmt.Sprintf("%dM", v), (v*1000000 + 1<<20 - 1) >> 20, true},
			{fmt.Sprintf(" %dMi ", v), v, true},
			{int64(v << 20), v, true},
			{"", 0, false},
			{"fast", 0, false},
			{fmt.Sprintf("-%dMi", v), 0, false},
		}
	}
	return []form{
		{strconv.Itoa(v), v, true},
		{int64(v), v, true},
		{float64(v), v, true},
		{fmt.Sprintf("%d.0", v), 0, false},
		{fmt.Sprintf("%dMi", v), 0, false},
		{"", 0, false},
		{nil, 0, false},
	}
}

// floorCases builds the input space from the platform tables
func floorCases(m *capability.Map) []floorCase {
	var out []floorCase
	for _, p := range m.Platforms {
		for i := range p.Translate.Storage {
			st := &p.Translate.Storage[i]
			// each way the tier's class is written: every provisioner, every value in its own case and upper case, the key in lower case, and no value for a default tier
			type shape struct {
				what   string
				prov   string
				params map[string]any
			}
			var shapes []shape
			for _, prov := range st.Provisioners {
				for _, v := range st.Values {
					shapes = append(shapes, shape{prov + " " + v, prov, map[string]any{st.Parameter: v}})
				}
				if st.Default {
					shapes = append(shapes, shape{prov + " unset", prov, map[string]any{}})
				}
			}
			for _, v := range st.Values {
				shapes = append(shapes, shape{"upper " + v, st.Provisioners[0], map[string]any{st.Parameter: strings.ToUpper(v)}})
				shapes = append(shapes, shape{"lower key " + v, st.Provisioners[0], map[string]any{strings.ToLower(st.Parameter): v}})
			}
			for _, sh := range shapes {
				// its tier as the tables read it, the shape is skipped when it reads as another tier, like a value two tiers share
				_, src := m.TierOf(sh.prov, asRead(sh.params))
				if src != st {
					continue
				}
				zoned := func(params map[string]any) bool {
					_, ok := zoneValue(src, asRead(params))
					return ok
				}
				// the zone forms: as it is, and each zone value the tier knows, in its own case and upper case
				zones := []map[string]any{sh.params}
				for _, zv := range st.ZoneValues {
					for _, v := range []string{zv, strings.ToUpper(zv)} {
						z := clone(sh.params)
						z[st.ZoneParameter] = v
						zones = append(zones, z)
					}
				}
				for _, z := range zones {
					out = append(out, floorCase{from: p.Distribution, what: p.Name + " " + sh.what + fmt.Sprint(z), prov: sh.prov, params: z, src: src, zoned: zoned(z)})
					pf := st.Performance
					if pf == nil {
						continue
					}
					// the IOPS: at the baseline, above it, above every target's maximum, and in forms no driver reads
					if pf.IOPS != "" {
						for _, v := range []int{pf.BaseIOPS, 6000, 20000, 400000} {
							if v == 0 {
								continue
							}
							c := clone(z)
							c[pf.IOPS] = strconv.Itoa(v)
							out = append(out, floorCase{from: p.Distribution, what: fmt.Sprintf("%s %s %s=%d", p.Name, sh.what, pf.IOPS, v), prov: sh.prov, params: c, src: src, iops: v, zoned: zoned(z)})
						}
						for _, bad := range []any{"", nil, "3000.5", "-3000", "fast"} {
							c := clone(z)
							c[pf.IOPS] = bad
							out = append(out, floorCase{from: p.Distribution, what: fmt.Sprintf("%s %s %s=%#v", p.Name, sh.what, pf.IOPS, bad), prov: sh.prov, params: c, src: src, unread: true, zoned: zoned(z)})
						}
					}
					// the throughput, in each form, at 600 and above every target's maximum
					if pf.Throughput != "" {
						for _, v := range []int{600, 5000} {
							for _, f := range throughputForms(pf, v) {
								c := clone(z)
								c[pf.Throughput] = f.value
								out = append(out, floorCase{from: p.Distribution, what: fmt.Sprintf("%s %s %s=%#v", p.Name, sh.what, pf.Throughput, f.value), prov: sh.prov, params: c, src: src, thr: f.reads, unread: !f.ok, zoned: zoned(z)})
							}
						}
					}
				}
			}
		}
	}
	return out
}

// asRead gives back parameters as translate reads them, each value as fmt.Sprint writes it, as storageClass does
func asRead(params map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range params {
		out[k] = fmt.Sprint(v)
	}
	return out
}

// clone copies a parameter map
func clone(params map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range params {
		out[k] = v
	}
	return out
}

// guaranteed gives back what a class written on the target gives, its IOPS and its throughput in the target tier's unit, read from the tables, and the tier
// a parameter it sets is what it gives, else its baseline, a regional class's from its redundant performance, ok is false when the tables know no class like it
func guaranteed(m *capability.Map, to *capability.Platform, prov string, params map[string]string) (iops, thr int, pf *capability.Performance, ok bool) {
	for i := range to.Translate.Storage {
		st := &to.Translate.Storage[i]
		key := st.Parameter
		// a class is the tier's when its driver family and its tier value are the class's, regional when its zone value is the redundant class's
		match := func(c capability.StorageClass) bool {
			if !slices.Contains(st.Provisioners, prov) && c.Provisioner != prov {
				return false
			}
			want, _ := capability.Param(c.Parameters, key)
			got, _ := capability.Param(params, key)
			if key != "" && !strings.EqualFold(want, got) {
				return false
			}
			if st.ZoneParameter != "" {
				wz, _ := capability.Param(c.Parameters, st.ZoneParameter)
				gz, _ := capability.Param(params, st.ZoneParameter)
				return strings.EqualFold(wz, gz)
			}
			return true
		}
		switch {
		case st.Redundant != nil && match(*st.Redundant):
			pf = st.RedundantPerformance
		case match(st.Class):
			pf = st.Performance
		default:
			continue
		}
		if pf == nil {
			return 0, 0, nil, true
		}
		iops, thr = pf.BaseIOPS, pf.BaseThroughput
		if n, set := perfNum(params, pf.IOPS, ""); pf.IOPS != "" && set && n > 0 {
			iops = n
		}
		if n, set := perfNum(params, pf.Throughput, pf.ThroughputUnit); pf.Throughput != "" && set && n > 0 {
			thr = n
		}
		return iops, thr, pf, true
	}
	return 0, 0, nil, false
}

// check the two properties over the space, in each mode for the zones and source-floor for the floor
func TestStorageFloorProperty(t *testing.T) {
	m := load(t)
	cases := floorCases(m)
	checked, zonedN := 0, 0
	for _, c := range cases {
		for _, to := range m.Platforms {
			if to.Distribution == c.from || len(to.Translate.Storage) == 0 || !slices.Contains(m.ProvisionerOwners(c.prov), c.from) {
				continue
			}
			for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
				obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": map[string]any{"name": "c"}, "provisioner": c.prov, "parameters": c.params}}
				r, err := Translate([]*unstructured.Unstructured{obj}, c.from, to.Distribution, m, nil, Source{Mode: mode})
				if err != nil {
					t.Fatalf("%s to %s: %v", c.what, to.Name, err)
				}
				p := patchFor(r, "StorageClass", "c")
				asked := func(prefix ...string) bool {
					return slices.ContainsFunc(r.Decisions, func(d Decision) bool {
						return slices.ContainsFunc(prefix, func(f string) bool { return d.Feature == f+"/c" })
					})
				}
				// a class asked about as a whole, left out, or unwritten is the user's, not a floor
				if p == nil || p.Delete || asked("storage", "storage-built", "storage-per-gib") {
					continue
				}
				prov, _ := opAt(p, "/provisioner").Value.(string)
				written := asRead(opAt(p, "/parameters").Value.(map[string]any))
				// the zones, in every mode: a regional class, or asked, or listed as lost
				if c.zoned {
					zonedN++
					regional := false
					for _, st := range to.Translate.Storage {
						if _, z := zoneValue(&st, written); z {
							regional = true
						}
					}
					if !regional && !asked("zone-redundancy") && !lostFor(r, "c") {
						t.Errorf("%s to %s %s: wrote %v in one zone, not asked or listed", c.what, to.Name, mode, written)
					}
				}
				if mode != ModeSourceFloor {
					continue
				}
				checked++
				gi, gt, gpf, ok := guaranteed(m, &to, prov, written)
				if !ok {
					t.Errorf("%s to %s: wrote %s %v, a class the tables don't know", c.what, to.Name, prov, written)
					continue
				}
				// the floor, source-floor only: a setting that can't be read is asked, else what's written gives at least the source's floor, unless asked
				if c.unread {
					if !asked("storage-floor") {
						t.Errorf("%s to %s: an unreadable setting wasn't asked: %v", c.what, to.Name, written)
					}
					continue
				}
				if asked("storage-floor") {
					continue
				}
				fi, ft, _, _ := floorOf(c.src, c.iops, c.thr)
				if gpf != nil && ft > 0 && c.src.Performance != nil {
					ft = convertThroughput(ft, c.src.Performance, gpf)
				}
				if gi < fi || gt < ft {
					t.Errorf("%s to %s: wrote %s %v giving %d IOPS and %d throughput, below the floor of %d and %d, not asked", c.what, to.Name, prov, written, gi, gt, fi, ft)
				}
			}
		}
	}
	// the space isn't empty, so the test can't pass by checking nothing
	if checked < 500 || zonedN < 100 {
		t.Errorf("checked %d floors and %d zoned classes, fewer than the tables give", checked, zonedN)
	}
	t.Logf("%d source classes, %d floors checked under source-floor, %d zoned class checks", len(cases), checked, zonedN)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
