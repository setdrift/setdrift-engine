#!/usr/bin/env bash
# holds the read-only Azure probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a list or show, in the fixture's node resource group or of the fixture itself, nothing here writes to Azure,
# probe_storage_provision applies one Pod in the case's namespace, and the disk the fixture's own CSI driver makes for it is only ever read here
# a probe fails while what it reads isnt built yet, gt_probe in kube.sh calls it again until its deadline
#
# the fixture is setdrift-fixture in setdrift-fixtures-rg, its subscription named by FIXTURE_AZURE_SUBSCRIPTION as fixture-lib.sh reads it
# FIXTURE_AZURE_CLUSTER and FIXTURE_AZURE_RESOURCE_GROUP take no other value, and the subscription is only ever a name or id from the environment, never written here

gt_az_sub=${FIXTURE_AZURE_SUBSCRIPTION:-setdrift-mfs-sub}
gt_az_cluster=${FIXTURE_AZURE_CLUSTER:-setdrift-fixture}
gt_az_rg=${FIXTURE_AZURE_RESOURCE_GROUP:-setdrift-fixtures-rg}

# gt_az takes az arguments and runs them in the fixture's subscription
gt_az() { e2e_deadline az "$@" --subscription "$gt_az_sub" -o json; }

# azure-guard.sh sits two folders up, beside the other e2e scripts, and holds guard_node_rg_proof, the one proof of a node resource group
# shellcheck source-path=SCRIPTDIR source=../../azure-guard.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../../azure-guard.sh"

# gt_az_refuse takes a reason and prints it as a refusal
gt_az_refuse() { say "REFUSED: $*"; }

# gt_az_probe_cluster prints the cluster and resource group a probe reads, one to a line, the fixture, or while run.sh names one in
# GT_AZURE_PROBE_CLUSTER, the per-run AKS Automatic cluster of aks.sh in setdrift-e2e-testing-rg, refusing any other
gt_az_probe_cluster() {
  local cl=${GT_AZURE_PROBE_CLUSTER:-}
  if [[ -z $cl ]]; then
    [[ $gt_az_cluster == setdrift-fixture && $gt_az_rg == setdrift-fixtures-rg ]] ||
      { gt_az_refuse "$gt_az_cluster in $gt_az_rg is not the fixture, setdrift-fixture in setdrift-fixtures-rg"; return 1; }
    printf '%s\n%s\n' "$gt_az_cluster" "$gt_az_rg"
    return 0
  fi
  [[ $cl =~ ^sd-azure-auto-[0-9]{14}[0-9a-f]{4}-aks$ ]] ||
    { gt_az_refuse "$cl is not a per-run AKS Automatic cluster of aks.sh, sd-azure-auto-<run>-aks"; return 1; }
  printf '%s\n%s\n' "$cl" "$e2e_group"
}

# gt_az_node_proof prints, one to a line, the node resource group of the cluster the probe reads, the cluster's resource id and the group's managedBy,
# refusing any group but the one AKS manages for that cluster, see guard_node_rg_proof
gt_az_node_proof() {
  local p c
  c=$(gt_az_probe_cluster) || return 1
  p=$(guard_node_rg_proof "$gt_az_sub" "$(sed -n 2p <<<"$c")" "$(sed -n 1p <<<"$c")" gt_az_refuse) || return 1
  sed -n '2,4p' <<<"$p"
}

# gt_az_node_rg prints the fixture's node resource group, the group AKS builds its load balancers in, refusing any other, see gt_az_node_proof
gt_az_node_rg() {
  local p
  p=$(gt_az_node_proof) || return 1
  echo "${p%%$'\n'*}"
}

# gt_az_service takes a kubeconfig, namespace and a Service, waits for its address, and prints the Service and the node group's load balancers
gt_az_service() {
  local kubeconfig=$1 ns=$2 object=$3 svc g lbs
  svc=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$svc" || return 1
  g=$(gt_az_node_rg) || return 1
  lbs=$(gt_read "the node resource group's load balancers" gt_az network lb list -g "$g") || return 1
  jq -cn --argjson service "$svc" --argjson lbs "$lbs" '{service: $service, lbs: $lbs}'
}

# probe_lb_exposure reads a Service's frontend, a<uid>, on the kubernetes or kubernetes-internal load balancer
probe_lb_exposure() { gt_az_service "$1" "$2" "$3"; }

# probe_idle_timeout reads the same, the frontend's load balancing rules hold the idle timeout in minutes
probe_idle_timeout() { gt_az_service "$1" "$2" "$3"; }

# probe_private_link reads the frontend and the node group's Private Link services, one fronting the frontend when the Service asked
probe_private_link() {
  local base g pls
  base=$(gt_az_service "$1" "$2" "$3") || return 1
  g=$(gt_az_node_rg) || return 1
  pls=$(gt_read "the node resource group's Private Link services" gt_az network private-link-service list -g "$g") || return 1
  jq -c --argjson pls "$pls" '. + {pls: $pls}' <<<"$base"
}

# probe_ingress_exposure prints the Ingress only, AKS has no Ingress controller of its own to read without Application Gateway for Containers
# gt then says the probe has no reading on Azure yet, a fact the run records instead of a pass
probe_ingress_exposure() {
  local ing
  ing=$(gt_object_json "$1" "$2" "$3") || return 1
  jq -c '{ingress: .}' <<<"$ing"
}

# probe_cluster_platform reads the cluster from the AKS API, the fixture or the per-run Automatic one, whose network profile names its plugin and mode
probe_cluster_platform() {
  local c
  local which
  which=$(gt_az_probe_cluster) || return 1
  c=$(gt_read "the AKS cluster" gt_az aks show -g "$(sed -n 2p <<<"$which")" -n "$(sed -n 1p <<<"$which")") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_az_consumer is the name of the Pod probe_storage_provision applies, the one Pod of a run that mounts a claim, see checkUnmounted in compare/renamespace.go
gt_az_consumer=sd-gt-consumer

# gt_az_consumer_pod takes the case's namespace and a claim's name and prints the consumer Pod, the pause image doing nothing,
# with the run's label, the smallest requests, no service account token, and no grace period, so its delete is at once
gt_az_consumer_pod() {
  jq -cn --arg ns "$1" --arg claim "$2" --arg name "$gt_az_consumer" --arg label "$gt_label" --arg run "$gt_run" '{apiVersion: "v1", kind: "Pod",
    metadata: {name: $name, namespace: $ns, labels: {($label): $run}},
    spec: {terminationGracePeriodSeconds: 0, automountServiceAccountToken: false, enableServiceLinks: false,
      securityContext: {runAsNonRoot: true, runAsUser: 65535, seccompProfile: {type: "RuntimeDefault"}},
      containers: [{name: "pause", image: "registry.k8s.io/pause:3.10", imagePullPolicy: "IfNotPresent",
        resources: {requests: {cpu: "10m", memory: "16Mi"}, limits: {memory: "16Mi"}},
        securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: ["ALL"]}},
        volumeMounts: [{name: "data", mountPath: "/data"}]}],
      volumes: [{name: "data", persistentVolumeClaim: {claimName: $claim}}]}}'
}

# gt_az_disk_id takes a disk's id, the volume handle of a claim's volume, and prints it when its a disk of the fixture's node resource group, refusing any other,
# the id is compared whole and without case, as guard_gt_delete compares, so a disk of another group, or of a group whose name starts the same, is never read
gt_az_disk_id() {
  local id=$1 g sub lid
  g=$(gt_az_node_rg) || return 1
  sub=$(gt_az_sub_id) || return 1
  lid=$(tr '[:upper:]' '[:lower:]' <<<"$id")
  g=$(tr '[:upper:]' '[:lower:]' <<<"$g")
  [[ $lid =~ ^/subscriptions/([0-9a-f-]+)/resourcegroups/([^/]+)/providers/microsoft\.compute/disks/[a-z0-9_.-]+$ && ${BASH_REMATCH[2]} == "$g" ]] ||
    { say "REFUSED: couldnt read the disk ${id:-<none>}, it isnt a disk of the fixture's node resource group"; return 1; }
  [[ ${BASH_REMATCH[1]} == "$sub" ]] || { say "REFUSED: couldnt read the disk ${id:-<none>}, it isnt in the fixture's subscription"; return 1; }
  echo "$id"
}

# gt_az_sub_id prints the id of the fixture's subscription, in lowercase, read from Azure when the environment names it by name,
# so a disk or VM id is compared with the subscription every read runs in, and --ids never reads one of another subscription
gt_az_sub_id() {
  local id=$gt_az_sub
  if ! [[ $id =~ ^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$ ]]; then
    id=$(gt_read "the id of the fixture's subscription" gt_az account show --query id) || return 1
    id=$(jq -r 'if type == "string" then . else "" end' <<<"$id" 2>/dev/null) || id=""
  fi
  id=$(tr '[:upper:]' '[:lower:]' <<<"$id")
  [[ $id =~ ^[0-9a-f-]+$ ]] || { say "couldnt read the id of the fixture's subscription, Azure gave ${id:-nothing}"; return 1; }
  echo "$id"
}

# probe_storage_provision takes a kubeconfig, namespace and a claim of the run's translation, has the fixture's Azure Disk CSI driver build its disk,
# and prints the claim, its class, the consumer Pod, the volume, the labels of the Pod's node, the disk as az disk show gives it, and the node VM's data disks
# it applies the consumer Pod, gt_az_consumer_pod, only for a claim of the run's own namespace whose class is the run's, applied from the translation by gt renamespace,
# an Azure Disk class of that namespace that waits for a Pod and deletes its disk with the claim, so the disk is built through the translated class and goes with it
# it fails, and gt_probe calls it again, until the claim is Bound and the Pod Running, then reads the disk read-only, refusing one outside the fixture's node group
# gt_az_provision_end in run.sh's case then captures the diagnostics, deletes the Pod and the claim and checks the disk went
probe_storage_provision() {
  local kubeconfig=$1 ns=$2 object=$3 name claim cls class pod pvn pv node disk id vm
  name=${object#persistentvolumeclaim/}
  [[ -n ${gt_run:-} && $ns == "sd-gt-$gt_run-"?* && $object == persistentvolumeclaim/* && $name =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
    { say "REFUSED: couldnt provision $object in $ns, only a claim of a namespace of run ${gt_run:-<none>} gets a consumer Pod"; return 1; }
  claim=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  cls=$(jq -r '.spec.storageClassName // ""' <<<"$claim") || { say "couldnt read the class of $object"; return 1; }
  [[ $cls == "sd-gt-$gt_run-"?* ]] || { say "REFUSED: couldnt provision $object, it names the class ${cls:-<none>}, not one the run applied from the translation"; return 1; }
  class=$(gt_read "the class $cls" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get storageclass "$cls" -o json) || return 1
  jq -e --arg ns "$ns" '.provisioner == "disk.csi.azure.com" and (.reclaimPolicy // "Delete") == "Delete" and .volumeBindingMode == "WaitForFirstConsumer"
    and (.metadata.labels // {})["setdrift.io/e2e-namespace"] == $ns' >/dev/null <<<"$class" ||
    { say "REFUSED: couldnt provision through $cls, it isnt an Azure Disk class of $ns that waits for a Pod and deletes its disk"; return 1; }
  gt_az_consumer_pod "$ns" "$name" | kubectl --kubeconfig "$kubeconfig" --request-timeout=60s apply -f - >/dev/null ||
    { say "couldnt apply the consumer Pod in $ns"; return 1; }
  pod=$(gt_object_json "$kubeconfig" "$ns" "pod/$gt_az_consumer") || return 1
  [[ $(jq -r '.status.phase // ""' <<<"$claim") == Bound ]] || { say "the claim $name isnt Bound yet"; return 1; }
  [[ $(jq -r '.status.phase // ""' <<<"$pod") == Running ]] || { gt_az_attach_wait "$kubeconfig" "$ns"; return 1; }
  pvn=$(jq -r '.spec.volumeName // ""' <<<"$claim")
  [[ -n $pvn ]] || { say "couldnt read the volume of the Bound claim $name"; return 1; }
  pv=$(gt_read "the volume $pvn" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get pv "$pvn" -o json) || return 1
  node=$(gt_read "the node of the consumer Pod" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get node "$(jq -r '.spec.nodeName // ""' <<<"$pod")" -o json) || return 1
  id=$(gt_az_disk_id "$(jq -r '.spec.csi.volumeHandle // ""' <<<"$pv")") || return 1
  disk=$(gt_read "the disk $id" gt_az disk show --ids "$id") || return 1
  vm=$(gt_az_node_vm "$(jq -r '.spec.providerID // ""' <<<"$node")") || return 1
  # the disk's host caching as Azure attached it, from the VM's own data disks, never the class or the volume's attributes, which echo the translation
  jq -e --arg id "$id" '[.storageProfile.dataDisks // [] | .[] | select((.managedDisk.id // "" | ascii_downcase) == ($id | ascii_downcase))] | length == 1' >/dev/null <<<"$vm" ||
    { say "the disk $id isnt attached to the consumer Pod's node yet, by the VM's data disks"; return 1; }
  jq -cn --argjson claim "$claim" --argjson class "$class" --argjson pod "$pod" --argjson pv "$pv" --argjson node "$node" --argjson disk "$disk" --argjson vm "$vm" \
    '{claim: $claim, class: $class, pod: $pod, pv: $pv, node: {metadata: {labels: ($node.metadata.labels // {})}}, disk: $disk,
      vm: {storageProfile: {dataDisks: [$vm.storageProfile.dataDisks[] | {lun, name, caching, managedDisk: {id: .managedDisk.id}}]}}}' ||
    { say "couldnt read the claim, the Pod, the volume, the disk or the node's VM"; return 1; }
}

# gt_az_node_vm takes a node's providerID and prints its VM as Azure shows it, a scale set instance or a VM of the fixture's node resource group, refusing any other,
# read-only, the VM's data disks say how Azure attached each disk, its host caching among them
gt_az_node_vm() {
  local pid=${1#azure://} g sub lid
  g=$(gt_az_node_rg) || return 1
  sub=$(gt_az_sub_id) || return 1
  lid=$(tr '[:upper:]' '[:lower:]' <<<"$pid")
  g=$(tr '[:upper:]' '[:lower:]' <<<"$g")
  if [[ $lid =~ ^/subscriptions/([0-9a-f-]+)/resourcegroups/ && ${BASH_REMATCH[1]} != "$sub" ]]; then
    say "REFUSED: couldnt read the VM ${pid:-<none>} of the consumer Pod's node, it isnt in the fixture's subscription"
    return 1
  elif [[ $lid =~ ^/subscriptions/[0-9a-f-]+/resourcegroups/([^/]+)/providers/microsoft\.compute/virtualmachinescalesets/([a-z0-9_.-]+)/virtualmachines/([0-9]+)$ && ${BASH_REMATCH[1]} == "$g" ]]; then
    gt_read "the VM of the consumer Pod's node" gt_az vmss show -g "${BASH_REMATCH[1]}" -n "${BASH_REMATCH[2]}" --instance-id "${BASH_REMATCH[3]}"
  elif [[ $lid =~ ^/subscriptions/[0-9a-f-]+/resourcegroups/([^/]+)/providers/microsoft\.compute/virtualmachines/[a-z0-9_.-]+$ && ${BASH_REMATCH[1]} == "$g" ]]; then
    gt_read "the VM of the consumer Pod's node" gt_az vm show --ids "$pid"
  else
    say "REFUSED: couldnt read the VM ${pid:-<none>} of the consumer Pod's node, it isnt a VM of the fixture's node resource group"
    return 1
  fi
}

# gt_az_attach_wait takes a kubeconfig and the case's namespace, and says why the consumer Pod isnt Running yet, naming a failed attach,
# which isnt the probe's end: the attach-detach controller tries the attach again with its own backoff, and gt_probe reads again until the volume deadline,
# so an attach that fails while Premium SSD v2 copies a nonzonal disk to the node's zone, see aks.yaml's attach note, is waited out, never read as the answer
gt_az_attach_wait() {
  local ev msg
  ev=$(kubectl --kubeconfig "$1" --request-timeout=60s -n "$2" get events --field-selector "involvedObject.name=$gt_az_consumer,reason=FailedAttachVolume" -o json 2>/dev/null) &&
    msg=$(jq -r '[.items // [] | .[] | .message // ""] | last // ""' <<<"$ev" 2>/dev/null) || msg=""
  if [[ -n $msg ]]; then
    say "the consumer Pod isnt Running yet, its attach failed and is tried again: $(head -c 300 <<<"$msg")"
  else
    say "the consumer Pod isnt Running yet"
  fi
}

# gt_az_redact takes text on stdin and prints it with the subscription and directory ids an Azure answer holds taken out,
# so a diagnostics file names the resource and never the account
gt_az_redact() {
  sed -E 's#/subscriptions/[0-9a-fA-F-]{36}#/subscriptions/<subscription>#g; s#("?(tenantId|subscriptionId|principalId|clientId|objectId)"?[:=] *"?)[0-9a-fA-F-]{36}#\1<redacted>#g'
}

# gt_az_diag_to takes a folder, a file and a command, and writes the command's output and errors to the file, redacted, saying so when the command failed
gt_az_diag_to() {
  local dir=$1 f=$2
  shift 2
  { "$@" 2>&1 || echo "couldnt read: $* failed"; } | gt_az_redact >"$dir/$f"
}

# gt_az_attachments takes a kubeconfig and a volume and prints the VolumeAttachments of that volume
gt_az_attachments() {
  local out
  out=$(kubectl --kubeconfig "$1" --request-timeout=60s get volumeattachment -o json) || return 1
  jq --arg pv "$2" '[.items[] | select(.spec.source.persistentVolumeName == $pv)]' <<<"$out"
}

# gt_az_storage_diagnostics takes a kubeconfig, the case's namespace, the claim, the time the case started and a folder, and writes everything a failed provision is read by, redacted,
# the Pod, claim and volume as YAML and described, the namespace's and the volume's events, the VolumeAttachment, the nodes' zone labels, the run's applied class,
# the Azure Disk CSI driver's logs since the case started, the controller's when the cluster runs it and the node plugin's of the Pod's node, and the disk as Azure shows it
# every read is read-only, and one that fails says so in its file and stops nothing, so a run always keeps what it could read
gt_az_storage_diagnostics() {
  local kubeconfig=$1 ns=$2 object=$3 since=$4 dir=$5 pvn node id p
  mkdir -p "$dir" || return 1
  local k=(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s)
  pvn=$(e2e_timed "${k[@]}" -n "$ns" get "$object" -o jsonpath='{.spec.volumeName}' 2>/dev/null || true)
  node=$(e2e_timed "${k[@]}" -n "$ns" get "pod/$gt_az_consumer" -o jsonpath='{.spec.nodeName}' 2>/dev/null || true)
  gt_az_diag_to "$dir" objects.yaml "${k[@]}" -n "$ns" get pod,pvc -o yaml
  gt_az_diag_to "$dir" describe.txt "${k[@]}" -n "$ns" describe pod,pvc
  gt_az_diag_to "$dir" events.txt "${k[@]}" -n "$ns" get events -o wide --sort-by=.lastTimestamp
  gt_az_diag_to "$dir" classes.yaml "${k[@]}" get storageclass -l "setdrift.io/e2e-namespace=$ns" -o yaml
  gt_az_diag_to "$dir" nodes.txt "${k[@]}" get nodes -L topology.kubernetes.io/zone,topology.disk.csi.azure.com/zone,node.kubernetes.io/instance-type,kubernetes.azure.com/agentpool
  gt_az_diag_to "$dir" csidrivers.yaml "${k[@]}" get csidriver disk.csi.azure.com -o yaml
  if [[ -n $pvn ]]; then
    gt_az_diag_to "$dir" pv.yaml "${k[@]}" get pv "$pvn" -o yaml
    gt_az_diag_to "$dir" pv-describe.txt "${k[@]}" describe pv "$pvn"
    gt_az_diag_to "$dir" pv-events.txt "${k[@]}" get events -A -o wide --field-selector "involvedObject.name=$pvn"
    gt_az_diag_to "$dir" volumeattachments.json gt_az_attachments "$kubeconfig" "$pvn"
    id=$(e2e_timed "${k[@]}" get pv "$pvn" -o jsonpath='{.spec.csi.volumeHandle}' 2>/dev/null || true)
    if id=$(gt_az_disk_id "$id" 2>>"$dir/disk.json.err"); then gt_az_diag_to "$dir" disk.json gt_az disk show --ids "$id"; fi
  else
    echo "the claim has no volume, so no PV, VolumeAttachment or disk to read" >"$dir/pv.yaml"
  fi
  # AKS runs the managed driver's controller outside the cluster, so its logs are there only when the cluster runs it itself
  gt_az_diag_to "$dir" csi-controller.log "${k[@]}" -n kube-system logs -l app=csi-azuredisk-controller --all-containers --prefix --since-time="$since" --tail=-1
  if [[ -n $node ]]; then
    for p in $(e2e_timed "${k[@]}" -n kube-system get pods -l app=csi-azuredisk-node --field-selector "spec.nodeName=$node" -o name 2>/dev/null || true); do
      gt_az_diag_to "$dir" "csi-node-${p#pod/}.log" "${k[@]}" -n kube-system logs "$p" --all-containers --prefix --since-time="$since"
    done
  fi
  return 0
}

# gt_az_disk_missing takes a disk's id and az's error file, and says whether the error is Azure's ResourceNotFound for that disk itself,
# its name under its own group, so a SubscriptionNotFound, a ResourceGroupNotFound or another disk's not found, from a wrong subscription or group, never reads as gone
gt_az_disk_missing() {
  local id=$1 err=$2 rg name
  [[ $id =~ /[rR][eE][sS][oO][uU][rR][cC][eE][gG][rR][oO][uU][pP][sS]/([^/]+)/[pP][rR][oO][vV][iI][dD][eE][rR][sS]/[mM][iI][cC][rR][oO][sS][oO][fF][tT]\.[cC][oO][mM][pP][uU][tT][eE]/[dD][iI][sS][kK][sS]/([^/]+)$ ]] || return 1
  rg=${BASH_REMATCH[1]} name=${BASH_REMATCH[2]}
  grep -qE '\(ResourceNotFound\)|Code: ResourceNotFound' "$err" || return 1
  grep -qiF "Microsoft.Compute/disks/$name' under resource group '$rg' was not found" "$err"
}

# gt_az_disk_gone takes a disk's id and waits for Azure to answer it isnt there, up to the disk delete deadline, printing NotFound, or present when it stayed,
# it fails on any other answer, a read that failed or a not found that isnt the disk's own, see gt_az_disk_missing, so it never takes one for gone
gt_az_disk_gone() {
  local id=$1 end err rc
  end=$(($(date +%s) + $("$gt" deadline --delete disk)))
  err=$(gt_raw disk-gone) || return 1
  while :; do
    rc=0
    gt_az disk show --ids "$id" >/dev/null 2>"$err" || rc=$?
    if ((rc != 0)); then
      if gt_az_disk_missing "$id" "$err"; then rm -f "$err"; echo NotFound; return 0; fi
      say "couldnt read whether the disk $id is gone, Azure didnt answer ResourceNotFound for it, az's output is in $err"
      return 1
    fi
    (($(date +%s) < end)) || { rm -f "$err"; echo present; return 0; }
    sleep 15
  done
}

# gt_az_kget takes a kubeconfig and kubectl get arguments and prints the answer, nothing when the object isnt there,
# failing on any other error, so an object that couldnt be read never reads as gone
gt_az_kget() {
  local kubeconfig=$1
  shift
  kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get "$@" --ignore-not-found
}

# gt_az_late_volume takes a kubeconfig, the case's namespace, the claim's uid and the number of reads, and waits, after the claim's delete,
# for the volume a provision still running makes for it, pvc-<uid>, as the CSI provisioner names it, or the claim's ProvisioningSucceeded event,
# printing the volume's name and handle, or the event's volume and no handle, or nothing when neither came, and failing when either cant be read
gt_az_late_volume() {
  local kubeconfig=$1 ns=$2 uid=$3 tries=$4 i pv ev v=""
  for ((i = 0; i < tries; i++)); do
    ((i == 0)) || sleep 15
    pv=$(gt_az_kget "$kubeconfig" pv "pvc-$uid" -o json) || { say "couldnt read whether the volume pvc-$uid came after the claim's delete"; return 1; }
    if [[ -n $pv ]]; then
      jq -r '"\(.metadata.name) \(.spec.csi.volumeHandle // "")"' <<<"$pv" || { say "couldnt read the volume pvc-$uid"; return 1; }
      return 0
    fi
    ev=$(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s -n "$ns" get events --field-selector "involvedObject.uid=$uid,reason=ProvisioningSucceeded" -o json) &&
      v=$(jq -r '[.items[] | .message // "" | capture("volume (?<v>pvc-[-a-z0-9]+)").v] | last // ""' <<<"$ev") ||
      { say "couldnt read the claim's provisioning events after its delete"; return 1; }
  done
  [[ -z $v ]] || echo "$v"
}

# gt_az_provision_end takes a kubeconfig, the case's namespace, the claim, the time the case started, the target's fact file and a folder for diagnostics,
# and ends what probe_storage_provision started, whether it passed or not: it captures the diagnostics first, then deletes the consumer Pod and the claim,
# waits for the volume to go, as reclaim Delete has it, and reads the disk again, expecting NotFound, writing that into the fact's teardown for gt judge
# a claim with no volume yet may still be provisioning, so after its delete it waits for a late volume or a ProvisioningSucceeded event, see gt_az_late_volume,
# and a claim that was ever Bound, by the fact or the cluster, or that provisioned, with no disk id found, fails, never reads as no disk
# every read that fails fails the teardown, never reads as no claim, no volume or no disk
# a teardown that fails says why in the fact, so the case fails, and the namespace's delete and the node resource group's inventory check after it still find what is left
gt_az_provision_end() {
  local kubeconfig=$1 ns=$2 object=$3 since=$4 fact=$5 dir=$6 pvn="" id="" uid="" bound=false provisioned=false after=none why="" t c pv late tries secs
  local k=(kubectl --kubeconfig "$kubeconfig" --request-timeout=60s)
  [[ -n ${gt_run:-} && $ns == "sd-gt-$gt_run-"?* ]] || { say "REFUSED: $ns isnt a namespace of run ${gt_run:-<none>}"; return 1; }
  gt_az_storage_diagnostics "$kubeconfig" "$ns" "$object" "$since" "$dir" || say "couldnt write the diagnostics of $object in $dir"
  # what the probe read, when it read the claim Bound, its volume and handle
  # the fields are joined by |, which none of them holds, so an empty one keeps its place
  if t=$(jq -er '[(.raw.claim.status.phase // ""), (.raw.claim.spec.volumeName // ""), (.raw.pv.spec.csi.volumeHandle // "")] | join("|")' "$fact" 2>/dev/null); then
    IFS='|' read -r c pvn id <<<"$t" || true
    [[ $c != Bound ]] || bound=true
  else
    why="couldnt read the fact $fact"
  fi
  # the Pod goes first, so no Pod is scheduled for the claim after it is read
  E2E_CLI_DEADLINE=240 e2e_timed "${k[@]}" -n "$ns" delete "pod/$gt_az_consumer" --ignore-not-found --grace-period=0 --wait --timeout=180s >/dev/null || why="${why:+$why, }the consumer Pod didnt go"
  if c=$(gt_az_kget "$kubeconfig" -n "$ns" "$object" -o json); then
    if [[ -n $c ]]; then
      if t=$(jq -er '[.metadata.uid // "", .status.phase // "", .spec.volumeName // ""] | join("|")' <<<"$c"); then
        IFS='|' read -r uid t c <<<"$t" || true
        [[ $t != Bound ]] || bound=true
        [[ -z $c ]] || pvn=$c
      else
        why="${why:+$why, }couldnt read the claim $object"
      fi
    fi
  else
    why="${why:+$why, }couldnt read the claim $object"
  fi
  if [[ -n $pvn && -z $id ]]; then
    if pv=$(gt_az_kget "$kubeconfig" pv "$pvn" -o json); then
      [[ -z $pv ]] || id=$(jq -r '.spec.csi.volumeHandle // ""' <<<"$pv") || why="${why:+$why, }couldnt read the volume $pvn"
    else
      why="${why:+$why, }couldnt read the volume $pvn"
    fi
  fi
  E2E_CLI_DEADLINE=240 e2e_timed "${k[@]}" -n "$ns" delete "$object" --ignore-not-found --wait --timeout=180s >/dev/null || why="${why:+$why, }the claim didnt go"
  # a claim still provisioning when it was deleted gets its volume, and its disk, only now, watched up to the disk delete deadline, whether a node was picked for it or not,
  # since a class the probe refused may bind at once, with no node picked, and make its disk after the claim's delete all the same
  if [[ -z $id && -n $uid ]]; then
    tries=$(($("$gt" deadline --delete disk) / 15 + 1))
    if late=$(gt_az_late_volume "$kubeconfig" "$ns" "$uid" "$tries"); then
      if [[ -n $late ]]; then
        provisioned=true
        read -r pvn id <<<"$late" || true
      fi
    else
      why="${why:+$why, }couldnt read whether the claim provisioned after its delete"
    fi
  fi
  if [[ -n $pvn ]]; then
    secs=$("$gt" deadline --delete disk) || return 1
    E2E_CLI_DEADLINE=$((secs + 60)) e2e_timed "${k[@]}" wait --for=delete "pv/$pvn" --timeout="${secs}s" >/dev/null 2>&1 || true
    t=$(gt_az_kget "$kubeconfig" pv "$pvn" -o name 2>/dev/null) || t="unread"
    [[ -z $t ]] || why="${why:+$why, }the volume $pvn didnt go"
  fi
  if [[ -n $id ]]; then
    if ! id=$(gt_az_disk_id "$id") || ! after=$(gt_az_disk_gone "$id"); then
      after=unread why="${why:+$why, }the disk couldnt be read after the teardown"
    elif [[ $after != NotFound ]]; then
      why="${why:+$why, }the disk $id was still there after the delete deadline, reclaim Delete didnt take it"
    fi
  elif [[ $bound == true || $provisioned == true ]]; then
    after=unread why="${why:+$why, }the claim was Bound or provisioned, but no disk id was found to check, so whether its disk went is unknown"
  fi
  t=$(gt_raw teardown) || return 1
  if ! jq -c --arg a "$after" --arg pv "$pvn" --arg why "$why" --arg dir "$dir" '.raw.teardown = {disk_after_delete: $a, volume: $pv, diagnostics: $dir}
    | if $why != "" and (.error // "") == "" then .error = "the teardown failed, \($why), diagnostics in \($dir)" else . end' "$fact" >"$t" || ! mv "$t" "$fact"; then
    say "couldnt write the teardown into $fact"
    return 1
  fi
  [[ -z $why ]] || { say "FAILED: $why, diagnostics in $dir"; return 1; }
}

# gt_azure_caps prints the fixture's capabilities as a JSON list, none of the cases on Azure need one yet
gt_azure_caps() { echo '[]'; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
