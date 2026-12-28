// writes the step for custom resources of the APIs k3s installs with its own Traefik, which a cluster that isnt k3s doesnt serve until Traefik's CRDs are installed

package kustomize

import (
	"fmt"
	"path"
	"regexp"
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
	// gatewayGroup is the Gateway API's group, k3s's traefik-crd chart installs its CRDs, Traefik's own chart doesnt (its README, chart v43.4.0)
	gatewayGroup = "gateway.networking.k8s.io"
	// the annotations the Gateway API puts on each of its CRDs, the release they came from and its channel, standard or experimental
	gatewayBundleVersion = "gateway.networking.k8s.io/bundle-version"
	gatewayChannel       = "gateway.networking.k8s.io/channel"
	// gatewayReleases is where the Gateway API publishes its releases, each with a standard-install.yaml and an experimental-install.yaml
	gatewayReleases = "https://github.com/kubernetes-sigs/gateway-api/releases"
)

// the shapes of the versions RESTORE.md prints, from annotations and fields anyone can set, a value of another shape is never printed or put in a command
var (
	// gatewayRelease is a Gateway API release tag, v1.4.1 or a release candidate like v1.5.0-rc.1
	gatewayRelease = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
	// chartVersion is a k3s chart version, 40.1.4+up40.1.0 or v1.30.2+k3s1, or the upstream chart's after +up
	chartVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?(\+[0-9A-Za-z.]+)?$`)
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
// a new k3s cluster serves them, any other cluster rejects them until Traefik's CRDs, or the Gateway API's, are installed
// Traefik's own chart installs only Traefik's CRDs, so the Gateway API's kinds get the Gateway API's own install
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
		p.printf("| `%s` | %s |\n", cell(g), textCell(strings.Join(kinds[g], ", ")))
	}
	p.printf("\n")
	// invoking traefikNeeds for what to install, its defined below
	p.printf("**On a cluster that isn't k3s, install %s first.**\n", traefikNeeds(kinds))
	_, gateway := kinds[gatewayGroup]
	// checking if any of the kinds are Traefik's own, if so the step installs Traefik's chart
	if len(kinds) > 1 || !gateway {
		k3s, upstream := d.k3sChartVersion("traefik-crd")
		cmd := fmt.Sprintf(`helm --kube-context "$DST" install traefik traefik --repo %s -n traefik --create-namespace`, traefikRepo)
		// checking if the snapshot shows the chart version k3s used, if so the command installs the same one, unless its not a chart version
		switch {
		case k3s == "":
			p.printf("The snapshot doesn't show which chart version k3s used. Traefik's own\n" +
				"chart installs the same Traefik CRDs.\n\n")
		case !chartVersion.MatchString(k3s) || !chartVersion.MatchString(upstream):
			p.printf("The snapshot's traefik-crd chart version isn't a chart version, so this\n" +
				"installs Traefik's latest chart. It installs the same Traefik CRDs.\n\n")
		default:
			p.printf("k3s used traefik-crd %s, which is Traefik's own chart %s.\n"+
				"That chart installs the same Traefik CRDs.\n\n", k3s, upstream)
			cmd += " --version " + shellWord(upstream)
		}
		p.code(cmd)
		// invoking k3sTraefikValues for what k3s set in its traefik chart's values, its defined below
		if set := d.k3sTraefikValues(); len(set) > 0 {
			p.printf("k3s set its own values for Traefik (%s).\n"+
				"They are in `spec.valuesContent` of the HelmChart kube-system/traefik in the\n"+
				"snapshot (`setdrift snapshot json`), not in the export. Carry over what you\n"+
				"need with `--set` or `-f`.\n\n", strings.Join(set, ", "))
		}
	}
	// checking if the Gateway API's kinds are among them, if so the step installs the Gateway API's own CRDs, Traefik's chart doesnt
	if gateway {
		// invoking k3sGatewayBundle for the release and channel of the Gateway API CRDs k3s installed, its defined below
		version, channel, odd := d.k3sGatewayBundle()
		url := gatewayReleases + "/latest/download/" + channel + "-install.yaml"
		// checking if the snapshot shows the release, if so the command installs the same one, the URL is quoted as the release comes from a CRD's annotation
		switch {
		case version != "":
			p.printf("Traefik's own chart doesn't install the Gateway API CRDs. k3s installed\n"+
				"the Gateway API's %s CRDs from release %s. Install the same.\n\n", channel, version)
			url = gatewayReleases + "/download/" + version + "/" + channel + "-install.yaml"
		case odd:
			p.printf("Traefik's own chart doesn't install the Gateway API CRDs. The snapshot's\n" +
				"release annotation isn't a release version, so this installs the latest.\n\n")
		default:
			p.printf("Traefik's own chart doesn't install the Gateway API CRDs. The snapshot\n" +
				"doesn't show which release k3s installed, so this installs the latest.\n\n")
		}
		p.code(fmt.Sprintf(`kubectl --context "$DST" apply --server-side -f %s`, shellWord(url)))
		p.printf("A cluster with another Gateway API implementation may have them already.\n\n")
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

// k3sGatewayBundle gives back the Gateway API release and channel of the Gateway API CRDs k3s's traefik-crd or gateway-api-crd chart installed, from their annotations
// the version is empty when the snapshot doesnt show it, or names one that isnt a release, then odd says so, the channel is standard unless the CRDs say experimental
func (d *restoreData) k3sGatewayBundle() (version, channel string, odd bool) {
	channel = "standard"
	// looking for one of the Gateway API's CRDs from k3s's traefik-crd or gateway-api-crd chart in the snapshot
	for _, r := range d.s.GetResources() {
		chart := r.GetProvenance().GetEvidence()[k3sChartEvidence]
		// invoking isCRD and Platform, theyre defined in kustomize.go, and checking if k3s's traefik-crd or gateway-api-crd chart installed the CRD
		if !isCRD(r) || !Platform(r) || r.GetProvenance().GetManager() != "k3s" || (chart != k3sTraefikCRD && chart != k3sGatewayCRD) {
			continue
		}
		m := d.manifests.of(r)
		// checking if its one of the Gateway API's CRDs
		if str(m, "spec", "group") != gatewayGroup {
			continue
		}
		// checking if its annotations say the experimental channel, if so thats the file to install
		if str(m, "metadata", "annotations", gatewayChannel) == "experimental" {
			channel = "experimental"
		}
		// checking if its annotations name a release, if so thats the one, unless its not a release tag
		if v := str(m, "metadata", "annotations", gatewayBundleVersion); gatewayRelease.MatchString(v) {
			version = v
		} else if v != "" {
			odd = true
		}
	}
	return version, channel, odd && version == ""
}

// traefikNeeds gives back what a cluster that isnt k3s needs installed for the kinds from k3sTraefikKinds
// Traefik and its CRDs for Traefik's own kinds, the Gateway API CRDs for the Gateway API's, which Traefik's chart doesnt install
func traefikNeeds(kinds map[string][]string) string {
	_, gateway := kinds[gatewayGroup]
	// checking if theyre all the Gateway API's or none are, if not both are needed
	switch {
	case gateway && len(kinds) == 1:
		return "the Gateway API CRDs"
	case gateway:
		return "Traefik, its CRDs and the Gateway API CRDs"
	}
	return "Traefik and its CRDs"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
