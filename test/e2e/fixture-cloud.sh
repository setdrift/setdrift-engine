#!/usr/bin/env bash
# holds the cloud sweep of a fixture run, sourced by fixture.sh and testclusters.sh, and tested by fixture-test.sh
# a fixture cluster stays, so what it made in the cloud for a run, load balancers, addresses, disks and snapshots, has to go before the run ends
# the cluster deletes most of it as the run's Services and claims go, this finds what it left and deletes it, then lists again
# it finds a resource only by what the cloud tagged it with for the run, the run's namespace or Service, or by the uid of a Service of the run
# it never matches a broad name pattern, so nothing the fixture made for itself is touched
# on Azure it also lists the node resource group at the start of the run, deletes only what is new since and tied to the run,
# and the run passes only when the group matches that start list again, see fx_azure_inventory
#
#   fx_cloud_left <record>    prints each cloud resource of the run still there, one per line, nothing when its clean
#   fx_cloud_sweep <record>   deletes them, every Azure delete through guard_delete in azure-guard.sh
#   fx_azure_start <record>   lists the Azure fixture's node resource group before the run makes anything
#   fx_azure_verify <record>  waits for the group to match that list again and fails loudly when it doesnt
#
# the caller runs fx_config and sources fixture-lib.sh first, on Azure it also sources azure-guard.sh and sets account, run, name,
# fixture_name, fixture_rg and fixture_node_rg as the guard asks, on gcp fx_project, fx_zone, on aws fx_region and fx_profile

# fx_aws takes aws arguments and runs them with the fixture's profile, when theres one, and region
fx_aws() {
  if [[ -n ${fx_profile:-} ]]; then aws --profile "$fx_profile" --region "$fx_region" "$@"; else aws --region "$fx_region" "$@"; fi
}

# fx_aws_tagged takes a tag key and a value and prints the ARN of each resource tagged with it, a load balancer, target group, security group, volume or snapshot
fx_aws_tagged() {
  fx_aws resourcegroupstaggingapi get-resources --tag-filters "Key=$1,Values=$2" \
    --resource-type-filters elasticloadbalancing:loadbalancer elasticloadbalancing:targetgroup ec2:security-group ec2:volume ec2:snapshot \
    --query 'ResourceTagMappingList[].ResourceARN' --output text | tr '\t' '\n' | sed '/^$/d; /^None$/d'
}

# fx_aws_exists takes an ARN or a volume id and succeeds when it still exists, a read that fails for another reason than not found counts as there
fx_aws_exists() {
  local id=$1 out rc=0
  case $id in
    arn:*:elasticloadbalancing:*:loadbalancer/app/* | arn:*:elasticloadbalancing:*:loadbalancer/net/*)
      out=$(fx_aws elbv2 describe-load-balancers --load-balancer-arns "$id" --output text 2>&1) || rc=$? ;;
    arn:*:elasticloadbalancing:*:loadbalancer/*)
      out=$(fx_aws elb describe-load-balancers --load-balancer-names "${id##*/}" --output text 2>&1) || rc=$? ;;
    arn:*:elasticloadbalancing:*:targetgroup/*)
      out=$(fx_aws elbv2 describe-target-groups --target-group-arns "$id" --output text 2>&1) || rc=$? ;;
    arn:*:ec2:*:security-group/*)
      out=$(fx_aws ec2 describe-security-groups --group-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    arn:*:ec2:*:volume/* | vol-*)
      out=$(fx_aws ec2 describe-volumes --volume-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    arn:*:ec2:*:snapshot/*)
      out=$(fx_aws ec2 describe-snapshots --snapshot-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    eni-*)
      out=$(fx_aws ec2 describe-network-interfaces --network-interface-ids "$id" --output text 2>&1) || rc=$? ;;
    *) return 0 ;;
  esac
  ((rc == 0)) && return 0
  ! grep -qE 'NotFound|not found|does not exist|InvalidGroup\.NotFound|InvalidVolume\.NotFound|InvalidSnapshot\.NotFound|LoadBalancerNotFound|TargetGroupNotFound|AccessPointNotFound' <<<"$out"
}

# fx_aws_found takes the record file and prints every AWS resource the run caused, read by its tags, whether or not its still there
# the tagging API can lag a delete by minutes, so fx_cloud_left checks each one again by id
fx_aws_found() {
  local rec=$1 svc ns key handle
  for svc in $(fx_recorded "$rec" svc | awk '{print $1}'); do
    # the cloud controller's load balancers and security groups, and the AWS Load Balancer Controller's
    for key in kubernetes.io/service-name service.k8s.aws/stack; do
      fx_aws_tagged "$key" "$svc" || return 1
    done
  done
  for ns in $(fx_recorded "$rec" ns); do
    # the EBS CSI driver's volumes and snapshots, tagged with the namespace of their claim or snapshot
    for key in kubernetes.io/created-for/pvc/namespace kubernetes.io/created-for/volumesnapshot/namespace; do
      fx_aws_tagged "$key" "$ns" || return 1
    done
  done
  # the volumes the run's claims were bound to, by id
  fx_recorded "$rec" pv | while read -r _ _ handle; do
    [[ $handle == vol-* ]] && echo "$handle"
  done
  return 0
}

# fx_aws_enis takes ARNs of load balancers and security groups and prints the network interfaces still on them, which go with the load balancer
fx_aws_enis() {
  local id lb
  for id in "$@"; do
    case $id in
      arn:*:loadbalancer/app/* | arn:*:loadbalancer/net/*)
        lb=${id#*:loadbalancer/}
        fx_aws ec2 describe-network-interfaces --filters "Name=description,Values=ELB $lb" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text ;;
      arn:*:loadbalancer/*)
        fx_aws ec2 describe-network-interfaces --filters "Name=description,Values=ELB ${id##*/}" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text ;;
      arn:*:security-group/*)
        fx_aws ec2 describe-network-interfaces --filters "Name=group-id,Values=${id##*/}" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text ;;
    esac
  done | tr '\t' '\n' | sed '/^$/d; /^None$/d'
}

# fx_aws_delete takes an ARN or volume id of the run and deletes it, network interfaces are left to their load balancer
fx_aws_delete() {
  local id=$1
  say "deleting $id"
  case $id in
    arn:*:loadbalancer/app/* | arn:*:loadbalancer/net/*) fx_aws elbv2 delete-load-balancer --load-balancer-arn "$id" ;;
    arn:*:elasticloadbalancing:*:loadbalancer/*) fx_aws elb delete-load-balancer --load-balancer-name "${id##*/}" ;;
    arn:*:targetgroup/*) fx_aws elbv2 delete-target-group --target-group-arn "$id" ;;
    arn:*:security-group/*) fx_aws ec2 delete-security-group --group-id "${id##*/}" ;;
    arn:*:volume/* | vol-*) fx_aws ec2 delete-volume --volume-id "${id##*/}" ;;
    arn:*:snapshot/*) fx_aws ec2 delete-snapshot --snapshot-id "${id##*/}" ;;
    *) return 0 ;;
  esac
}

# fx_gcp_kinds are the compute resources a GKE Service or claim makes, in the order they can be deleted
fx_gcp_kinds="forwarding-rules target-pools backend-services health-checks firewall-rules addresses disks snapshots"

# fx_gcp_found takes the record file and prints the URI of each compute resource of the run, by the namespace GKE wrote in its description
# or by the uid of a Service of the run in its name, or a disk a claim of the run was bound to
fx_gcp_found() {
  local rec=$1 kind out uids disks
  uids=$(fx_uids "$rec" | cut -c1-31 | sed 's/^/a/')
  disks=$(fx_recorded "$rec" pv | awk '{n = split($3, a, "/"); print a[n]}')
  for kind in $fx_gcp_kinds; do
    out=$(gcloud compute "$kind" list --project "$fx_project" --format=json) || return 1
    jq -r --arg p "$(fx_prefix)" --arg uids "$uids" --arg disks "$disks" --arg kind "$kind" '
      ($uids | split("\n") | map(select(. != ""))) as $u | ($disks | split("\n") | map(select(. != ""))) as $d |
      .[] | . as $r | ((.description // "") | (try fromjson catch {})) as $desc |
      select(
        (($desc | type) == "object" and ([$desc["kubernetes.io/service-name"], $desc["networking.gke.io/service-name"],
          $desc["kubernetes.io/created-for/pvc/namespace"], $desc["kubernetes.io/created-for/volumesnapshot/namespace"]]
          | map(select(. != null) | tostring | startswith($p)) | any))
        or ([$u[] | . as $x | $r.name | contains($x)] | any)
        or ($kind == "disks" and any($d[]; . == $r.name)))
      | .selfLink' <<<"$out"
  done
}

# fx_gcp_delete takes the URI of a compute resource of the run and deletes it
fx_gcp_delete() {
  local uri=$1 kind
  case $uri in
    */forwardingRules/*) kind=forwarding-rules ;;
    */targetPools/*) kind=target-pools ;;
    */backendServices/*) kind=backend-services ;;
    */healthChecks/*) kind=health-checks ;;
    */firewalls/*) kind=firewall-rules ;;
    */addresses/*) kind=addresses ;;
    */disks/*) kind=disks ;;
    */snapshots/*) kind=snapshots ;;
    *) say "not a kind the sweep deletes: $uri"; return 1 ;;
  esac
  say "deleting $kind ${uri##*/}"
  retry gcloud 300 -- gcloud compute "$kind" delete "$uri" --project "$fx_project" --quiet >/dev/null
}

# the Azure fixture's node resource group is a friend's house, what was there when the run came stays as it was, what the run made goes
# fx_azure_inventory lists it at the start of the run, before anything is made, and again at the end, and the run passes only when they match
# every item is one json line, its key, kind|id or kind|id|part, and the fields a change would show in, in props
#   resource      every resource az resource list shows, its type, sku and tags, not managedBy, which a disk changes as its Pod moves node
#   frontend-ip   a frontend of a load balancer, its public IP or private address and subnet
#   rule          a load balancing rule, its frontend, ports, protocol, probe and timeouts
#   probe         a health probe, its port, protocol and path
#   nsg-rule      a rule of a network security group, its priority, direction, access, protocol, ports and prefixes
# ids are compared in lower case, since Azure gives them in either

# fx_azure_inventory prints the inventory of the fixture's node resource group, it fails when any of it cant be read
fx_azure_inventory() {
  local res lbs nsgs
  [[ -n ${fixture_node_rg:-} ]] || { say "the fixture's node resource group isn't known"; return 1; }
  res=$(az resource list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  lbs=$(az network lb list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  nsgs=$(az network nsg list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  jq -cn --argjson res "$res" --argjson lbs "$lbs" --argjson nsgs "$nsgs" '
    def l: if type == "string" then ascii_downcase else . end;
    def ref: if . == null then null else (.id // null | l) end;
    def arr($a; $b): ([$a // empty] + ($b // []) | map(tostring) | sort);
    ($res[] | {key: "resource|\(.id | l)", kind: "resource", id: (.id | l), name: .name,
      props: {type: (.type | l), sku: (.sku // null), tags: (.tags // {})}}),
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

# fx_start_file takes the record file and prints the file the start inventory of its run is kept in, beside it in the run's folder
fx_start_file() { echo "${1%.txt}.azure-start.jsonl"; }

# fx_azure_start takes the record file and writes the start inventory, before the run makes anything
# an item there that looks like what an earlier run left, named for an sd-e2e- namespace, is named and left untouched, the owner decides on it
fx_azure_start() {
  local file inv old
  file=$(fx_start_file "$1")
  inv=$(fx_azure_inventory) || { say "FAILED: couldn't list the fixture's node resource group $fixture_node_rg"; return 1; }
  printf '%s\n' "$inv" >"$file"
  say "$(grep -c . "$file") items in $fixture_node_rg at the start of run ${E2E_FIXTURE_RUN:-}, none of them is deleted or changed, the list is in $file"
  old=$(jq -r 'select(.kind == "resource") | select([.props.tags["k8s-azure-service"] // "", .props.tags["kubernetes.io-created-for-pvc-namespace"] // "",
      .props.tags["kubernetes.io-created-for-volumesnapshot-namespace"] // ""] | map(split(",")[] | select(startswith("sd-e2e-"))) | length > 0) | .id' "$file")
  [[ -z $old ]] || say "WARNING: these look like what an earlier run left, the run leaves them as it found them, delete them by hand if they are: $(tr '\n' ' ' <<<"$old")"
}

# fx_azure_tied takes the record file and reads json lines of the inventory, and prints the ones tied to the run, each with tied set
# tied is a Service or claim namespace of the run in its tags, a load balancer or security rule part named a and the first 31 hex of a uid of
# the run's Services (k8s.io/cloud-provider's DefaultLoadBalancerName, which cloud-provider-azure uses, then -<protocol>-<port>), or a disk
# named for a volume the run recorded
fx_azure_tied() {
  local rec=$1
  jq -c --arg p "$(fx_prefix)" --arg uids "$(fx_uids "$rec")" --arg disks "$(fx_disks "$rec")" '
    ($uids | split("\n") | map(select(. != "") | "a" + .[0:31])) as $u | ($disks | split("\n") | map(select(. != ""))) as $d |
    def runs($t): ($t // "" | split(",") | map(select(. != "") | startswith($p)) | any);
    . + {tied: (
      if .kind == "resource" then
        runs(.props.tags["k8s-azure-service"]) or runs(.props.tags["kubernetes.io-created-for-pvc-namespace"])
        or runs(.props.tags["kubernetes.io-created-for-volumesnapshot-namespace"])
        or ((.props.type == "microsoft.compute/disks" or .props.type == "microsoft.compute/snapshots") and ((.name | ascii_downcase) as $n | [$d[] | . == $n] | any))
      else .name as $n | [$u[] as $x | $n == $x or ($n | startswith($x + "-"))] | any end)}'
}

# fx_azure_diff takes the start inventory file and the inventory now, and prints a line for each difference
#   missing <key>   in the start inventory, gone now
#   changed <key>   in both, its props differ
#   new <key>       not in the start inventory
fx_azure_diff() {
  jq -rn --slurpfile a "$1" --argjson b "$(jq -sc . <<<"$2")" '
    ($a | map({(.key): .props}) | add // {}) as $s | ($b | map({(.key): .props}) | add // {}) as $n |
    ($s | keys[] | select($n[.] == null) | "missing \(.)"),
    ($s | keys[] | select($n[.] != null and $n[.] != $s[.]) | "changed \(.)"),
    ($n | keys[] | select($s[.] == null) | "new \(.)")'
}

# fx_azure_found takes the record file and prints each item new since the start inventory and tied to the run, which the sweep may delete
# a public IP, disk or snapshot as resource <id>, a load balancer part as lb-part <lb id>|<part>|<name>, a security rule as nsg-rule <nsg id>|<name>
# an item new and not tied to the run is never listed here, so never deleted, the end check names it and fails the run
fx_azure_found() {
  local rec=$1 start inv
  start=$(fx_start_file "$rec")
  [[ -f $start ]] || { say "there's no start inventory of run ${E2E_FIXTURE_RUN:-}, $start, so nothing in $fixture_node_rg can be told the run's"; return 1; }
  inv=$(fx_azure_inventory) || return 1
  # the ids in the lines are the inventory's, in lower case, which the guard compares without case
  jq -c --slurpfile s "$start" '($s | map({(.key): true}) | add // {}) as $k | select($k[.key] | not)' <<<"$inv" | fx_azure_tied "$rec" |
    jq -r 'select(.tied) | if .kind == "resource" then "resource \(.id)" elif .kind == "nsg-rule" then "nsg-rule \(.id)|\(.name)" else "lb-part \(.id)|\(.kind)|\(.name)" end'
}

# fx_azure_matches takes the record file and succeeds when the node resource group matches the start inventory, nothing missing, changed or new
fx_azure_matches() { [[ -z $(fx_azure_left "$1") ]]; }

# fx_azure_left takes the record file and prints each difference from the start inventory, a new item tied to the run marked so
# it fails when the group or the start inventory cant be read, so a failed read never passes as clean
fx_azure_left() {
  local rec=$1 start inv d tied
  start=$(fx_start_file "$rec")
  [[ -f $start ]] || { say "there's no start inventory of run ${E2E_FIXTURE_RUN:-}, $start"; return 1; }
  inv=$(fx_azure_inventory) || return 1
  tied=$(jq -c --slurpfile s "$start" '($s | map({(.key): true}) | add // {}) as $k | select($k[.key] | not)' <<<"$inv" | fx_azure_tied "$rec" | jq -r 'select(.tied) | .key')
  d=$(fx_azure_diff "$start" "$inv") || return 1
  while read -r line; do
    [[ -n $line ]] || continue
    case $line in
      new\ *) if grep -qxF "${line#new }" <<<"$tied"; then echo "$line, the run's, left by the sweep"; else echo "$line, not tied to the run, left for the owner"; fi ;;
      *) echo "$line, from before the run" ;;
    esac
  done <<<"$d"
}

# fx_azure_verify takes the record file and waits for the node resource group to match the start inventory, failing loudly when it doesnt
fx_azure_verify() {
  local rec=$1 left
  e2e_wait_until "${FX_AZURE_VERIFY_SECONDS:-300}" "$fixture_node_rg as run ${E2E_FIXTURE_RUN:-} found it" fx_azure_matches "$rec" && return 0
  left=$(fx_azure_left "$rec" 2>&1 || true)
  say "FAILED: $fixture_node_rg doesn't match what run ${E2E_FIXTURE_RUN:-} found at its start, $(fx_start_file "$rec"):"
  printf '%s\n' "$left" | sed 's/^/    /' >&2
  return 1
}

# fx_cloud_left takes the record file and prints each cloud resource of the run still there, nothing when its clean
# it fails when the cloud cant be read, so a failed read never passes as clean
fx_cloud_left() {
  local rec=$1 found id ids=()
  case $fx_cloud in
    aws)
      found=$(fx_aws_found "$rec") || return 1
      for id in $(sort -u <<<"$found"); do
        fx_aws_exists "$id" && { echo "$id"; ids+=("$id"); }
      done
      # the network interfaces of the run's load balancers and security groups, which outlive them by minutes
      [[ ${#ids[@]} -eq 0 ]] || fx_aws_enis "${ids[@]}"
      ;;
    gcp) fx_gcp_found "$rec" ;;
    azure) fx_azure_found "$rec" ;;
  esac
}

# fx_cloud_clean succeeds when no cloud resource of the run is left
fx_cloud_clean() {
  local left
  left=$(fx_cloud_left "$1") || return 1
  [[ -z $left ]]
}

# fx_cloud_sweep takes the record file and deletes each cloud resource of the run still there, load balancers before what they use
fx_cloud_sweep() {
  local rec=$1 left line kind id fails=0
  left=$(fx_cloud_left "$rec") || { say "couldn't list the run's cloud resources"; return 1; }
  [[ -n $left ]] || { say "no cloud resource of run $E2E_FIXTURE_RUN left"; return 0; }
  case $fx_cloud in
    aws)
      # load balancers, then target groups, then security groups once the load balancers' interfaces are gone, then volumes and snapshots
      for kind in 'loadbalancer/' 'targetgroup/' 'security-group/' 'volume/|^vol-' 'snapshot/'; do
        for id in $(grep -E "$kind" <<<"$left" || true); do
          [[ $kind == security-group/ ]] && e2e_wait_until 300 "the network interfaces of $id gone" fx_aws_no_enis "$id"
          fx_aws_delete "$id" >/dev/null || { say "WARNING: deleting $id failed"; fails=$((fails + 1)); }
        done
      done
      ;;
    gcp)
      for kind in forwardingRules targetPools backendServices healthChecks firewalls addresses disks snapshots; do
        for id in $(grep "/$kind/" <<<"$left" || true); do
          fx_gcp_delete "$id" || { say "WARNING: deleting $id failed"; fails=$((fails + 1)); }
        done
      done
      ;;
    azure)
      # the security rules and the load balancer's rules and probes before its frontends, then the addresses the frontends used, then disks
      while read -r line; do
        [[ -n $line ]] || continue
        guard_delete fixture-nsg-rule "${line#nsg-rule }" || fails=$((fails + 1))
      done <<<"$(grep '^nsg-rule ' <<<"$left" || true)"
      for kind in '|rule|' '|probe|' '|frontend-ip|'; do
        while read -r line; do
          [[ -n $line ]] || continue
          guard_delete fixture-lb-part "${line#lb-part }" || fails=$((fails + 1))
        done <<<"$(grep '^lb-part ' <<<"$left" | grep -F "$kind" || true)"
      done
      while read -r line; do
        [[ -n $line ]] || continue
        guard_delete fixture-resource "${line#resource }" || fails=$((fails + 1))
      done <<<"$(grep '^resource ' <<<"$left" || true)"
      ;;
  esac
  ((fails == 0))
}

# fx_aws_no_enis takes a security group ARN and succeeds when no network interface uses it
fx_aws_no_enis() { [[ -z $(fx_aws_enis "$1") ]]; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
