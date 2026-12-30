#!/usr/bin/env bash
# holds guard_delete, the only way the Azure e2e deletes anything, sourced by aks.sh and tested by azure-guard-test.sh
# the SetDrift platform runs in the same subscription, so a delete must never reach past what this run made
# guard_delete refuses every target but these
#   a resource in setdrift-e2e-testing-rg tagged setdrift-e2e-run with the id of this run
#   a role assignment scoped to such a resource
#   the node resource group setdrift-e2e-node-<run> whose managedBy is the cluster of this run
#   on a fixture run, a public IP, disk or snapshot in the fixture cluster's own node resource group that the cluster made for this run alone,
#   found by the tags AKS puts on it, the Service or claim namespace it was made for, which must be one of this run's sd-e2e-<run>- namespaces
#   on a fixture run, a rule, frontend or probe of a load balancer in that group named for a load balancer Service of this run, a and its uid's first 31 hex
#   on a fixture run, a k8s-azure-lb_ rule of a network security group in that group, which loses only this run's addresses, in fixture_ips,
#   and goes only when no other destination is left, see guard_nsg_strip
#   or a disk named for a volume the run recorded, in fixture_disks
#   and on a fixture run only what isnt in the start inventory, the list of that group fixture.sh made before the run made anything,
#   so what was there when the run came is never deleted, whatever it looks like
# the group setdrift-e2e-testing-rg itself is never a target, it stays between runs
# the fixture cluster, its group and its node resource group are never a target, and guard_aks_op refuses any az aks call that would stop, start, change or delete it
#
# the caller sets account to the subscription id, run to the id of the run and name to the name of its cluster
# on a fixture run it also sets fixture_name and fixture_rg to the fixture cluster and its group, fixture_node_rg to the node resource group
# that cluster names, proven with guard_node_rg_proof, which guard_delete runs again before each delete there,
# fixture_uids to the uids, without dashes, of the run's load balancer Services,
# fixture_ips to their addresses, fixture_disks to the names of the run's volumes and fixture_start to the start inventory file,
# see fx_azure_inventory in fixture-cloud.sh, and e2e_ctx to the fixture's context, which the live Services are read through
# it also defines say, which cloud-run.sh does
#
# it also holds guard_gt_delete, the only way the ground-truth sweep, test/e2e/groundtruth/lib/sweep.sh, deletes on Azure
# that run works on the standing cluster setdrift-fixture, so guard_gt_delete reaches only into the node resource group the cluster names,
# never the cluster, its own group or any other group, see the comment above guard_gt_delete

# the one group the Azure e2e works in
e2e_group=setdrift-e2e-testing-rg

# lower takes a string and prints it in lower case, since Azure compares ids without case
lower() { printf %s "$1" | tr '[:upper:]' '[:lower:]'; }

# refuse takes a reason and prints it as a refusal, the caller returns 1 after it
refuse() { printf '==> REFUSED: %s\n' "$*" >&2; }

# guard_same_id takes two Azure ids and succeeds when they are the same id, compared without case and in full,
# so an empty one, a trailing slash or a path below the other never passes
guard_same_id() { [[ -n $1 && -n $2 && "$(lower "$1")" == "$(lower "$2")" ]]; }

# guard_node_rg_proof takes a subscription, a cluster's group and name, and a refuser, refuse or guard_gt_refuse, and prints,
# one to a line, the cluster's subscription id, its node resource group, the cluster's id and the group's managedBy
# it is the one proof that a group is the node resource group AKS manages for that cluster, and every Azure path that lists
# or deletes in a node resource group goes through it: the group is the nodeResourceGroup az aks show gives for the cluster asked for,
# in the subscription asked for when thats an id, and its managedBy is that cluster's id, see guard_same_id
# a value that is empty or cant be read refuses, as does a group the e2e keeps or the cluster's own group, whatever the group's name
guard_node_rg_proof() {
  local sub=$1 crg=$2 cluster=$3 refuser=$4 out id rg csub want owner name='^[A-Za-z0-9_.()-]+$'
  out=$(e2e_deadline az aks show --subscription "$sub" --resource-group "$crg" --name "$cluster" --query '{id: id, nodeResourceGroup: nodeResourceGroup}' -o json) &&
    jq -e 'type == "object"' >/dev/null 2>&1 <<<"$out" || {
    "$refuser" "couldnt read $cluster in $crg to learn its node resource group"
    return 1
  }
  id=$(jq -r '.id // ""' <<<"$out") rg=$(jq -r '.nodeResourceGroup // ""' <<<"$out")
  csub=$(sed -n 's|^/subscriptions/\([0-9a-fA-F-]*\)/.*|\1|p' <<<"$id")
  want="/subscriptions/$csub/resourceGroups/$crg/providers/Microsoft.ContainerService/managedClusters/$cluster"
  # checking the answer is the cluster asked for, in the subscription asked for when its an id, so a node group of another cluster is never taken
  if [[ -z $csub ]] || ! guard_same_id "$id" "$want" || { [[ $sub =~ ^[0-9a-fA-F-]{36}$ ]] && ! guard_same_id "$csub" "$sub"; }; then
    "$refuser" "az aks show answered with ${id:-no id}, not $cluster in $crg of $sub"
    return 1
  fi
  if [[ ! $rg =~ $name ]] || guard_same_id "$rg" "$crg" || guard_same_id "$rg" "$e2e_group"; then
    "$refuser" "the node resource group of $cluster is ${rg:-<none>}, not a group of its own"
    return 1
  fi
  # checking AKS manages the group for this cluster, so a group of that name another cluster or nothing manages is refused
  out=$(e2e_deadline az group show --subscription "$csub" -n "$rg" --query '{managedBy: managedBy}' -o json) &&
    jq -e 'type == "object"' >/dev/null 2>&1 <<<"$out" || {
    "$refuser" "couldnt read what manages $rg, the node resource group of $cluster"
    return 1
  }
  owner=$(jq -r '.managedBy // ""' <<<"$out")
  if ! guard_same_id "$owner" "$id"; then
    "$refuser" "$rg is managed by ${owner:-nothing}, not $cluster"
    return 1
  fi
  printf '%s\n%s\n%s\n%s\n' "$csub" "$rg" "$id" "$owner"
}

# guard_fixture_node_rg checks fixture_node_rg is the node resource group AKS manages for the fixture in subscription account,
# proven again from the cluster before each delete there, see guard_node_rg_proof
guard_fixture_node_rg() {
  local p
  if [[ -z ${fixture_node_rg:-} || -z ${fixture_name:-} || -z ${fixture_rg:-} ]]; then
    refuse "the fixture's node resource group isnt known, so nothing in it can be checked"
    return 1
  fi
  p=$(guard_node_rg_proof "$account" "$fixture_rg" "$fixture_name" refuse) || return 1
  if ! guard_same_id "$(sed -n 1p <<<"$p")" "$account" || ! guard_same_id "$(sed -n 2p <<<"$p")" "$fixture_node_rg"; then
    refuse "$fixture_node_rg in $account isnt the node resource group $fixture_name names, $(sed -n 2p <<<"$p") in $(sed -n 1p <<<"$p")"
    return 1
  fi
}

# guard_owned takes a resource id and checks its in the e2e group and tagged with the id of this run
# it prints present when it is, gone when no such resource exists, and returns 1 with a reason for anything else
guard_owned() {
  local id=$1 prefix tag err
  prefix=$(lower "/subscriptions/$account/resourceGroups/$e2e_group/providers/")
  # checking the id names something under the providers of the e2e group, so the group itself and every other group fail here
  if [[ $id == *..* || $id == *[[:space:]]* || $(lower "$id") != "$prefix"?* ]]; then
    refuse "$id is not a resource in $e2e_group of subscription $account"
    return 1
  fi
  err=$(mktemp)
  # reading the run tag of the resource, a resource that isnt there is gone, any other failure is refused
  if ! tag=$(az resource show --subscription "$account" --ids "$id" --query 'tags."setdrift-e2e-run"' -o tsv 2>"$err"); then
    if grep -qE "$e2e_az_gone" "$err"; then
      rm -f "$err"
      echo gone
      return 0
    fi
    rm -f "$err"
    refuse "could not read the tags of $id"
    return 1
  fi
  rm -f "$err"
  # checking the tag is this run's, so a resource of another run or one without the tag is refused
  if [[ $tag != "$run" ]]; then
    refuse "$id is tagged setdrift-e2e-run=${tag:-<none>}, not this run's $run"
    return 1
  fi
  echo present
}

# guard_fixture_target takes a target and refuses it when its the fixture cluster, its group or its node resource group
guard_fixture_target() {
  local lt
  lt=$(lower "$1")
  [[ -n ${fixture_name:-} && -n ${fixture_rg:-} ]] || return 0
  if [[ $lt == "$(lower "/subscriptions/$account/resourceGroups/$fixture_rg/providers/Microsoft.ContainerService/managedClusters/$fixture_name")" ||
    $lt == "$(lower "$fixture_rg")" || $lt == "$(lower "/subscriptions/$account/resourceGroups/$fixture_rg")" ||
    (-n ${fixture_node_rg:-} && ($lt == "$(lower "$fixture_node_rg")" || $lt == "$(lower "/subscriptions/$account/resourceGroups/$fixture_node_rg")")) ]]; then
    refuse "$1 is the fixture cluster $fixture_name or one of its groups, which a test never deletes"
    return 1
  fi
}

# guard_aks_op takes an az aks verb, a cluster and its group, and refuses any verb but a read on the fixture cluster
# the fixture always runs, so a test never stops, starts, scales, updates or deletes it
guard_aks_op() {
  local verb=$1 cluster=$2 group=$3
  [[ -n ${fixture_name:-} ]] || return 0
  [[ $(lower "$cluster") == "$(lower "$fixture_name")" && $(lower "$group") == "$(lower "${fixture_rg:-}")" ]] || return 0
  case $verb in
    show | get-credentials | list | nodepool-list) return 0 ;;
  esac
  refuse "az aks $verb on the fixture cluster $fixture_name, a test only reads it"
  return 1
}

# the Azure fixture's node resource group is a friend's house, what was there when the run came stays as it was, what the run made goes
# a run lists it with azure_inventory at its start, before anything is made, and again at the end, and passes only when they match
# fixture.sh through fx_azure_inventory in fixture-cloud.sh, the ground-truth run through gt_az_inventory in groundtruth/lib/sweep.sh
# every item is one json line, its key, kind|id or kind|id|part, and the fields a change would show in, in props
#   resource      every resource az resource list shows, its type, sku and tags, not managedBy, which a disk changes as its Pod moves node,
#                 nor the sku's capacity, which the cluster autoscaler changes on a node pool's scale set by itself
#   frontend-ip   a frontend of a load balancer, its public IP or private address and subnet
#   rule          a load balancing rule, its frontend, ports, protocol, probe and timeouts
#   probe         a health probe, its port, protocol and path
#   nsg-rule      a rule of a network security group, its priority, direction, access, protocol, ports and prefixes
# ids are compared in lower case, since Azure gives them in either
# a resource's tags are compared but for the keys AKS itself stamps, those starting with a prefix of azure_managed_tag_prefixes, which AKS adds
# to what was there before, like aks-managed-cluster-name on the fixture's node NSG, and which name no Service, every other key is compared,
# k8s-azure-* and kubernetes.io-* included, since those can name a Service or claim of the run
azure_managed_tag_prefixes="aks-managed-"

# azure_inventory takes the json of az resource list, az network lb list and az network nsg list of one group, and prints its inventory, sorted
azure_inventory() {
  local res=$1 lbs=$2 nsgs=$3
  jq -cn --argjson res "$res" --argjson lbs "$lbs" --argjson nsgs "$nsgs" --arg managed "$azure_managed_tag_prefixes" '
    def l: if type == "string" then ascii_downcase else . end;
    ($managed | split(" ") | map(select(. != ""))) as $mp |
    def own_tags: (. // {}) | with_entries(select(.key as $k | any($mp[]; . as $p | $k | startswith($p)) | not));
    def ref: if . == null then null else (.id // null | l) end;
    def arr($a; $b): ([$a // empty] + ($b // []) | map(tostring) | sort);
    ($res[] | {key: "resource|\(.id | l)", kind: "resource", id: (.id | l), name: .name,
      props: {type: (.type | l), sku: (.sku // null | if type == "object" then del(.capacity) else . end), tags: (.tags | own_tags)}}),
    ($lbs[] | (.id | l) as $lb |
      ((.frontendIPConfigurations // [])[] | {key: "frontend-ip|\($lb)|\(.name)", kind: "frontend-ip", id: $lb, name: .name,
        props: {publicIp: (.publicIPAddress | ref), privateIp: (.privateIPAddress // null), subnet: (.subnet | ref)}}),
      ((.loadBalancingRules // [])[] | {key: "rule|\($lb)|\(.name)", kind: "rule", id: $lb, name: .name,
        props: {frontend: (.frontendIPConfiguration | ref), probe: (.probe | ref), protocol: .protocol, frontendPort: .frontendPort,
          backendPort: .backendPort, idle: (.idleTimeoutInMinutes // null), floating: (.enableFloatingIP // null), reset: (.enableTcpReset // null)}}),
      ((.probes // [])[] | {key: "probe|\($lb)|\(.name)", kind: "probe", id: $lb, name: .name,
        props: {protocol: .protocol, port: .port, path: (.requestPath // null), interval: (.intervalInSeconds // null), count: (.numberOfProbes // null)}})),
    ($nsgs[] | (.id | l) as $nsg | (.securityRules // [])[] | {key: "nsg-rule|\($nsg)|\(.name)", kind: "nsg-rule", id: $nsg, name: .name,
      props: {priority: .priority, direction: .direction, access: .access, protocol: .protocol,
        sourcePorts: arr(.sourcePortRange; .sourcePortRanges), destinationPorts: arr(.destinationPortRange; .destinationPortRanges),
        sources: arr(.sourceAddressPrefix; .sourceAddressPrefixes), destinations: arr(.destinationAddressPrefix; .destinationAddressPrefixes)}})
  ' | sort
}

# azure_inventory_diff takes the start inventory file and the inventory now, and prints a line for each difference
#   missing <key>   in the start inventory, gone now
#   changed <key>   in both, its props differ
#   new <key>       not in the start inventory
azure_inventory_diff() {
  jq -rn --slurpfile a "$1" --argjson b "$(jq -sc . <<<"$2")" '
    ($a | map({(.key): .props}) | add // {}) as $s | ($b | map({(.key): .props}) | add // {}) as $n |
    ($s | keys[] | select($n[.] == null) | "missing \(.)"),
    ($s | keys[] | select($n[.] != null and $n[.] != $s[.]) | "changed \(.)"),
    ($n | keys[] | select($s[.] == null) | "new \(.)")'
}

# azure_inventory_has takes a start inventory file and a key, kind|id or kind|id|name, and prints true when the file holds it, false when not
# the id is compared in lower case, as the inventory keeps it, and a file that cant be read prints nothing and fails
azure_inventory_has() {
  local kind=${2%%|*} rest=${2#*|} id part=""
  id=${rest%%|*}
  [[ $rest == *"|"* ]] && part=${rest#*|}
  [[ -f $1 ]] || return 1
  jq -n --arg k "$kind|$(lower "$id")${part:+|$part}" '[inputs | select(.key == $k)] | length > 0' "$1" 2>/dev/null
}

# guard_fixture_new takes an inventory key, kind|id or kind|id|name, and succeeds only when the start inventory is there and doesnt hold it
guard_fixture_new() {
  local found
  if [[ -z ${fixture_start:-} || ! -f $fixture_start ]]; then
    refuse "there's no start inventory of the fixture's node resource group, so nothing in it can be told new"
    return 1
  fi
  found=$(azure_inventory_has "$fixture_start" "$1") || found=""
  case $found in
    false) return 0 ;;
    true) refuse "$1 was in the fixture's node resource group before the run, so it stays as it was"; return 1 ;;
    *) refuse "couldn't read the start inventory $fixture_start"; return 1 ;;
  esac
}

# guard_fixture_owned takes a resource id in the fixture's node resource group and checks AKS made it for this run alone
# it prints present when it did, gone when no such resource exists, and returns 1 with a reason for anything else
guard_fixture_owned() {
  local id=$1 lid prefix tags err value e own
  if [[ -z ${fixture_node_rg:-} ]]; then
    refuse "the fixture's node resource group isnt known, so nothing in it can be checked"
    return 1
  fi
  lid=$(lower "$id")
  prefix=$(lower "/subscriptions/$account/resourceGroups/$fixture_node_rg/providers/")
  if [[ $id == *..* || $id == *[[:space:]]* || $lid != "$prefix"?* ]]; then
    refuse "$id is not a resource in the fixture's node resource group $fixture_node_rg"
    return 1
  fi
  # the id must be one public IP, disk or snapshot right under the group's provider, never a path below one, see guard_fixture_child
  local k kind=""
  for k in microsoft.network/publicipaddresses/ microsoft.compute/disks/ microsoft.compute/snapshots/; do
    guard_fixture_child "$id" "$prefix$k" && kind=$k
  done
  if [[ -z $kind ]]; then
    refuse "$id is not one public IP, disk or snapshot right under the fixture's node resource group, the only kinds a fixture run deletes there"
    return 1
  fi
  err=$(mktemp)
  if ! tags=$(az resource show --subscription "$account" --ids "$id" --query tags -o json 2>"$err"); then
    if grep -qE "$e2e_az_gone" "$err"; then
      rm -f "$err"
      echo gone
      return 0
    fi
    rm -f "$err"
    refuse "could not read the tags of $id"
    return 1
  fi
  rm -f "$err"
  own="sd-e2e-$run-"
  case $kind in
    microsoft.network/publicipaddresses/)
      # AKS tags an address with every Service it serves, namespace/name joined by commas, each must be the run's
      value=$(jq -r '.["k8s-azure-service"] // ""' <<<"${tags:-null}" 2>/dev/null)
      [[ -n $value ]] || { refuse "$id has no k8s-azure-service tag, so AKS didn't make it for a Service"; return 1; }
      for e in ${value//,/ }; do
        [[ $e == "$own"*/* ]] || { refuse "$id serves $e, which isn't a Service of this run"; return 1; }
      done
      ;;
    microsoft.compute/disks/ | microsoft.compute/snapshots/)
      value=$(jq -r '.["kubernetes.io-created-for-pvc-namespace"] // .["kubernetes.io-created-for-volumesnapshot-namespace"] // ""' <<<"${tags:-null}" 2>/dev/null)
      # a disk named for a volume the run recorded is the run's too, whatever its tags
      if [[ $value != "$own"* ]] && ! [[ $kind == microsoft.compute/disks/ && " ${fixture_disks:-} " == *" ${lid##*/} "* ]]; then
        refuse "$id was made for the namespace ${value:-<none>}, not one of this run's, and isn't a volume the run recorded"
        return 1
      fi
      ;;
    *)
      refuse "$id is not a public IP, disk or snapshot, the only kinds a fixture run deletes there"
      return 1
      ;;
  esac
  echo present
}

# azure_leftovers takes a start inventory file and namespace prefixes, like sd-e2e-, and prints each resource on it that AKS tagged for a Service
# or claim in a namespace starting with one of them, as its id and that namespace/name, what a run that ended before its cleanup left
# a run refuses to start on such a list, since it would keep them as the fixture's own, see fx_azure_start in fixture-cloud.sh
azure_leftovers() {
  local file=$1
  shift
  jq -r --arg p "$*" '($p | split(" ") | map(select(. != ""))) as $ps | select(.kind == "resource")
    | [(.props.tags // {}) | (.["k8s-azure-service"], .["k8s-azure-owner-service"], .["kubernetes.io-created-for-pvc-namespace"],
        .["kubernetes.io-created-for-volumesnapshot-namespace"]) // "" | split(",")[] | gsub("^\\s+|\\s+$"; "")
        | select(. as $v | any($ps[]; . as $x | $v | startswith($x)))] as $hit
    | select($hit | length > 0) | "\(.id) \($hit[0])"' "$file"
}

# azure_orphan_parts takes an inventory file and every Service of the cluster as json, and prints each load balancer part or security rule there
# named a and the first 31 hex of a uid, as cloud-provider-azure names a Service's, that no live Service has, as its key and orphan,
# what a Service that went without its cleanup left, which carries no tag that could name its run
azure_orphan_parts() {
  jq -r --argjson svc "$2" '([$svc.items[]?.metadata.uid // empty | gsub("-"; "") | "a" + .[0:31]]) as $live
    | select(.kind == "rule" or .kind == "probe" or .kind == "frontend-ip" or .kind == "nsg-rule")
    | select(.name | test("^a[0-9a-f]{31}(-|$)")) | select((.name[0:32]) as $n | $live | index($n) | not) | "\(.key) orphan"' "$1"
}

# azure_leftovers_check takes an inventory file of the node resource group and every Service of the cluster as json, and refuses the inventory
# when it holds what a fixture run, sd-e2e-, or a ground-truth run, sd-gt-, left when it ended before its cleanup, or a load balancer part
# or security rule of a Service that is gone, see azure_orphan_parts, naming each and how to clean it, since a run would keep them on its
# start list as the fixture's own, the one check both runs make at their start, fx_azure_start in fixture-cloud.sh and gt_az_start in groundtruth/lib/sweep.sh
# E2E_FIXTURE_ACCEPT_LEFTOVERS=1 keeps them as found instead, with a warning, and the run then leaves them as they are
azure_leftovers_check() {
  local inv old orphans r found keep
  # read once, since the file may be a pipe, like a process substitution
  inv=$(cat "$1") || { say "FAILED: couldn't read the inventory $1 for leftovers"; return 1; }
  old=$(azure_leftovers <(printf '%s\n' "$inv") sd-e2e- sd-gt-) || { say "FAILED: couldn't read the inventory $1 for leftovers"; return 1; }
  orphans=$(azure_orphan_parts <(printf '%s\n' "$inv") "$2") || { say "FAILED: couldn't read the inventory $1 and the live Services for leftover parts"; return 1; }
  [[ -n $old || -n $orphans ]] || return 0
  if [[ ${E2E_FIXTURE_ACCEPT_LEFTOVERS:-} == 1 ]]; then
    say "WARNING: E2E_FIXTURE_ACCEPT_LEFTOVERS=1, keeping what looks like an earlier run left as found, the run leaves it as it is: $(printf '%s\n%s\n' "$old" "$orphans" | awk 'NF {print $1}' | tr '\n' ' ')"
    return 0
  fi
  say "REFUSED: the node resource group holds what looks like an earlier run left, which this run would keep as the fixture's own:"
  printf '%s\n%s\n' "$old" "$orphans" | sed '/^$/d; s/^/    /' >&2
  keep=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}
  for r in $(awk '{print $2}' <<<"$old" | sed -n 's|^sd-e2e-\([a-z0-9]*\)-.*|\1|p' | sort -u); do
    found=$(grep -lx "ns sd-e2e-$r-.*" "$keep"/fixture-azure-*/made.txt 2>/dev/null | head -1 || true)
    [[ -n $found ]] || found="<the made.txt in the folder of run $r under $keep>"
    say "clean fixture run $r first: E2E_FIXTURE_RUN=$r E2E_FIXTURE_RECORD=$found test/e2e/testclusters.sh empty azure fixture"
  done
  for r in $(awk '{print $2}' <<<"$old" | sed -n 's|^sd-gt-\([a-z0-9]*\)-.*|\1|p' | sort -u); do
    say "ground-truth run $r left these, the owner deletes them, its folder ${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/groundtruth-$r names what it made in record-azure"
  done
  [[ -z $orphans ]] || say "each orphan is a load balancer part or security rule named for a Service no longer in the cluster, the owner deletes it"
  say "or set E2E_FIXTURE_ACCEPT_LEFTOVERS=1 to keep them as found, the run then leaves them as they are"
  return 1
}

# azure_start_destinations takes a start inventory file and a security rule's key, nsg-rule|<group id>|<name>, and prints the rule's destinations
# at the start, one per line, and fails when the rule wasnt on the list or the list cant be read
azure_start_destinations() {
  local kind=${2%%|*} rest=${2#*|} id name
  id=${rest%%|*} name=${rest#*|}
  [[ -f $1 ]] || return 1
  jq -er --arg k "$kind|$(lower "$id")|$name" 'select(.key == $k) | (.props.destinations // []) | .[]' "$1" 2>/dev/null ||
    jq -e --arg k "$kind|$(lower "$id")|$name" 'select(.key == $k)' "$1" >/dev/null 2>&1
}

# guard_nsg_strip takes a refusal function, a function that prints every Service of the cluster as json, the subscription id, the node resource group,
# the security group's name, the rule's name, the run's addresses, one per line, and, for a rule that was there when the run started,
# its destinations then, one per line, and the word before
# it takes the run's addresses out of the rule's destinations, the one way the fixture sweep and the ground-truth sweep change a security rule
#   a new rule loses each of the run's addresses, and goes only when no other destination is left
#   a rule there before the run loses only the run's addresses it didnt hold then, and is never deleted, so it goes back to how the run found it
# cloud-provider-azure names the rule k8s-azure-lb_<access>_<IPv4 or IPv6>_<hash> of its protocol, sources and ports, so one rule can serve many Services,
# kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/securitygroup/securityrule.go:44-71
# an address a live Service holds again, as Azure can hand a freed address to another Service, or a pending Service asks for, refuses the change
# the rule is read with its etag through az rest and changed only with If-Match on it, so a change the cloud controller made since is never overwritten
# it prints what it did, gone, clean, deleted <the run's addresses> or updated <the run's addresses>|<the kept ones>, and returns 1 when it refuses
# the caller checks the security group is in the node resource group
guard_nsg_strip() {
  local refuser=$1 services=$2 sub=$3 rg=$4 nsgname=$5 name=$6 run_ips=$7 start_ips=${8:-} before=${9:-} err out svc dests ip live etag rule_url body
  local keep_ips=() drop_ips=()
  if [[ $name != k8s-azure-lb_* || $name == *[!A-Za-z0-9_.-]* || -z $nsgname || $nsgname == *[!A-Za-z0-9_.-]* || $sub == *[!A-Za-z0-9-]* || $rg == *[!A-Za-z0-9_.\(\)-]* ]]; then
    "$refuser" "$name of ${nsgname:-<none>} isnt a k8s-azure-lb_ security rule"
    return 1
  fi
  if [[ -z ${run_ips//[[:space:]]/} ]]; then
    "$refuser" "the run recorded no address, so no destination of $name can be shown to be its"
    return 1
  fi
  rule_url="https://management.azure.com/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/networkSecurityGroups/$nsgname/securityRules/$name?api-version=2024-05-01"
  err=$(mktemp)
  # reading the rule and its etag again just before the change
  if ! out=$(az rest --method get --url "$rule_url" 2>"$err"); then
    if grep -qE "$e2e_az_gone" "$err"; then
      rm -f "$err"
      echo gone
      return 0
    fi
    rm -f "$err"
    "$refuser" "could not read the security rule $name of $nsgname"
    return 1
  fi
  rm -f "$err"
  etag=$(jq -r '.etag // ""' <<<"$out")
  [[ -n $etag ]] || { "$refuser" "the security rule $name of $nsgname came back without an etag, so a change couldnt be made safely"; return 1; }
  dests=$(jq -r '.properties // {} | [.destinationAddressPrefix // empty] + (.destinationAddressPrefixes // []) | .[] | select(. != "")' <<<"$out" | sort -u)
  for ip in $dests; do
    if grep -qxF "$ip" <<<"$run_ips" && ! grep -qxF "$ip" <<<"$start_ips"; then drop_ips+=("$ip"); else keep_ips+=("$ip"); fi
  done
  if ((${#drop_ips[@]} == 0)); then
    echo clean
    return 0
  fi
  svc=$("$services") || return 1
  # with the addresses a pending Service asks for, in spec.loadBalancerIP or the azure-load-balancer-ipv4 and -ipv6 annotations, comma separated
  live=$(jq -r '.items[] | ((.status.loadBalancer.ingress // [])[] | .ip // empty), (.spec.loadBalancerIP // empty),
      ((.metadata.annotations // {}) | (.["service.beta.kubernetes.io/azure-load-balancer-ipv4"] // ""), (.["service.beta.kubernetes.io/azure-load-balancer-ipv6"] // "")
        | split(",")[] | gsub("^\\s+|\\s+$"; "") | select(. != ""))' <<<"$svc") || { "$refuser" "could not read the live Services to check none holds an address of $name"; return 1; }
  for ip in "${drop_ips[@]}"; do
    if grep -qxF "$ip" <<<"$live"; then
      "$refuser" "$ip in $name of $nsgname is an address of a live Service again, the owner checks it"
      return 1
    fi
  done
  if ((${#keep_ips[@]} == 0)); then
    if [[ $before == before ]]; then
      "$refuser" "$name of $nsgname was there before the run and would be left with no destination, a rule there before is never deleted, the owner checks it"
      return 1
    fi
    say "deleting security rule $name of $nsgname, its only destinations were the run's ${drop_ips[*]}"
    az rest --method delete --url "$rule_url" --headers "$(jq -cn --arg e "$etag" '{"If-Match": $e}')" --output none ||
      { "$refuser" "deleting $name of $nsgname failed, or it changed since it was read"; return 1; }
    echo "deleted ${drop_ips[*]}"
    return 0
  fi
  say "taking the run's ${drop_ips[*]} out of security rule $name of $nsgname, keeping ${keep_ips[*]}"
  body=$(jq -c --args '{properties: (.properties | del(.provisioningState, .destinationAddressPrefix) | .destinationAddressPrefixes = $ARGS.positional)}' "${keep_ips[@]}" <<<"$out")
  az rest --method put --url "$rule_url" --headers "$(jq -cn --arg e "$etag" '{"If-Match": $e}')" --body "$body" --output none ||
    { "$refuser" "updating $name of $nsgname failed, or it changed since it was read"; return 1; }
  echo "updated ${drop_ips[*]}|${keep_ips[*]}"
}

# guard_lb_part_strip takes a refusal function, the subscription id, the node resource group, a load balancer's name, a part, rule, probe or frontend-ip,
# and the part's name, and takes that one part out of the load balancer, the one way the fixture sweep and the ground-truth sweep change a load balancer
# az network lb <part> delete reads the load balancer and writes it back whole without If-Match, so it could undo a change cloud-provider-azure made
# in between to the kubernetes load balancer every Service shares, so the load balancer is read with its etag through az rest, the part taken out,
# nothing else of it changed, and it is written back with one PUT with If-Match on that etag, which ARM refuses with 412 when it changed since,
# the way cloud-provider-azure writes it, with the etag it read
# it prints gone or deleted, and returns 1 when it refuses, the caller checks the part is the run's and the load balancer is in the node resource group
guard_lb_part_strip() {
  local refuser=$1 sub=$2 rg=$3 lbname=$4 part=$5 pname=$6 field lb_url err out etag body
  case $part in
    rule) field=loadBalancingRules ;;
    probe) field=probes ;;
    frontend-ip) field=frontendIPConfigurations ;;
    *) "$refuser" "$part is not a rule, frontend-ip or probe"; return 1 ;;
  esac
  if [[ -z $lbname || $lbname == *[!A-Za-z0-9_.-]* || -z $pname || $pname == *[!A-Za-z0-9_.-]* || $sub == *[!A-Za-z0-9-]* || $rg == *[!A-Za-z0-9_.\(\)-]* ]]; then
    "$refuser" "$part ${pname:-<none>} of ${lbname:-<none>} isnt a load balancer part the sweep changes"
    return 1
  fi
  lb_url="https://management.azure.com/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/loadBalancers/$lbname?api-version=2024-05-01"
  err=$(mktemp)
  # reading the load balancer and its etag again just before the change
  if ! out=$(az rest --method get --url "$lb_url" 2>"$err"); then
    if grep -qE "$e2e_az_gone" "$err"; then
      rm -f "$err"
      echo gone
      return 0
    fi
    rm -f "$err"
    "$refuser" "could not read the load balancer $lbname"
    return 1
  fi
  rm -f "$err"
  etag=$(jq -r '.etag // ""' <<<"$out" 2>/dev/null)
  [[ -n $etag ]] || { "$refuser" "the load balancer $lbname came back without an etag, so a change couldnt be made safely"; return 1; }
  if [[ $(jq --arg f "$field" --arg n "$pname" '[(.properties[$f] // [])[] | select(.name == $n)] | length' <<<"$out") == 0 ]]; then
    echo gone
    return 0
  fi
  body=$(jq -c --arg f "$field" --arg n "$pname" 'del(.etag) | .properties[$f] |= map(select(.name != $n))' <<<"$out")
  # checking the body differs from what was read only by that one part, so nothing else of the load balancer is ever changed
  if ! jq -en --argjson a "$out" --argjson b "$body" --arg f "$field" --arg n "$pname" '
      ($a | del(.etag) | del(.properties[$f])) == ($b | del(.properties[$f]))
      and ($b.properties[$f] | length) == ($a.properties[$f] | length) - 1
      and ($b.properties[$f] | map(.name) | index($n)) == null
      and ($b.properties[$f]) == ($a.properties[$f] | map(select(.name != $n)))' >/dev/null; then
    "$refuser" "taking $part $pname out of $lbname would change more of it than that part"
    return 1
  fi
  say "deleting load balancer $part $pname of $lbname"
  az rest --method put --url "$lb_url" --headers "$(jq -cn --arg e "$etag" '{"If-Match": $e}')" --body "$body" --output none ||
    { "$refuser" "taking $part $pname out of $lbname failed, or the load balancer changed since it was read"; return 1; }
  echo deleted
}

# guard_fixture_child takes an id and a lower case prefix, like the node resource group's loadBalancers/, and succeeds when the id is one
# resource right under it, its name and nothing after, so a part or a path below one never passes as the resource
guard_fixture_child() {
  local rest
  [[ -n ${fixture_node_rg:-} && $1 != *..* && $1 != *[[:space:]]* ]] || return 1
  rest=$(lower "$1")
  [[ $rest == "$2"?* ]] || return 1
  rest=${rest#"$2"}
  [[ $rest != */* ]]
}

# guard_fixture_services prints every Service of the fixture as json, read through its context e2e_ctx, for guard_nsg_strip
guard_fixture_services() {
  kubectl --context "${e2e_ctx:-}" --request-timeout=60s get services -A -o json 2>/dev/null ||
    { refuse "could not list the Services of ${e2e_ctx:-the fixture} to check none still holds what the run left"; return 1; }
}

# guard_delete takes a kind, resource, role-assignment, node-group, fixture-resource, fixture-lb-part or fixture-nsg-rule,
# and the resource id, assignment id, group name, load balancer part or security rule
# it deletes the target only when the rules at the top of this file allow it, returns 0 when its gone, and 1 with a reason when refused
guard_delete() {
  local kind=$1 target=$2 state lt lscope scope managed cluster err
  # checking the run is known, since an empty run id would match resources with no tag
  if [[ -z ${run:-} || -z ${account:-} || -z ${name:-} ]]; then
    refuse "no run id, subscription or cluster name set"
    return 1
  fi
  guard_fixture_target "$target" || return 1
  case $kind in
  resource)
    state=$(guard_owned "$target") || return 1
    [[ $state == gone ]] && { say "already gone: $target"; return 0; }
    say "deleting $target"
    E2E_CLI_DEADLINE=${E2E_CLI_DEADLINE:-1800} az resource delete --subscription "$account" --ids "$target" --output none
    ;;
  role-assignment)
    # an assignment id is the id of its scope followed by /providers/Microsoft.Authorization/roleAssignments/<name>
    lt=$(lower "$target")
    if [[ $lt != */providers/microsoft.authorization/roleassignments/* ]]; then
      refuse "$target is not a role assignment"
      return 1
    fi
    lscope=${lt%/providers/microsoft.authorization/roleassignments/*}
    scope=${target:0:${#lscope}}
    # checking the scope is a resource of this run, an assignment on the e2e group, another group or the subscription is refused
    state=$(guard_owned "$scope") || return 1
    if [[ $state == gone ]]; then
      refuse "the scope of $target is gone, so it cant be checked as this run's"
      return 1
    fi
    say "deleting role assignment $target"
    az role assignment delete --subscription "$account" --ids "$target" --output none
    ;;
  node-group)
    # checking the group is the one named for this run, which also rules out the e2e group and every other group
    if [[ $target != "setdrift-e2e-node-$run" ]]; then
      refuse "$target is not this run's node resource group setdrift-e2e-node-$run"
      return 1
    fi
    err=$(mktemp)
    # reading what manages the group, a group that isnt there is gone, any other failure is refused
    if ! managed=$(az group show --subscription "$account" --name "$target" --query managedBy -o tsv 2>"$err"); then
      if grep -qE "$e2e_az_gone" "$err"; then
        rm -f "$err"
        say "already gone: $target"
        return 0
      fi
      rm -f "$err"
      refuse "could not read $target"
      return 1
    fi
    rm -f "$err"
    cluster="/subscriptions/$account/resourceGroups/$e2e_group/providers/Microsoft.ContainerService/managedClusters/$name"
    # checking the group is managed by the cluster of this run, so a group another cluster manages is refused
    if ! guard_same_id "$managed" "$cluster"; then
      refuse "$target is managed by ${managed:-nothing}, not this run's cluster $name"
      return 1
    fi
    say "deleting node resource group $target"
    E2E_CLI_DEADLINE=${E2E_CLI_DEADLINE:-1800} az group delete --subscription "$account" --name "$target" --yes --output none
    ;;
  fixture-resource)
    guard_fixture_node_rg || return 1
    guard_fixture_new "resource|$target" || return 1
    state=$(guard_fixture_owned "$target") || return 1
    [[ $state == gone ]] && { say "already gone: $target"; return 0; }
    say "deleting $target"
    E2E_CLI_DEADLINE=${E2E_CLI_DEADLINE:-1800} az resource delete --subscription "$account" --ids "$target" --output none
    ;;
  fixture-lb-part)
    guard_fixture_node_rg || return 1
    # the target is the load balancer's id, the part, rule, frontend-ip or probe, and its name, joined by |
    local lb part pname uid ok="" lbs out
    IFS='|' read -r lb part pname <<<"$target"
    # the id must be a load balancer right under the node resource group's provider, never a path below one, as for a security group
    lbs=$(lower "/subscriptions/$account/resourceGroups/${fixture_node_rg:-}/providers/Microsoft.Network/loadBalancers/")
    if ! guard_fixture_child "$lb" "$lbs"; then
      refuse "$lb is not a load balancer in the fixture's node resource group"
      return 1
    fi
    case $part in rule | frontend-ip | probe) ;; *) refuse "$part is not a rule, frontend-ip or probe"; return 1 ;; esac
    # checking the part is named for a load balancer Service of this run, so a part of any other Service is refused
    # the name is a and the first 31 of the uid's hex, k8s.io/cloud-provider's DefaultLoadBalancerName, then -<protocol>-<port> or -IPv6
    local n
    for uid in ${fixture_uids:-}; do
      n=a${uid:0:31}
      [[ -n $uid && ( $pname == "$n" || $pname == "$n"-* ) ]] && ok=1
    done
    [[ -n $ok ]] || { refuse "$pname is not named for a load balancer Service of this run"; return 1; }
    guard_fixture_new "$part|$lb|$pname" || return 1
    # a live Service whose uid the part is named for still uses it, whatever namespace its in
    local svc live pls
    svc=$(guard_fixture_services) || return 1
    for live in $(jq -r '.items[].metadata.uid // empty' <<<"$svc" | tr -d '-'); do
      n=a${live:0:31}
      if [[ $pname == "$n" || $pname == "$n"-* ]]; then
        refuse "$part $pname belongs to a live Service, uid $live"
        return 1
      fi
    done
    # a frontend a Private Link service still uses is the owner's to free, the service would lose its load balancer
    if [[ $part == frontend-ip ]]; then
      pls=$(az network private-link-service list --subscription "$account" --resource-group "$fixture_node_rg" -o json 2>/dev/null) ||
        { refuse "could not list the Private Link services of $fixture_node_rg to check none uses $pname"; return 1; }
      if jq -e --arg fe "$(lower "$lb/frontendIPConfigurations/$pname")" 'any(.[]; any((.loadBalancerFrontendIpConfigurations // [])[]; (.id // "" | ascii_downcase) == $fe))' <<<"$pls" >/dev/null; then
        refuse "the frontend $pname is still used by a Private Link service, the owner removes that first"
        return 1
      fi
    fi
    out=$(guard_lb_part_strip refuse "$account" "$fixture_node_rg" "${lb##*/}" "$part" "$pname") || return 1
    [[ $out != gone ]] || say "already gone: $part $pname of ${lb##*/}"
    ;;
  fixture-nsg-rule)
    guard_fixture_node_rg || return 1
    # the target is the security group's id and the rule's name, joined by |, a k8s-azure-lb_ rule that holds an address of a Service of this run
    local nsg rname out
    IFS='|' read -r nsg rname <<<"$target"
    # the id must be a security group right under the node resource group's provider, never a path below one
    if ! guard_fixture_child "$nsg" "$(lower "/subscriptions/$account/resourceGroups/${fixture_node_rg:-}/providers/Microsoft.Network/networkSecurityGroups/")"; then
      refuse "$nsg is not a network security group in the fixture's node resource group"
      return 1
    fi
    # a rule there when the run started loses only the run's addresses it didnt hold then, and is never deleted
    local start_ips before="" found
    if [[ -z ${fixture_start:-} || ! -f $fixture_start ]]; then
      refuse "there's no start inventory of the fixture's node resource group, so nothing in it can be told new"
      return 1
    fi
    found=$(azure_inventory_has "$fixture_start" "nsg-rule|$nsg|$rname") || { refuse "couldn't read the start inventory $fixture_start"; return 1; }
    if [[ $found == true ]]; then
      before=before
      start_ips=$(azure_start_destinations "$fixture_start" "nsg-rule|$nsg|$rname" || true)
    fi
    out=$(guard_nsg_strip refuse guard_fixture_services "$account" "$fixture_node_rg" "${nsg##*/}" "$rname" "$(printf '%s\n' ${fixture_ips:-})" "${start_ips:-}" "$before") || return 1
    case $out in gone | clean) say "already clean: $rname of ${nsg##*/} holds none of this run's addresses" ;; esac
    ;;
  *)
    refuse "unknown kind $kind"
    return 1
    ;;
  esac
}

# guard_gt_delete takes a kind the ground-truth sweep picks and its id, and deletes it on setdrift-fixture only when all of these hold
#   the run holds the lock testcluster-azure-fixture, so no other run or fixture script works on the cluster meanwhile
#   the id is in the node resource group the cluster itself names, read again for each delete, compared whole and without case
#   an address, Private Link service, disk or snapshot still carries tags, read again just before the delete,
#     whose every Service or claim is in a namespace sd-gt-<run>- of this run
#   a rule, probe or frontend of a load balancer is named a<uid31> or a<uid31>-... for a uid this run recorded, and no live Service has that uid,
#     the load balancer itself is never deleted, other Services use it
#   a k8s-azure-lb_ security rule loses only this run's addresses, and goes only when no other destination is left
#   and the target isnt in the run's start inventory, $gt_work/azure-start.jsonl, so what was there when the run came is never deleted or changed
# a Private Link service with a connection, or a frontend a Private Link service still uses, is refused for the owner
# it returns 0 when the target is gone or was deleted, and 1 with a reason when refused, and logs each delete and refusal in the run's folder
#
# the caller sets gt_run and gt_work, the run's id and folder, whose record-azure holds the uid and ip lines of the run's Services,
# gt_az_sub, gt_az_rg and gt_az_cluster, the fixture, and gt_az_kubeconfig, its kubeconfig

# guard_gt_log takes a word and the rest of a line, and adds it to the run's guard log
guard_gt_log() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >>"$gt_work/azure-guard.log"; }

# guard_gt_refuse takes a reason and prints and logs it as a refusal, the caller returns 1 after it
guard_gt_refuse() {
  refuse "$*"
  [[ -n ${gt_work:-} && -d $gt_work ]] && guard_gt_log REFUSED "$*"
  return 0
}

# guard_gt_lock prints the folder of the lock testcluster-azure-fixture, as e2e_lock in e2e-lib.sh makes it
guard_gt_lock() { echo "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks/testcluster-azure-fixture"; }

# guard_gt_locked checks this process holds the lock testcluster-azure-fixture
guard_gt_locked() {
  local dir
  dir=$(guard_gt_lock)
  [[ $(cat "$dir/pid" 2>/dev/null || true) == "$$" ]] || {
    guard_gt_refuse "run $gt_run doesnt hold the lock testcluster-azure-fixture at $dir"
    return 1
  }
}

# guard_gt_gone takes az's error file and says whether it names a resource that isnt there
guard_gt_gone() { grep -qE "$e2e_az_gone" "$1"; }

# guard_gt_fixture prints the subscription id and the node resource group of the fixture, read from the cluster itself, see guard_node_rg_proof
guard_gt_fixture() {
  local p
  p=$(guard_node_rg_proof "$gt_az_sub" "$gt_az_rg" "$gt_az_cluster" guard_gt_refuse) || return 1
  echo "$(sed -n 1p <<<"$p") $(sed -n 2p <<<"$p")"
}

# guard_gt_in_group takes an id, the subscription id and the node resource group, and checks the id is a resource of that one group
# the whole group segment is compared, so a group whose name starts the same is refused
guard_gt_in_group() {
  local id=$1 sub=$2 rg=$3
  if [[ $id == *..* || $id == *[[:space:]]* || $(lower "$id") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/")"?* ]]; then
    guard_gt_refuse "$id is not a resource in $rg, the node resource group of $gt_az_cluster"
    return 1
  fi
}

# guard_gt_kube_ok checks the kubeconfig's current context is the fixture's, named for it, and that its server is the fixture's API server,
# the fqdn or privateFqdn az aks show gives, so the Services read are setdrift-fixture's and never another cluster's
guard_gt_kube_ok() {
  local ctx server host fqdns
  ctx=$(kubectl --kubeconfig "$gt_az_kubeconfig" config current-context 2>/dev/null) || ctx=""
  if [[ $ctx != "$gt_az_cluster" ]]; then
    guard_gt_refuse "the current context of $gt_az_kubeconfig is ${ctx:-none}, not $gt_az_cluster"
    return 1
  fi
  server=$(kubectl --kubeconfig "$gt_az_kubeconfig" config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null) || server=""
  # the server is https://<host>, a port and a slash at most, never a userinfo@ that would hide the real host behind the fixture's name
  local re='^https://([A-Za-z0-9.-]+)(:[0-9]{1,5})?/?$'
  host=""
  if [[ $server != *@* && $server =~ $re ]]; then host=$(lower "${BASH_REMATCH[1]}"); fi
  # az prints None for a privateFqdn a public cluster doesnt have, which no server may match, nor may an empty line
  fqdns=$(az aks show --subscription "$gt_az_sub" -g "$gt_az_rg" -n "$gt_az_cluster" --query '[fqdn, privateFqdn]' -o tsv 2>/dev/null | tr '\t' '\n' | tr '[:upper:]' '[:lower:]' |
    grep -vxE '[[:space:]]*|none|null') || fqdns=""
  if [[ -z $host ]] || ! grep -qxF "$host" <<<"$fqdns"; then
    guard_gt_refuse "the server of context $ctx is ${server:-none}, not https:// and the API server of $gt_az_cluster"
    return 1
  fi
}

# guard_gt_services prints the fixture's Services as JSON, every namespace, so a live Service is never missed
# it reads them only through the fixture's own context, checked by guard_gt_kube_ok first
guard_gt_services() {
  guard_gt_kube_ok || return 1
  kubectl --kubeconfig "$gt_az_kubeconfig" --context "$gt_az_cluster" --request-timeout=60s get services -A -o json 2>/dev/null || {
    guard_gt_refuse "could not list the Services on $gt_az_cluster to check none still uses what the run left"
    return 1
  }
}

# guard_gt_record takes uid or ip and prints those lines of the run's record
guard_gt_record() {
  [[ -f $gt_work/record-azure ]] || return 0
  awk -v k="$1" '$1 == k && NF == 2 {print $2}' "$gt_work/record-azure" | sort -u
}

# guard_gt_lbname takes a Service uid and prints the name AKS gives its frontend and the start of its rules' and probes' names,
# a and the uid without dashes cut to 32 characters, k8s.io/cloud-provider@v0.37.4 cloud.go:89-98 DefaultLoadBalancerName,
# which kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:534-536 GetLoadBalancerName returns
guard_gt_lbname() { local n=a${1//-/}; echo "${n:0:32}"; }

# guard_gt_owns takes a part's name and an LB name, and checks the part is named lbname or lbname-...
# frontends azure_loadbalancer.go:5201-5229, rules azure_standard.go:286-303, probes take the rule's name, azure_loadbalancer_healthprobe.go:199
guard_gt_owns() { [[ $1 == "$2" || $1 == "$2"-* ]]; }

# guard_gt_resource takes a kind, an id, the subscription id and the node resource group, and deletes an address, Private Link service, disk or snapshot of the run
guard_gt_resource() {
  local kind=$1 id=$2 sub=$3 rg=$4 want err out owners o p
  case $kind in
    address) want=microsoft.network/publicipaddresses ;;
    private-link-service) want=microsoft.network/privatelinkservices ;;
    disk) want=microsoft.compute/disks ;;
    snapshot) want=microsoft.compute/snapshots ;;
  esac
  guard_gt_in_group "$id" "$sub" "$rg" || return 1
  err=$(mktemp)
  # reading the resource again just before the delete, a resource that isnt there is gone, any other failure is refused
  if ! out=$(az resource show --subscription "$sub" --ids "$id" -o json 2>"$err"); then
    if guard_gt_gone "$err"; then
      rm -f "$err"
      guard_gt_log GONE "$kind $id"
      say "already gone: $id"
      return 0
    fi
    rm -f "$err"
    guard_gt_refuse "could not read $id"
    return 1
  fi
  rm -f "$err"
  if [[ $(lower "$(jq -r '.type // ""' <<<"$out")") != "$want" ]]; then
    guard_gt_refuse "$id is a $(jq -r '.type // "resource of no type"' <<<"$out"), not the $kind the sweep picked"
    return 1
  fi
  # every Service the tags name, namespace/name comma separated, and every claim's namespace must be of this run
  owners=$(jq -r '(.tags // {}) as $t
      | (($t["k8s-azure-service"] // ""), ($t["k8s-azure-owner-service"] // "") | split(",")[] | gsub("^\\s+|\\s+$"; "") | select(. != "") | "svc " + .),
        (($t["kubernetes.io-created-for-pvc-namespace"] // ""), ($t["kubernetes.io-created-for-volumesnapshot-namespace"] // "") | select(. != "") | "ns " + .)' <<<"$out")
  if [[ -z $owners ]]; then
    guard_gt_refuse "$id carries no k8s-azure-service, k8s-azure-owner-service or claim namespace tag, so it cant be shown to be run $gt_run's"
    return 1
  fi
  p="sd-gt-$gt_run-"
  while read -r o; do
    case $o in
      "svc "*/*) o=${o#svc } ;;
      "ns "*) o=${o#ns }/ ;;
      *) guard_gt_refuse "$id names ${o#* }, which isnt namespace/name"; return 1 ;;
    esac
    if [[ ${o%%/*} != "$p"?* ]]; then
      guard_gt_refuse "$id is also tagged for ${o%/}, outside run $gt_run's namespaces $p..."
      return 1
    fi
  done <<<"$owners"
  # a Private Link service someone connected to is the owner's to remove, a delete would cut that endpoint off
  if [[ $kind == private-link-service ]] && [[ $(jq '(.properties.privateEndpointConnections // []) | length' <<<"$out") != 0 ]]; then
    guard_gt_refuse "the Private Link service $id has a private endpoint connection, the owner removes it"
    return 1
  fi
  say "deleting $kind $id"
  az resource delete --subscription "$sub" --ids "$id" --output none || { guard_gt_refuse "deleting $id failed"; return 1; }
  guard_gt_log DELETED "$kind $id"
}

# guard_gt_lb_part takes a kind, lb-rule, lb-probe or lb-frontend, the id the sweep gives it, <load balancer id>|<rule, probe or frontend-ip>|<name>,
# the subscription id and the node resource group, and deletes that one part, never the load balancer
guard_gt_lb_part() {
  local kind=$1 target=$2 sub=$3 rg=$4 lb part name want lbname uid live mine="" svc out pls fe
  lb=${target%%|*} part=${target#*|} name=${target##*|}
  part=${part%|*}
  case $kind in
    lb-rule) want=rule ;;
    lb-probe) want=probe ;;
    lb-frontend) want=frontend-ip ;;
  esac
  if [[ $target != "$lb|$part|$name" || $part != "$want" || -z $name || $name == *[!A-Za-z0-9_.-]* ]]; then
    guard_gt_refuse "$target isnt a load balancer $want the sweep picks"
    return 1
  fi
  guard_gt_in_group "$lb" "$sub" "$rg" || return 1
  lbname=${lb##*/}
  if [[ $(lower "$lb") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/loadBalancers/$lbname")" || -z $lbname ]]; then
    guard_gt_refuse "$lb isnt a load balancer of $rg"
    return 1
  fi
  # the part must be named for a Service this run recorded
  for uid in $(guard_gt_record uid); do
    [[ $uid =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || continue
    guard_gt_owns "$name" "$(guard_gt_lbname "$uid")" && mine=$uid
  done
  if [[ -z $mine ]]; then
    guard_gt_refuse "$want $name of $lbname isnt named a<uid31> for a Service run $gt_run recorded"
    return 1
  fi
  # a live Service named the same still uses the part, whatever namespace its in
  svc=$(guard_gt_services) || return 1
  for live in $(jq -r '.items[].metadata.uid // empty' <<<"$svc"); do
    if guard_gt_owns "$name" "$(guard_gt_lbname "$live")"; then
      guard_gt_refuse "$want $name of $lbname belongs to the live Service $(jq -r --arg u "$live" '.items[] | select(.metadata.uid == $u) | .metadata.namespace + "/" + .metadata.name' <<<"$svc")"
      return 1
    fi
  done
  # a frontend a Private Link service still uses is the owner's to free, the service would lose its load balancer
  if [[ $kind == lb-frontend ]]; then
    pls=$(az network private-link-service list --subscription "$sub" -g "$rg" -o json 2>/dev/null) || {
      guard_gt_refuse "could not list the Private Link services of $rg to check none uses $name"
      return 1
    }
    fe=$(lower "$lb/frontendIPConfigurations/$name")
    if jq -e --arg fe "$fe" 'any(.[]; any((.loadBalancerFrontendIpConfigurations // [])[]; (.id // "" | ascii_downcase) == $fe))' <<<"$pls" >/dev/null; then
      guard_gt_refuse "the frontend $name of $lbname is still used by a Private Link service, the owner removes that first"
      return 1
    fi
  fi
  # reading the load balancer again with its etag, taking only the part out, and writing it back with If-Match, see guard_lb_part_strip
  out=$(guard_lb_part_strip guard_gt_refuse "$sub" "$rg" "$lbname" "$want" "$name") || return 1
  if [[ $out == gone ]]; then
    guard_gt_log GONE "$kind $target"
    say "already gone: $target"
    return 0
  fi
  guard_gt_log DELETED "$kind $target"
}

# guard_gt_nsg_rule takes the id the sweep gives a security rule, <security group id>|rule|<name>, the subscription id and the node resource group,
# and takes this run's addresses out of the rule's destinations, deleting the rule only when no other destination is left, with guard_nsg_strip,
# which the fixture sweep's guard uses too, a rule on the start inventory loses only the run's addresses it didnt hold then and is never deleted
guard_gt_nsg_rule() {
  local target=$1 sub=$2 rg=$3 nsg name nsgname out
  nsg=${target%%|*} name=${target##*|}
  if [[ $target != "$nsg|rule|$name" || $name != k8s-azure-lb_* || $name == *[!A-Za-z0-9_.-]* ]]; then
    guard_gt_refuse "$target isnt a k8s-azure-lb_ security rule"
    return 1
  fi
  guard_gt_in_group "$nsg" "$sub" "$rg" || return 1
  nsgname=${nsg##*/}
  if [[ $(lower "$nsg") != "$(lower "/subscriptions/$sub/resourceGroups/$rg/providers/Microsoft.Network/networkSecurityGroups/$nsgname")" || -z $nsgname ]]; then
    guard_gt_refuse "$nsg isnt a network security group of $rg"
    return 1
  fi
  # a rule there when the run started loses only the run's addresses it didnt hold then, and is never deleted, see guard_nsg_strip
  local start=$gt_work/azure-start.jsonl key found before="" start_ips=""
  [[ -f $start ]] || { guard_gt_refuse "run $gt_run has no start inventory of the node resource group, $start, so nothing in it can be told new"; return 1; }
  key=$(guard_gt_key nsg-rule "$target") || return 1
  found=$(azure_inventory_has "$start" "$key") || { guard_gt_refuse "couldnt read the start inventory $start"; return 1; }
  if [[ $found == true ]]; then
    before=before
    start_ips=$(azure_start_destinations "$start" "$key" || true)
  fi
  out=$(guard_nsg_strip guard_gt_refuse guard_gt_services "$sub" "$rg" "$nsgname" "$name" "$(guard_gt_record ip)" "$start_ips" "$before") || return 1
  case $out in
    gone) guard_gt_log GONE "nsg-rule $target"; say "already gone: $target" ;;
    clean) guard_gt_log GONE "nsg-rule $target, none of run $gt_run's addresses is left in it"; say "already clean: $target" ;;
    deleted*) guard_gt_log DELETED "nsg-rule $target" ;;
    updated*) out=${out#updated }; guard_gt_log UPDATED "nsg-rule $target, removed ${out%%|*}, kept ${out#*|}" ;;
  esac
}

# guard_gt_key takes a kind and an id as gt sweep-select prints them, and prints the item's key in the start inventory, see azure_inventory
guard_gt_key() {
  local kind=$1 target=$2
  case $kind in
    address | private-link-service | disk | snapshot) echo "resource|$target" ;;
    # <load balancer id>|<rule, probe or frontend-ip>|<name>
    lb-rule | lb-probe | lb-frontend) echo "$(cut -d'|' -f2 <<<"$target")|${target%%|*}|${target##*|}" ;;
    # <security group id>|rule|<name>
    nsg-rule) echo "nsg-rule|${target%%|*}|${target##*|}" ;;
    *) return 1 ;;
  esac
}

# guard_gt_new takes a kind and an id, and succeeds only when the run's start inventory, $gt_work/azure-start.jsonl, is there and doesnt hold it
guard_gt_new() {
  local key found start=$gt_work/azure-start.jsonl
  key=$(guard_gt_key "$1" "$2") || { guard_gt_refuse "$1 $2 isnt a kind the ground-truth sweep deletes on Azure"; return 1; }
  [[ -f $start ]] || { guard_gt_refuse "run $gt_run has no start inventory of the node resource group, $start, so nothing in it can be told new"; return 1; }
  found=$(azure_inventory_has "$start" "$key") || found=""
  case $found in
    false) return 0 ;;
    true) guard_gt_refuse "$1 $2 was in the node resource group when run $gt_run started, so it stays as it was"; return 1 ;;
    *) guard_gt_refuse "couldnt read the start inventory $start"; return 1 ;;
  esac
}

# guard_gt_delete takes a kind and an id as gt sweep-select prints them, and deletes the target only when the rules above guard_gt_log allow it
guard_gt_delete() {
  local kind=$1 target=$2 fixture sub rg
  # checking the run and the fixture are known, an empty run id would match every run's namespaces
  if [[ ! ${gt_run:-} =~ ^[a-z0-9]{4,12}$ || -z ${gt_work:-} || ! -d ${gt_work:-} || -z ${gt_az_sub:-} || -z ${gt_az_rg:-} || -z ${gt_az_cluster:-} || -z ${gt_az_kubeconfig:-} ]]; then
    guard_gt_refuse "no run id, run folder, fixture or fixture kubeconfig set"
    return 1
  fi
  guard_gt_locked || return 1
  fixture=$(guard_gt_fixture) || return 1
  sub=${fixture% *} rg=${fixture#* }
  # what was in the node resource group when the run started stays as it was, never deleted or changed, see azure_inventory,
  # but for a shared security rule, which loses only the run's addresses it gained, see guard_gt_nsg_rule
  [[ $kind == nsg-rule ]] || guard_gt_new "$kind" "$target" || return 1
  case $kind in
    address | private-link-service | disk | snapshot) guard_gt_resource "$kind" "$target" "$sub" "$rg" ;;
    lb-rule | lb-probe | lb-frontend) guard_gt_lb_part "$kind" "$target" "$sub" "$rg" ;;
    nsg-rule) guard_gt_nsg_rule "$target" "$sub" "$rg" ;;
    *) guard_gt_refuse "$kind $target isnt a kind the ground-truth sweep deletes on Azure"; return 1 ;;
  esac
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
