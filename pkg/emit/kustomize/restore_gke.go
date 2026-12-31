// writes the GKE playbook, platform/gcp/gke/RESTORE.md, the cluster's settings held in Google Cloud and the IAM service accounts use with workload identity

package kustomize

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gkeAddons maps an add-on's name in GKE's API to the name gcloud's --update-addons takes
var gkeAddons = map[string]string{
	"httpLoadBalancing":                "HttpLoadBalancing",
	"horizontalPodAutoscaling":         "HorizontalPodAutoscaling",
	"networkPolicyConfig":              "NetworkPolicy",
	"cloudRunConfig":                   "CloudRun",
	"configConnectorConfig":            "ConfigConnector",
	"dnsCacheConfig":                   "NodeLocalDNS",
	"gcePersistentDiskCsiDriverConfig": "GcePersistentDiskCsiDriver",
	"gcpFilestoreCsiDriverConfig":      "GcpFilestoreCsiDriver",
	"gkeBackupAgentConfig":             "BackupRestore",
	"gcsFuseCsiDriverConfig":           "GcsFuseCsiDriver",
	"statefulHaConfig":                 "StatefulHA",
	"parallelstoreCsiDriverConfig":     "ParallelstoreCsiDriver",
	"rayOperatorConfig":                "RayOperator",
}

// gkeSettings writes the GKE playbook's step for the cluster's settings, what to match when creating the new cluster and what to turn on
func (d *restoreData) gkeSettings() {
	q := d.gkep
	// checking if theres no GKE playbook, if so this step isnt written
	if q == nil {
		return
	}
	q.section("Cluster settings outside Kubernetes")
	g := d.s.GetInventory().GetGcp()
	// checking if the export was taken without --cloud, if so the step says how to see the settings on the source instead
	if g == nil {
		q.printf("Networking, add-ons and node pools are GKE settings, not Kubernetes objects.\n" +
			"Export with `--cloud` to have them listed here, or show them on the source:\n\n")
		q.code(`gcloud container clusters describe ` + argWord(d.s.GetCluster().GetName()) + ` --location '<source-location>'`)
		return
	}
	n := g.GetNetwork()
	q.printf("The source's settings, to match when creating the new cluster. Most network\n" +
		"settings are set when it's created; pod and service ranges must not overlap\n" +
		"others in the new cluster's network.\n\n")
	q.printf("| Setting | Source |\n|---|---|\n")
	// row writes one setting of the table, leaving out a value thats unknown
	// name is a fixed label, or a node pool's with its name already a code span by codeCell
	row := func(name, value string) {
		// checking if the value is known, an unset one is left out
		if value != "" {
			q.printf("| %s | `%s` |\n", name, cell(value))
		}
	}
	row("Kubernetes version", g.GetKubernetesVersion())
	row("Release channel", g.GetReleaseChannel())
	row("Mode", text.Choose(g.GetAutopilot(), "Autopilot", "Standard"))
	row("Network", lastPart(n.GetNetwork()))
	row("Subnetwork", lastPart(n.GetSubnetwork()))
	row("Dataplane", text.Choose(n.GetDatapathProvider() == "ADVANCED_DATAPATH", "Dataplane V2", n.GetDatapathProvider()))
	row("Network policy", n.GetNetworkPolicy())
	row("Pod range", n.GetPodCidr())
	row("Service range", n.GetServiceCidr())
	row("Private nodes", text.Choose(n.GetPrivateNodes(), "on", ""))
	row("Workload identity pool", g.GetWorkloadPool())
	// going through the node pools, a row each
	for _, p := range g.GetNodePools() {
		size := fmt.Sprintf("%d", p.GetCount())
		// checking if the autoscaler runs it, if so its bounds are shown
		if p.GetMaxCount() > 0 {
			size = fmt.Sprintf("%d to %d", p.GetMinCount(), p.GetMaxCount())
		}
		extra := ""
		// checking if its spot capacity
		if p.GetSpot() {
			extra += ", spot"
		}
		// checking if its spread over zones
		if len(p.GetLocations()) > 0 {
			extra += ", zones " + strings.Join(p.GetLocations(), ", ")
		}
		// the pool's name comes from the snapshot, so its a code span, codeCell is defined in restore_secrets.go
		row("Node pool "+codeCell(p.GetName()), fmt.Sprintf("%s, %s %s per zone%s", p.GetMachineType(), size, text.Choose(size == "1", "node", "nodes"), extra))
	}
	q.printf("\n")
	// checking if its Autopilot, if so GKE runs workload identity and the add-ons itself
	if g.GetAutopilot() {
		q.printf("Autopilot turns on workload identity and manages the add-ons itself, so a new\n" +
			"Autopilot cluster needs neither command.\n\n")
	} else {
		// checking if the source had workload identity, if so the new cluster needs it before the identity step
		if g.GetWorkloadPool() != "" {
			q.printf("Turn on workload identity, which the identity step needs:\n\n")
			q.code(`gcloud container clusters update "$DST_CLUSTER" --location "$DST_LOCATION" --workload-pool "$DST_PROJECT.svc.id.goog"`)
		}
		// invoking gkeAddonsStep for the add-ons, its defined below
		d.gkeAddonsStep(g.GetAddons())
	}
	// checking if some Google Cloud reads failed, if so the step lists them since the playbook may be missing those
	if len(g.GetErrors()) > 0 {
		q.printf("Not read from Google Cloud (the playbook may be missing these):\n\n")
		// listing each failed read
		for _, e := range g.GetErrors() {
			q.printf("- %s\n", e)
		}
		q.printf("\n")
	}
}

// gkeAddonsStep writes the command that turns on the source's add-ons, and names those gcloud has no name for
func (d *restoreData) gkeAddonsStep(addons []string) {
	q := d.gkep
	var names, unknown []string
	// going through the add-ons, by the name gcloud takes
	for _, a := range addons {
		// checking if gcloud knows this add-on, if so its name for gcloud goes on the command, otherwise its named for the user
		if cli, ok := gkeAddons[a]; ok {
			names = append(names, cli+"=ENABLED")
		} else {
			unknown = append(unknown, a)
		}
	}
	// checking if gcloud knows any of them
	if len(names) > 0 {
		q.printf("Turn on the same add-ons. Some take settings of their own;\n" +
			"`gcloud container clusters update --help` lists them.\n\n")
		q.code(`gcloud container clusters update "$DST_CLUSTER" --location "$DST_LOCATION" --update-addons ` + strings.Join(names, ","))
	}
	// checking if some arent in the map, if so theyre named for the user to find
	if len(unknown) > 0 {
		q.printf("Also on in the source, by GKE's name: %s.\n\n", codeList(unknown))
	}
}

// gkeIdentity writes the GKE playbook's workload identity step, letting the new cluster's ServiceAccounts act as the same Google service accounts and keep their direct grants
// on another platform, RESTORE.md gets a note that the service accounts naming a Google service account get no Google credentials there
func (d *restoreData) gkeIdentity(p *playbook) {
	var named []string // namespace/name of each ServiceAccount naming a Google service account
	// going through what was written for ServiceAccounts naming one
	for _, w := range d.written {
		r := w.resource
		// checking if its a ServiceAccount naming a Google service account
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" && annotation(d.manifests.of(r), capability.IdentityAnnotation(capability.GCP)) != "" {
			named = append(named, r.Namespace+"/"+r.Name)
		}
	}
	g := d.s.GetInventory().GetGcp()
	q := d.gkep
	// checking if no ServiceAccount names a Google service account and the source has neither accounts nor direct grants, if so theres no step
	if len(named) == 0 && len(g.GetGoogleServiceAccounts()) == 0 && len(g.GetDirectGrants()) == 0 {
		return
	}
	// checking if theres no GKE playbook, if so RESTORE.md notes the service accounts, which get no Google credentials off GKE
	if q == nil {
		// checking if any name a Google service account, direct grants alone have no meaning off GKE
		if len(named) > 0 {
			p.section("Workload identity")
			p.printf("These service accounts act as a Google service account with GKE workload\n"+
				"identity, which needs a GKE cluster in a project its binding names. Elsewhere,\n"+
				"give them the target's own identity: %s.\n", codeList(named))
		}
		return
	}
	q.section("Workload identity")
	// checking if the export was taken without --cloud, if so the step names the service accounts and how to see their bindings
	if g == nil {
		q.printf("These service accounts act as a Google service account: %s. Export with\n"+
			"`--cloud` to have who may act as each, and their roles, listed here, or see\n"+
			"them on the source with `gcloud iam service-accounts get-iam-policy`.\n", codeList(named))
		return
	}
	q.printf("The source's ServiceAccounts act through the workload identity pool %s,\n"+
		"which is the project's, not the cluster's. **A new cluster in the same project\n"+
		"needs no change here**, with workload identity on. In another project, the\n"+
		"new pool needs the same bindings:\n\n", inlineCode(g.GetWorkloadPool()))
	q.code(`DST_PROJECT_NUMBER=$(gcloud projects describe "$DST_PROJECT" --format 'value(projectNumber)')`)
	// going through the Google service accounts, a binding for each ServiceAccount that may act as it
	for _, ga := range g.GetGoogleServiceAccounts() {
		// the names come from the snapshot, so each is a code span, codeList is defined in restore_secrets.go
		q.printf("**%s**, named by %s.\n\n", inlineCode(ga.GetEmail()), codeList(ga.GetServiceAccounts()))
		var cmds []string
		// building a binding for each ServiceAccount that may act as it
		for _, sa := range ga.GetWorkloadIdentityUsers() {
			// the ServiceAccount comes from the snapshot and goes inside double quotes, inQuotes closes them around it when it needs quoting, its defined in restore.go
			// the email is a positional, argWord refuses one gcloud could read as an option, its defined in restore_args.go
			cmds = append(cmds, fmt.Sprintf(`gcloud iam service-accounts add-iam-policy-binding %s --role roles/iam.workloadIdentityUser \`+"\n"+
				`  --member "serviceAccount:$DST_PROJECT.svc.id.goog[%s]"`, argWord(ga.GetEmail()), inQuotes(sa)))
		}
		// checking if its IAM policy was read, if not who may act as it is unknown, so the step says how to see it rather than claiming none may
		// checking then if no ServiceAccount of the pool may act as it, if so the step says so rather than leaving a gap
		switch {
		case !ga.GetPolicyRead() && len(ga.GetWorkloadIdentityUsers()) == 0:
			q.printf("Its IAM policy wasn't read (the export's errors say why), so who may act as\nit isn't known here. See it on the source:\n\n")
			q.code("gcloud iam service-accounts get-iam-policy " + argWord(ga.GetEmail()))
		case len(cmds) == 0:
			q.printf("No ServiceAccount of the source's pool may act as it, so the annotation has\nno effect on the source either.\n\n")
		default:
			q.code(cmds...)
		}
		// checking if it has roles, if so theyre listed, they apply wherever the account is used
		if len(ga.GetProjectRoles()) > 0 {
			q.printf("Its roles on %s, unchanged, which apply from any cluster:\n\n", inlineCode(g.GetProjectId()))
			// listing each role as a code span, so a line break or fence in one cant start a block, inlineCode is defined in internal/shellmd
			for _, r := range ga.GetProjectRoles() {
				q.printf("- %s\n", inlineCode(r))
			}
			q.printf("\n")
		}
	}
	// invoking gkeDirectGrants for the roles granted to ServiceAccounts with no Google service account between, its defined below
	d.gkeDirectGrants(g.GetProjectId(), g.GetDirectGrants())
}

// gkeDirectGrants writes the commands that give the new pool's ServiceAccounts the roles the source's have directly, on the source's project so they reach the same resources
func (d *restoreData) gkeDirectGrants(project string, grants []*snapshotv1alpha1.WorkloadGrant) {
	q := d.gkep
	// checking if there are no direct grants, if so theres no step
	if len(grants) == 0 {
		return
	}
	q.printf("Roles %s grants ServiceAccounts directly, as principals of the pool. Grant\n"+
		"the same to the new pool's, on the same project so they reach the same\n"+
		"resources:\n\n", inlineCode(project))
	pool := `principal://iam.googleapis.com/projects/$DST_PROJECT_NUMBER/locations/global/workloadIdentityPools/$DST_PROJECT.svc.id.goog`
	var cmds, conditional []string
	// building a command for each grant, or listing it when it has a condition
	for _, g := range grants {
		ns, sa, _ := strings.Cut(g.GetServiceAccount(), "/")
		// the namespace and ServiceAccount come from the snapshot and go inside double quotes, inQuotes closes them around each when it needs quoting, its defined in restore.go
		member := pool + "/subject/ns/" + inQuotes(ns) + "/sa/" + inQuotes(sa)
		// checking if its every ServiceAccount of a namespace, which is a principal set
		if sa == "*" {
			member = "principalSet" + strings.TrimPrefix(pool, "principal") + "/namespace/" + inQuotes(ns)
		}
		// checking if the role has a condition, if so its listed to grant by hand, with its condition, each a code span so it reads as text, never a link or HTML, inlineCode is defined in internal/shellmd
		if strings.Contains(g.GetRole(), " (when ") {
			conditional = append(conditional, fmt.Sprintf("%s for %s", inlineCode(g.GetRole()), inlineCode(g.GetServiceAccount())))
			continue
		}
		// the project is a positional and the role a flag's value, argWord and flagArg refuse one gcloud could read as an option, theyre defined in restore_args.go
		cmds = append(cmds, fmt.Sprintf(`gcloud projects add-iam-policy-binding %s %s \`+"\n"+`  --member "%s"`,
			argWord(project), flagArg("--role", g.GetRole()), member))
	}
	// checking if any can be granted by a command
	if len(cmds) > 0 {
		q.code(cmds...)
	}
	// checking if some have conditions, if so theyre listed to grant by hand with the same condition
	if len(conditional) > 0 {
		q.printf("With a condition, to grant by hand with the same condition:\n\n")
		// listing each conditional grant
		for _, c := range conditional {
			q.printf("- %s\n", c)
		}
		q.printf("\n")
	}
}

// lastPart gives back the last part of a Google resource path, a network's name
func lastPart(s string) string { return s[strings.LastIndex(s, "/")+1:] }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
