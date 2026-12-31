// entry point for gt, the ground-truth suite's comparer, which run.sh calls for every step that needs no cloud

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"setdrift.io/setdrift-engine/test/e2e/groundtruth/compare"
)

// main hands off to run and exits with its status
func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

// usage is what gt prints for a missing or unknown command
const usage = `gt validate     --cases DIR
gt plan         --cases DIR --run ID [--cloud C] [--phase N] [--case GLOB] (--caps FILE | --assume-all) [--release]
gt pending      --file translate-decisions.yaml
gt choose       --file translate-decisions.yaml --feature F --option O
gt judge        --cases DIR --run ID --case ID --source FACT [--target FACT --key RUNKEY --readme FILE] [--export FILE] --out RESULTS.jsonl
gt skip         --case ID [--key RUNKEY] --why TEXT --out RESULTS.jsonl
gt report       --cases DIR --results RESULTS.jsonl --tsv FILE [--release]
gt sweep-select --cloud C --run ID [--node-rg GROUP --cluster-id ID --node-rg-managed-by ID] < listing.json
gt deadline     --probe P | --delete KIND
gt renamespace  --from NS --to NS --run ID < overlay.yaml
gt kinds        < manifest.yaml
gt drop-kinds   --kinds FILE < overlay.yaml
gt catalog      --claims FILE --answers FILE`

// run takes the arguments and streams and runs one command, giving back the exit status
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "validate":
		err = validate(args[1:], stdout)
	case "plan":
		err = plan(args[1:], stdout, stderr)
	case "pending":
		err = pending(args[1:], stdout)
	case "choose":
		err = choose(args[1:])
	case "judge":
		err = judge(args[1:], stdout)
	case "skip":
		err = skip(args[1:])
	case "report":
		err = report(args[1:], stdout)
	case "sweep-select":
		err = sweepSelect(args[1:], stdin, stdout)
	case "deadline":
		err = deadline(args[1:], stdout)
	case "catalog":
		err = catalog(args[1:], stdout)
	case "renamespace":
		err = renamespace(args[1:], stdin, stdout)
	case "kinds":
		err = kinds(stdin, stdout)
	case "drop-kinds":
		err = dropKinds(args[1:], stdin, stdout)
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "gt:", compare.Why("gt "+args[0], err))
		return 1
	}
	return 0
}

// flags gives back a flag set for a command that reports its own errors
func flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// validate loads every case and prints how many there are by phase
func validate(args []string, stdout io.Writer) error {
	fs := flags("validate")
	dir := fs.String("cases", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	cs, err := compare.LoadCases(*dir, time.Now())
	if err != nil {
		return err
	}
	by := map[string]int{}
	runs := 0
	for _, c := range cs {
		by[c.Phase]++
		runs += len(compare.Expand(c, "validate"))
	}
	var ps []string
	for p, n := range by {
		ps = append(ps, fmt.Sprintf("phase %s %d", p, n))
	}
	sort.Strings(ps)
	fmt.Fprintf(stdout, "%d cases (%s), %d target runs\n", len(cs), strings.Join(ps, ", "), runs)
	return nil
}

// plan selects cases and prints each one's plan as a JSON line, the skips and the estimate to stderr
func plan(args []string, stdout, stderr io.Writer) error {
	fs := flags("plan")
	dir := fs.String("cases", "", "")
	runID := fs.String("run", "", "")
	cloud := fs.String("cloud", "all", "")
	phase := fs.String("phase", "", "")
	glob := fs.String("case", "", "")
	capsFile := fs.String("caps", "", "")
	assume := fs.Bool("assume-all", false, "")
	release := fs.Bool("release", false, "")
	credit := fs.Float64("gcp-credit", -1, "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	cs, err := compare.LoadCases(*dir, time.Now())
	if err != nil {
		return err
	}
	sel, err := compare.SelectCases(cs, *cloud, *phase, *glob)
	if err != nil {
		return err
	}
	var caps compare.Capabilities
	switch {
	case *assume && *release:
		return compare.Faultf("a release plan reads the real capabilities, not --assume-all")
	case *assume:
		caps = assumeAll(sel)
	default:
		b, err := os.ReadFile(*capsFile)
		if err != nil {
			return compare.Within(err, "reading %s", *capsFile)
		}
		if caps, err = compare.ReadCapabilities(b); err != nil {
			return err
		}
	}
	items, perr := compare.Plan(sel, *runID, caps, *release)
	enc := json.NewEncoder(stdout)
	for _, it := range items {
		if err := enc.Encode(it); err != nil {
			return compare.Within(err, "writing the plan")
		}
		if it.Skipped != "" {
			fmt.Fprintf(stderr, "skipped %s: %s\n", it.Case, it.Skipped)
		}
		for k, why := range it.SkippedRuns {
			fmt.Fprintf(stderr, "skipped %s: %s\n", k, why)
		}
	}
	est := compare.Estimate(items)
	total := 0.0
	for _, c := range []string{"aws", "azure", "gcp"} {
		if v, ok := est[c]; ok {
			fmt.Fprintf(stderr, "estimate %s $%.2f\n", c, v)
			total += v
		}
	}
	fmt.Fprintf(stderr, "estimate total $%.2f over about %.1f hours\n", total, compare.RunHours(items))
	if perr != nil {
		return perr
	}
	// checking the GCP trial's credit when the run touches GCP, a run that could run it out is refused
	if g, ok := est["gcp"]; ok && *credit >= 0 {
		return compare.CheckCredit(g, *credit)
	}
	if _, ok := est["gcp"]; ok && *release {
		return compare.Faultf("a release run on GCP needs --gcp-credit, the trial's remaining credit")
	}
	return nil
}

// assumeAll gives back capabilities with every cluster up and every need on, for a dry run that calls no cloud
func assumeAll(cs []*compare.Case) compare.Capabilities {
	caps := compare.Capabilities{}
	add := func(cloud, cluster string, needs []string) {
		if caps[cloud] == nil {
			caps[cloud] = map[string][]string{}
		}
		caps[cloud][cluster] = append(caps[cloud][cluster], needs...)
	}
	for _, c := range cs {
		add(c.Source.Cloud, c.Source.Cluster, c.Source.Needs)
		// the Automatic runs too, so a dry run shows what a 6-way run does
		for _, r := range compare.ExpandAll(c, "dryrun") {
			add(compare.TargetCloud(r.Target), compare.TargetCluster(r.Target), r.Needs)
		}
	}
	return caps
}

// pending prints the features of a decisions file that wait for a choice
func pending(args []string, stdout io.Writer) error {
	fs := flags("pending")
	file := fs.String("file", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	b, err := os.ReadFile(*file)
	if err != nil {
		return compare.Within(err, "reading %s", *file)
	}
	ps, err := compare.Pending(b)
	for _, p := range ps {
		fmt.Fprintln(stdout, p)
	}
	return err
}

// choose writes one choice into a decisions file, as a user does
func choose(args []string) error {
	fs := flags("choose")
	file := fs.String("file", "", "")
	feature := fs.String("feature", "", "")
	option := fs.String("option", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	b, err := os.ReadFile(*file)
	if err != nil {
		return compare.Within(err, "reading %s", *file)
	}
	out, err := compare.Choose(b, *feature, *option)
	if err != nil {
		return err
	}
	return compare.Within(os.WriteFile(*file, out, 0o600), "writing %s", *file)
}

// judge judges one case's source, or one of its runs, and appends the result to the results file
func judge(args []string, stdout io.Writer) error {
	fs := flags("judge")
	dir := fs.String("cases", "", "")
	runID := fs.String("run", "", "")
	id := fs.String("case", "", "")
	src := fs.String("source", "", "")
	tgt := fs.String("target", "", "")
	key := fs.String("key", "", "")
	readme := fs.String("readme", "", "")
	export := fs.String("export", "", "")
	outFile := fs.String("out", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	c, err := compare.LoadCase(filepath.Join(*dir, *id, "case.yaml"), time.Now())
	if err != nil {
		return err
	}
	sf, err := readFact(*src)
	if err != nil {
		return err
	}
	var res compare.Result
	if *tgt == "" {
		exp := ""
		if *export != "" {
			b, err := os.ReadFile(*export)
			if err != nil {
				return compare.Within(err, "reading %s", *export)
			}
			exp = string(b)
		}
		res = compare.SourceOnly(c, sf, exp)
	} else {
		tf, err := readFact(*tgt)
		if err != nil {
			return err
		}
		var r *compare.Run
		for _, x := range compare.ExpandAll(c, *runID) {
			if x.Key() == *key {
				r = &x
			}
		}
		if r == nil {
			return compare.Faultf("case %s has no run %s", *id, *key)
		}
		rd := ""
		if *readme != "" {
			b, err := os.ReadFile(*readme)
			if err != nil {
				return compare.Within(err, "reading %s", *readme)
			}
			rd = string(b)
		}
		res = compare.Judge(c, *r, sf, tf, rd)
	}
	fmt.Fprintf(stdout, "%s %s %s %s\n", res.Status, res.Case, res.Run, res.Detail)
	return appendResult(*outFile, res)
}

// skip appends a skipped result, which covers nothing
func skip(args []string) error {
	fs := flags("skip")
	id := fs.String("case", "", "")
	key := fs.String("key", "", "")
	why := fs.String("why", "", "")
	outFile := fs.String("out", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	return appendResult(*outFile, compare.Result{Case: *id, Run: *key, Status: compare.StatusSkipped, Detail: *why})
}

// report reads the results, writes results.tsv, prints the summary and what the run covered, and with --release fails unless the run can gate a release
func report(args []string, stdout io.Writer) error {
	fs := flags("report")
	dir := fs.String("cases", "", "")
	results := fs.String("results", "", "")
	tsv := fs.String("tsv", "", "")
	release := fs.Bool("release", false, "")
	glob := fs.String("case", "", "")
	cloud := fs.String("cloud", "all", "")
	phase := fs.String("phase", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	cs, err := compare.LoadCases(*dir, time.Now())
	if err != nil {
		return err
	}
	sel, err := compare.SelectCases(cs, *cloud, *phase, *glob)
	if err != nil {
		return err
	}
	rs, err := readResults(*results)
	if err != nil {
		return err
	}
	f, err := os.Create(*tsv)
	if err != nil {
		return compare.Within(err, "making %s", *tsv)
	}
	if err := compare.WriteTSV(f, rs); err != nil {
		_ = f.Close()
		return compare.Within(err, "writing %s", *tsv)
	}
	if err := f.Close(); err != nil {
		return compare.Within(err, "writing %s", *tsv)
	}
	fmt.Fprintln(stdout, compare.Summarize(rs))
	fmt.Fprintln(stdout, "covered:", strings.Join(compare.Covered(sel, rs), " "))
	if *release {
		return compare.ReleaseCheck(sel, rs)
	}
	if compare.Summarize(rs).Fail > 0 {
		return compare.Faultf("a case failed, see %s", *tsv)
	}
	return nil
}

// sweepSelect reads a cloud's listing on stdin and prints the run's resources, kind and id, in delete order
// --record is the run's record file, lines of uid <uid>, ip <address> and name <kind> <gcp resource name>, kept before the run's namespaces went
func sweepSelect(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flags("sweep-select")
	in := compare.SweepInput{}
	fs.StringVar(&in.Cloud, "cloud", "", "")
	fs.StringVar(&in.Run, "run", "", "")
	fs.StringVar(&in.NodeRG, "node-rg", "", "")
	fs.StringVar(&in.ClusterID, "cluster-id", "", "")
	fs.StringVar(&in.NodeRGManagedBy, "node-rg-managed-by", "", "")
	fs.StringVar(&in.AutoCluster, "auto-cluster", "", "")
	fs.StringVar(&in.Fixture, "fixture", "", "")
	record := fs.String("record", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	if *record != "" {
		b, err := os.ReadFile(*record)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return compare.Within(err, "reading %s", *record)
		}
		if err := compare.ParseRecord(&in, b); err != nil {
			return err
		}
	}
	b, err := io.ReadAll(stdin)
	if err != nil {
		return compare.Within(err, "reading stdin")
	}
	in.Listing = b
	ls, err := compare.SweepSelect(in)
	if err != nil {
		return err
	}
	for _, l := range ls {
		fmt.Fprintln(stdout, l.Kind, l.ID)
	}
	return nil
}

// deadline prints a probe's or a delete's deadline in seconds
func deadline(args []string, stdout io.Writer) error {
	fs := flags("deadline")
	probe := fs.String("probe", "", "")
	del := fs.String("delete", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	if *del != "" {
		d, ok := compare.DeleteDeadlines[*del]
		if !ok {
			return compare.Faultf("no delete deadline for %s", *del)
		}
		fmt.Fprintln(stdout, int(d.Seconds()))
		return nil
	}
	p, ok := compare.Probes[*probe]
	if !ok {
		return compare.Faultf("probe %q isnt registered", *probe)
	}
	fmt.Fprintln(stdout, int(compare.Deadlines[p.Class].Seconds()))
	return nil
}

// catalog compares the catalog claims with the catalogs' answers and prints a line per claim, failing when one failed
func catalog(args []string, stdout io.Writer) error {
	fs := flags("catalog")
	claims := fs.String("claims", "", "")
	answers := fs.String("answers", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	var c compare.Claims
	var a compare.Answers
	if err := readJSON(*claims, &c); err != nil {
		return err
	}
	if err := readJSON(*answers, &a); err != nil {
		return err
	}
	rs := compare.CatalogCompare(c, a)
	if err := compare.WriteTSV(stdout, rs); err != nil {
		return compare.Within(err, "writing the results")
	}
	if s := compare.Summarize(rs); s.Fail > 0 {
		return compare.Faultf("%d catalog claims failed", s.Fail)
	}
	return nil
}

// renamespace moves an overlay on stdin into the run's namespace and prints it
func renamespace(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flags("renamespace")
	from := fs.String("from", "", "")
	to := fs.String("to", "", "")
	runID := fs.String("run", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	b, err := io.ReadAll(stdin)
	if err != nil {
		return compare.Within(err, "reading stdin")
	}
	out, err := compare.Renamespace(b, *from, *to, *runID)
	if err != nil {
		return err
	}
	_, err = stdout.Write(out)
	return compare.Within(err, "writing the overlay")
}

// kinds prints the apiVersion and kind of each object of the YAML on stdin, a tab between, each once
func kinds(stdin io.Reader, stdout io.Writer) error {
	b, err := io.ReadAll(stdin)
	if err != nil {
		return compare.Within(err, "reading stdin")
	}
	gvks, err := compare.Kinds(b)
	if err != nil {
		return err
	}
	for _, g := range gvks {
		if _, err := fmt.Fprintf(stdout, "%s\t%s\n", g.APIVersion, g.Kind); err != nil {
			return compare.Within(err, "writing the kinds")
		}
	}
	return nil
}

// dropKinds takes --kinds, a file of apiVersion and kind lines as kinds prints them, and prints the YAML on stdin without the objects of those kinds
func dropKinds(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flags("drop-kinds")
	file := fs.String("kinds", "", "")
	if err := fs.Parse(args); err != nil {
		return compare.Within(err, "reading the flags")
	}
	if *file == "" {
		return compare.Faultf("--kinds is required")
	}
	list, err := os.ReadFile(*file)
	if err != nil {
		return compare.Within(err, "reading --kinds")
	}
	var drop []compare.GVK
	for _, line := range strings.Split(string(list), "\n") {
		if line == "" {
			continue
		}
		v, k, ok := strings.Cut(line, "\t")
		if !ok || v == "" || k == "" {
			return compare.Faultf("--kinds has a line that isnt an apiVersion and a kind, a tab between")
		}
		drop = append(drop, compare.GVK{APIVersion: v, Kind: k})
	}
	b, err := io.ReadAll(stdin)
	if err != nil {
		return compare.Within(err, "reading stdin")
	}
	out, err := compare.DropKinds(b, drop)
	if err != nil {
		return err
	}
	_, err = stdout.Write(out)
	return compare.Within(err, "writing the overlay")
}

// readFact reads a probe's fact file
func readFact(p string) (compare.Fact, error) {
	var f compare.Fact
	err := readJSON(p, &f)
	return f, err
}

// readJSON reads a JSON file into v
func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return compare.Within(err, "reading %s", p)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return compare.Within(err, "decoding %s", p)
	}
	return nil
}

// appendResult appends a result as a JSON line to the results file
func appendResult(p string, r compare.Result) error {
	if p == "" {
		return compare.Faultf("no --out results file")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return compare.Within(err, "opening %s", p)
	}
	if err := json.NewEncoder(f).Encode(r); err != nil {
		_ = f.Close()
		return compare.Within(err, "writing %s", p)
	}
	return compare.Within(f.Close(), "writing %s", p)
}

// readResults reads the results file, one JSON result a line
func readResults(p string) ([]compare.Result, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, compare.Within(err, "opening %s", p)
	}
	defer func() { _ = f.Close() }()
	var out []compare.Result
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; s.Scan(); n++ {
		if strings.TrimSpace(s.Text()) == "" {
			continue
		}
		var r compare.Result
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, compare.Within(err, "decoding line %d of %s", n, p)
		}
		out = append(out, r)
	}
	return out, compare.Within(s.Err(), "reading %s", p)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
