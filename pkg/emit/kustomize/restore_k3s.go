// writes the step for custom resources of the APIs k3s installs with its own Traefik, which a cluster that isnt k3s doesnt serve until Traefik's CRDs are installed

package kustomize

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
)

// the evidence provenance gives the objects of k3s's own Helm releases, the HelmChart that installed them, and the HelmChart k3s installs Traefik's CRDs with
const (
	k3sChartEvidence = "helmChart"
	k3sTraefikCRD    = "kube-system/traefik-crd"
	// k3sGatewayCRD is the HelmChart newer k3s installs the Gateway API's CRDs with, older releases install them with traefik-crd
	k3sGatewayCRD = "kube-system/gateway-api-crd"
	// traefikRepo is Traefik's own chart repository, k3s repackages its chart
	traefikRepo = "https://traefik.github.io/charts"
	// gatewayGroup is the Gateway API's group, Traefik's chart installs its CRDs too
	gatewayGroup = "gateway.networking.k8s.io"
)

// k3sTraefikKinds gives back, by api group, the kinds of written custom resources whose CRD k3s installed with its traefik-crd or gateway-api-crd chart
// those CRDs are the platform's and left out, so the export's objects of them need Traefik's CRDs on a cluster that isnt k3s
func (d *restoreData) k3sTraefikKinds() map[string][]string {
	charted := map[string]bool{} // keyed by group/kind
	// collecting the group and kind each of k3s's traefik-crd and gateway-api-crd CRDs defines
	for _, r := range d.s.GetResources() {
		chart := r.GetProvenance().GetEvidence()[k3sChartEvidence]
		// invoking isCRD and Platform, theyre defined in kustomize.go, and checking if k3s's traefik-crd or gateway-api-crd chart installed the CRD
		if !isCRD(r) || !Platform(r) || r.GetProvenance().GetManager() != "k3s" || (chart != k3sTraefikCRD && chart != k3sGatewayCRD) {
			continue
		}
		// invoking of for the decoded manifest and str to read the group and kind, theyre defined in manifest.go
		m := d.manifests.of(r)
		charted[str(m, "spec", "group")+"/"+str(m, "spec", "names", "kind")] = true
	}
	out := map[string][]string{}
	// going through what was written for kinds of those CRDs
	for _, w := range d.written {
		// invoking resourceGroupKind for the resource's api group and kind, its defined in platformset.go
		gk := resourceGroupKind(w.resource)
		// checking if a k3s CRD defines the kind and its not listed already
		if charted[gk.Group+"/"+gk.Kind] && !slices.Contains(out[gk.Group], gk.Kind) {
			out[gk.Group] = append(out[gk.Group], gk.Kind)
		}
	}
	// sorting each group's kinds so the table comes out the same every time
	for g := range out {
		out[g] = sortedCopy(out[g])
	}
	return out
}

// k3sChartVersion gives back the version of k3s's HelmChart kube-system/name as k3s packaged it (40.1.4+up40.1.0) and the upstream chart's (40.1.0), empty when the snapshot doesnt show it
// k3s points the HelmChart at the chart file it serves, named <chart>-<version>.tgz, and names the upstream version after +up
func (d *restoreData) k3sChartVersion(name string) (k3s, upstream string) {
	// looking for the HelmChart in the snapshot
	for _, r := range d.s.GetResources() {
		// checking if its k3s's HelmChart by that name
		if r.Kind != "HelmChart" || r.Namespace != "kube-system" || r.Name != name || r.GetProvenance().GetManager() != "k3s" {
			continue
		}
		m := d.manifests.of(r)
		k3s = str(m, "spec", "version")
		// checking if the chart names no version, if so its file name does
		if k3s == "" {
			file := path.Base(str(m, "spec", "chart"))
			// checking if its a chart file named for the chart, if so whats between is the version
			if v, ok := strings.CutPrefix(strings.TrimSuffix(file, ".tgz"), name+"-"); ok && strings.HasSuffix(file, ".tgz") {
				k3s = v
			}
		}
	}
	upstream = k3s
	// checking if k3s names the upstream version, if so thats Traefik's own chart's
	if _, up, ok := strings.Cut(k3s, "+up"); ok {
		upstream = up
	}
	return k3s, upstream
}

// k3sTraefik writes the step for the export's custom resources of the APIs k3s installed with its traefik-crd chart, Traefik's own and the Gateway API's
// a new k3s cluster serves them, any other cluster rejects them until Traefik, or the Gateway API, is installed
func (d *restoreData) k3sTraefik(p *playbook) {
	kinds := d.k3sTraefikKinds()
	// checking if the export has none of them, if so theres no step
	if len(kinds) == 0 {
		return
	}
	n := 0
	// counting the kinds
	for _, ks := range kinds {
		n += len(ks)
	}
	p.section("Traefik's APIs")
	p.printf("The export has custom resources of %s that k3s installs with its own\n"+
		"Traefik (its traefik-crd chart, and gateway-api-crd from k3s 1.37). A new\n"+
		"k3s cluster serves them. Any other cluster rejects them until their CRDs\n"+
		"are installed.\n\n", text.Plural(n, "kind", "kinds"))
	p.printf("| API group | Kinds |\n|---|---|\n")
	// writing a table row per api group
	for _, g := range sortedMapKeys(kinds) {
		p.printf("| `%s` | %s |\n", cell(g), cell(strings.Join(kinds[g], ", ")))
	}
	p.printf("\n")
	k3s, upstream := d.k3sChartVersion("traefik-crd")
	// invoking traefikNeeds for what to install, its defined below
	what := traefikNeeds(kinds)
	p.printf("**On a cluster that isn't k3s, install %s first.**\n", what)
	cmd := fmt.Sprintf(`helm --kube-context "$DST" install traefik traefik --repo %s -n traefik --create-namespace`, traefikRepo)
	// checking if the snapshot shows the chart version k3s used, if so the command installs the same one
	if k3s != "" {
		p.printf("k3s used traefik-crd %s, which is Traefik's own chart %s.\n"+
			"That chart installs the same CRDs", k3s, upstream)
		cmd += " --version " + text.ShellQuote(upstream)
	} else {
		p.printf("The snapshot doesn't show which chart version k3s used. Traefik's own\n" +
			"chart installs the same CRDs")
	}
	p.printf(", the Gateway API's too.\n\n")
	p.code(cmd)
	// invoking k3sTraefikValues for what k3s set in its traefik chart's values, its defined below
	if set := d.k3sTraefikValues(); len(set) > 0 && traefikNeeds(kinds) != "the Gateway API CRDs" {
		p.printf("k3s set its own values for Traefik (%s).\n"+
			"They are in `spec.valuesContent` of the HelmChart kube-system/traefik in the\n"+
			"snapshot (`setdrift snapshot json`), not in the export. Carry over what you\n"+
			"need with `--set` or `-f`.\n\n", strings.Join(set, ", "))
	}
	// checking if the Gateway API's kinds are among them, if so the step says another implementation serves them too
	if _, ok := kinds[gatewayGroup]; ok {
		p.printf("The Gateway API kinds need only the Gateway API CRDs. A cluster with\n" +
			"another Gateway API implementation has them already.\n\n")
	}
	// checking if theres a platform set, if so it says these objects are in it
	if d.platDir != "" && d.platformObjects > 0 {
		p.printf("These objects are in the k3s set only. Once the CRDs are in, apply that\n" +
			"set when you apply the export.\n\n")
	}
}

// traefikValues are the values k3s sets in its traefik HelmChart that the step names, by the key in valuesContent and what it sets
var traefikValues = []struct{ key, what string }{
	{"tolerations:", "tolerations"}, {"priorityClassName:", "priority class"}, {"image:", "a mirrored image"}, {"publishedService:", "the published service for Ingress"},
}

// k3sTraefikValues gives back what k3s's HelmChart kube-system/traefik sets in its valuesContent, of traefikValues, empty when the snapshot doesnt have it
func (d *restoreData) k3sTraefikValues() []string {
	var out []string
	// looking for k3s's traefik HelmChart in the snapshot
	for _, r := range d.s.GetResources() {
		// checking if its k3s's HelmChart kube-system/traefik
		if r.Kind != "HelmChart" || r.Namespace != "kube-system" || r.Name != "traefik" || r.GetProvenance().GetManager() != "k3s" {
			continue
		}
		values := str(d.manifests.of(r), "spec", "valuesContent")
		// naming each known value it sets
		for _, v := range traefikValues {
			if strings.Contains(values, v.key) {
				out = append(out, v.what)
			}
		}
	}
	return out
}

// traefikNeeds gives back what a cluster that isnt k3s needs installed for the kinds from k3sTraefikKinds, Traefik and its CRDs, or only the Gateway API CRDs when theyre all the Gateway API's
func traefikNeeds(kinds map[string][]string) string {
	// checking if any group is Traefik's own rather than the Gateway API's, if so Traefik is needed
	for g := range kinds {
		if g != gatewayGroup {
			return "Traefik and its CRDs"
		}
	}
	return "the Gateway API CRDs"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
