// removes what the Azure Workload Identity webhook added to a bare Pod when it was created, the way eksidentity.go does for EKS
// the names, paths and values are the ones azure-workload-identity writes, from its pkg/webhook/webhook.go and pkg/webhook/consts.go,
// in both shapes it has used, a fixed token volume up to v1.5 (what AKS runs) and one named after a hash of the Pod's name from v1.6
// the evidence is the same as for EKS, the Pod has managedFields, no field manager owns the field, and the field holds exactly what the webhook writes for the Pod's ServiceAccount

package normalize

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// AzureIdentityRemoved is the code of the finding on a Pod whose Azure Workload Identity injection was left out
const AzureIdentityRemoved = "AZURE_IDENTITY_REMOVED"

// AzureProxyOn is the code of the finding on a Pod or Pod template whose inject-proxy-sidecar annotation reads as off, which the webhook takes as on
const AzureProxyOn = "AZURE_PROXY_SIDECAR_ON"

// AzureProxyRejected is the code of the finding on an AKS Pod or Pod template the webhook refuses to create, on the node's network and asking for the proxy
const AzureProxyRejected = "AZURE_PROXY_SIDECAR_REJECTED"

// the label a Pod carries for the webhook to mutate it, the annotations on its ServiceAccount, and the Pod annotation asking for the proxy
const (
	azureUseLabel      = "azure.workload.identity/use"
	azureClientIDAnn   = "azure.workload.identity/client-id"
	azureTenantIDAnn   = "azure.workload.identity/tenant-id"
	azureProxyAnn      = "azure.workload.identity/inject-proxy-sidecar"
	azureAudience      = "api://AzureADTokenExchange"
	azureProxyInit     = "azwi-proxy-init"
	azureProxy         = "azwi-proxy"
	azureProxyInitRepo = "proxy-init"
	azureProxyRepo     = "proxy"
)

// the token volume up to v1.5, its name is also the token's path, and its mount
const (
	azureLegacyVolume = "azure-identity-token"
	azureLegacyMount  = "/var/run/secrets/azure/tokens"
)

// the token volume from v1.6, named by the prefix and a hash of the Pod's name, mounted under the path prefix and the same hash
const (
	azureVolumePrefix = "azure-workload-identity-reserved-"
	azureMountPrefix  = "/var/run/secrets/azure/wi/"
	azureTokenPath    = "token/azure-identity-token"
)

// azureAuthorityHosts are the Microsoft Entra endpoints the webhook writes to AZURE_AUTHORITY_HOST, one per Azure cloud, from go-autorest's environments
var azureAuthorityHosts = []string{"https://login.microsoftonline.com/", "https://login.microsoftonline.us/", "https://login.chinacloudapi.cn/", "https://login.microsoftonline.de/"}

// azureAccounts takes the collected objects and gives back the workload identity annotations of each ServiceAccount, keyed by namespace and name, client ID first, tenant ID second
// every ServiceAccount is in it, the webhook mutates a labeled Pod whatever its ServiceAccount sets
func azureAccounts(objs []*resource.Object) map[[2]string][2]string {
	out := map[[2]string][2]string{}
	// going through each object, looking for ServiceAccounts
	for _, o := range objs {
		// checking if its a ServiceAccount
		if gvk := o.GroupVersionKind(); gvk.Group != "" || gvk.Kind != "ServiceAccount" {
			continue
		}
		ann := o.GetAnnotations()
		out[[2]string{o.GetNamespace(), o.GetName()}] = [2]string{ann[azureClientIDAnn], ann[azureTenantIDAnn]}
	}
	return out
}

// azureIdentity takes a bare Pod and the ServiceAccounts azureAccounts found, and removes what the webhook added for Azure Workload Identity
// the env vars, the token volume, its mounts and the proxy containers go, each only when no field manager owns it, the Pod's label and annotations are the user's and stay
// the Pod's ServiceAccount must be in the export, AZURE_CLIENT_ID and AZURE_TENANT_ID must hold what it sets
func azureIdentity(o *resource.Object, accounts map[[2]string][2]string) {
	// checking if the Pod has managedFields and the label the webhook selects on, without managedFields theres no telling what someone sent
	if len(o.GetManagedFields()) == 0 || o.GetLabels()[azureUseLabel] != "true" {
		return
	}
	spec, _ := o.Object["spec"].(map[string]any)
	// checking if the Pod has no spec
	if spec == nil {
		return
	}
	sa, _ := spec["serviceAccountName"].(string)
	// checking if the Pod names no ServiceAccount, if so the webhook read the default one
	if sa == "" {
		sa = "default"
	}
	ids, ok := accounts[[2]string{o.GetNamespace(), sa}]
	// checking if the ServiceAccount isnt in the export, if so the client and tenant IDs cant be checked
	if !ok {
		return
	}
	// invoking azureVolume to find the token volume the webhook wrote, its defined below
	m := azureVolume(o, spec, ids)
	// checking if theres none, if so the webhook added nothing that can be told apart
	if m == nil {
		return
	}

	// removing the proxy containers first, the webhook gave them the env vars and mount too
	proxies := 0
	// checking if the Pod asked for the proxy, the webhook adds it on the annotation alone
	if _, ok := o.GetAnnotations()[azureProxyAnn]; ok {
		proxies += dropProxy(o, spec, "initContainers", map[string]string{azureProxyInit: azureProxyInitRepo, azureProxy: azureProxyRepo})
		proxies += dropProxy(o, spec, "containers", map[string]string{azureProxy: azureProxyRepo})
	}

	envs, used := 0, false
	// going through each container, removing the env vars and mount when the webhook added all of them
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			name, _ := c["name"].(string)
			// invoking eksAdded to check the mount and every env var, its defined in eksidentity.go
			if !eksAdded(o, field, name, c, *m) {
				continue
			}
			used = true
			var mounts []any
			// going through each mount, removing the token's
			for _, mt := range items(c, "volumeMounts") {
				// checking if its the token volume's mount
				if mt["name"] == m.volume {
					continue
				}
				mounts = append(mounts, mt)
			}
			setOrDrop(c, "volumeMounts", mounts)
			var env []any
			// going through each env var, removing the ones the webhook added, their values and owners were checked already
			for _, e := range items(c, "env") {
				key, _ := e["name"].(string)
				// checking if the webhook adds it, invoking eksEnv which is defined in eksidentity.go
				if v, isString := e["value"].(string); isString && eksEnv([]eksMode{*m}, key, v) {
					envs++
					continue
				}
				env = append(env, e)
			}
			setOrDrop(c, "env", env)
		}
	}
	vols := 0
	// removing the token volume, unless a container still mounts it, invoking mounted which is defined in eksidentity.go
	if !mounted(spec, m.volume) && len(dropInjected(o, spec, "volumes", []string{m.volume})) > 0 {
		vols++
	}
	// checking if anything was removed, if not the Pod stays as it is
	if !used && vols == 0 && proxies == 0 {
		return
	}
	extra := ""
	// checking if proxy containers went too, if so the finding names them
	if proxies > 0 {
		extra = ", " + text.Plural(proxies, "proxy container", "proxy containers")
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, AzureIdentityRemoved,
		"left out what Azure Workload Identity added (%s, %s%s and their mounts); "+
			"its webhook adds them again when the Pod is created with the %s label set to \"true\"", text.Plural(envs, "env var", "env vars"), text.Plural(vols, "volume", "volumes"), extra, azureUseLabel)
}

// replicationControllerGK is the GroupKind of a ReplicationController, which only azureProxyOn's rejected check reads
var replicationControllerGK = schema.GroupKind{Kind: "ReplicationController"}

// azureProxyOn takes a Pod or a workload and adds a finding when its Pod's inject-proxy-sidecar annotation reads as off, like "false"
// the webhook checks only that the key is there, shouldInjectProxySidecar in its pkg/webhook/webhook.go, so any value turns the proxy on
// it sees only Pods with the use label set to "true", its objectSelector in deploy/azure-wi-webhook.yaml, so a Pod without it gets no finding
// a value that reads as on is what the user asked for and gets no finding
// on AKS a Pod with hostNetwork true and the key, any value, gets AzureProxyRejected instead, Handle in webhook.go refuses to add the proxy there, the same check as proxyReason in pkg/verify/dryrun.go
// the source's Pods were made before the webhook or are refused already, either way an export applied again is refused
func azureProxyOn(o *resource.Object, aks bool) {
	gk := o.GroupVersionKind().GroupKind()
	path, ok := podSpecPath[gk]
	rc := gk == replicationControllerGK
	// checking if its a ReplicationController, podSpecPath leaves it out so its defaults stay, only the rejected check reads its template
	if rc {
		path, ok = []string{"spec", "template", "spec"}, true
	}
	// checking if the kind has no Pod spec
	if !ok {
		return
	}
	// the Pod's own metadata, or the template's, which sits next to its spec
	meta := append(slices.Clone(path[:len(path)-1]), "metadata")
	v, found, _ := unstructured.NestedString(o.Object, append(slices.Clone(meta), "annotations", azureProxyAnn)...)
	use, _, _ := unstructured.NestedString(o.Object, append(slices.Clone(meta), "labels", azureUseLabel)...)
	hostNet, _, _ := unstructured.NestedBool(o.Object, append(slices.Clone(path), "hostNetwork")...)
	// checking if the webhook sees the Pod and the key is there
	if use != "true" || !found {
		return
	}
	// checking if the source is AKS and the Pod is on the node's network, if so the webhook refuses it, which matters more than an unwanted proxy
	if aks && hostNet {
		// invoking AddFinding to say the Pod cant be created as it is, its defined in pkg/resource/resource.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AzureProxyRejected,
			"the Pod has hostNetwork set to true and the annotation %s, so Azure Workload Identity's webhook refuses to create it. "+
				"The webhook can't add its proxy sidecar to a Pod on the node's network, and any value of the key asks for one. Delete the key, or set hostNetwork to false.", azureProxyAnn)
		return
	}
	// checking if its a ReplicationController or the value reads as on, the proxy-on warning has never covered ReplicationControllers
	if rc || !proxyOff(v) {
		return
	}
	// invoking AddFinding to say the proxy is on, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AzureProxyOn,
		"the Pod annotation %s is %q. Azure Workload Identity's webhook checks only that the key is there, so any value turns on the proxy sidecar. Delete the key to keep the proxy off.", azureProxyAnn, v)
}

// proxyOff tells if an inject-proxy-sidecar value reads as off, false as ParseBool reads it, or no, off, disabled or empty, whatever the case
func proxyOff(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	b, err := strconv.ParseBool(v)
	return (err == nil && !b) || slices.Contains([]string{"no", "off", "disabled", ""}, v)
}

// azureVolume takes a Pod and its ServiceAccount's client and tenant IDs, and gives back what the webhook adds to each container when the Pod has the token volume as the webhook writes it, nil when it doesnt
// the volume is the fixed one up to v1.5, or from v1.6 the one named after the Pod's name, or its generateName when the name wasnt set yet
func azureVolume(o *resource.Object, spec map[string]any, ids [2]string) *eksMode {
	var m *eksMode
	file := ""
	// checking if its the fixed volume, invoking tokenVolume which is defined in eksidentity.go
	if tokenVolume(spec, azureLegacyVolume, azureAudience, azureLegacyVolume) {
		m = &eksMode{volume: azureLegacyVolume, mount: azureLegacyMount}
		file = azureLegacyMount + "/" + azureLegacyVolume
	}
	// going through each name the webhook could have hashed, looking for the volume named after it
	for _, name := range []string{o.GetName(), o.GetGenerateName() + " (prefix)"} {
		h := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:63-len(azureVolumePrefix)]
		// checking if no volume was found yet and this ones there
		if m == nil && tokenVolume(spec, azureVolumePrefix+h, azureAudience, azureTokenPath) {
			m = &eksMode{volume: azureVolumePrefix + h, mount: azureMountPrefix + h}
			file = azureMountPrefix + h + "/" + azureTokenPath
		}
	}
	// checking if neither is there
	if m == nil {
		return nil
	}
	m.name = "Azure Workload Identity"
	m.env = map[string]func(string) bool{
		"AZURE_FEDERATED_TOKEN_FILE": func(v string) bool { return v == file },
		"AZURE_AUTHORITY_HOST":       func(v string) bool { return containsName(azureAuthorityHosts, v) },
		// the ServiceAccount's tenant ID, or the cluster's from the webhook's config when it sets none
		"AZURE_TENANT_ID": func(v string) bool { return v != "" && (ids[1] == "" || v == ids[1]) },
	}
	// checking if the ServiceAccount sets a client ID, the webhook adds AZURE_CLIENT_ID only then
	if ids[0] != "" {
		m.env["AZURE_CLIENT_ID"] = func(v string) bool { return v == ids[0] }
	}
	return m
}

// dropProxy takes a Pod and one of its container lists, removes the proxy containers the webhook added to it, each named as the webhook names it, from the image it uses, and owned by no field manager, and gives back how many it removed
// repos gives the image repository each container name runs
func dropProxy(o *resource.Object, spec map[string]any, field string, repos map[string]string) int {
	var names []string
	// going through each container, keeping the names of the proxy ones
	for _, c := range items(spec, field) {
		name, _ := c["name"].(string)
		image, _ := c["image"].(string)
		// checking if the name is a proxy's and the image is the proxy's, the registry and tag can be anything
		if repo, ok := repos[name]; ok && imageRepo(image) == repo {
			names = append(names, name)
		}
	}
	// invoking dropInjected to remove the ones no one sent, its defined in injection.go
	return len(dropInjected(o, spec, field, names))
}

// imageRepo gives back the last part of an image's repository, without the registry, path, tag or digest
func imageRepo(image string) string {
	// removing the digest
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	// keeping what follows the last slash
	if i := strings.LastIndex(image, "/"); i >= 0 {
		image = image[i+1:]
	}
	// removing the tag
	if i := strings.Index(image, ":"); i >= 0 {
		image = image[:i]
	}
	return image
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
