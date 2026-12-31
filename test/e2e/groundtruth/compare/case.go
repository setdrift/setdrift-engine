// reads and checks the ground-truth cases, each a case.yaml under cases/ with the manifest it applies

// Package compare is the ground-truth suite's oracle side, it loads cases, expands their runs, normalizes what the clouds built and compares the two sides
// it never imports anything else of setdrift-engine, oracle_guard_test.go in the directory above holds it to that
package compare

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// Case is one case.yaml, a manifest applied on a source cluster, what the cloud should build for it, and what a translation should build on each target
type Case struct {
	// ID names the case, its category and name, like lb/aks-internal, and is its directory under cases/
	ID string `json:"id"`
	// Phase is the build phase the case belongs to, like 1 or 1b
	Phase string `json:"phase"`
	// Covers are the inventory ids and families the case proves, checked by the completeness gate
	Covers []string `json:"covers"`
	// Members are the families a group in Covers stands for, a case covering a group runs each of them
	Members []string `json:"members,omitempty"`
	// Source is where the manifest is applied first
	Source Source `json:"source"`
	// Probe is the registered probe that reads what the cloud built, the same one runs on the target
	Probe string `json:"probe"`
	// Reads says in words what is read from each cloud, the source's and the target's, every case has both
	Reads Reads `json:"reads"`
	// TargetProbe is another probe for the target, when what the target shows is read another way, like the IngressClass a translated Ingress names
	TargetProbe string `json:"targetProbe,omitempty"`
	// Expect is the hand-written answer with the evidence it rests on
	Expect Expect `json:"expect"`
	// Translate says which targets the export is translated for, and how
	Translate *Translate `json:"translate,omitempty"`
	// Meaning is how the target's fact is judged, same, declared-loss, expected or source-only
	Meaning string `json:"meaning"`
	// Compare are the fact fields meaning same compares, exposure when empty
	Compare []string `json:"compare,omitempty"`
	// Loss is the one difference a declared-loss case expects, and the words translate's README must say about it
	Loss *Loss `json:"loss,omitempty"`
	// Export is a check of the export's own files against the source fact, for the cases about reading the source
	Export *ExportCheck `json:"export,omitempty"`
	// Also are more runs of the case with other translate args and their meaning, like a second mode
	Also []map[string]any `json:"also,omitempty"`
	// Variants are versions of the case on another cloud, manifest or setting, each with its own reads, meaning and evidence
	Variants []map[string]any `json:"variants,omitempty"`
	// Unscheduled says why the runner doesnt run the case yet, set by the loader for a case with no phase, whose probe the runner may not have
	Unscheduled string `json:"-"`
	// Dir is the case's directory, set by the loader
	Dir string `json:"-"`
}

// Reads says in words what a case reads from each cloud
type Reads struct {
	// Source is what is read from the source cloud
	Source []string `json:"source"`
	// Target is what is read from each target cloud
	Target []string `json:"target"`
}

// Values is an expected fact by field, each value a string, a list or another value written as its compact JSON, like ["app"]
type Values map[string]string

// UnmarshalJSON reads a fact whose values may be strings, numbers, booleans or lists, a string as it is and any other as its compact JSON
func (v *Values) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := Values{}
	for k, m := range raw {
		var s string
		if err := json.Unmarshal(m, &s); err == nil {
			out[k] = s
			continue
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, m); err != nil {
			return err
		}
		out[k] = buf.String()
	}
	*v = out
	return nil
}

// Source is the cluster a case applies its manifest on first
type Source struct {
	// Cloud is aws, azure or gcp
	Cloud string `json:"cloud"`
	// Cluster is which cluster of the cloud, fixture (the default) or a per-run one, auto-mode, autopilot, aks-automatic or aks-standard
	Cluster string `json:"cluster,omitempty"`
	// Needs are the capabilities the cluster must have on, a case is skipped with the reason when one is off
	Needs []string `json:"needs,omitempty"`
	// Manifest is the file applied, relative to the case's directory
	Manifest string `json:"manifest"`
	// Object is what the probe reads, kind/name in the case's namespace, like service/shop
	Object string `json:"object"`
}

// Expect is the hand-written answer, never one setdrift wrote
type Expect struct {
	// Source is the fact the source cloud must show, by field
	Source Values `json:"source,omitempty"`
	// Target is the fact each target must show, for meaning expected
	Target Values `json:"target,omitempty"`
	// Options is the fact each target must show for each choice of a decision
	Options map[string]map[string]string `json:"options,omitempty"`
	// Evidence is where the answer comes from, a docs URL with its read date or a controller's repo@tag path:line
	Evidence []string `json:"evidence"`
}

// Translate says how the source's export is translated
type Translate struct {
	// Targets are the platforms translated for, eks, aks or gke, with a variant after a slash, like eks/auto-mode
	Targets []string `json:"targets"`
	// TargetNeeds are capabilities a target cluster must have on, by target, the run for that target is skipped when one is off
	TargetNeeds map[string][]string `json:"targetNeeds,omitempty"`
	// Args are more flags for setdrift translate, like --mode match
	Args []string `json:"args,omitempty"`
	// Decisions are the decisions the case answers, each option a run of its own, {ns} in a feature is the case's namespace
	Decisions map[string][]string `json:"decisions,omitempty"`
	// Answers are the decisions the case answers one way on every run, as its source shows them, {ns} as in Decisions,
	// so translate never takes a default for the case with nobody choosing, they make no runs of their own
	Answers map[string]string `json:"answers,omitempty"`
	// AutomaticSkip says why the case's Automatic runs, see Siblings, cant run, empty when they can, a reason is listed in the plan and results
	AutomaticSkip string `json:"automaticSkip,omitempty"`
}

// Loss is the one difference a declared-loss case expects on the target
type Loss struct {
	// Field is the fact field that differs
	Field string `json:"field"`
	// Readme is words the translation's README must hold about it
	Readme string `json:"readme"`
	// Target is the value the target cloud builds for the field instead, like false for a Private Link service it cant make
	Target string `json:"target"`
}

// ExportCheck is a check that the export says what the source cloud says
type ExportCheck struct {
	// File is the export's file, relative to the cluster's directory in the export, a glob
	File string `json:"file"`
	// Contains are fact fields whose source values the file must hold, without regard to case
	Contains []string `json:"contains"`
}

// the meanings a case can take
const (
	MeaningSame         = "same"
	MeaningDeclaredLoss = "declared-loss"
	MeaningExpected     = "expected"
	MeaningSourceOnly   = "source-only"
)

// the clusters a case can run on, fixture is the standing one, the rest are made and deleted per run
var clusters = []string{"fixture", "auto-mode", "autopilot", "aks-automatic", "aks-standard"}

// unswept are the clusters a case cant run on yet, since no sweep deletes what the cloud builds for them, see lib/sweep.sh
// aks-automatic is swept with itself, it's made per run by aks.sh in setdrift-e2e-testing-rg with a node resource group of its own,
// setdrift-e2e-node-<run>, which AKS deletes with the cluster and aks.sh checks is gone, so nothing Azure builds for a case outlives it
var unswept = []string{"aks-standard"}

// the targets a translation can be for, aks/automatic is translated with --to aks, AKS has no variant of its own for Automatic
var targets = []string{"eks", "eks/standard", "eks/auto-mode", "aks", "aks/automatic", "gke", "gke/autopilot"}

// the phases cases are built in, from design.md
var phases = []string{"1", "1b", "2", "3", "4", "5", "6", "7", "8"}

var (
	idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*/[a-z0-9]+(-[a-z0-9]+)*$`)
	// either may go on with a note after the date or the line, like ", the only value", as the cases' format allows
	urlEvidence    = regexp.MustCompile(`^https://\S+ read (\d{4}-\d{2}-\d{2})(\D.*)?$`)
	sourceEvidence = regexp.MustCompile(`^[\w.-]+/[\w.-]+@v?[\w.-]+ \S+:\d+(\D.*)?$`)
	// a feature is a prefix and what it's for, like exposure/{ns}/shop, or a decision asked once a translation, like load-balancer-class
	featurePattern = regexp.MustCompile(`^[a-z-]+(/|$)`)
	needPattern    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	objectPattern  = regexp.MustCompile(`^[a-z.]+/[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	errNoEvidence  = Faultf("has no evidence, a case without evidence doesnt load")
)

// CheckEvidence takes one evidence line and says why it isnt pinned, nil when it is
// a docs URL needs the date it was read, a source line needs repo@tag and path:line, so a reader can find exactly what was read
func CheckEvidence(e string, now time.Time) error {
	if m := urlEvidence.FindStringSubmatch(e); m != nil {
		d, err := time.Parse("2006-01-02", m[1])
		if err != nil {
			return Faultf("evidence %q has a read date that isnt a date", e)
		}
		// checking if the read date is after today, if so it was never read
		if d.After(now) {
			return Faultf("evidence %q was read in the future", e)
		}
		return nil
	}
	if sourceEvidence.MatchString(e) {
		return nil
	}
	return Faultf("evidence %q is neither a docs URL with \"read YYYY-MM-DD\" nor owner/repo@tag path:line", e)
}

// EvidenceDate takes an evidence line and gives back its read date, zero for a source line, which is pinned by its tag
func EvidenceDate(e string) time.Time {
	if m := urlEvidence.FindStringSubmatch(e); m != nil {
		d, _ := time.Parse("2006-01-02", m[1])
		return d
	}
	return time.Time{}
}

// LoadCases takes the cases directory and reads every case.yaml under it, failing on the first that doesnt check
func LoadCases(dir string, now time.Time) ([]*Case, error) {
	var out []*Case
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return Within(err, "walking %s", p)
		}
		if d.IsDir() || d.Name() != "case.yaml" {
			return nil
		}
		c, err := LoadCase(p, now)
		if err != nil {
			return err
		}
		// checking that the case sits in the directory its id names, so ids stay unique
		rel, _ := filepath.Rel(dir, filepath.Dir(p))
		if filepath.ToSlash(rel) != c.ID {
			return Faultf("%s: id %s isnt its directory %s", p, c.ID, filepath.ToSlash(rel))
		}
		out = append(out, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// LoadCase takes a case.yaml path and reads and checks it
func LoadCase(p string, now time.Time) (*Case, error) {
	// a probe field that declares no source fails every case, so a new field is never judged by default
	if err := CheckProbes(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, Within(err, "reading %s", p)
	}
	var c Case
	// a case with a phase is read strictly, so a misspelled field fails, the cases' format grows by phase, so an unscheduled one may hold fields the runner doesnt read yet
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, Within(err, "decoding %s", p)
	}
	if c.Phase != "" {
		c = Case{}
		// the loose read above passed, so a strict one that fails met a field a case doesnt have, or one given twice
		if err := yaml.UnmarshalStrict(b, &c); err != nil {
			return nil, Faultf("%s holds an unknown field, or a field twice", p)
		}
	}
	c.Dir = filepath.Dir(p)
	if err := c.check(now); err != nil {
		return nil, Within(err, "%s", p)
	}
	return &c, nil
}

// check takes today and says what is wrong with the case, every rule of design.md that a file can show
func (c *Case) check(now time.Time) error {
	if !idPattern.MatchString(c.ID) {
		return Faultf("id %q isnt category/name in lowercase", c.ID)
	}
	if err := c.checkShape(now); err != nil {
		return err
	}
	if err := c.checkCopied(); err != nil {
		return err
	}
	if err := c.checkSelfRead(); err != nil {
		return err
	}
	// a case with no phase is written in the cases' format but not scheduled, its probe or kinds may be ones the runner doesnt have yet
	if c.Phase == "" {
		c.Unscheduled = "it has no phase, so the runner doesnt run it yet"
		return nil
	}
	if !slices.Contains(phases, c.Phase) {
		return Faultf("phase %q isnt one of %v", c.Phase, phases)
	}
	if len(c.Covers) == 0 {
		return Faultf("covers nothing")
	}
	for _, cv := range c.Covers {
		// checking if a cover is a group, if so the case must list the members it runs
		if strings.Contains(cv, "*") && len(c.Members) == 0 {
			return Faultf("covers group %s but lists no members it runs", cv)
		}
	}
	if err := c.Source.check(c.Dir); err != nil {
		return err
	}
	p, ok := Probes[c.Probe]
	if !ok {
		return Faultf("probe %q isnt registered", c.Probe)
	}
	if len(c.Expect.Evidence) == 0 {
		return errNoEvidence
	}
	for _, e := range c.Expect.Evidence {
		if err := CheckEvidence(e, now); err != nil {
			return err
		}
	}
	if len(c.Expect.Source) == 0 {
		return Faultf("expects nothing of the source, the source probe is what makes it ground truth")
	}
	if err := fieldsOf(c.Probe, p, c.Expect.Source); err != nil {
		return err
	}
	tp := c.TargetProbeName()
	tpr, ok := Probes[tp]
	if !ok {
		return Faultf("target probe %q isnt registered", tp)
	}
	for _, m := range append([]map[string]string{c.Expect.Target}, optionFacts(c)...) {
		if err := fieldsOf(tp, tpr, m); err != nil {
			return err
		}
	}
	if err := c.checkProvisions(); err != nil {
		return err
	}
	if c.TargetProbe != "" && c.Meaning == MeaningSame {
		return Faultf("compares the same fields of two different probes, use meaning expected with a target probe")
	}
	return c.checkMeaning()
}

// checkShape says what is wrong with the fields every case has, scheduled or not, the format cases_test.go in the directory above loads
// what it covers, the source cloud and manifest, what is read from each cloud, the source fact, a meaning, translate targets unless source-only, and pinned evidence
func (c *Case) checkShape(now time.Time) error {
	if len(c.Covers) == 0 {
		return Faultf("covers nothing")
	}
	if !slices.Contains([]string{"aws", "azure", "gcp"}, c.Source.Cloud) {
		return Faultf("source cloud %q isnt aws, azure or gcp", c.Source.Cloud)
	}
	if c.Source.Manifest == "" || filepath.IsAbs(c.Source.Manifest) || strings.Contains(c.Source.Manifest, "..") {
		return Faultf("manifest %q must be a file in the case's directory", c.Source.Manifest)
	}
	if c.Probe == "" {
		return Faultf("names no probe")
	}
	// a source-only case reads no target
	if len(c.Reads.Source) == 0 || (len(c.Reads.Target) == 0) != (c.Meaning == MeaningSourceOnly) {
		return Faultf("reads.source and reads.target say what is read from each cloud, each is needed, and a source-only case reads no target")
	}
	if len(c.Expect.Source) == 0 {
		return Faultf("expects nothing of the source, the source probe is what makes it ground truth")
	}
	if !slices.Contains([]string{MeaningSame, MeaningDeclaredLoss, MeaningExpected, MeaningSourceOnly}, c.Meaning) {
		return Faultf("meaning %q isnt same, declared-loss, expected or source-only", c.Meaning)
	}
	// a source-only case reads no target, so an answer about one would never be read, scheduled or not
	if c.Meaning == MeaningSourceOnly && (c.Translate != nil || c.TargetProbe != "" || c.hasTargetFacts()) {
		return Faultf("is source-only, so it takes no translate, targetProbe, expect.target or expect.options")
	}
	if c.Meaning != MeaningSourceOnly && (c.Translate == nil || len(c.Translate.Targets) == 0) {
		return Faultf("meaning %q needs translate targets", c.Meaning)
	}
	if len(c.Expect.Evidence) == 0 {
		return errNoEvidence
	}
	for _, e := range c.Expect.Evidence {
		if err := CheckEvidence(e, now); err != nil {
			return err
		}
	}
	return nil
}

// fieldsOf says whether every field of an expected fact is one the probe reads
func fieldsOf(name string, p Probe, m map[string]string) error {
	for f := range m {
		if !p.Has(f) {
			return Faultf("field %s isnt one probe %s reads, it reads %v", f, name, p.Names())
		}
	}
	return nil
}

// hasTargetFacts says whether the case writes an answer about a target
func (c *Case) hasTargetFacts() bool { return len(c.Expect.Target) > 0 || len(c.Expect.Options) > 0 }

// optionFacts gives back the expected fact of each decision option
func optionFacts(c *Case) []map[string]string {
	var out []map[string]string
	for _, m := range c.Expect.Options {
		out = append(out, m)
	}
	return out
}

// checkProvisions says what is wrong with where a case runs a probe that has the cluster build a disk
// it runs only as a targetProbe on setdrift-fixture, where run.sh tears the disk down and checks it went,
// and the fixture's own CSI identity builds it in the fixture's own MC_ group, which the sweep reaches
func (c *Case) checkProvisions() error {
	if Probes[c.Probe].Provisions {
		return Faultf("probe %s has the cluster build a disk, so it runs only as a targetProbe, on setdrift-fixture", c.Probe)
	}
	if !Probes[c.TargetProbeName()].Provisions || c.Translate == nil {
		return nil
	}
	for _, t := range c.Translate.Targets {
		if TargetCloud(t) != "azure" || TargetCluster(t) != "fixture" {
			return Faultf("target probe %s has the cluster build a disk, so it runs only on setdrift-fixture, not on %s", c.TargetProbeName(), t)
		}
	}
	return nil
}

// TargetProbeName gives back the probe run on each target, the case's probe unless it names another
func (c *Case) TargetProbeName() string {
	if c.TargetProbe != "" {
		return c.TargetProbe
	}
	return c.Probe
}

// checkMeaning says what is wrong with the case's meaning and what it needs for it
func (c *Case) checkMeaning() error {
	if c.Meaning == MeaningSourceOnly {
		return c.checkExport()
	}
	if c.Translate == nil || len(c.Translate.Targets) == 0 {
		return Faultf("meaning %q needs translate targets", c.Meaning)
	}
	for _, t := range c.Translate.Targets {
		if !slices.Contains(targets, t) {
			return Faultf("target %q isnt one of %v", t, targets)
		}
	}
	for t, needs := range c.Translate.TargetNeeds {
		if !slices.Contains(c.Translate.Targets, t) {
			return Faultf("targetNeeds names %s, which isnt a target", t)
		}
		for _, n := range needs {
			if !needPattern.MatchString(n) {
				return Faultf("target need %q isnt a capability name", n)
			}
		}
	}
	for f, opts := range c.Translate.Decisions {
		if !featurePattern.MatchString(f) || len(opts) == 0 {
			return Faultf("decision %q needs a feature and options", f)
		}
		for _, o := range opts {
			if _, ok := c.Expect.Options[o]; !ok {
				return Faultf("decision %s option %s has no expected target fact under expect.options", f, o)
			}
		}
	}
	for f, o := range c.Translate.Answers {
		if !featurePattern.MatchString(f) || o == "" {
			return Faultf("answer %q needs a feature and an option", f)
		}
		if _, ok := c.Translate.Decisions[f]; ok {
			return Faultf("%s is both a decision and an answer, its options are runs of their own, so give it in one", f)
		}
	}
	if len(c.Translate.Decisions) > 1 {
		return Faultf("answers more than one decision, options of one decision are compared against expect.options, split the case")
	}
	switch c.Meaning {
	case MeaningSame:
		if c.Loss != nil {
			return Faultf("is same but declares a loss")
		}
	case MeaningDeclaredLoss:
		if c.Loss == nil || c.Loss.Field == "" || c.Loss.Readme == "" || c.Loss.Target == "" {
			return Faultf("is declared-loss but has no loss field, readme words and target value")
		}
		if !Probes[c.Probe].Has(c.Loss.Field) {
			return Faultf("loss field %s isnt one probe %s reads", c.Loss.Field, c.Probe)
		}
	case MeaningExpected:
		if len(c.Expect.Target) == 0 && len(c.Translate.Decisions) == 0 {
			return Faultf("is expected but has no expect.target")
		}
	default:
		return Faultf("meaning %q isnt same, declared-loss, expected or source-only", c.Meaning)
	}
	for _, f := range c.Compare {
		if !Probes[c.Probe].Has(f) {
			return Faultf("compare field %s isnt one probe %s reads", f, c.Probe)
		}
	}
	return c.checkExport()
}

// checkExport says what is wrong with the case's export check
func (c *Case) checkExport() error {
	if c.Export == nil {
		return nil
	}
	if c.Export.File == "" || len(c.Export.Contains) == 0 {
		return Faultf("export check needs a file and fields it contains")
	}
	for _, f := range c.Export.Contains {
		if !Probes[c.Probe].Has(f) {
			return Faultf("export check field %s isnt one probe %s reads", f, c.Probe)
		}
	}
	return nil
}

// check takes the case's directory and says what is wrong with its source
func (s *Source) check(dir string) error {
	if !slices.Contains([]string{"aws", "azure", "gcp"}, s.Cloud) {
		return Faultf("source cloud %q isnt aws, azure or gcp", s.Cloud)
	}
	if s.Cluster == "" {
		s.Cluster = "fixture"
	}
	if !slices.Contains(clusters, s.Cluster) {
		return Faultf("source cluster %q isnt one of %v", s.Cluster, clusters)
	}
	if slices.Contains(unswept, s.Cluster) {
		return Faultf("source cluster %q has no sweep yet, so what Azure builds for it would be left behind", s.Cluster)
	}
	for _, n := range s.Needs {
		if !needPattern.MatchString(n) {
			return Faultf("need %q isnt a capability name", n)
		}
	}
	if s.Manifest == "" || filepath.IsAbs(s.Manifest) || strings.Contains(s.Manifest, "..") {
		return Faultf("manifest %q must be a file in the case's directory", s.Manifest)
	}
	b, err := os.ReadFile(filepath.Join(dir, s.Manifest)) //#nosec G304 -- a file of the case's own directory
	if err != nil {
		return Within(err, "reading the manifest")
	}
	if err := CheckSourceManifest(b); err != nil {
		return Within(err, "manifest %s", s.Manifest)
	}
	if !objectPattern.MatchString(s.Object) {
		return Faultf("object %q isnt kind/name", s.Object)
	}
	return nil
}

// checkCopied refuses an expected source class the manifest itself sets, the probe would only read it back, so checking it proves nothing
// a class is expected only where the cluster gives it, like the AWS Load Balancer Controller's webhook, or none where nothing should
func (c *Case) checkCopied() error {
	want, ok := c.Expect.Source["class"]
	if !ok {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(c.Dir, c.Source.Manifest)) //#nosec G304 -- a file of the case's own directory
	if err != nil {
		return Within(err, "reading the manifest")
	}
	for _, doc := range splitDocs(b) {
		var o struct {
			Spec struct {
				LoadBalancerClass string `json:"loadBalancerClass"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return Within(err, "decoding manifest %s", c.Source.Manifest)
		}
		if o.Spec.LoadBalancerClass != "" {
			return Faultf("expect.source class %s proves nothing, the manifest sets class %s itself, take it out", want, o.Spec.LoadBalancerClass)
		}
	}
	return nil
}

// judgedTarget gives back each target field the case judges and how, by expect.target or expect.options, or by meaning same or declared-loss's compare
// or loss.field, the case's own or an also run's, one the probe reads but the case doesnt judge is still in the fact, recorded, results.tsv prints it
func (c *Case) judgedTarget() map[string]string {
	judged := map[string]string{}
	for f := range c.Expect.Target {
		judged[f] = "expect.target"
	}
	for o, m := range c.Expect.Options {
		for f := range m {
			judged[f] = "expect.options." + o
		}
	}
	meanings := []string{c.Meaning}
	for _, a := range c.Also {
		if m, ok := a["meaning"].(string); ok {
			meanings = append(meanings, m)
		}
	}
	for _, m := range meanings {
		if m != MeaningSame && m != MeaningDeclaredLoss {
			continue
		}
		for _, f := range c.CompareFields() {
			judged[f] = "meaning " + m + "'s compare"
		}
		if m == MeaningDeclaredLoss && c.Loss != nil {
			judged[c.Loss.Field] = "loss.field"
		}
	}
	return judged
}

// checkSelfRead refuses a judged target field unless its probe declares it observed, read from the cloud's API, written by a controller,
// observed on a node or answered by the cluster, see Observed in probes.go, so a field read back from an object the run applied, the translation's claim,
// class or Service, or one the harness fills in itself, is never judged, judging it grades SetDrift by its own output, and a field of no declared source fails closed
func (c *Case) checkSelfRead() error {
	tp := c.TargetProbeName()
	p, ok := Probes[tp]
	if !ok {
		return nil
	}
	judged := c.judgedTarget()
	var bad []string
	for _, f := range slices.Sorted(maps.Keys(judged)) {
		if s, has := p.Fields[f]; has && !s.Observed() {
			bad = append(bad, judged[f]+" "+f+" ("+string(s)+")")
		}
	}
	if len(bad) > 0 {
		return Faultf("judges the target by %s, which probe %s doesnt observe, it reads them back from the objects the run applied from the translation, or fills them in itself, "+
			"so judging them grades SetDrift by its own output, judge what the cloud or the cluster built instead, or leave them out, recorded, not judged", strings.Join(bad, ", "), tp)
	}
	return nil
}

// CompareFields gives back the fields meaning same compares
func (c *Case) CompareFields() []string {
	if len(c.Compare) > 0 {
		return c.Compare
	}
	return []string{"exposure"}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
