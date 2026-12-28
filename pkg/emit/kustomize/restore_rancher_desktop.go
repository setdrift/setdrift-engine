// writes the step for custom resources of the APIs Rancher Desktop installs with Wasm turned on, cert-manager's and the spin operator's, which another cluster doesnt serve until their CRDs are installed

package kustomize

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
)

// the provenance and labels the step reads, Rancher Desktop's manager and the annotation naming the Addon an object came from, and the labels that give a chart's version
const (
	desktopManager = "rancher-desktop"
	// desktopAddonEvidence is the evidence key provenance gives the Addon that applied an object, k3s's objectset owner annotation
	desktopAddonEvidence = "objectset.rio.cattle.io/owner-name"
	// helmChartLabel is the label a chart's objects carry, <chart>-<version>, by Helm's own convention
	helmChartLabel = "helm.sh/chart"
	// appVersionLabel is the version label cert-manager's CRDs carry
	appVersionLabel = "app.kubernetes.io/version"
	// certManagerChart is cert-manager's chart (cert-manager.io/docs/installation/helm)
	certManagerChart = "oci://quay.io/jetstack/charts/cert-manager"
	// spinOperatorChart and spinOperatorReleases are the spin operator's chart and its release files (spinkube.dev/docs/install/installing-with-helm)
	spinOperatorChart    = "oci://ghcr.io/spinframework/charts/spin-operator"
	spinOperatorReleases = "https://github.com/spinframework/spin-operator/releases"
	// spinKubeInstall is SpinKube's install guide, for the Spin shim on the nodes
	spinKubeInstall = "https://www.spinkube.dev/docs/install/installing-with-helm/"
)

// desktopChart is one of the charts Rancher Desktop installs with Wasm on, its CRDs come from their own Addon (rancher-desktop pkg/rancher-desktop/backend/backendHelper.ts, configureSpinOperator)
type desktopChart struct {
	// the Addon that applies its CRDs, named after the manifest z110-cert-manager.crds.yaml up to the first dot
	addon string
	// the HelmChart in kube-system, its release has the same name
	chart string
	// the name the step uses
	title string
}

// the charts, cert-manager first since the spin operator's webhook needs it
var (
	certManager   = desktopChart{addon: "z110-cert-manager", chart: "cert-manager", title: "cert-manager"}
	spinOperator  = desktopChart{addon: "z120-spin-operator", chart: "spin-operator", title: "the spin operator"}
	desktopCharts = []desktopChart{certManager, spinOperator}
)

// desktopKinds gives back, by api group, the kinds of written custom resources whose CRD Rancher Desktop installed for cert-manager or the spin operator, and which of the charts they need
// those CRDs are the platform's and left out, so the export's objects of them need the CRDs on a cluster that isnt Rancher Desktop with Wasm on
func (d *restoreData) desktopKinds() (map[string][]string, map[string]bool) {
	chartOf := map[string]string{} // the chart each group/kind's CRD came with
	// collecting the group and kind each of Rancher Desktop's CRDs defines
	for _, r := range d.s.GetResources() {
		// invoking isCRD and Platform, theyre defined in kustomize.go, and checking if Rancher Desktop applied the CRD
		if !isCRD(r) || !Platform(r) || r.GetProvenance().GetManager() != desktopManager {
			continue
		}
		addon := r.GetProvenance().GetEvidence()[desktopAddonEvidence]
		// checking which chart's CRDs Addon it came from
		for _, c := range desktopCharts {
			if addon == c.addon {
				m := d.manifests.of(r)
				chartOf[str(m, "spec", "group")+"/"+str(m, "spec", "names", "kind")] = c.chart
			}
		}
	}
	kinds, needs := map[string][]string{}, map[string]bool{}
	// going through what was written for kinds of those CRDs
	for _, w := range d.written {
		// invoking resourceGroupKind for the resource's api group and kind, its defined in platformset.go
		gk := resourceGroupKind(w.resource)
		chart, ok := chartOf[gk.Group+"/"+gk.Kind]
		// checking if one of Rancher Desktop's CRDs defines the kind
		if !ok {
			continue
		}
		needs[chart] = true
		// checking if its not listed already
		if !slices.Contains(kinds[gk.Group], gk.Kind) {
			kinds[gk.Group] = append(kinds[gk.Group], gk.Kind)
		}
	}
	// sorting each group's kinds so the table comes out the same every time
	for g := range kinds {
		kinds[g] = sortedCopy(kinds[g])
	}
	// checking if the spin operator is needed, if so cert-manager is too, its webhook gets its certificate from it
	if needs[spinOperator.chart] {
		needs[certManager.chart] = true
	}
	return kinds, needs
}

// desktopNeeds gives back what a cluster that isnt Rancher Desktop needs installed for the charts from desktopKinds, empty for none
func desktopNeeds(needs map[string]bool) string {
	var out []string
	// naming each chart needed, in install order
	for _, c := range desktopCharts {
		if needs[c.chart] {
			out = append(out, c.title)
		}
	}
	return strings.Join(out, " and ")
}

// desktopChartVersion gives back the version of the chart c Rancher Desktop installed, as the snapshot shows it, empty when it doesnt
// Rancher Desktop serves the chart as <chart>.tgz with no version in the name, so its read from the helm.sh/chart label of the release's objects, or else the version label of its CRDs
func (d *restoreData) desktopChartVersion(c desktopChart) string {
	var fromCRD string
	// looking through Rancher Desktop's objects for the chart's
	for _, r := range d.s.GetResources() {
		ev := r.GetProvenance().GetEvidence()
		// checking if its Rancher Desktop's
		if !Platform(r) || r.GetProvenance().GetManager() != desktopManager {
			continue
		}
		labels := d.manifests.of(r)
		// checking if its an object of the chart's release, if so its label names the chart's version
		if ev["helmChart"] == "kube-system/"+c.chart {
			if v, ok := strings.CutPrefix(str(labels, "metadata", "labels", helmChartLabel), c.chart+"-"); ok && v != "" {
				return v
			}
		}
		// checking if its one of the chart's CRDs with a version label, if so thats the fallback
		if fromCRD == "" && isCRD(r) && ev[desktopAddonEvidence] == c.addon {
			fromCRD = str(labels, "metadata", "labels", appVersionLabel)
		}
	}
	return fromCRD
}

// rancherDesktop writes the step for what the export uses of Rancher Desktop's own additions to k3s, the APIs of its cert-manager and spin operator and its RuntimeClasses
// a new Rancher Desktop cluster with Wasm on has them, any other cluster rejects the custom resources and cant start the Pods until theyre installed
func (d *restoreData) rancherDesktop(p *playbook) {
	kinds, needs := d.desktopKinds()
	// invoking desktopRuntimeUses for the workloads that run with Rancher Desktop's RuntimeClasses, its defined below
	classes, uses := d.desktopRuntimeUses()
	// checking if the export uses none of them, if so theres no step
	if len(kinds) == 0 && len(uses) == 0 {
		return
	}
	p.section("Rancher Desktop's additions")
	// checking if the export has custom resources of its charts' APIs, if so their part comes first
	if len(kinds) > 0 {
		d.desktopAPIs(p, kinds, needs)
	}
	// checking if workloads run with its RuntimeClasses, if so their part follows
	if len(uses) > 0 {
		desktopRuntimes(p, classes, uses)
	}
}

// desktopAPIs writes the part of the step for the export's custom resources of the APIs Rancher Desktop installed for cert-manager and the spin operator
func (d *restoreData) desktopAPIs(p *playbook, kinds map[string][]string, needs map[string]bool) {
	n := 0
	// counting the kinds
	for _, ks := range kinds {
		n += len(ks)
	}
	what := desktopNeeds(needs)
	p.printf("The export has custom resources of %s that Rancher Desktop installs\n"+
		"with Wasm on (%s). Rancher Desktop with Wasm on serves them. Any other\n"+
		"cluster rejects them until their CRDs are installed.\n\n", text.Plural(n, "kind", "kinds"), what)
	p.printf("| API group | Kinds |\n|---|---|\n")
	// writing a table row per api group
	for _, g := range sortedMapKeys(kinds) {
		spans := make([]string, len(kinds[g]))
		// the kinds come from the snapshot, so each is a code span, codeCell is defined in restore_secrets.go
		for i, k := range kinds[g] {
			spans[i] = codeCell(k)
		}
		p.printf("| `%s` | %s |\n", cell(g), strings.Join(spans, ", "))
	}
	p.printf("\n**On any other cluster, install %s first.**\n", what)
	// checking if its for the spin operator, if so cert-manager is there for its webhook
	if needs[spinOperator.chart] {
		p.printf("The spin operator's webhook gets its certificate from cert-manager.\n")
	}
	// invoking desktopVersion for the version Rancher Desktop used, empty when the snapshot shows none or one that isnt a version, its defined below
	v, bad := desktopVersion(d.desktopChartVersion(certManager))
	// invoking certManagerCRDsValue for the value that has the chart install its CRDs, its defined below
	crds := certManagerCRDsValue(v)
	cmd := fmt.Sprintf(`helm --kube-context "$DST" install cert-manager %s -n cert-manager --create-namespace --set %s`, certManagerChart, crds)
	// checking if the snapshot shows the version Rancher Desktop used, if so the command installs the same one, otherwise the latest
	switch {
	case v != "":
		p.printf("Rancher Desktop used cert-manager %s. Its chart installs the same\nCRDs with `%s`.\n\n", v, crds)
		cmd += " --version " + shellWord(v)
	case bad:
		p.printf("The snapshot's cert-manager version isn't a version number, so this\ninstalls the latest. Its chart installs the same CRDs with `%s`.\n\n", crds)
	default:
		p.printf("The snapshot doesn't show which cert-manager version Rancher Desktop\nused. Its chart installs the same CRDs with `%s`.\n\n", crds)
	}
	p.code(cmd)
	// checking if the spin operator is needed, if so its CRDs, executor and chart follow
	if needs[spinOperator.chart] {
		d.spinOperatorInstall(p)
	}
	// checking if theres a platform set, if so it says these objects are in it
	if d.platDir != "" && d.platformObjects > 0 {
		// invoking PlatformName for the set's name, its defined in kustomize.go
		p.printf("These objects are in the %s set only. Once the CRDs are in, apply that\n"+
			"set when you apply the export.\n\n", PlatformName(string(d.cls.Distribution)))
	}
}

// releaseVersion is a release version as charts and labels write it, like v1.22.0, 0.6.1 or 1.2.3-rc.1+k3s1, and nothing else
// TODO merge with chartVersion in restore_k3s.go once #468 lands, its the same pattern
var releaseVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?(\+[0-9A-Za-z.]+)?$`)

// desktopVersion gives back v if its a release version, otherwise empty, and bad when v was there but isnt one
// the version comes from a label, which a crafted or --from-dir snapshot can fill with anything, so only a version reaches the prose, the URL and the commands
func desktopVersion(v string) (string, bool) {
	// checking if its empty or a release version, if so it goes back as it is
	if v == "" || releaseVersion.MatchString(v) {
		return v, false
	}
	return "", true
}

// certManagerCRDsValue gives back the chart value that has cert-manager's chart install its CRDs, crds.enabled=true since v1.15 and installCRDs=true before
// v1.15 added crds.enabled and crds.keep to replace installCRDs (cert-manager.io/docs/releases/release-notes/release-notes-1.15), its chart's values.yaml marks installCRDs deprecated from v1.15.0 and has no crds before
// an empty or unreadable version gets the current one
func certManagerCRDsValue(version string) string {
	var major, minor int
	// checking if the version reads as an older one than v1.15, if so it takes the old value
	if _, err := fmt.Sscanf(strings.TrimPrefix(version, "v"), "%d.%d", &major, &minor); err == nil && major == 1 && minor < 15 {
		return "installCRDs=true"
	}
	return "crds.enabled=true"
}

// spinOperatorInstall writes the spin operator's part of the step, its CRDs, the containerd-shim-spin executor Rancher Desktop creates too, and its chart, as SpinKube installs them
func (d *restoreData) spinOperatorInstall(p *playbook) {
	// invoking desktopVersion for the version Rancher Desktop used, empty when the snapshot shows none or one that isnt a version, its defined below
	v, bad := desktopVersion(d.desktopChartVersion(spinOperator))
	// the release files, of the version Rancher Desktop used or the latest
	files := spinOperatorReleases + "/latest/download/"
	helm := fmt.Sprintf(`helm --kube-context "$DST" install spin-operator %s -n spin-operator --create-namespace --wait`, spinOperatorChart)
	// checking if the snapshot shows the version Rancher Desktop used, if so the commands install the same one
	p.printf("Then install the spin operator's CRDs, the `containerd-shim-spin`\n" +
		"executor SpinApps use by default, and its chart.")
	switch {
	case v != "":
		p.printf(" Rancher Desktop used\nversion %s.\n\n", v)
		files = spinOperatorReleases + "/download/v" + strings.TrimPrefix(v, "v") + "/"
		helm += " --version " + shellWord(v)
	case bad:
		p.printf(" The snapshot's version isn't\na version number, so these install the latest.\n\n")
	default:
		p.printf(" The snapshot doesn't show\nwhich version Rancher Desktop used.\n\n")
	}
	p.code(
		`kubectl --context "$DST" apply -f `+shellWord(files+"spin-operator.crds.yaml"),
		`kubectl --context "$DST" apply -f `+shellWord(files+"spin-operator.shim-executor.yaml"),
		helm)
	p.printf("SpinApps run only on nodes with the Spin shim, which Rancher Desktop\n"+
		"ships itself. SpinKube's runtime class manager installs it, see\n"+
		"[installing with Helm](%s).\n\n", spinKubeInstall)
}

// desktopRuntimeAddon is the Addon Rancher Desktop writes a RuntimeClass to for each containerd shim it installs, named and handled as the shim, like spin (rancher-desktop pkg/rancher-desktop/backend/backendHelper.ts, configureRuntimeClasses)
// SpinKube's runtime class manager names its class for the Spin shim wasmtime-spin-v2 with the same handler spin (spin-operator's spin-operator.runtime-class.yaml)
const desktopRuntimeAddon = "z100-runtimes"

// podSpecPaths are where a written object holds its Pod spec, a Pod's own, a workload's template and a CronJob's job template
var podSpecPaths = [][]string{{"spec"}, {"spec", "template", "spec"}, {"spec", "jobTemplate", "spec", "template", "spec"}}

// desktopRuntimeUses gives back Rancher Desktop's RuntimeClasses the export's workloads run with, by name with their handler, and by class the workloads that use it, as Kind namespace/name
// those classes are the platform's and left out, and another cluster has none of them, so the Pods dont start there
func (d *restoreData) desktopRuntimeUses() (map[string]string, map[string][]string) {
	classes := map[string]string{}
	// collecting Rancher Desktop's RuntimeClasses and their handlers
	for _, r := range d.s.GetResources() {
		// checking if its a RuntimeClass of Rancher Desktop's runtimes Addon
		if r.Kind != "RuntimeClass" || !Platform(r) || r.GetProvenance().GetManager() != desktopManager || r.GetProvenance().GetEvidence()[desktopAddonEvidence] != desktopRuntimeAddon {
			continue
		}
		classes[r.Name] = str(d.manifests.of(r), "handler")
	}
	uses := map[string][]string{}
	// checking if theres none, if so no workload can use one
	if len(classes) == 0 {
		return classes, uses
	}
	// going through what was written for a Pod spec that names one of them
	for _, w := range d.written {
		m := d.manifests.of(w.resource)
		// looking in each place a Pod spec can be
		for _, path := range podSpecPaths {
			name := str(m, append(slices.Clone(path), "runtimeClassName")...)
			// checking if it names one of Rancher Desktop's classes
			if _, ok := classes[name]; ok {
				r := w.resource
				// the name comes from the snapshot, so its a code span, codeCell is defined in restore_secrets.go
				uses[name] = append(uses[name], textCell(r.Kind)+" "+codeCell(r.Namespace+"/"+r.Name))
				break
			}
		}
	}
	return classes, uses
}

// desktopRuntimes writes the part of the step for the workloads that run with Rancher Desktop's RuntimeClasses, which another cluster lacks
func desktopRuntimes(p *playbook, classes map[string]string, uses map[string][]string) {
	names := sortedMapKeys(uses)
	p.printf("Workloads in the export run with %s that Rancher Desktop\n"+
		"creates for the containerd shims it ships (its %s Addon). Another\n"+
		"cluster has none of them, so those Pods don't start there.\n\n",
		text.Plural(len(names), "RuntimeClass", "RuntimeClasses"), desktopRuntimeAddon)
	p.printf("| RuntimeClass | Handler | Used by |\n|---|---|---|\n")
	// writing a table row per class
	for _, n := range names {
		p.printf("| `%s` | `%s` | %s |\n", cell(n), cell(classes[n]), strings.Join(sortedCopy(uses[n]), ", "))
	}
	p.printf("\n**On any other cluster, install the shims on the nodes, then create the\n" +
		"classes.** A class's handler must be the shim's runtime name in the nodes'\n" +
		"containerd config.\n\n")
	var lines []string
	// writing a RuntimeClass manifest per class, with the same name and handler
	for i, n := range names {
		// checking if its not the first, if so a document separator comes first
		if i > 0 {
			lines = append(lines, "---")
		}
		lines = append(lines, "apiVersion: node.k8s.io/v1", "kind: RuntimeClass", "metadata:", "  name: "+yamlString(n), "handler: "+yamlString(classes[n]))
	}
	p.code(append(append([]string{`kubectl --context "$DST" apply -f - <<'EOF'`}, lines...), "EOF")...)
	// checking if the Spin class is among them, if so the step says how SpinKube names its own
	if _, ok := uses["spin"]; ok {
		p.printf("For Spin, SpinKube's runtime class manager installs the shim, see\n"+
			"[installing with Helm](%s). It names its own class `wasmtime-spin-v2`,\n"+
			"with the same `spin` handler. Create `spin` as above, or change the\n"+
			"workloads' `runtimeClassName` to `wasmtime-spin-v2`.\n\n", spinKubeInstall)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
