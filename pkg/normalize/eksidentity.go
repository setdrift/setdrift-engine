// removes what the EKS Pod Identity webhook added to a bare Pod when it was created, for IRSA and for EKS Pod Identity, the same way injection.go does for Istio
// the names, paths and values are the ones amazon-eks-pod-identity-webhook writes, from its pkg/handler/handler.go, pkg/handler/workloadidentity.go and pkg/constants.go
// the webhook keeps no list of what it added, so the evidence is that the Pod has managedFields and no field manager owns the field, like admissionSet in defaults.go,
// and that the field holds exactly what the webhook writes for the Pod's service account

package normalize

import (
	"fmt"
	"strings"

	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// EKSIdentityRemoved is the code of the finding on a Pod whose IRSA or EKS Pod Identity injection was left out
const EKSIdentityRemoved = "EKS_IDENTITY_REMOVED"

// the annotations on a ServiceAccount that bind it to an IAM role for IRSA, and set the token's audience
const (
	irsaRoleAnnotation     = "eks.amazonaws.com/role-arn"
	irsaAudienceAnnotation = "eks.amazonaws.com/audience"
)

// what the webhook adds for IRSA, the token volume, its mount and the two env vars naming the role and the token
const (
	irsaVolume    = "aws-iam-token"
	irsaMountPath = "/var/run/secrets/eks.amazonaws.com/serviceaccount"
	irsaTokenPath = "token"
	// irsaAudience is the audience the webhook gives the token when the ServiceAccount sets none
	irsaAudience = "sts.amazonaws.com"
)

// what the webhook adds for EKS Pod Identity, the label, the token volume, its mount and the two env vars pointing the SDK at the Pod Identity Agent
const (
	podIdentityLabel     = "eks.amazonaws.com/pod-identity"
	podIdentityVolume    = "eks-pod-identity-token"
	podIdentityMountPath = "/var/run/secrets/pods.eks.amazonaws.com/serviceaccount"
	podIdentityAudience  = "pods.eks.amazonaws.com"
	// the workload identity socket, added next to Pod Identity when the association turns on SPIFFE identities
	workloadIdentityVolume    = "eks-workload-identity-socket"
	workloadIdentityMountPath = "/var/run/secrets/pods.eks.amazonaws.com/workloadidentity"
	workloadIdentityDriver    = "spiffe.csi.eks.amazonaws.com"
)

// podIdentityURIs are the Pod Identity Agent's credential endpoints, on its IPv4 and IPv6 link-local addresses
var podIdentityURIs = []string{"http://169.254.170.23/v1/credentials", "http://[fd00:ec2::23]/v1/credentials"}

// eksMode is one way the webhook injects credentials, what it adds to the pod spec and to each container
type eksMode struct {
	name   string
	volume string
	mount  string
	// env gives back, for each env var the mode adds, whether a value is the one the webhook writes
	env map[string]func(string) bool
}

// irsaRoles takes the collected objects and gives back the IAM role each ServiceAccount with the IRSA annotation names, keyed by namespace and name, and the audience it sets
func irsaRoles(objs []*resource.Object) map[[2]string][2]string {
	out := map[[2]string][2]string{}
	// going through each object, looking for ServiceAccounts
	for _, o := range objs {
		// checking if its a ServiceAccount
		if gvk := o.GroupVersionKind(); gvk.Group != "" || gvk.Kind != "ServiceAccount" {
			continue
		}
		ann := o.GetAnnotations()
		// checking if it names a role, if so its bound
		if role := ann[irsaRoleAnnotation]; role != "" {
			aud := ann[irsaAudienceAnnotation]
			// checking if it sets no audience, if so the webhook's default is used
			if aud == "" {
				aud = irsaAudience
			}
			out[[2]string{o.GetNamespace(), o.GetName()}] = [2]string{role, aud}
		}
	}
	return out
}

// eksIdentity takes a bare Pod and the IRSA roles irsaRoles found, and removes what the webhook added for IRSA or EKS Pod Identity
// the env vars, the token volume and its mounts go, and the region and STS env vars the webhook adds next to them, each only when no field manager owns it
// IRSA needs the Pod's ServiceAccount in the export with the role annotation, and AWS_ROLE_ARN must name that role
// a Pod Identity association lives in the EKS API, not in the cluster, so its evidence is the webhook's label and the exact values it writes
func eksIdentity(o *resource.Object, roles map[[2]string][2]string) {
	// checking if the Pod has managedFields, without them theres no telling what someone sent, and the user may have set the same env vars by hand
	if len(o.GetManagedFields()) == 0 {
		return
	}
	spec, _ := o.Object["spec"].(map[string]any)
	// checking if the Pod has no spec
	if spec == nil {
		return
	}
	var modes []eksMode
	sa, _ := spec["serviceAccountName"].(string)
	// checking if the ServiceAccount is bound to a role for IRSA, and the token volume is the one the webhook writes for it
	if bound, ok := roles[[2]string{o.GetNamespace(), sa}]; ok && tokenVolume(spec, irsaVolume, bound[1], irsaTokenPath) {
		file := irsaMountPath + "/" + irsaTokenPath
		modes = append(modes, eksMode{name: "IRSA", volume: irsaVolume, mount: irsaMountPath, env: map[string]func(string) bool{
			"AWS_ROLE_ARN":                func(v string) bool { return v == bound[0] },
			"AWS_WEB_IDENTITY_TOKEN_FILE": func(v string) bool { return v == file || v == windowsPath(file) },
		}})
	}
	// checking if the webhook labeled the Pod for Pod Identity and no one sent the label, and the token volume is the one it writes, invoking injected which is defined in injection.go
	if o.GetLabels()[podIdentityLabel] == "enabled" && injected(o, "metadata", "labels", podIdentityLabel) &&
		tokenVolume(spec, podIdentityVolume, podIdentityAudience, podIdentityVolume) {
		file := podIdentityMountPath + "/" + podIdentityVolume
		modes = append(modes, eksMode{name: "EKS Pod Identity", volume: podIdentityVolume, mount: podIdentityMountPath, env: map[string]func(string) bool{
			"AWS_CONTAINER_CREDENTIALS_FULL_URI":     func(v string) bool { return containsName(podIdentityURIs, v) },
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": func(v string) bool { return v == file || v == windowsPath(file) },
		}})
		// checking if the webhook added the workload identity socket too, its CSI volume is the evidence
		if socketVolume(spec) {
			modes = append(modes, eksMode{name: "workload identity", volume: workloadIdentityVolume, mount: workloadIdentityMountPath, env: map[string]func(string) bool{
				"SPIFFE_ENDPOINT_SOCKET": func(v string) bool { return v == "unix://"+workloadIdentityMountPath+"/agent.sock" },
			}})
		}
	}
	// checking if neither way was used, if so theres nothing the webhook added
	if len(modes) == 0 {
		return
	}

	used := map[string]bool{}
	envs := 0
	// going through each container, removing what each mode added to it
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			name, _ := c["name"].(string)
			// invoking eksContainer to remove it, its defined below
			envs += eksContainer(o, field, name, c, modes, used)
		}
	}
	// removing each mode's volume, unless a container still mounts it, as one the user sent would
	vols := 0
	for _, m := range modes {
		// checking if a container still mounts the volume
		if mounted(spec, m.volume) {
			continue
		}
		// invoking dropInjected to remove the volume if no one sent it, its defined in injection.go
		if len(dropInjected(o, spec, "volumes", []string{m.volume})) > 0 {
			used[m.name] = true
			vols++
		}
	}
	// checking if anything was removed, if not the Pod stays as it is, label and all
	if len(used) == 0 {
		return
	}
	labels := o.GetLabels()
	// removing the Pod Identity label when no one sent it
	if _, ok := labels[podIdentityLabel]; ok && injected(o, "metadata", "labels", podIdentityLabel) {
		delete(labels, podIdentityLabel)
		setLabels(o, labels)
	}
	var names []string
	// naming the modes something was removed for, in the order they were found
	for _, m := range modes {
		// checking if something was removed for it
		if used[m.name] {
			names = append(names, m.name)
		}
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, EKSIdentityRemoved,
		"left out what EKS added for %s (%s, %s and their mounts); "+
			"EKS adds them again when the Pod is created with a service account that has an IAM role, by annotation for IRSA or by a Pod Identity association", strings.Join(names, " and "), text.Plural(envs, "env var", "env vars"), text.Plural(vols, "volume", "volumes"))
}

// eksContainer takes a Pod, a container and the modes in use, removes what each mode added to it, marks those modes in used, and gives back how many env vars it removed
// a mode's mount and env vars go together or not at all, each must hold the webhook's value and be owned by no field manager, so a Pod never keeps half its credentials
// AWS_REGION, AWS_DEFAULT_REGION and AWS_STS_REGIONAL_ENDPOINTS go too when no one sent them, but only from a container a mode was removed from, the webhook adds them alongside
func eksContainer(o *resource.Object, field, name string, c map[string]any, modes []eksMode, used map[string]bool) int {
	var done []eksMode
	// going through each mode, keeping the ones whose mount and every env var the webhook added here
	for _, m := range modes {
		// invoking eksAdded to check, its defined below
		if eksAdded(o, field, name, c, m) {
			done = append(done, m)
			used[m.name] = true
		}
	}
	// checking if no mode added to this container, if so it stays as it is
	if len(done) == 0 {
		return 0
	}
	var mounts []any
	// going through each mount, removing the ones a removed mode added
	for _, item := range items(c, "volumeMounts") {
		// checking if its a removed mode's mount
		if modeFor(done, fmt.Sprint(item["name"])) != nil {
			continue
		}
		mounts = append(mounts, item)
	}
	setOrDrop(c, "volumeMounts", mounts)

	n := 0
	var env []any
	// going through each env var, removing the ones a removed mode added, and the region vars no one sent
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, isString := e["value"].(string)
		// checking if a removed mode adds it, its value and owner were checked already, or its a region var no one sent
		if isString && (eksEnv(done, key, v) || (regionEnv(key, v) && containerItem(o, field, name, "env", "name", key))) {
			n++
			continue
		}
		env = append(env, e)
	}
	setOrDrop(c, "env", env)
	return n
}

// eksAdded tells if the mode's mount and each of its env vars are in the container as the webhook writes them, and no field manager owns any of them
func eksAdded(o *resource.Object, field, name string, c map[string]any, m eksMode) bool {
	found := false
	// going through each mount, looking for the mode's
	for _, mt := range items(c, "volumeMounts") {
		path, _ := mt["mountPath"].(string)
		// checking if its the mode's volume at the mode's path, and no one sent it, invoking containerItem which is defined below
		if mt["name"] == m.volume {
			if strings.TrimSuffix(path, "/") != m.mount || !containerItem(o, field, name, "volumeMounts", "mountPath", path) {
				return false
			}
			found = true
		}
	}
	// checking if the mount isnt there
	if !found {
		return false
	}
	// going through each env var the mode adds, it must be there with the webhook's value and no owner
	for key, ok := range m.env {
		v, has := "", false
		for _, e := range items(c, "env") {
			// checking if its this env var
			if e["name"] == key {
				v, has = e["value"].(string)
			}
		}
		// checking if its missing, holds another value, or someone sent it
		if !has || !ok(v) || !containerItem(o, field, name, "env", "name", key) {
			return false
		}
	}
	return true
}

// eksEnv tells if one of the modes adds the env var key with the value v
func eksEnv(modes []eksMode, key, v string) bool {
	for _, m := range modes {
		// checking if the mode adds it with this value
		if ok := m.env[key]; ok != nil && ok(v) {
			return true
		}
	}
	return false
}

// regionEnv tells if the env var is one of the region or STS ones the webhook adds when the cluster or ServiceAccount configures them, with a value it writes
func regionEnv(key, v string) bool {
	switch key {
	case "AWS_REGION", "AWS_DEFAULT_REGION":
		return v != ""
	case "AWS_STS_REGIONAL_ENDPOINTS":
		return v == "regional"
	}
	return false
}

// modeFor gives back the mode whose volume is vol, nil when none is
func modeFor(modes []eksMode, vol string) *eksMode {
	for i := range modes {
		// checking if its this mode's volume
		if modes[i].volume == vol {
			return &modes[i]
		}
	}
	return nil
}

// tokenVolume tells if the pod spec has the volume name as the webhook writes it, a projected volume with one service account token of that audience and path
func tokenVolume(spec map[string]any, name, audience, path string) bool {
	for _, v := range items(spec, "volumes") {
		// checking if its the volume
		if v["name"] != name {
			continue
		}
		proj, _ := v["projected"].(map[string]any)
		sources, _ := proj["sources"].([]any)
		// checking if it has exactly one source
		if len(sources) != 1 {
			return false
		}
		src, _ := sources[0].(map[string]any)
		tok, _ := src["serviceAccountToken"].(map[string]any)
		return tok != nil && tok["audience"] == audience && tok["path"] == path
	}
	return false
}

// socketVolume tells if the pod spec has the workload identity socket volume as the webhook writes it, a CSI volume of the SPIFFE driver
func socketVolume(spec map[string]any) bool {
	for _, v := range items(spec, "volumes") {
		// checking if its the volume
		if v["name"] == workloadIdentityVolume {
			csi, _ := v["csi"].(map[string]any)
			return csi != nil && csi["driver"] == workloadIdentityDriver
		}
	}
	return false
}

// mounted tells if any container in the pod spec still mounts the volume
func mounted(spec map[string]any, vol string) bool {
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			for _, m := range items(c, "volumeMounts") {
				// checking if this mount is the volume
				if m["name"] == vol {
					return true
				}
			}
		}
	}
	return false
}

// windowsPath gives back the path the webhook writes for a Windows Pod, under C: with backslashes
func windowsPath(p string) string {
	return "C:" + strings.ReplaceAll(p, "/", `\`)
}

// containerItem tells if no field manager owns the item of a container's list, the env var or mount keyed by key and value, see unownedPath in injection.go
func containerItem(o *resource.Object, field, container, list, key, value string) bool {
	fp, err := fieldpath.MakePath("spec", field, fieldpath.KeyByFields("name", container), list, fieldpath.KeyByFields(key, value))
	// checking if the path couldnt be made, if so theres no proof
	if err != nil {
		return false
	}
	return unownedPath(o, fp)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
