// writes RESTORE.md's controllers step, the helm releases, gitops tools and admission webhooks to have in place before the rest is applied

package kustomize

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/helmsource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// helmInstall is a helm release to install before the rest, as the export shows it
type helmInstall struct {
	// the release's namespace and name, and its chart and version when known
	ns, name, chart, version string
	// how many written objects belong to the release
	objects int
	// the release record from the inventory, nil when the export has none
	meta *snapshotv1alpha1.HelmRelease
}

// controllers writes the step for what must run before the rest is applied, helm releases, gitops tools, Config Sync and admission webhooks
func (d *restoreData) controllers(p *playbook) {
	// invoking gatherControllers to find all three in what was written, its defined below
	releases, gitopsObjects, webhooks := d.gatherControllers()
	// invoking configSyncs for Config Sync's RootSyncs and RepoSyncs, its defined in restore_configsync.go
	syncs, orphans := d.configSyncs()
	// checking if there are none of them, if so theres no step
	if len(releases) == 0 && gitopsObjects == 0 && len(webhooks) == 0 && len(syncs) == 0 && orphans == 0 {
		return
	}
	p.section("Controllers to install first")
	// checking if there are helm releases, if so helmSteps writes how to install them, its defined below
	if len(releases) > 0 {
		d.helmSteps(p, releases)
	}
	// checking if argo cd or flux manage objects, if so gitopsNote says they restore them, its defined below
	if gitopsObjects > 0 {
		gitopsNote(p, gitopsObjects)
	}
	// checking if Config Sync runs or synced objects, if so configSyncNote says what it restores and from where, its defined in restore_configsync.go
	if len(syncs) > 0 || orphans > 0 {
		configSyncNote(p, syncs, orphans)
	}
	// checking if there are admission webhooks, if so webhookSteps says to wait for their services, its defined below
	if len(webhooks) > 0 {
		webhookSteps(p, webhooks)
	}
}

// gatherControllers gives back the helm releases the written objects belong to, how many objects argo cd or flux manage, and the services admission webhooks call
func (d *restoreData) gatherControllers() (releases map[string]*helmInstall, gitopsObjects int, webhooks []string) {
	releases = map[string]*helmInstall{}
	// going through what was written
	for _, w := range d.written {
		r := w.resource
		// checking who manages the object, helm, argo cd or flux
		switch r.GetProvenance().GetSource() {
		case snapshotv1alpha1.Source_SOURCE_HELM:
			// invoking helmRelease for the release that installed it, its defined below
			m := helmRelease(r)
			// checking if only a low-confidence guess says helm, if so its not counted as a release
			if m == "" {
				break
			}
			rel := releases[m]
			// checking if this is the release's first object, if so its added
			if rel == nil {
				ns, name, _ := strings.Cut(m, "/")
				rel = &helmInstall{ns: ns, name: name}
				releases[m] = rel
			}
			rel.objects++
			// checking if the chart isnt known yet, if so chartOf reads it from the helm.sh/chart label, its defined below, labels in manifest.go
			if rel.chart == "" {
				rel.chart, rel.version = chartOf(labels(d.manifests.of(r))["helm.sh/chart"])
			}
		case snapshotv1alpha1.Source_SOURCE_ARGO_CD, snapshotv1alpha1.Source_SOURCE_FLUX:
			gitopsObjects++
		}
		// checking if its a webhook configuration, if so webhookServices gives the services it calls, its defined below
		if r.Kind == "MutatingWebhookConfiguration" || r.Kind == "ValidatingWebhookConfiguration" {
			webhooks = append(webhooks, webhookServices(d.manifests.of(r))...)
		}
	}
	// matching the inventory's helm release records to the releases found
	for _, h := range d.s.GetInventory().GetHelmReleases() {
		// checking if the record is for one of the releases
		if rel := releases[h.Namespace+"/"+h.Name]; rel != nil {
			rel.meta = h
			// checking if the record names the chart, if so it wins over the label
			if h.Chart != "" {
				rel.chart, rel.version = h.Chart, h.ChartVersion
			}
		}
	}
	return releases, gitopsObjects, webhooks
}

// helmSteps writes the helm releases to install, a table, the commands, and what is left for the user to fill in
func (d *restoreData) helmSteps(p *playbook, releases map[string]*helmInstall) {
	p.printf("**Helm releases.** Their objects are in this export, but Helm's release\n" +
		"records are not, so applying the export would leave them unmanaged by Helm.\n" +
		"Install each release with Helm before applying the rest; the exported\n" +
		"copies then match and change no object. They keep Helm's managed-by label\n" +
		"and release annotations, so if they were applied first, `helm install`\n" +
		"adopts them instead of failing. Take the values from the source;\n" +
		"they can hold secrets, so the commands keep them in a temporary file\n" +
		"outside the export:\n\n")
	p.printf("| Release | Namespace | Chart | Objects |\n|---|---|---|---|\n")
	// sortedMapKeys is defined in restore.go
	keys := sortedMapKeys(releases)
	// writing a table row per release, cell is defined in manifest.go
	for _, k := range keys {
		r := releases[k]
		// the release, namespace and chart come from the snapshot, so each is a code span cell leaves no backtick in, and comment no control character, comment is defined in manifest.go
		chart := "`" + cell(comment(r.chart)) + "`"
		// checking if the chart is unknown, otherwise if the version is known its added
		if r.chart == "" {
			chart = "unknown"
		} else if r.version != "" {
			chart = "`" + cell(comment(r.chart+" "+r.version)) + "`"
		}
		p.printf("| `%s` | `%s` | %s | %d |\n", cell(comment(r.name)), cell(comment(r.ns)), chart, r.objects)
	}
	p.printf("\n")
	// invoking helmInstallCommands for the commands and what they couldnt fill in, its defined below
	lines, borrowed, noChart, unknown, odd := d.helmInstallCommands(releases, keys)
	p.code(lines...)
	// checking if some releases have a value no command line can show, if so the step lists them to check
	if len(odd) > 0 {
		oddValues(p, odd)
	}
	// checking if some repositories were taken from argo cd or flux, if so the step says to check them
	if len(borrowed) > 0 {
		p.printf("Helm does not record which repository a chart came from; these are\n"+
			"taken from Argo CD or Flux installing the same chart in this cluster.\n"+
			"Check them, or name the repository with `--helm-repos`:\n\n%s\n\n", strings.Join(borrowed, "\n"))
	}
	// checking if some charts are unknown, if so chartsToFind says how to find them, its defined below
	if len(noChart) > 0 {
		chartsToFind(p, noChart)
	}
	// checking if some repositories are unknown, if so reposToFind says how to fill them in, its defined below
	if len(unknown) > 0 {
		reposToFind(p, unknown)
	}
}

// helmInstallCommands gives back, for each release in keys' order, the commands that copy its values from the source and install it
// it also gives back the repositories taken from argo cd or flux, the releases whose chart or repository is unknown, and those with a value the commands show as a placeholder
func (d *restoreData) helmInstallCommands(releases map[string]*helmInstall, keys []string) (lines, borrowed []string, noChart, unknown, odd []*helmInstall) {
	// invoking gitopsChartRepos for the repositories argo cd and flux install charts from, its defined below
	gitops := gitopsChartRepos(d.s.GetResources(), &d.manifests)
	// the values file names given out so far, so two releases never share one
	used := map[string]bool{}
	// building the commands for each release
	for _, k := range keys {
		r := releases[k]
		// the release, namespace, chart and version come from the snapshot, so a line break in one could put a command of its own on the next line
		// invoking shellArg for each, it gives back a placeholder for a value that cant go on a command line, its defined below
		name, nameOK := shellArg(r.name, "<release>")
		ns, nsOK := shellArg(r.ns, "<namespace>")
		chartName, chartOK := shellArg(r.chart, "<chart>")
		version, versionOK := shellArg(r.version, "<version>")
		// checking if any of them got a placeholder, if so the release is listed to check
		if !nameOK || !nsOK || !chartOK || !versionOK {
			odd = append(odd, r)
		}
		// the chart's name as it goes in a reference, its placeholder when its unknown or cant go on a command line
		chartRef := r.chart
		if !chartOK {
			chartRef = "<chart>"
		}
		// checking if the chart is unknown, if so the command gets a placeholder and the release is listed to find
		if r.chart == "" {
			chartRef = "<chart>"
			chartName = shellWord(chartRef)
			noChart = append(noChart, r)
		}
		// helm install <release> <chart ref> [--repo <url>]
		// the placeholders are quoted, so one left as it is is an argument helm refuses, never a shell redirection like <repo>/<chart> writing to /<chart>
		chart := shellWord("<repo>/" + chartRef)
		// invoking Lookup for the repository, the --helm-repos file first, then the post-renderer's annotation, its defined in pkg/helmsource/repos.go
		repo := d.helmRepos.Lookup(r.ns, r.name, r.chart, r.meta.GetRepository())
		// checking if theres still no repository and argo cd or flux installs the same chart, if so theirs is borrowed
		if g, ok := gitops[r.chart]; ok && repo == "" && r.chart != "" && fitsLine(g.repo) {
			repo = g.repo
			// the name and repository come from the snapshot, so each is a code span, from has its own, inlineCode is defined below
			borrowed = append(borrowed, fmt.Sprintf("- %s: %s, as %s installs it", inlineCode(r.name), inlineCode(g.repo), g.from))
		}
		// checking what kind of repository it is, an oci one takes the chart in its url, an https one goes in --repo, none is unknown
		switch {
		// checking if the repository cant go on a command line, if so its for the user to fill in like an unknown one, fitsLine is defined in restore.go
		case !fitsLine(repo):
			unknown = append(unknown, r)
		case strings.HasPrefix(repo, "oci://"):
			chart = argWord(strings.TrimSuffix(repo, "/") + "/" + chartRef)
		case repo != "":
			// checking if helm would ignore --repo for the chart, an oci:// reference or a local path, if so its refused, helmLocal is defined below
			if chartOK && helmLocal(r.chart) {
				chartName = refused(r.chart)
			}
			// invoking urlWord, a repository is a web address, but not a file or an option, its defined in restore_args.go
			chart = chartName + " --repo " + urlWord(repo)
		default:
			unknown = append(unknown, r)
		}
		// the values file is outside the export, so the values (which can hold secrets) never reach git, SafeName is defined in kustomize.go
		// mktemp makes it new and only the user's, so no one else on a shared /tmp can read it or put their own in its place first
		// invoking valuesName for a name no other release has, so each file says whose values it holds, its defined below
		mktemp := `VALUES=$(mktemp "${TMPDIR:-/tmp}/setdrift-` + valuesName(used, r.ns, r.name) + `-values.XXXXXX")`
		install := fmt.Sprintf(`helm --kube-context "$DST" install %s %s -n %s --create-namespace -f "$VALUES"`,
			name, chart, ns)
		// checking if the chart version is known, if so the install pins it
		if r.version != "" {
			install += " --version " + version
		}
		// one line, so it runs whole when copied alone or run line by line, and helm installs only once its own values are in its own new file
		lines = append(lines, fmt.Sprintf(`%s && helm --kube-context "$SRC" get values %s -n %s -o yaml > "$VALUES" && %s   # get values reads the source cluster, read-only`,
			mktemp, name, ns, install))
	}
	return lines, borrowed, noChart, unknown, odd
}

// helmLocal reports if helm install reads chart as an oci:// reference or a path, which it does before it looks at --repo, so the chart would come from somewhere else
// helm takes an oci:// prefix first, then a path that exists, starts with . or is absolute, a name with a / or \ could be one, and helm trims spaces off it
func helmLocal(chart string) bool {
	lower := strings.ToLower(strings.TrimSpace(chart))
	return strings.TrimSpace(chart) != chart || strings.HasPrefix(lower, "oci:") || strings.ContainsAny(chart, `/\`) ||
		strings.HasPrefix(chart, ".") || strings.HasPrefix(chart, "~")
}

// valuesName gives back the name of the values file for release name in namespace ns, one used doesnt have yet, and adds it to used
// SafeName makes a b and a_b the same name, so a name thats taken gets a short hash of the namespace and release, and a count if thats taken too
func valuesName(used map[string]bool, ns, name string) string {
	// invoking SafeName for each part, its defined in kustomize.go
	base := SafeName(ns) + "-" + SafeName(name)
	n := base
	// checking if the name is taken, if so the hash goes on it
	if used[n] {
		sum := sha256.Sum256([]byte(ns + "\x00" + name))
		hashed := base + "-" + hex.EncodeToString(sum[:4])
		n = hashed
		// counting up while its still taken
		for i := 2; used[n]; i++ {
			n = fmt.Sprintf("%s-%d", hashed, i)
		}
	}
	used[n] = true
	return n
}

// shellArg gives back s quoted as one shell word, or placeholder when argRefused refuses it, and whether s could
// a value starting with - gets the placeholder too, helm would read a release or chart like --kube-context=prod as an option
// the placeholder is quoted, so left as it is helm refuses it as a name, never the shell reading <release> as a redirection
// fitsLine and shellWord are defined in restore.go, text.ShellQuote in internal/text/text.go
func shellArg(s, placeholder string) (string, bool) {
	// checking if s cant be shown on a command line, a line break in it would put what follows on a line of its own, or if it starts with -, if so the placeholder takes its place
	// argRefused is defined in restore_args.go
	if argRefused(s, false) {
		return text.ShellQuote(placeholder), false
	}
	return shellWord(s), true
}

// oddValues lists the releases whose commands show a placeholder for a value with a line break or other hidden character, or starting with -, to check on the source
func oddValues(p *playbook, odd []*helmInstall) {
	p.printf("These releases have a name, namespace, chart or version with a line break\n" +
		"or another character a command line can't show, or that starts with `-`,\n" +
		"`@`, `[`, `{` or a file or web address, which helm could read as an option\n" +
		"or a file, so their commands have `<release>`,\n" +
		"`<namespace>`, `<chart>` or `<version>` in their place. Check them on the\n" +
		"source with `helm --kube-context \"$SRC\" list -A`:\n\n")
	// writing a line per release, each value from the snapshot is a code span, inlineCode is defined below
	for _, r := range odd {
		line := fmt.Sprintf("- release %s in namespace %s", inlineCode(r.name), inlineCode(r.ns))
		// checking if the chart is known, if so its named too
		if r.chart != "" {
			line += ", chart " + inlineCode(strings.TrimSpace(r.chart+" "+r.version))
		}
		p.printf("%s\n", line)
	}
	p.printf("\n")
}

// inlineCode gives back s as a markdown code span nothing in s can end, so a value from the snapshot reads as text, never a link, HTML or a code fence
// its fence is a run of backticks longer than any run in s, and comment turns line breaks, other control characters and bidi or zero-width characters into spaces, its defined in manifest.go
// TODO merge with code() in manifest.go once #469 lands
func inlineCode(s string) string {
	// invoking codeSpan on s with its hidden characters made spaces, comment is defined in manifest.go
	return codeSpan(comment(s))
}

// codeSpan gives back s, on one line already, as a markdown code span nothing in s can end, its backticks kept as they are
// a command copied out of it, rendered or raw, is the command as written
func codeSpan(s string) string {
	// checking if theres nothing to show, if so theres no span
	if s == "" {
		return s
	}
	longest, run := 0, 0
	// finding the longest run of backticks in s
	for _, r := range s {
		run++
		if r != '`' {
			run = 0
		}
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	// checking if s starts or ends with a backtick, or with a space at both ends, if so a space pads each side, which markdown takes off again
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || (strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.Trim(s, " ") != "") {
		s = " " + s + " "
	}
	return fence + s + fence
}

// chartsToFind says how to find the charts of releases the export has no record of, by listing them on the source
func chartsToFind(p *playbook, noChart []*helmInstall) {
	p.printf("The export has no Helm release record for these (Helm keeps it in a Secret\n" +
		"in the release's namespace, which --from-dir input lacks), and their objects\n" +
		"have no helm.sh/chart label, so `<chart>` is for you to fill in. The CHART\n" +
		"column on the source shows it:\n\n")
	var cmds []string
	// building a helm list command per release, filtered to its exact name
	for _, r := range noChart {
		cmds = append(cmds, fmt.Sprintf(`helm --kube-context "$SRC" list -n %s --filter %s`, argWord(r.ns), argWord("^"+regexp.QuoteMeta(r.name)+"$")))
	}
	p.code(cmds...)

}

// reposToFind lists what the charts of releases with an unknown repository say about themselves, and a --helm-repos file to fill in
func reposToFind(p *playbook, unknown []*helmInstall) {
	p.printf("Helm does not record which repository a chart came from, so `<repo>` is\n" +
		"for you to fill in. What the charts say about themselves:\n\n")
	// writing each release's hints, its home page and sources
	for _, r := range unknown {
		var hints []string
		// checking if the chart names a home page
		if h := r.meta.GetHome(); h != "" {
			hints = append(hints, "home "+inlineCode(h))
		}
		// adding each source the chart names
		for _, src := range r.meta.GetSources() {
			hints = append(hints, "source "+inlineCode(src))
		}
		// checking if the chart names neither, if so the line says so
		if len(hints) == 0 {
			hints = append(hints, "no home page or sources")
		}
		// the name, home page and sources come from the snapshot, so each is a code span, inlineCode is defined below
		p.printf("- %s: %s\n", inlineCode(r.name), strings.Join(hints, ", "))
	}
	// a ready-to-fill --helm-repos file, one entry per chart
	var charts []string
	// collecting each chart once, or the release when the chart is unknown
	for _, r := range unknown {
		key := r.chart
		// checking if the chart is unknown, if so the entry is for the release
		if key == "" {
			key = r.ns + "/" + r.name
		}
		// checking if the entry isnt listed yet
		if !slices.Contains(charts, key) {
			charts = append(charts, key)
		}
	}
	sort.Strings(charts)
	p.printf("\nTo have the next export write the full commands, fill in this file,\n" +
		"save it at the root of the export repository (outside clusters/, which\n" +
		"each export replaces), and pass it with `setdrift export --helm-repos\n" +
		"<file>`. An entry for a chart covers every release of it;\n" +
		"`<namespace>/<release>` covers one. One file can serve every cluster.\n\n")
	lines := []string{"# chart (or <namespace>/<release>): repository URL, https:// or oci://"}
	// adding a line per entry to fill in
	// each key comes from the snapshot, so its written as a YAML string that reads back as exactly that one key, yamlString is defined in restore.go
	for _, c := range charts {
		key := yamlString(c)
		// checking if the key is over 1024 characters, which YAML allows only as an explicit key, if so its written as one, with ? before it and : on the next line
		if len(key) > 1024 {
			lines = append(lines, "? "+key, ": <url>")
			continue
		}
		lines = append(lines, key+": <url>")
	}
	// invoking block for the fenced file, its defined in restore.go
	p.block("yaml", lines)
	p.printf("Teams that run Helm from scripts or CI can record the repository at\n" +
		"install time instead, with the post-renderer in contrib/helm of the\n" +
		"SetDrift repository.\n\n")

}

// gitopsNote says that argo cd or flux restore what they manage, so those objects need no step of their own
func gitopsNote(p *playbook, objects int) {
	// text.Plural is defined in internal/text/text.go
	p.printf("**GitOps.** %s are managed by Argo CD or Flux from Git. The\n"+
		"Applications and Kustomizations are in this export, so once Argo CD or Flux\n"+
		"runs in the new cluster (installed from this export or as you installed\n"+
		"it), it syncs them from Git; the exported copies of what they manage match\n"+
		"what they apply.\n\n", text.Plural(objects, "object", "objects"))

}

// webhookSteps says to wait for the admission webhooks' services, since applying fails until they run
func webhookSteps(p *playbook, webhooks []string) {
	// sorting and dropping repeats, several webhooks can call the same service
	sort.Strings(webhooks)
	webhooks = slices.Compact(webhooks)
	p.printf("**Admission webhooks.** The API server calls these services before it\n" +
		"accepts some objects. Until they run in the new cluster, applying those\n" +
		"objects fails with `failed calling webhook`; when that happens, wait for\n" +
		"them and apply again (the apply is idempotent):\n\n")
	var lines []string
	// building two wait commands per service, it waits for the endpoints to exist, then to have an address
	// a wait on an object that isn't there yet fails at once, and the chart that makes it may still be installing
	for _, w := range webhooks {
		ns, svc, _ := strings.Cut(w, "/")
		lines = append(lines,
			fmt.Sprintf(`kubectl --context "$DST" -n %s wait --for=create endpoints/%s --timeout=300s`,
				argWord(ns), partWord(svc)),
			fmt.Sprintf(`kubectl --context "$DST" -n %s wait --for=jsonpath='{.subsets[0].addresses[0].ip}' endpoints/%s --timeout=300s`,
				argWord(ns), partWord(svc)))
	}
	p.code(lines...)
	p.printf("The first wait needs kubectl 1.31 or later. With an older kubectl, skip it\n" +
		"and run the second again until it stops saying `NotFound`.\n\n")
}

// chartSource is where argo cd or flux installs a chart from, and which object does it
type chartSource struct{ repo, from string }

// gitopsChartRepos maps chart names to the repository an argo cd Application or a flux HelmRelease installs them from, for helm releases of the same chart installed by hand
// a chart installed from two repositories is left out, since theres no telling which one the hand-installed release used
func gitopsChartRepos(resources []*snapshotv1alpha1.Resource, man *manifests) map[string]chartSource {
	found := chartRepos{} // chart > repo > what installs it
	// for flux, HelmRelease > HelmRepository (spec.chart) or OCIRepository (spec.chartRef)
	sources := map[string]map[string]any{}
	var helmReleases []*snapshotv1alpha1.Resource
	// going through the resources for flux sources, flux HelmReleases and argo cd Applications
	for _, r := range resources {
		// invoking kube.Group for the api group, its defined in internal/kube/kube.go
		g := kube.Group(r.ApiVersion)
		// checking which of the three it is, of and str are defined in manifest.go
		switch {
		case g == "source.toolkit.fluxcd.io" && (r.Kind == "HelmRepository" || r.Kind == "OCIRepository"):
			sources[r.Kind+"/"+r.Namespace+"/"+r.Name] = man.of(r)
		case g == "helm.toolkit.fluxcd.io" && r.Kind == "HelmRelease":
			helmReleases = append(helmReleases, r)
		case g == "argoproj.io" && r.Kind == "Application":
			m := man.of(r)
			from := "Argo CD Application " + inlineCode(r.Namespace+"/"+r.Name)
			// invoking add for the single source, its defined below
			found.add(str(m, "spec", "source", "chart"), str(m, "spec", "source", "repoURL"), from)
			list, _, _ := unstructured.NestedSlice(m, "spec", "sources")
			// going through the multi-source list too
			for _, item := range list {
				// checking if the item is a map, if so its chart and repo are added
				if src, ok := item.(map[string]any); ok {
					found.add(str(src, "chart"), str(src, "repoURL"), from)
				}
			}
		}
	}
	// invoking addFlux for each flux HelmRelease once all sources are known, its defined below
	for _, r := range helmReleases {
		found.addFlux(r, man.of(r), sources)
	}
	out := map[string]chartSource{}
	// keeping only the charts installed from one repository
	for chart, repos := range found {
		// checking if theres exactly one repository
		if len(repos) == 1 {
			// taking that one entry out of the map
			for repo, from := range repos {
				out[chart] = chartSource{repo, from}
			}
		}
	}
	return out
}

// chartRepos holds, by chart, each repository something installs it from, and what installs it
type chartRepos map[string]map[string]string

// add records that from installs chart from repo, if repo is a valid repository url
func (c chartRepos) add(chart, repo, from string) {
	// invoking helmsource.CheckRepoURL and checking if the chart is empty or the url isnt valid, if so the chart isnt recorded, its defined in pkg/helmsource/helmsource.go
	if chart == "" || helmsource.CheckRepoURL(repo) != nil {
		return
	}
	repo = strings.TrimSuffix(repo, "/")
	// checking if this is the chart's first repository
	if c[chart] == nil {
		c[chart] = map[string]string{}
	}
	// checking if the repository isnt recorded yet, if so the first one to install from it is kept
	if _, ok := c[chart][repo]; !ok {
		c[chart][repo] = from
	}
}

// addFlux records the chart and repository of a flux HelmRelease (m), from the HelmRepository or OCIRepository it names in sources
func (c chartRepos) addFlux(r *snapshotv1alpha1.Resource, m map[string]any, sources map[string]map[string]any) {
	from := "Flux HelmRelease " + inlineCode(r.Namespace+"/"+r.Name)
	// ref finds a source by kind and name, in the HelmRelease's own namespace when it names none
	ref := func(kind, name, ns string) map[string]any {
		return sources[kind+"/"+cmp.Or(ns, r.Namespace)+"/"+name]
	}
	// checking if the release names its chart in spec.chart, if so the repository comes from its sourceRef
	if chart := str(m, "spec", "chart", "spec", "chart"); chart != "" {
		// checking if the source it names is in the snapshot, a sourceRef without a kind means HelmRepository
		if src := ref(cmp.Or(str(m, "spec", "chart", "spec", "sourceRef", "kind"), "HelmRepository"),
			str(m, "spec", "chart", "spec", "sourceRef", "name"), str(m, "spec", "chart", "spec", "sourceRef", "namespace")); src != nil {
			// invoking add with the source's url, its defined above
			c.add(chart, str(src, "spec", "url"), from)
		}
		return
	}
	// checking if the release points to anything but an OCIRepository, if so theres no repository to record
	if str(m, "spec", "chartRef", "kind") != "OCIRepository" {
		return
	}
	// the OCIRepository's url is the chart itself, oci://<registry>/<path>/<chart>
	// checking if the OCIRepository it names is in the snapshot
	if src := ref("OCIRepository", str(m, "spec", "chartRef", "name"), str(m, "spec", "chartRef", "namespace")); src != nil {
		// checking if the url has a path, if so its last part is the chart and the rest the repository
		if url := strings.TrimSuffix(str(src, "spec", "url"), "/"); strings.Contains(url, "/") {
			i := strings.LastIndex(url, "/")
			c.add(url[i+1:], url[:i], from)
		}
	}
}

// chartOf splits a helm.sh/chart label, <chart>-<version>, into the chart and its version
func chartOf(label string) (chart, version string) {
	// trying each dash from the right, the first one followed by a digit starts the version
	for i := strings.LastIndex(label, "-"); i > 0; i = strings.LastIndex(label[:i], "-") {
		// checking if a digit follows this dash
		if i+1 < len(label) && label[i+1] >= '0' && label[i+1] <= '9' {
			return label[:i], label[i+1:]
		}
	}
	return label, ""
}

// helmRelease gives back "<namespace>/<release>" of the helm release that installed r, or "" if helm didnt (or only the low-confidence label says so)
func helmRelease(r *snapshotv1alpha1.Resource) string {
	p := r.GetProvenance()
	// checking if helm didnt install it, or only the low-confidence label says so
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_HELM || p.GetEvidence()["confidence"] == "low" {
		return ""
	}
	return p.GetManager()
}

// webhookServices gives back "<namespace>/<service>" of the services a webhook configuration calls
func webhookServices(m map[string]any) []string {
	webhooks, _, _ := unstructured.NestedSlice(m, "webhooks")
	var out []string
	// going through the configuration's webhooks
	for _, item := range webhooks {
		w, _ := item.(map[string]any)
		// checking if the webhook calls a service, a webhook can call a url instead
		if name := str(w, "clientConfig", "service", "name"); name != "" {
			out = append(out, str(w, "clientConfig", "service", "namespace")+"/"+name)
		}
	}
	return out
}

// manager names who installs r, for RESTORE.md's tables
func manager(r *snapshotv1alpha1.Resource) string {
	p := r.GetProvenance()
	// the source's enum name lowercased is the fallback, like operator or platform
	src := strings.ToLower(strings.TrimPrefix(p.GetSource().String(), "SOURCE_"))
	// checking which source it is, the known ones get their proper names
	switch p.GetSource() {
	case snapshotv1alpha1.Source_SOURCE_HELM:
		src = "Helm"
	case snapshotv1alpha1.Source_SOURCE_ARGO_CD:
		src = "Argo CD"
	case snapshotv1alpha1.Source_SOURCE_FLUX:
		src = "Flux"
	case snapshotv1alpha1.Source_SOURCE_CI_CD:
		src = "CI/CD"
	case snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC:
		src = "Config Sync"
	case snapshotv1alpha1.Source_SOURCE_UNMANAGED, snapshotv1alpha1.Source_SOURCE_UNSPECIFIED:
		return "applied by hand"
	}
	// checking if the manager is known, like the release or application name, if so its added
	if m := p.GetManager(); m != "" {
		return src + " " + m
	}
	return src
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
