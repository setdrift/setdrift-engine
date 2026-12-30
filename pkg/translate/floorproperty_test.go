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

	"k8s.io/apimachinery/pkg/api/resource"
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
							// checking if the driver reads quantities, like GKE's, if so 3000.5 is a quantity it rounds up to 3,001, not one it can't read
							if bad == "3000.5" && pf.Quantity {
								continue
							}
							c := clone(z)
							c[pf.IOPS] = bad
							out = append(out, floorCase{from: p.Distribution, what: fmt.Sprintf("%s %s %s=%#v", p.Name, sh.what, pf.IOPS, bad), prov: sh.prov, params: c, src: src, unread: true, zoned: zoned(z)})
						}
					}
					// the throughput, in each form, at 600 and above every target's maximum
					if pf.Throughput != "" {
						for _, v := range []int{600, 2400, 5000} {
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

// disk is what a disk gets with nothing set, its IOPS and its throughput in bytes a second, zero where the cloud documents no fixed number, the performance going by size
type disk struct{ iops, bytes int }

// documented is each cloud's disk performance as its docs publish it, written here and not read from the platform tables, so a wrong or missing number in them fails the test
// AWS: gp3 3,000 IOPS and 125 MiB/s, gp3a's least 1,000 IOPS and 125 MiB/s, https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html
// Google: pd-balanced and Hyperdisk Balanced 3,000 and 140 MiB/s, pd-ssd 6,000 and 240, https://docs.cloud.google.com/compute/docs/disks/performance
// Azure: Premium SSD v2 3,000 and 125 MB/s, Standard SSD 500 and 100 up to 4 TiB, https://learn.microsoft.com/azure/virtual-machines/disks-types
// outside it, as their performance goes by the disk's size, which a class doesn't say, the types of bySize
var documented = map[string]disk{
	"gp3": {3000, 125 << 20}, "gp3a": {1000, 125 << 20},
	"pd-balanced": {3000, 140 << 20}, "pd-ssd": {6000, 240 << 20}, "dynamic": {3000, 140 << 20}, "hyperdisk-balanced": {3000, 140 << 20}, "hyperdisk-balanced-high-availability": {3000, 140 << 20},
	"premiumv2_lrs": {3000, 125e6}, "standardssd_lrs": {500, 100e6}, "standardssd_zrs": {500, 100e6},
	// by size, so a class of them is sure of no number
	"st1": {}, "pd-standard": {}, "standard_lrs": {},
}

// bySize are the disk types whose performance goes by the disk's size, so source-floor says it isn't carried
// AWS: gp2 3 IOPS per GiB and 128 to 250 MiB/s, general-purpose.html above, st1 40 and sc1 12 MiB/s per TiB, https://docs.aws.amazon.com/ebs/latest/userguide/hdd-vols.html
// Azure: Standard HDD, Standard SSD and Premium SSD's S, E and P sizes (P10 100 MB/s, P20 150, P30 200), disks-types above
// Google: pd-standard 0.12 MiB/s per GiB, pd-balanced and pd-ssd add 0.28 and 0.48 MiB/s per GiB to their baseline, performance above, Hyperdisk Throughput with none set
var bySize = []string{"gp2", "st1", "sc1", "standard_lrs", "standardssd_lrs", "standardssd_zrs", "premium_lrs", "premium_zrs", "pd-standard", "pd-balanced", "pd-ssd", "hyperdisk-throughput"}

// fromIOPS gives back the throughput in bytes a second a source disk type's IOPS give, where it follows them
// AWS: io2 and io2a 0.256 MiB/s per IOPS up to 4,000, io1 256 KiB per IOPS up to 500 MiB/s, and 16 KiB per IOPS above 32,000 up to 1,000, https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html
// Google: Hyperdisk Extreme 250 MiB/s per 1,000 IOPS up to 5,000, https://docs.cloud.google.com/compute/docs/disks/hyperdisk-performance, pd-extreme 256 KiB/s per IOPS, performance above
func fromIOPS(kind string, iops int) int {
	switch kind {
	case "io2", "io2a":
		return min(iops*256/1000, 4000) << 20
	case "io1":
		if iops > 32000 {
			return min(iops*16<<10, 1000<<20)
		}
		return min(iops*256<<10, 500<<20)
	case "hyperdisk-extreme":
		return min(iops/4, 5000) << 20
	case "pd-extreme":
		return iops * 256 << 10
	}
	return 0
}

// specialNodes are the disk types that attach only to nodes most clusters don't have, so a class of them is never written without asking
// Google: Hyperdisk Extreme and pd-extreme only on machine types of 60 vCPUs or more, like N2 from 80 and C3 from 88, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-extreme,
// Hyperdisk Throughput only on some series, not E2 or N1, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-throughput
// Azure: Ultra Disk only on a node pool made with --enable-ultra-ssd in availability zones, https://learn.microsoft.com/azure/aks/use-ultra-disks
var specialNodes = []string{"hyperdisk-extreme", "pd-extreme", "hyperdisk-throughput", "ultrassd_lrs"}

// valid gives back why a written disk of gib GiB is one its cloud refuses, its size, its IOPS or throughput out of range, the IOPS too many or too few for its size, or one too much for the other, empty when its cloud takes it, a size of zero checks no size
// AWS gp3 3,000 to 80,000 IOPS and 125 to 2,000 MiB/s, at most 0.25 MiB/s per IOPS and 500 IOPS per GiB above its 3,000, io2 4 GiB at least, 100 to 256,000 IOPS and 1,000 per GiB at most, the AWS pages above
// Azure Premium SSD v2 3,000 to 80,000 and 125 to 2,000 MB/s, and 500 IOPS per GiB above its 3,000, Ultra Disk 4 GiB at least, 100 to 400,000 and 1 to 10,000 MB/s and 1,000 IOPS per GiB, both at most 0.25 MB/s per IOPS, disks-types above
// Google Hyperdisk Balanced 3,000 to 160,000 and 140 to 2,400 MiB/s, from IOPS/256 to IOPS/4 MiB/s, and 500 IOPS per GiB, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced,
// Hyperdisk Extreme 64 GiB at least, 128 to 350,000 IOPS, and from 2 to 1,200 IOPS per GiB, the Hyperdisk Extreme page above
func valid(params map[string]string, d disk, gib int) string {
	type limits struct {
		key                              string
		loI, hiI, loT, hiT, unit, minPer int
		// minGi is the smallest disk, perGi the most IOPS per GiB above free, the IOPS any size takes, and leastPerGi the fewest IOPS per GiB
		minGi, perGi, free, leastPerGi int
	}
	const gcp = "provisioned-iops-on-create"
	l, ok := map[string]limits{
		"gp3": {"iops", 3000, 80000, 125, 2000, 1 << 20, 0, 1, 500, 3000, 0}, "io2": {"iops", 100, 256000, 0, 0, 1 << 20, 0, 4, 1000, 0, 0},
		"premiumv2_lrs": {"DiskIOPSReadWrite", 3000, 80000, 125, 2000, 1e6, 0, 1, 500, 3000, 0}, "ultrassd_lrs": {"DiskIOPSReadWrite", 100, 400000, 1, 10000, 1e6, 0, 4, 1000, 0, 0},
		"hyperdisk-balanced": {gcp, 3000, 160000, 140, 2400, 1 << 20, 256, 4, 500, 3000, 0}, "dynamic": {gcp, 3000, 160000, 140, 2400, 1 << 20, 256, 4, 500, 3000, 0},
		"hyperdisk-extreme": {gcp, 128, 350000, 0, 0, 1 << 20, 0, 64, 1200, 0, 2},
	}[kindOf(params)]
	if !ok {
		return ""
	}
	iops, thr := d.iops, d.bytes/l.unit
	// an IOPS written that isn't a number above zero
	if v, set := capability.Param(params, l.key); set && iops == 0 {
		return fmt.Sprintf("IOPS %q", v)
	}
	switch {
	case gib > 0 && gib < l.minGi:
		return fmt.Sprintf("a %d GiB disk, under its %d GiB", gib, l.minGi)
	case gib > 0 && iops > max(l.free, l.perGi*gib):
		return fmt.Sprintf("%d IOPS on a %d GiB disk, more than %d per GiB", iops, gib, l.perGi)
	case gib > 0 && iops < l.leastPerGi*gib:
		return fmt.Sprintf("%d IOPS on a %d GiB disk, fewer than %d per GiB", iops, gib, l.leastPerGi)
	case iops > 0 && (iops < l.loI || iops > l.hiI):
		return fmt.Sprintf("%d IOPS, outside %d to %d", iops, l.loI, l.hiI)
	case l.hiT > 0 && thr > 0 && (thr < l.loT || thr > l.hiT):
		return fmt.Sprintf("throughput %d, outside %d to %d", thr, l.loT, l.hiT)
	case l.hiT > 0 && thr > 0 && iops > 0 && thr*4 > iops:
		return fmt.Sprintf("throughput %d, more than %d IOPS take", thr, iops)
	case l.minPer > 0 && iops > thr*l.minPer:
		return fmt.Sprintf("%d IOPS, more than throughput %d takes", iops, thr)
	}
	return ""
}

// kindOf gives back a class's disk type, whichever cloud's parameter names it
func kindOf(params map[string]string) string {
	for _, k := range []string{"type", "skuName", "storageaccounttype"} {
		if v, ok := capability.Param(params, k); ok {
			return strings.ToLower(v)
		}
	}
	return ""
}

// given gives back what a disk of a written class is sure to get, ok is false for a type the table doesn't have
// a setting counts only where the cloud's disk type takes it: pd-balanced, pd-ssd and Standard SSD take none, GKE's dynamic comes out as pd-balanced on a node that can't attach Hyperdisk, so it's sure of no more than that,
// and io2's and Hyperdisk Extreme's throughput follows their IOPS, fromIOPS
// it fails the test for a disk its cloud refuses, valid, for claims of gib GiB, unless the translation says the claims stay Pending, and for a disk of specialNodes written without asking
func given(t *testing.T, what string, params map[string]string, gib int, r *Result) (disk, bool) {
	d, ok := givenDisk(params)
	// the disk as the cloud makes it, every value set or its default, checked against the cloud's limits
	all := d
	if kind := kindOf(params); kind == "dynamic" || kind == "hyperdisk-balanced" {
		all = disk{3000, 140 << 20}
		if n := quantity(params, "provisioned-iops-on-create"); n > 0 {
			all.iops = n
		}
		if n := quantity(params, "provisioned-throughput-on-create"); n > 0 {
			all.bytes = n
		}
	}
	if why := valid(params, all, gib); why != "" && !strings.Contains(notes(r), "stays Pending") {
		t.Errorf("%s: wrote %v, which its cloud refuses for a %d GiB claim, not said: %s", what, params, gib, why)
	}
	if kind := kindOf(params); slices.Contains(specialNodes, kind) && !slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, "storage-tier/") }) {
		t.Errorf("%s: wrote %v, which attaches only to nodes most clusters don't have, without asking", what, params)
	}
	return d, ok
}

// quantity reads a parameter as a Kubernetes quantity, zero when its unset or not one
func quantity(params map[string]string, name string) int {
	v, set := capability.Param(params, name)
	if !set {
		return 0
	}
	q, err := resource.ParseQuantity(v)
	if err != nil {
		return 0
	}
	return int(q.Value())
}

// givenDisk is given without the check
func givenDisk(params map[string]string) (disk, bool) {
	kind := kindOf(params)
	d, ok := documented[kind]
	num := func(name string) int { return quantity(params, name) }
	set := func(iops, thr string, unit int) {
		if n := num(iops); n > 0 {
			d.iops = n
		}
		if n := num(thr); n > 0 {
			d.bytes = n * unit
		}
	}
	switch kind {
	case "gp3":
		set("iops", "throughput", 1<<20)
	case "io2":
		d.iops, ok = num("iops"), true
		d.bytes = fromIOPS(kind, d.iops)
	case "premiumv2_lrs", "ultrassd_lrs":
		set("DiskIOPSReadWrite", "DiskMBpsReadWrite", 1e6)
		ok = true
	case "hyperdisk-extreme":
		set("provisioned-iops-on-create", "", 1)
		d.bytes, ok = fromIOPS(kind, d.iops), true
	case "hyperdisk-balanced":
		set("provisioned-iops-on-create", "provisioned-throughput-on-create", 1)
	case "st1":
		ok = true
	}
	return d, ok
}

// floorOfCase gives back the source class's floor, each value it sets, else what its disk type gets with none set
func floorOfCase(c floorCase) disk {
	d := documented[kindOf(asRead(c.params))]
	if kindOf(asRead(c.params)) == "" {
		// a class naming no type gets its driver's default type, gp3, pd-standard or Standard SSD
		switch c.from {
		case platform.EKS:
			d = documented["gp3"]
		case platform.AKS:
			d = documented["standardssd_lrs"]
		}
		if c.src.Tier != "general-ssd" {
			d = disk{}
		}
	}
	if c.iops > 0 {
		d.iops = c.iops
	}
	if c.thr > 0 {
		unit := 1 << 20
		if c.from == platform.AKS {
			unit = 1e6
		}
		d.bytes = c.thr * unit
	}
	kind := kindOf(asRead(c.params))
	if c.thr == 0 {
		d.bytes = max(d.bytes, fromIOPS(kind, d.iops))
	}
	// Hyperdisk Throughput gets 4 IOPS per MiB/s up to 9,600, hyperdisk-performance above
	if kind == "hyperdisk-throughput" && c.iops == 0 {
		d.iops = min(4*c.thr, 9600)
	}
	return d
}

// floorClaimGi is the size of the claim each class of TestStorageFloorProperty is translated with
const floorClaimGi = 20

// below tells if a disk gives less than a floor
func (d disk) below(floor disk) bool { return d.iops < floor.iops || d.bytes < floor.bytes }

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
				// a claim of the class, so the sizes its cloud takes are checked too
				claim := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "data", "namespace": "shop"},
					"spec": map[string]any{"storageClassName": "c", "accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": fmt.Sprintf("%dGi", floorClaimGi)}}}}}
				// AKS's profile names its zones, so its classes are Premium SSD v2 and Ultra Disk, whose limits the test knows, not Premium SSD
				src := Source{Mode: mode}
				if to.Distribution == platform.AKS {
					src = zonedAKS(src)
				}
				r, err := Translate([]*unstructured.Unstructured{obj, claim}, c.from, to.Distribution, m, nil, src)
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
				// a disk that needs nodes most clusters don't have is never written without asking, in every mode
				if kind := kindOf(written); slices.Contains(specialNodes, kind) && !asked("storage-tier") {
					t.Errorf("%s to %s %s: wrote %v, which attaches only to nodes most clusters don't have, without asking", c.what, to.Name, mode, written)
				}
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
				// shared storage, a file share's performance goes by its size on every cloud
				if c.src.Tier == "shared-file" {
					continue
				}
				got, ok := given(t, c.what+" to "+to.Name+" "+mode, written, floorClaimGi, r)
				if !ok {
					t.Errorf("%s to %s: wrote %s %v, a disk type the test doesn't know", c.what, to.Name, prov, written)
					continue
				}
				// the floor, source-floor only: a setting that can't be read is asked, else what's written gives at least the source's floor, unless asked
				if c.unread {
					if !asked("storage-floor") {
						t.Errorf("%s to %s: an unreadable setting wasn't asked: %v", c.what, to.Name, written)
					}
					continue
				}
				// a floor asked about, or a disk type asked about, is the user's
				if asked("storage-floor", "storage-tier") {
					continue
				}
				// a disk type that goes by its size is said, for the claims of its larger disks
				if kind := kindOf(asRead(c.params)); slices.Contains(bySize, kind) || kind == "" && c.src.Default && c.from != platform.EKS {
					if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "goes by disk size") }) {
						t.Errorf("%s to %s: its disks go by their size, and no note says so: %v", c.what, to.Name, r.Notes)
					}
				}
				if floor := floorOfCase(c); got.below(floor) {
					t.Errorf("%s to %s: wrote %v giving %+v, below the floor of %+v, not asked", c.what, to.Name, written, got, floor)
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

// claimFloor translates claims under source-floor and gives back what each claim's disk is sure to get, ok is false when it's asked about or binds to a class of the target's own
// a class it adds for a source disk type that goes by its size, kind, must be said
func claimFloor(t *testing.T, m *capability.Map, from platform.Distribution, to *capability.Platform, cls string, classes map[string]capability.StorageClass, kind string) (disk, string, bool) {
	spec := map[string]any{"accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": "10Gi"}}}
	if cls != "" {
		spec["storageClassName"] = cls
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "data", "namespace": "shop"}, "spec": spec}}
	src := Source{Mode: ModeSourceFloor, StorageClasses: classes}
	if to.Distribution == platform.AKS {
		src = zonedAKS(src)
	}
	r, err := Translate([]*unstructured.Unstructured{obj}, from, to.Distribution, m, nil, src)
	if err != nil {
		t.Fatalf("%s claim of %q to %s: %v", from, cls, to.Name, err)
	}
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool {
		return strings.HasPrefix(d.Feature, "claim-class/") || strings.HasPrefix(d.Feature, "storage-floor/")
	}) {
		return disk{}, "", false
	}
	name := cls
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p != nil {
		if op := opAt(p, "/spec/storageClassName"); op != nil {
			name = op.Value.(string)
		}
	}
	for _, o := range r.Added {
		if o.GetKind() == "StorageClass" && (o.GetName() == name || name == "") {
			written := asRead(o.Object["parameters"].(map[string]any))
			got, ok := given(t, fmt.Sprint(from, " claim of ", cls, " to ", to.Name), written, 10, r)
			if !ok {
				t.Errorf("%s to %s: added %v, a disk type the test doesn't know", from, to.Name, written)
			}
			if slices.Contains(bySize, kind) && !strings.Contains(strings.Join(r.Notes, "\n"), "goes by disk size") {
				t.Errorf("%s claim of %q to %s: added %v for disks that go by their size, and no note says so", from, cls, to.Name, written)
			}
			return got, fmt.Sprint(written), ok
		}
	}
	// a claim left naming no class gets the target's default class, the one add-default writes on EKS
	if name == "" {
		kind := map[platform.Distribution]string{platform.EKS: "gp3", platform.AKS: "standardssd_lrs", platform.GKE: "pd-balanced"}[to.Distribution]
		return documented[kind], "the default class, " + kind, true
	}
	return disk{}, "", false
}

// check that under source-floor a claim of a class the export doesn't hold, a built-in or the source's default, gets at least the floor of the source's disks, or is asked about
func TestClaimFloorProperty(t *testing.T) {
	m := load(t)
	checked := 0
	check := func(what string, c floorCase, cls string, classes map[string]capability.StorageClass) {
		for _, to := range m.Platforms {
			if to.Distribution == c.from || len(to.Translate.Storage) == 0 {
				continue
			}
			got, written, ok := claimFloor(t, m, c.from, &to, cls, classes, kindOf(asRead(c.params)))
			if !ok {
				continue
			}
			checked++
			if floor := floorOfCase(c); got.below(floor) {
				t.Errorf("%s to %s: %s giving %+v, below the floor of %+v, not asked", what, to.Name, written, got, floor)
			}
		}
	}
	for _, p := range m.Platforms {
		// each built-in named by a claim, and a claim naming none, which the platform's default class served
		for _, b := range p.Translate.BuiltinClasses {
			if b.Class.Provisioner == "" {
				continue
			}
			params := map[string]any{}
			for k, v := range b.Class.Parameters {
				params[k] = v
			}
			_, src := m.TierOf(b.Class.Provisioner, b.Class.Parameters)
			if src == nil || src.Tier == "shared-file" {
				continue
			}
			c := floorCase{from: p.Distribution, params: params, src: src}
			check(p.Name+" claim of "+b.Name, c, b.Name, nil)
			if dc := p.Translate.DefaultClass; dc != nil && (b.Name == dc.Name || b.Name == dc.Marked) {
				check(p.Name+" claim of no class, default "+b.Name, c, "", nil)
			}
		}
	}
	// a claim naming no class, with each source class as the default the source's snapshot records
	for _, c := range floorCases(m) {
		if !c.unread && c.src.Tier != "shared-file" {
			check("default "+c.what, c, "", map[string]capability.StorageClass{"fast": {Provisioner: c.prov, Parameters: asRead(c.params), Default: true}})
		}
	}
	if checked < 200 {
		t.Errorf("checked %d claims, fewer than the tables give", checked)
	}
	t.Logf("%d claims checked", checked)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
