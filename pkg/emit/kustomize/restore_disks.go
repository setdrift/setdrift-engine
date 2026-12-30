// writes RESTORE.md's snapshot and copy commands for Azure managed disks and Google Compute Engine persistent disks

package kustomize

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	k8sresource "k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// azureDisk is a volume on an Azure managed disk, with the parts of its resource ID the commands need
type azureDisk struct {
	v *snapshotv1alpha1.Volume
	// the resource group the source disk is in
	group string
}

// gceDisk is a volume on a Compute Engine persistent disk, with the parts of its volume handle the commands need
type gceDisk struct {
	v *snapshotv1alpha1.Volume
	// the project, location and name the handle gives, regional when the disk is replicated across two zones
	project, location, name string
	regional                bool
}

// azureDiskOf tells if v is on an Azure managed disk, its handle /subscriptions/<id>/resourceGroups/<group>/providers/Microsoft.Compute/disks/<name>
func azureDiskOf(v *snapshotv1alpha1.Volume) (azureDisk, bool) {
	parts := strings.Split(v.VolumeHandle, "/")
	// checking if the handle has the shape of a managed disk's resource ID, if not its another kind of volume
	if len(parts) != 9 || parts[0] != "" || !strings.EqualFold(parts[1], "subscriptions") || !strings.EqualFold(parts[3], "resourceGroups") ||
		!strings.EqualFold(parts[6], "Microsoft.Compute") || !strings.EqualFold(parts[7], "disks") || parts[8] == "" {
		return azureDisk{}, false
	}
	return azureDisk{v: v, group: parts[4]}, true
}

// gceDiskOf tells if v is on a persistent disk, its handle projects/<project>/zones/<zone>/disks/<name> or projects/<project>/regions/<region>/disks/<name>
func gceDiskOf(v *snapshotv1alpha1.Volume) (gceDisk, bool) {
	parts := strings.Split(v.VolumeHandle, "/")
	// checking if the handle has the shape of a persistent disk's, if not its another kind of volume
	if len(parts) != 6 || parts[0] != "projects" || (parts[2] != "zones" && parts[2] != "regions") || parts[4] != "disks" || parts[1] == "" || parts[3] == "" || parts[5] == "" {
		return gceDisk{}, false
	}
	return gceDisk{v: v, project: parts[1], location: parts[3], name: parts[5], regional: parts[2] == "regions"}, true
}

// cloudDisks sorts the volumes restore/volumes/ has a file for into Azure managed disks and persistent disks, the others are left out
func cloudDisks(vols []*snapshotv1alpha1.Volume) (azure []azureDisk, gce []gceDisk) {
	// going through the volumes another cluster can reach, the ones writeVolumes wrote a file for
	for _, v := range vols {
		// checking if its not a csi volume, if so it has no file
		if v.VolumeHandle == "" || v.Driver == "" {
			continue
		}
		// checking which cloud's disk the handle names, if any
		if a, ok := azureDiskOf(v); ok {
			azure = append(azure, a)
		} else if g, ok := gceDiskOf(v); ok {
			gce = append(gce, g)
		}
	}
	return azure, gce
}

// diskName gives back the name the commands give a volume's snapshot and copy, setdrift-<namespace>-<claim>, and whether sanitizing kept it as it is
// lowercase letters, digits and hyphens, at most 63 characters, so both Azure and Compute Engine take it
// a name sanitizing changed ends in a hash of the namespace and claim, so data.db and data-db in one namespace dont get one name, diskNames below makes them unique
func diskName(v *snapshotv1alpha1.Volume) (string, bool) {
	raw := "setdrift-" + v.Namespace + "-" + v.Claim
	// invoking sanitizedDiskName for the name with only lowercase letters, digits and hyphens, its defined below
	name := sanitizedDiskName(raw)
	// checking if sanitizing kept the name, it had only lowercase letters, digits and inner hyphens and fits, if so its used as it is
	if name == raw && len(name) <= 63 && !strings.HasSuffix(name, "-") {
		return name, true
	}
	// invoking hashedDiskName for the name with a hash, its defined below
	return hashedDiskName(name, v, 0), false
}

// sanitizedDiskName gives back raw with each rune that isnt a lowercase letter or digit as a hyphen, after lowercasing
func sanitizedDiskName(raw string) string {
	var b strings.Builder
	// keeping each lowercase letter and digit, and turning the rest into a hyphen
	for _, r := range strings.ToLower(raw) {
		// checking if its a letter or digit, if so its kept
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

// hashedDiskName gives back name, cut to fit, ending in a hash of v's namespace and claim, and of try when its above 0, for another hash when that name is taken
// invoking shortHash, its defined in kustomize.go
func hashedDiskName(name string, v *snapshotv1alpha1.Volume, try int) string {
	key := v.Namespace + "/" + v.Claim
	// checking if the first hash was taken, if so the try number goes in the hash
	if try > 0 {
		key += fmt.Sprintf("#%d", try)
	}
	// checking if its too long, if so its cut, so two claims that share a long prefix, like a StatefulSet's, keep apart by the hash
	if len(name) > 54 {
		name = name[:54]
	}
	return strings.TrimRight(name, "-") + "-" + shortHash(key)
}

// diskNames gives back the name for each volume's snapshot and copy, no two the same, with suffix ("-copy" for Azure's copied snapshots) added to each, none the same as another's name either
// a name sanitizing kept is used when no other volume's name or suffixed name is the same, like setdrift-a-b-c for namespace a-b, claim c and namespace a, claim b-c, otherwise it gets a hash
func diskNames(vols []*snapshotv1alpha1.Volume, suffix string) map[*snapshotv1alpha1.Volume]string {
	// forms gives back the names a volume named n takes, n and n with suffix
	forms := func(n string) []string {
		if suffix == "" {
			return []string{n}
		}
		return []string{n, n + suffix}
	}
	names := make(map[*snapshotv1alpha1.Volume]string, len(vols))
	kept := make(map[*snapshotv1alpha1.Volume]bool, len(vols))
	count := map[string]int{}
	// working out each volume's first name, and counting the names they take
	for _, v := range vols {
		names[v], kept[v] = diskName(v)
		for _, f := range forms(names[v]) {
			count[f]++
		}
	}
	used := map[string]bool{}
	// keeping the sanitized names no other volume takes
	for _, v := range vols {
		// checking if its name is only its own, if so its kept
		if kept[v] && count[names[v]] == 1 && (suffix == "" || count[names[v]+suffix] == 1) {
			for _, f := range forms(names[v]) {
				used[f] = true
			}
			continue
		}
		kept[v] = false
	}
	// giving each other volume a hashed name no volume has yet, in the snapshot's order
	for _, v := range vols {
		// checking if its name was kept, if so its done
		if kept[v] {
			continue
		}
		plain := sanitizedDiskName("setdrift-" + v.Namespace + "-" + v.Claim)
		n := hashedDiskName(plain, v, 0)
		// counting up while the name or its suffixed name is taken
		for try := 1; slices.ContainsFunc(forms(n), func(f string) bool { return used[f] }); try++ {
			n = hashedDiskName(plain, v, try)
		}
		for _, f := range forms(n) {
			used[f] = true
		}
		names[v] = n
	}
	return names
}

// azureVolumes gives back the volumes of disks, in order
func azureVolumes(disks []azureDisk) []*snapshotv1alpha1.Volume {
	vols := make([]*snapshotv1alpha1.Volume, len(disks))
	// going through the disks for their volumes
	for i, a := range disks {
		vols[i] = a.v
	}
	return vols
}

// gceVolumes gives back the volumes of disks, in order
func gceVolumes(disks []gceDisk) []*snapshotv1alpha1.Volume {
	vols := make([]*snapshotv1alpha1.Volume, len(disks))
	// going through the disks for their volumes
	for i, g := range disks {
		vols[i] = g.v
	}
	return vols
}

// classParams gives back the parameters of the storage class a volume uses, nil when its not in the snapshot
func (d *restoreData) classParams(v *snapshotv1alpha1.Volume) map[string]string {
	for _, r := range d.s.GetResources() {
		if r.Kind == "StorageClass" && strings.HasPrefix(r.ApiVersion, "storage.k8s.io/") && r.Name == v.StorageClass {
			params, _, _ := unstructured.NestedStringMap(d.manifests.of(r), "parameters")
			return params
		}
	}
	return nil
}

// classParam gives back a parameter of the storage class a volume uses, the first of keys it has, empty when its not in the snapshot
func (d *restoreData) classParam(v *snapshotv1alpha1.Volume, keys ...string) string {
	// finding the class in the snapshot's resources
	for _, r := range d.s.GetResources() {
		// checking if its the volume's StorageClass, if not its skipped
		if r.Kind != "StorageClass" || !strings.HasPrefix(r.ApiVersion, "storage.k8s.io/") || r.Name != v.StorageClass {
			continue
		}
		// the drivers lowercase every parameter key before reading it, so a key is matched in any case
		// kubernetes-sigs/aws-ebs-csi-driver@v1.70.0 pkg/driver/controller.go:156, gcp-compute-persistent-disk-csi-driver@v1.26.15 pkg/parameters/parameters.go:68, azuredisk-csi-driver@v1.36.4 pkg/azureutils/azure_disk_utils.go:619
		params, _, _ := unstructured.NestedStringMap(d.manifests.of(r), "parameters")
		// checking each key in order
		for _, k := range keys {
			// going through the class's keys for this one, in a sorted order so two spellings of it give the same answer every run
			for _, pk := range slices.Sorted(maps.Keys(params)) {
				// checking if the class sets it, if so thats the answer
				if strings.EqualFold(pk, k) && params[pk] != "" {
					return params[pk]
				}
			}
		}
	}
	return ""
}

// volumeFile gives back the path of v's file in restore/volumes/
func volumeFile(v *snapshotv1alpha1.Volume) string {
	// invoking volumeBase for the path without its extension, its defined in restore_volumes.go
	return volumeBase(v) + ".yaml"
}

// swapHandle gives back the command that puts the copy's handle, in $NEW, in place of the source's in v's file
// a handle that cant go on a command line gets <volume-handle>, perl would look for the escaped handle as it is and change nothing, saying nothing, oddHandles below lists those
func swapHandle(v *snapshotv1alpha1.Volume) string {
	old := "<volume-handle>"
	// checking if the handle can go on a command line, fitsLine is defined in internal/shellmd
	if fitsLine(v.VolumeHandle) {
		old = v.VolumeHandle
	}
	// the ids reach perl through its environment, so no shell expands them
	// only the volumeHandle line is changed, never the file's header, which names the handle too, and perl stops with an error when it changes nothing, as when yaml quoted or folded the handle
	return fmt.Sprintf(`OLD=%s NEW="$NEW" perl -pi -e '$n += s/^(\s*volumeHandle: )\Q$ENV{OLD}\E$/$1$ENV{NEW}/; END { die "volume handle not found in file\n" unless $n }' %s`, shellWord(old), shellWord(volumeFile(v)))
}

// oddHandles lists the volumes whose swapHandle line has <volume-handle>, their handle has a line break or another character a command line cant show
func oddHandles(q *playbook, vols []*snapshotv1alpha1.Volume) {
	var odd []*snapshotv1alpha1.Volume
	// picking out the volumes whose handle cant go on a command line
	for _, v := range vols {
		if !fitsLine(v.VolumeHandle) {
			odd = append(odd, v)
		}
	}
	// checking if theres none, if so theres nothing to say
	if len(odd) == 0 {
		return
	}
	q.printf("These volumes have a handle with a line break or another character a\n" +
		"command line can't show, so their `perl` line has `<volume-handle>` in its\n" +
		"place. In each file, put the new ID (`$NEW`) in place of the handle by hand:\n\n")
	// writing a line per volume, the claim comes from the snapshot, so its a code span, inlineCode is defined in internal/shellmd
	for _, v := range odd {
		q.printf("- %s in %s\n", inlineCode(v.Namespace+"/"+v.Claim), inlineCode(volumeFile(v)))
	}
	q.printf("\n")
}

// diskPlaybook gives back where a cloud's disk commands go, its platform playbook when there is one, and says so in RESTORE.md
func (d *restoreData) diskPlaybook(p, q *playbook, platform, disks, title string) *playbook {
	// checking if theres no platform playbook, if so the commands go in RESTORE.md itself
	if q == nil {
		return p
	}
	p.printf("On %s, %s/RESTORE.md copies the %s from snapshots\n"+
		"and puts the copies' IDs in restore/volumes/. Do it before the next command.\n\n", platform, d.platDir, disks)
	q.section(title)
	return q
}

// azureDiskSteps writes the snapshot, cross-region copy and new disk commands for the Azure managed disks, in the AKS playbook when there is one
func (d *restoreData) azureDiskSteps(p *playbook, disks []azureDisk) {
	q := d.diskPlaybook(p, d.aksp, "AKS", "Azure disks", "Azure disks")
	q.printf("**First, on the source cluster.** Take an incremental snapshot of each disk\n" +
		"(only incremental snapshots copy to another region) in a resource group that\n" +
		"outlives the source cluster, not its node resource group, and in the disk's\n" +
		"region. Each snapshot's ID is saved next to its volume file for the copy\n" +
		"below.\n\n")
	// invoking diskNames for a name per disk no other disk's snapshot, copied snapshot or copy has, its defined above
	names := diskNames(azureVolumes(disks), "-copy")
	snaps := []string{"SNAP_RG='<snapshot-resource-group>'   # keeps the snapshots, in the source's subscription"}
	// building one snapshot command per disk, snapshotFile is defined in restore_volumes.go
	for _, a := range disks {
		// each value from the snapshot is checked by flagArg, az reads a value starting with @ as a file, its defined in restore_args.go
		create := fmt.Sprintf(`az snapshot create --resource-group "$SNAP_RG" --name %s %s --incremental true`, shellWord(names[a.v]), flagArg("--source", a.v.VolumeHandle))
		// checking if the zone names the region, like eastus2-1, if so the snapshot goes there, otherwise it takes the resource group's
		if region, _, ok := strings.Cut(a.v.Zone, "-"); ok && region != "" {
			create += " " + flagArg("--location", region)
		}
		snaps = append(snaps, create+" --query id --output tsv > "+shellWord(snapshotFile(a.v)))
	}
	q.code(snaps...)
	q.printf("**In another region**, copy each snapshot there first. The copy is ready\n" +
		"when its completionPercent is 100, and its ID takes the snapshot's place in\n" +
		"the file. Skip this in the same region.\n\n")
	copies := []string{"DST_LOCATION='<target-region>'"}
	// building the copy commands for each disk
	for _, a := range disks {
		file := shellWord(snapshotFile(a.v))
		// the disk's lines are one command for block, they depend on each other
		copies = append(copies, strings.Join([]string{
			"# " + comment(a.v.Namespace+"/"+a.v.Claim),
			fmt.Sprintf(`SNAP=$(az snapshot create --resource-group "$SNAP_RG" --name %s --location "$DST_LOCATION" --source "$(cat %s)" --incremental true --copy-start true --query id --output tsv)`,
				shellWord(names[a.v]+"-copy"), file),
			"az snapshot wait --ids \"$SNAP\" --custom 'completionPercent==`100`'",
			fmt.Sprintf(`echo "$SNAP" > %s`, file)}, "\n"))
	}
	q.code(copies...)
	// invoking ownedGroup for the disks in the source cluster's node resource group, which AKS deletes with the cluster, so they're always copied, its defined below
	var owned []string
	for _, a := range disks {
		if d.ownedGroup(a.group) {
			owned = append(owned, a.v.Namespace+"/"+a.v.Claim)
		}
	}
	switch {
	case len(owned) == len(disks):
		q.printf("**Azure disks.** Copy each disk from its snapshot into the new cluster's node\n" +
			"resource group with these commands. Don't reuse them: they're in the source\n" +
			"cluster's node resource group, which AKS deletes with the cluster, reclaim\n" +
			"policy Retain or not.\n\n")
	default:
		q.printf("**Azure disks.** Either reuse each disk (same subscription and region, once\n" +
			"the source no longer uses it, with the new cluster's identity given Contributor\n" +
			"on its resource group) or create a copy from its snapshot in the new cluster's\n" +
			"node resource group. These commands make the copies.\n\n")
		// checking if some are in the node resource group, if so theyre named, those are copied
		if len(owned) > 0 {
			q.printf("Copy, don't reuse, the disks of %s: they're in the source cluster's node\n"+
				"resource group, which AKS deletes with the cluster, reclaim policy Retain or not.\n\n", strings.Join(codeSpans(owned), ", "))
		}
	}
	lines := []string{`DST_DISK_RG=$(az aks show -g "$DST_RG" -n "$DST_CLUSTER" --query nodeResourceGroup -o tsv)`}
	var vols []*snapshotv1alpha1.Volume
	// checking if the commands go in RESTORE.md itself, if so the target cluster isnt named and its node resource group is a placeholder
	if q == p {
		lines[0] = "DST_DISK_RG='<target-node-resource-group>'   # az aks show --query nodeResourceGroup"
	}
	// building the commands for each disk
	for _, a := range disks {
		create := fmt.Sprintf(`NEW=$(az disk create --resource-group "$DST_DISK_RG" --name %s --source "$SNAP"`, shellWord(names[a.v]))
		// checking if the volume is in a numbered zone, like eastus2-1, if so the copy goes in the same zone number
		if i := strings.LastIndex(a.v.Zone, "-"); i >= 0 && a.v.Zone[i+1:] != "" && a.v.Zone[i+1:] != "0" && strings.Trim(a.v.Zone[i+1:], "0123456789") == "" {
			create += " --zone " + a.v.Zone[i+1:]
		}
		// checking if the class names the disk's SKU, if so the copy keeps it, otherwise az's default (Premium_LRS) applies
		if sku := d.classParam(a.v, "skuName", "skuname", "storageaccounttype"); sku != "" {
			create += " " + flagArg("--sku", sku)
		}
		create += " --query id --output tsv)"
		// the disk's lines are one command for block, so a refused value leaves out all of them, never a swap with another disk's $NEW
		lines = append(lines, strings.Join([]string{
			"# " + comment(a.v.Namespace+"/"+a.v.Claim),
			fmt.Sprintf(`SNAP=$(cat %s)`, shellWord(snapshotFile(a.v))),
			create,
			swapHandle(a.v)}, "\n"))
		vols = append(vols, a.v)
	}
	q.code(lines...)
	// invoking oddHandles for the volumes whose handle the perl line couldnt show, its defined above
	oddHandles(q, vols)
	q.printf("In another region, also change the zone in each volume file\n" +
		"(`topology.kubernetes.io/zone`) to one of the new region's.\n\n")
}

// ownedGroup tells if an Azure resource group is the source AKS cluster's node resource group, which AKS deletes with the cluster, so what's in it never outlives the cluster
// the disk and file drivers put what they make there when a class names no group, the cloud's resource group, which is the node resource group on AKS,
// kubernetes-sigs/azuredisk-csi-driver@v1.36.4 pkg/azuredisk/controllerserver.go:217-219, kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/controllerserver.go:511-513
// --cloud's inventory names it, without one AKS's default name for it, MC_<group>_<cluster>_<location>, is read, https://learn.microsoft.com/azure/aks/faq#why-are-two-resource-groups-created-with-aks read 2026-12-29
func (d *restoreData) ownedGroup(g string) bool {
	if g == "" {
		return false
	}
	if nrg := d.s.GetInventory().GetAzure().GetNodeResourceGroup(); nrg != "" {
		return strings.EqualFold(g, nrg)
	}
	return len(g) > 3 && strings.EqualFold(g[:3], "MC_")
}

// nodeGroupCheck writes, when the export doesn't name the source cluster's node resource group and so only an MC_ name is taken for it, the command that prints it,
// and the groups of the Azure disks and shares taken as outside it, a node resource group of a custom name, set with --node-resource-group, being deleted with the cluster all the same
// https://learn.microsoft.com/azure/aks/faq#can-i-provide-my-own-name-for-the-aks-node-resource-group read 2026-12-29
func (d *restoreData) nodeGroupCheck(p *playbook, vols []*snapshotv1alpha1.Volume) {
	az := d.s.GetInventory().GetAzure()
	if az.GetNodeResourceGroup() != "" {
		return
	}
	var groups []string
	for _, v := range vols {
		var g string
		switch v.Driver {
		case "file.csi.azure.com":
			g, _, _ = strings.Cut(v.VolumeHandle, "#")
		case "disk.csi.azure.com", "kubernetes.io/azure-disk":
			parts := strings.Split(v.VolumeHandle, "/")
			if i := slices.IndexFunc(parts, func(s string) bool { return strings.EqualFold(s, "resourceGroups") }); i >= 0 && i+1 < len(parts) {
				g = parts[i+1]
			}
		}
		if g != "" && !d.ownedGroup(g) && !slices.Contains(groups, g) {
			groups = append(groups, g)
		}
	}
	if len(groups) == 0 {
		return
	}
	slices.Sort(groups)
	q := d.diskPlaybook(p, d.aksp, "AKS", "disks and shares", "Source node resource group")
	q.printf("**Check the source's node resource group.** The export doesn't name it\n" +
		"(`setdrift export --cloud` reads it), so only a group named `MC_...` was taken\n" +
		"for it. AKS deletes that group with the cluster whatever its name. If this\n" +
		"prints one of the groups below, copy the disks and shares there as the steps\n" +
		"above copy theirs, never reusing them.\n\n")
	src := "az aks show -g '<source resource group>' -n '<source cluster>' --query nodeResourceGroup -o tsv"
	if az.GetResourceGroup() != "" && az.GetClusterName() != "" {
		src = fmt.Sprintf("az aks show -g %s -n %s --query nodeResourceGroup -o tsv", argWord(az.GetResourceGroup()), argWord(az.GetClusterName()))
	}
	q.code(src)
	q.printf("The disks and shares are in %s.\n\n", strings.Join(codeSpans(groups), ", "))
}

// codeSpans writes each value as a code span, inlineCode is defined in internal/shellmd
func codeSpans(vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = inlineCode(v)
	}
	return out
}

// azureFileShare is a volume on an Azure Files share, its handle <group>#<account>#<share>#..., kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/azurefile.go:71
type azureFileShare struct {
	v                     *snapshotv1alpha1.Volume
	group, account, share string
}

// ownedShares gives back the Azure Files volumes whose share is in the source cluster's node resource group, which AKS deletes with the cluster
func (d *restoreData) ownedShares(vols []*snapshotv1alpha1.Volume) []azureFileShare {
	var out []azureFileShare
	for _, v := range vols {
		if v.Driver != "file.csi.azure.com" {
			continue
		}
		parts := strings.Split(v.VolumeHandle, "#")
		if len(parts) < 3 || !d.ownedGroup(parts[0]) {
			continue
		}
		out = append(out, azureFileShare{v: v, group: parts[0], account: parts[1], share: parts[2]})
	}
	return out
}

// azureFileSteps writes the commands that copy each Azure Files share in the source cluster's node resource group to a storage account outside it, and point its volume file at the copy
// a share left there is deleted with the source cluster, so it's always copied, never reused in place
// the volume file names no nodeStageSecretRef, and its volumeAttributes, fileAttributes in restore_volumes.go, leave out the keys naming the account, so the handle alone names the new account,
// which the driver would take from those otherwise, kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/azurefile.go:900-924 and 1076-1084
// an SMB share's key is read from the Secret azure-storage-account-<account>-secret in default, and without one with the cluster's identity from the account, azurefile.go:1046-1070,
// so the target's kubelet identity, which the node plugin runs as, is given a role that reads the keys, and no key is ever printed or stored; an NFS share takes no key, azurefile.go:959-966
func (d *restoreData) azureFileSteps(p *playbook, shares []azureFileShare) {
	q := d.diskPlaybook(p, d.aksp, "AKS", "Azure Files shares", "Azure Files shares")
	q.printf("**Azure Files shares.** These shares are in the source cluster's node\n" +
		"resource group, which AKS deletes with the cluster, reclaim policy Retain or not.\n" +
		"Before deleting the source cluster, copy each to a storage account in a\n" +
		"resource group that outlives it. `azcopy login` signs in with your Microsoft\n" +
		"Entra account, which needs Storage File Data Privileged Reader on the source\n" +
		"account and Contributor on the new one. The target cluster's kubelet identity\n" +
		"is given Reader and Data Access on the new account, so the Azure Files driver\n" +
		"reads its key for an SMB share itself.\n\n")
	kubelet := `KUBELET_ID=$(az aks show -g "$DST_RG" -n "$DST_CLUSTER" --query identityProfile.kubeletidentity.objectId -o tsv)`
	// checking if the commands go in RESTORE.md itself, if so the target cluster isnt named and its kubelet identity is a placeholder
	if q == p {
		kubelet = "KUBELET_ID='<target cluster kubelet identity object ID>'   # az aks show --query identityProfile.kubeletidentity.objectId"
	}
	lines := []string{
		"DST_ACCOUNT_RG='<resource group that outlives the cluster>'",
		"DST_ACCOUNT='<new storage account name>'",
		`az storage account create --resource-group "$DST_ACCOUNT_RG" --name "$DST_ACCOUNT" --kind FileStorage --sku Premium_LRS   # or the source account's kind and SKU`,
		kubelet,
		`az role assignment create --assignee-object-id "$KUBELET_ID" --assignee-principal-type ServicePrincipal --role "Reader and Data Access" --scope "$(az storage account show --resource-group "$DST_ACCOUNT_RG" --name "$DST_ACCOUNT" --query id -o tsv)"`,
		"azcopy login",
	}
	var vols []*snapshotv1alpha1.Volume
	var odd, nfs, held, signIn []string
	for _, f := range shares {
		// the class's settings naming the source's account, its key's Secret, endpoint or identity, which the copy's volume file leaves out
		if _, h, id := d.fileAttributes(f.v); len(h) > 0 {
			held = append(held, fmt.Sprintf("%s (%s)", inlineCode(f.v.Namespace+"/"+f.v.Claim), strings.Join(codeSpans(h), ", ")))
			if len(id) > 0 {
				signIn = append(signIn, fmt.Sprintf("%s (%s)", inlineCode(f.v.Namespace+"/"+f.v.Claim), strings.Join(codeSpans(id), ", ")))
			}
		}
		// checking if the account and share are names Azure allows, which go on the command line as they are, if not the share is listed to copy by hand
		if !accountName.MatchString(f.account) || !shareName.MatchString(f.share) {
			odd = append(odd, f.v.Namespace+"/"+f.v.Claim)
			continue
		}
		// the class's protocol, SMB unless it names nfs, the driver's default, and the share's size from the volume's
		proto, from := "SMB", ""
		if strings.EqualFold(d.classParam(f.v, "protocol"), "nfs") {
			proto, from = "NFS", " --from-to=FileNFSFileNFS"
			nfs = append(nfs, f.v.Namespace+"/"+f.v.Claim)
		}
		create := fmt.Sprintf(`az storage share-rm create --resource-group "$DST_ACCOUNT_RG" --storage-account "$DST_ACCOUNT" --name %s --enabled-protocols %s`, argWord(f.share), proto)
		if gi, ok := quotaGiB(f.v.Capacity); ok {
			create += fmt.Sprintf(" --quota %d", gi)
			if gi < 100 {
				create += "   # a Premium share starts at 100"
			}
		}
		// the share's lines are one command for block, so a refused value leaves out all of them, argWord is defined in restore_args.go
		lines = append(lines, strings.Join([]string{
			"# " + comment(f.v.Namespace+"/"+f.v.Claim),
			create,
			fmt.Sprintf(`azcopy copy "https://%s.file.core.windows.net/%s" "https://$DST_ACCOUNT.file.core.windows.net/%s" --recursive --preserve-permissions=true --preserve-info=true%s`, f.account, f.share, f.share, from),
			fmt.Sprintf(`NEW="$DST_ACCOUNT_RG#$DST_ACCOUNT#%s"`, f.share),
			swapHandle(f.v)}, "\n"))
		vols = append(vols, f.v)
	}
	q.code(lines...)
	// invoking oddHandles for the volumes whose handle the perl line couldnt show, its defined above
	oddHandles(q, vols)
	if len(held) > 0 {
		q.printf("The volume files of %s leave out their class's settings that name the\n"+
			"source's account, its key's Secret, endpoint or managed identity, which the new\n"+
			"account doesn't have. Set the target's own in the volume file's\n"+
			"`volumeAttributes` where the share needs them, like a private endpoint's server.\n\n", strings.Join(held, ", "))
	}
	// the settings that sign in without the account's key, held, so the copy mounts with the key the kubelet identity reads, which is said in bold, a security property lost until it's set back
	// a managed identity's or workload identity's SMB mount needs Managed Identity for SMB on the account and Storage File Data SMB MI Admin for the identity,
	// https://learn.microsoft.com/azure/aks/create-volume-azure-files#use-managed-identity-to-access-azure-files-storage read 2026-12-29
	if len(signIn) > 0 {
		q.printf("**The copies of %s mount with the new account's key, not as the\n"+
			"source's did.** Their volume files leave out how the source signed in, which\n"+
			"the new account isn't set up for, so the driver reads its key with the kubelet\n"+
			"identity. To mount without the key again, turn on Managed Identity for SMB on\n"+
			"the new account (`az storage account update --resource-group \"$DST_ACCOUNT_RG\"\n"+
			"--name \"$DST_ACCOUNT\" --enable-smb-oauth true`), give the identity that mounts it,\n"+
			"the kubelet identity or the workload's, the role Storage File Data SMB MI Admin\n"+
			"on the account, and set the setting back in the volume file's `volumeAttributes`.\n"+
			"`getaccountkeyfromsecret` is left out so the kubelet identity can read the key.\n\n", strings.Join(signIn, ", "))
	}
	if len(nfs) > 0 {
		q.printf("The shares of %s are NFS. AzCopy copies an NFS share only between\n"+
			"classic shares, made in a storage account, which the driver makes, keeping\n"+
			"owners and modes but not hard links or special files. Copy one it can't with\n"+
			"rsync from a VM that mounts both. An NFS share takes no key: give the target\n"+
			"cluster's virtual network access to the new account, by a private endpoint\n"+
			"or a network rule, as the source's had.\n\n", strings.Join(codeSpans(nfs), ", "))
	}
	if len(odd) > 0 {
		q.printf("The shares of %s have a handle whose account or share isn't a name Azure\n"+
			"allows, so they have no commands here. Copy each the same way by hand.\n\n", strings.Join(codeSpans(odd), ", "))
	}
}

// quotaGiB takes a volume's capacity, like 100Gi, and gives back the share's size in GiB, rounded up, ok false when it isn't a size
func quotaGiB(capacity string) (int64, bool) {
	q, err := k8sresource.ParseQuantity(capacity)
	if err != nil || q.Sign() <= 0 {
		return 0, false
	}
	const gib = 1 << 30
	return (q.Value() + gib - 1) / gib, true
}

// accountName and shareName are the names Azure allows for a storage account and a file share, which RESTORE.md's commands take as they are
// https://learn.microsoft.com/rest/api/storageservices/naming-and-referencing-shares--directories--files--and-metadata read 2026-12-29
var (
	accountName = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	shareName   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$`)
)

// gceDiskSteps writes the snapshot and new disk commands for the persistent disks, in the GKE playbook when there is one
func (d *restoreData) gceDiskSteps(p *playbook, disks []gceDisk) {
	q := d.diskPlaybook(p, d.gkep, "GKE", "persistent disks", "Persistent disks")
	q.printf("**First, on the source cluster.** Snapshot the persistent disks. Snapshots\n" +
		"are global, so a disk in any region can be created from one.\n\n")
	// invoking diskNames for a name per disk no other disk's snapshot or copy has, its defined above
	names := diskNames(gceVolumes(disks), "")
	var snaps []string
	// building one snapshot command per disk, a zonal disk by its zone and a regional one by its region
	for _, g := range disks {
		where := "--source-disk-zone="
		// checking if its a regional disk, if so its found by region
		if g.regional {
			where = "--source-disk-region="
		}
		// each value from the snapshot is checked by argWord, its defined in restore_args.go
		snaps = append(snaps, fmt.Sprintf(`gcloud compute snapshots create %s --project=%s --source-disk=%s %s%s`,
			shellWord(names[g.v]), argWord(g.project), argWord(g.name), where, argWord(g.location)))
	}
	q.code(snaps...)
	q.printf("**Persistent disks.** Either reuse each disk (same project and zone, once the\n" +
		"source no longer uses it) or create a copy from its snapshot. These commands\n" +
		"make the copies. In another region, change the zone here and in the volume\n" +
		"file (`topology.kubernetes.io/zone`).\n\n")
	var lines []string
	var vols []*snapshotv1alpha1.Volume
	// checking if the commands go in RESTORE.md itself, if so the target project isnt set yet
	if q == p {
		lines = append(lines, "DST_PROJECT='<target-project-id>'")
	}
	// building the commands for each disk
	for _, g := range disks {
		name := names[g.v]
		snap := "projects/" + g.project + "/global/snapshots/" + name
		var create, handle string
		// checking if its a regional disk, if so the copy is regional too, in two zones of the new region
		if g.regional {
			create = fmt.Sprintf(`gcloud compute disks create %s --project="$DST_PROJECT" --region=%s --replica-zones='<zone-1>,<zone-2>' --source-snapshot=%s`,
				shellWord(name), argWord(g.location), argWord(snap))
			handle = fmt.Sprintf(`NEW=projects/"$DST_PROJECT"/regions/%s/disks/%s`, argWord(g.location), shellWord(name))
		} else {
			zone := cmp.Or(g.location, g.v.Zone)
			create = fmt.Sprintf(`gcloud compute disks create %s --project="$DST_PROJECT" --zone=%s --source-snapshot=%s`,
				shellWord(name), argWord(zone), argWord(snap))
			handle = fmt.Sprintf(`NEW=projects/"$DST_PROJECT"/zones/%s/disks/%s`, argWord(zone), shellWord(name))
		}
		// checking if the class names the disk type, if so the copy keeps it, otherwise gcloud's default applies
		if t := d.classParam(g.v, "type"); t != "" {
			create += " " + flagArg("--type", t)
		}
		// the disk's lines are one command for block, so a refused value leaves out all of them
		lines = append(lines, strings.Join([]string{"# " + comment(g.v.Namespace+"/"+g.v.Claim), create, handle, swapHandle(g.v)}, "\n"))
		vols = append(vols, g.v)
	}
	q.code(lines...)
	// invoking oddHandles for the volumes whose handle the perl line couldnt show, its defined above
	oddHandles(q, vols)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
