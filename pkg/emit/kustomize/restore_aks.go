// writes the AKS playbook, platform/azure/aks/RESTORE.md, the cluster's settings held in Azure and the managed identities service accounts use with workload identity

package kustomize

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// aksAddons maps an add-on's name in Azure's API to the name az aks enable-addons takes
var aksAddons = map[string]string{
	"azureKeyvaultSecretsProvider": "azure-keyvault-secrets-provider",
	"azurepolicy":                  "azure-policy",
	"omsagent":                     "monitoring",
	"ingressApplicationGateway":    "ingress-appgw",
	"openServiceMesh":              "open-service-mesh",
	"aciConnectorLinux":            "virtual-node",
	"confcom":                      "confcom",
	"httpApplicationRouting":       "http_application_routing",
}

// aksSettings writes the AKS playbook's step for the cluster's settings, what to match when creating the new cluster and what to turn on
func (d *restoreData) aksSettings() {
	q := d.aksp
	// checking if theres no AKS playbook, if so this step isnt written
	if q == nil {
		return
	}
	q.section("Cluster settings outside Kubernetes")
	az := d.s.GetInventory().GetAzure()
	// checking if the export was taken without --cloud, if so the step says how to see the settings on the source instead
	if az == nil {
		q.printf("Networking, add-ons and node pools are AKS settings, not Kubernetes objects.\n" +
			"Export with `--cloud` to have them listed here, or show them on the source:\n\n")
		q.code(`az aks show -g '<source-resource-group>' ` + flagArg("--name", d.s.GetCluster().GetName()))
		return
	}
	n := az.GetNetwork()
	q.printf("The source's settings, to match when creating the new cluster. Most network\n" +
		"settings are set when it's created; pod and service ranges must not overlap\n" +
		"the new cluster's virtual network.\n\n")
	q.printf("| Setting | Source |\n|---|---|\n")
	// row writes one setting of the table, leaving out a value thats unknown
	// name is a fixed label, or a node pool's with its name already a code span by codeCell
	row := func(name, value string) {
		// checking if the value is known, an unset one is left out
		if value != "" {
			q.printf("| %s | `%s` |\n", name, cell(value))
		}
	}
	row("Kubernetes version", az.GetKubernetesVersion())
	row("Tier", az.GetSkuTier())
	row("Network plugin", strings.TrimSpace(n.GetPlugin()+" "+n.GetPluginMode()))
	row("Network policy", n.GetPolicy())
	row("Dataplane", n.GetDataplane())
	row("Pod range", n.GetPodCidr())
	row("Service range", n.GetServiceCidr())
	row("DNS service address", n.GetDnsServiceIp())
	row("Outbound", n.GetOutboundType())
	row("OIDC issuer", text.Choose(az.GetOidcIssuer() != "", "on", "off"))
	row("Workload identity", text.Choose(az.GetWorkloadIdentity(), "on", "off"))
	// going through the node pools, a row each
	for _, p := range az.GetNodePools() {
		size := fmt.Sprintf("%d", p.GetCount())
		// checking if the autoscaler runs it, if so its bounds are shown
		if p.GetMaxCount() > 0 {
			size = fmt.Sprintf("%d to %d", p.GetMinCount(), p.GetMaxCount())
		}
		zones := ""
		// checking if its spread over zones
		if len(p.GetZones()) > 0 {
			zones = ", zones " + strings.Join(p.GetZones(), ", ")
		}
		// the pool's name comes from the snapshot, so its a code span, codeCell is defined in restore_secrets.go
		row("Node pool "+codeCell(p.GetName()), fmt.Sprintf("%s %s %s, %s nodes%s", p.GetMode(), p.GetOsType(), p.GetVmSize(), size, zones))
	}
	q.printf("\n")
	// checking if the source had workload identity, if so the new cluster needs it and the OIDC issuer before the identity step
	if az.GetWorkloadIdentity() || az.GetOidcIssuer() != "" {
		q.printf("Turn on the OIDC issuer and workload identity, which the identity step needs:\n\n")
		q.code(`az aks update -g "$DST_RG" -n "$DST_CLUSTER" --enable-oidc-issuer --enable-workload-identity`)
	}
	// checking if add-ons were on, if so the command to turn them on
	if len(az.GetAddons()) > 0 {
		var names, unknown []string
		// going through the add-ons, by the name az takes
		for _, a := range az.GetAddons() {
			// checking if az knows this add-on, if so its name for az goes on the command, otherwise its named for the user
			if cli, ok := aksAddons[a]; ok {
				names = append(names, cli)
			} else {
				unknown = append(unknown, a)
			}
		}
		// checking if az knows any of them
		if len(names) > 0 {
			q.printf("Turn on the same add-ons. Some take settings of their own, like the Log\n" +
				"Analytics workspace for monitoring; `az aks enable-addons --help` lists them.\n\n")
			q.code(`az aks enable-addons -g "$DST_RG" -n "$DST_CLUSTER" --addons ` + strings.Join(names, ","))
		}
		// checking if some arent in the map, if so theyre named for the user to find
		if len(unknown) > 0 {
			q.printf("Also on in the source, by Azure's name: %s.\n\n", codeList(unknown))
		}
	}
	// checking if some azure reads failed, if so the step lists them since the playbook may be missing those
	if len(az.GetErrors()) > 0 {
		q.printf("Not read from Azure (the playbook may be missing these):\n\n")
		// listing each failed read
		for _, e := range az.GetErrors() {
			q.printf("- %s\n", textCell(e))
		}
		q.printf("\n")
	}
}

// aksIdentity writes the AKS playbook's workload identity step, a federated credential on each identity for the new cluster's issuer
// on another platform, RESTORE.md gets a note that the service accounts naming a client id get no Azure credentials there
func (d *restoreData) aksIdentity(p *playbook) {
	var named []string // namespace/name of each ServiceAccount naming a client id
	// going through what was written for ServiceAccounts naming a managed identity
	for _, w := range d.written {
		r := w.resource
		// checking if its a ServiceAccount naming a client id
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" && annotation(d.manifests.of(r), capability.IdentityAnnotation(capability.Azure)) != "" {
			named = append(named, r.Namespace+"/"+r.Name)
		}
	}
	az := d.s.GetInventory().GetAzure()
	q := d.aksp
	// checking if no ServiceAccount names a client id and the source has no managed identity, if so theres no step
	if len(named) == 0 && len(az.GetManagedIdentities()) == 0 {
		return
	}
	// checking if theres no AKS playbook, if so RESTORE.md notes the service accounts, which get no Azure credentials off AKS
	if q == nil {
		p.section("Workload identity")
		p.printf("These service accounts sign in to Azure as a managed identity with AKS\n"+
			"workload identity, which needs an AKS cluster with a federated credential for\n"+
			"it. Elsewhere, give them the target's own identity: %s.\n", codeList(named))
		return
	}
	q.section("Workload identity")
	// checking if the export was taken without --cloud, if so the step names the service accounts and how to see their identities
	if az == nil {
		q.printf("These service accounts use a managed identity: %s. Export with `--cloud`\n"+
			"to have each identity's federated credential and roles listed here, or list\n"+
			"them on the source with `az identity federated-credential list`.\n", codeList(named))
		return
	}
	q.printf("Each managed identity trusts the source cluster's OIDC issuer for its\n" +
		"service accounts. Give it a federated credential for the new cluster's issuer\n" +
		"too. The identity and its roles stay as they are.\n\n")
	q.code(`DST_ISSUER=$(az aks show -g "$DST_RG" -n "$DST_CLUSTER" --query oidcIssuerProfile.issuerUrl -o tsv)`)
	// going through the identities, the commands for each credential and the roles it keeps
	for _, mi := range az.GetManagedIdentities() {
		// the names come from the snapshot, so each is a code span, codeList is defined in restore_secrets.go
		q.printf("**%s** (resource group %s), used by %s.\n\n", inlineCode(mi.GetName()), inlineCode(mi.GetResourceGroup()), codeList(mi.GetServiceAccounts()))
		var cmds []string
		// going through its credentials for the source's issuer, one for the new cluster each
		for _, f := range mi.GetFederatedCredentials() {
			aud := "api://AzureADTokenExchange"
			// checking if the credential names its audiences, if so the same go on the new one, each checked by argWord, an audience like --issuer=... would replace the new issuer, its defined in restore_args.go
			if len(f.GetAudiences()) > 0 {
				auds := make([]string, len(f.GetAudiences()))
				for i, a := range f.GetAudiences() {
					auds[i] = argWord(a)
				}
				aud = strings.Join(auds, " ")
			}
			// each value from the snapshot is checked by argWord or flagArg, az reads a value starting with @ as a file, theyre defined in restore_args.go
			cmds = append(cmds, fmt.Sprintf(`az identity federated-credential create --name=%s-"$DST_CLUSTER" %s %s \`+"\n"+
				`  --issuer "$DST_ISSUER" %s --audiences %s`,
				argWord(f.GetName()), flagArg("--identity-name", mi.GetName()), flagArg("--resource-group", mi.GetResourceGroup()), flagArg("--subject", f.GetSubject()), aud))
		}
		// checking if its federated credentials were read, if not which trust the source is unknown, so the step says how to see them rather than claiming none do
		// checking then if it had none for this issuer, if so the step says so rather than leaving a gap
		switch {
		case !mi.GetFederatedCredentialsRead() && len(mi.GetFederatedCredentials()) == 0:
			q.printf("Its federated credentials weren't read (the export's errors say why), so which\ntrust the source's issuer isn't known here. See them on the source:\n\n")
			q.code("az identity federated-credential list " + flagArg("--identity-name", mi.GetName()) + " " + flagArg("--resource-group", mi.GetResourceGroup()))
		case len(cmds) == 0:
			q.printf("It has no federated credential for the source's issuer, so there is no credential to add.\n\n")
		default:
			q.code(cmds...)
		}
		// checking if it has roles, if so theyre listed, they apply wherever the identity is used
		if len(mi.GetRoleAssignments()) > 0 {
			q.printf("Its roles, unchanged, which apply in any cluster it's used from:\n\n")
			// listing each role and its scope, each a code span since they come from the snapshot, inlineCode is defined in internal/shellmd
			for _, ra := range mi.GetRoleAssignments() {
				q.printf("- %s on %s\n", inlineCode(ra.GetRole()), inlineCode(ra.GetScope()))
			}
			q.printf("\n")
		}
	}
}

// platformPointer writes the step of RESTORE.md that points to a platform's playbook, q, AKS or GKE by name, and says when to follow it
func (d *restoreData) platformPointer(p *playbook, name string, q *playbook) {
	p.section(name + " settings")
	p.printf("The source ran on %s. **If the new cluster is %s too**, follow these now; on\n"+
		"another platform skip them: the steps here cover what Kubernetes needs, and\n"+
		"its own identity, storage and secret services take their place. For EKS, AKS or\n"+
		"GKE, `setdrift translate --to <platform>` writes this export for it, with its own\n"+
		"RESTORE.md to follow instead of this one.\n\n", d.cls.Summary(), name)
	// checking if the playbook has steps, if so its linked with their titles, lowerList is defined in restore.go
	if len(q.steps) > 0 {
		p.printf("- [%s/RESTORE.md](%s/RESTORE.md): %s\n\n", d.platDir, d.platDir, lowerList(q.titles()))
	}
	p.printf("Then apply the %s set, `%s/`, instead of the generic one where the steps\n"+
		"below say so: it is the generic set plus the objects that need %s.\n", name, d.platDir, name)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
