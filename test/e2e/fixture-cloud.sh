#!/usr/bin/env bash
# holds the cloud sweep of a fixture run, sourced by fixture.sh and testclusters.sh, and tested by fixture-test.sh
# a fixture cluster stays, so what it made in the cloud for a run, load balancers, addresses, disks and snapshots, has to go before the run ends
# the cluster deletes most of it as the run's Services and claims go, this finds what it left and deletes it, then lists again
# it finds a resource only by what the cloud tagged it with for the run, the run's namespace or Service, or by the uid of a Service of the run
# it never matches a broad name pattern, so nothing the fixture made for itself is touched
# on Azure it also lists the node resource group at the start of the run, deletes only what is new since and tied to the run,
# and the run passes only when the group matches that start list again, see azure_inventory in azure-guard.sh
#
#   fx_cloud_left <record>    prints each cloud resource of the run still there, one per line, nothing when its clean
#   fx_cloud_sweep <record>   deletes them, every Azure delete through guard_delete in azure-guard.sh
#   fx_azure_start <record>   lists the Azure fixture's node resource group before the run makes anything
#   fx_azure_verify <record>  waits for the group to match that list again and fails loudly when it doesnt
#   fx_aws_start <record>     lists the security groups of the AWS fixture's VPC and their rules before the run makes anything
#
# the caller runs fx_config and sources fixture-lib.sh first, on Azure it also sources azure-guard.sh and sets account, run, name,
# fixture_name, fixture_rg and fixture_node_rg as the guard asks, on gcp fx_project, fx_zone, on aws fx_region and fx_profile

# fx_aws takes aws arguments and runs them with the fixture's profile, when theres one, and region
fx_aws() {
  if [[ -n ${fx_profile:-} ]]; then e2e_deadline aws --profile "$fx_profile" --region "$fx_region" "$@"; else e2e_deadline aws --region "$fx_region" "$@"; fi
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
    arn:*:ec2:*:security-group/* | sg-*)
      out=$(fx_aws ec2 describe-security-groups --group-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    arn:*:ec2:*:volume/* | vol-*)
      out=$(fx_aws ec2 describe-volumes --volume-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    arn:*:ec2:*:snapshot/* | snap-*)
      out=$(fx_aws ec2 describe-snapshots --snapshot-ids "${id##*/}" --output text 2>&1) || rc=$? ;;
    eni-*)
      out=$(fx_aws ec2 describe-network-interfaces --network-interface-ids "$id" --output text 2>&1) || rc=$? ;;
    *) return 0 ;;
  esac
  ((rc == 0)) && return 0
  # only the API's own error code says gone, such as InvalidVolume.NotFound or LoadBalancerNotFound
  ! grep -qE 'An error occurred \([A-Za-z.]*NotFound[A-Za-z]*\)' <<<"$out"
}

# fx_aws_found takes the record file and prints every AWS resource the run caused, read by its tags, whether or not its still there
# the tagging API can lag a delete by minutes, so fx_cloud_left checks each one again by id
fx_aws_found() {
  local rec=$1 svc ns key handle p
  # only what sits in the run's own sd-e2e-<run>- namespaces, as on GCP and Azure, never a namespace the run labeled, like an argocd it installed
  p=$(fx_prefix)
  for svc in $(fx_recorded "$rec" svc | awk -v p="$p" 'index($1, p) == 1 {print $1}'); do
    # the cloud controller's load balancers and security groups, and the AWS Load Balancer Controller's
    for key in kubernetes.io/service-name service.k8s.aws/stack; do
      fx_aws_tagged "$key" "$svc" || return 1
    done
  done
  for ns in $(fx_recorded "$rec" ns | awk -v p="$p" 'index($1, p) == 1'); do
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

# fx_aws_start_file takes the record file and prints the file the start list of the fixture VPC's security groups is kept in, beside it
fx_aws_start_file() { echo "${1%.txt}.aws-start.json"; }

# fx_aws_sgs prints, as json, every security group of the fixture cluster's VPC and every rule of each, {groups: [<id>], rules: [{id, group, ref}]}
# with ref the group a rule names as its source or destination, null when it names an address range
# it fails when any of it cant be read, so a failed read never passes as clean
fx_aws_sgs() {
  local vpc groups rules
  vpc=$(fx_aws eks describe-cluster --name "$fx_cluster" --query cluster.resourcesVpcConfig.vpcId --output text) || return 1
  [[ $vpc =~ ^vpc-[0-9a-f]+$ ]] || { say "the VPC of $fx_cluster came back as '$vpc'"; return 1; }
  groups=$(fx_aws ec2 describe-security-groups --filters "Name=vpc-id,Values=$vpc" --query 'SecurityGroups[].GroupId' --output json) || return 1
  [[ $(jq -r 'type' <<<"$groups" 2>/dev/null) == array ]] || { say "the security groups of $vpc didnt read as a list"; return 1; }
  rules=$(fx_aws ec2 describe-security-group-rules --filters "Name=group-id,Values=$(jq -r 'join(",")' <<<"$groups")" \
    --query 'SecurityGroupRules[].{id: SecurityGroupRuleId, group: GroupId, ref: ReferencedGroupInfo.GroupId}' --output json) || return 1
  jq -cn --argjson g "$groups" --argjson r "$rules" '{groups: $g, rules: $r}'
}

# fx_aws_start takes the record file and writes the start list of the fixture VPC's security groups and rules, before the run makes anything
fx_aws_start() {
  local file sgs
  file=$(fx_aws_start_file "$1")
  sgs=$(fx_aws_sgs) || { say "FAILED: couldn't list the security groups of $fx_cluster's VPC"; return 1; }
  printf '%s\n' "$sgs" >"$file"
  say "$(jq '.groups | length' <<<"$sgs") security groups with $(jq '.rules | length' <<<"$sgs") rules in the VPC of $fx_cluster at the start of run ${E2E_FIXTURE_RUN:-}, none of them is deleted or changed, the list is in $file"
}

# fx_aws_sg_found takes the record file and the ARNs of the run's own security groups, and prints what the run added to security groups it shares
# with the fixture, which the sweep never deletes, so the run fails loudly and the owner deletes them
#   sg-rule:<group>|<run group>   a rule of another group that names a group of the run, like the nodes' group the cloud controller opened to it,
#                                 as gt sweep-select's SecurityGroupRefs finds it
#   sg-rule:<group>|<rule id>     a rule of a group that isnt the run's, new since the start, like one the AWS Load Balancer Controller adds
#                                 to the nodes' group for the run's target group from its shared backend group
#   sg-new:<group>                a group new since the start that isnt the run's, like the controller's shared backend group
# it fails without the start list, so what the run added is never missed
fx_aws_sg_found() {
  local rec=$1 start now
  shift
  start=$(fx_aws_start_file "$rec")
  [[ -f $start ]] || { say "there's no start list of the security groups of run ${E2E_FIXTURE_RUN:-}, $start, so what it added to them can't be told"; return 1; }
  now=$(fx_aws_sgs) || return 1
  jq -r --slurpfile s "$start" --arg mine "$(printf '%s\n' "$@" | sed -n 's|^arn:.*:security-group/||p')" '
    ($mine | split("\n") | map(select(. != ""))) as $m | ($s[0].rules | map(.id)) as $old | ($s[0].groups) as $oldg
    | def has_($a; $x): any($a[]; . == $x);
      (.rules[] | select(has_($m; .group) | not)
      | if .ref != null and has_($m; .ref) then "sg-rule:\(.group)|\(.ref)"
        elif has_($old; .id) | not then "sg-rule:\(.group)|\(.id)" else empty end),
      (.groups[] | select((has_($m; .) or has_($oldg; .)) | not) | "sg-new:\(.)")' <<<"$now" | sort -u
}

# fx_aws_enis takes ARNs of load balancers and security groups and prints the network interfaces still on them, which go with the load balancer
fx_aws_enis() {
  local id lb
  for id in "$@"; do
    case $id in
      arn:*:loadbalancer/app/* | arn:*:loadbalancer/net/*)
        lb=${id#*:loadbalancer/}
        fx_aws ec2 describe-network-interfaces --filters "Name=description,Values=ELB $lb" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text || exit 1 ;;
      arn:*:loadbalancer/*)
        fx_aws ec2 describe-network-interfaces --filters "Name=description,Values=ELB ${id##*/}" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text || exit 1 ;;
      arn:*:security-group/*)
        fx_aws ec2 describe-network-interfaces --filters "Name=group-id,Values=${id##*/}" --query 'NetworkInterfaces[].NetworkInterfaceId' --output text || exit 1 ;;
    esac
  done | tr '\t' '\n' | sed '/^$/d; /^None$/d'
}

# fx_aws_delete takes an ARN or volume id of the run and deletes it, network interfaces are left to their load balancer
# each delete is retried on a transient error, and once on a cut by its deadline, since deleting again is safe
fx_aws_delete() {
  local id=$1
  say "deleting $id"
  case $id in
    arn:*:loadbalancer/app/* | arn:*:loadbalancer/net/*) retry aws 300 -- fx_aws elbv2 delete-load-balancer --load-balancer-arn "$id" ;;
    arn:*:elasticloadbalancing:*:loadbalancer/*) retry aws 300 -- fx_aws elb delete-load-balancer --load-balancer-name "${id##*/}" ;;
    arn:*:targetgroup/*) retry aws 300 -- fx_aws elbv2 delete-target-group --target-group-arn "$id" ;;
    arn:*:security-group/* | sg-*) retry aws 300 -- fx_aws ec2 delete-security-group --group-id "${id##*/}" ;;
    arn:*:volume/* | vol-*) retry aws 300 -- fx_aws ec2 delete-volume --volume-id "${id##*/}" ;;
    arn:*:snapshot/* | snap-*) retry aws 300 -- fx_aws ec2 delete-snapshot --snapshot-id "${id##*/}" ;;
    *) say "STOP: $id is a kind the sweep doesn't delete"; return 1 ;;
  esac
}

# fx_gcp_kinds are the compute resources a GKE Service or claim makes, in the order they can be deleted
fx_gcp_kinds="forwarding-rules target-pools backend-services network-endpoint-groups health-checks firewall-rules addresses disks snapshots"

# fx_gcp_found takes the record file and prints the URI of each compute resource of the run, by the namespace GKE wrote in its description,
# a NEG's namespace key, kubernetes/ingress-gce@v1.44.3 pkg/utils/negdescription.go:37-42, or by the uid of a Service of the run in its name,
# or a disk a claim of the run was bound to
fx_gcp_found() {
  local rec=$1 kind out uids disks
  uids=$(fx_uids "$rec" | cut -c1-31 | sed 's/^/a/')
  disks=$(fx_recorded "$rec" pv | awk '{n = split($3, a, "/"); print a[n]}')
  for kind in $fx_gcp_kinds; do
    out=$(e2e_deadline gcloud compute "$kind" list --project "$fx_project" --format=json) || return 1
    jq -r --arg p "$(fx_prefix)" --arg uids "$uids" --arg disks "$disks" --arg kind "$kind" '
      ($uids | split("\n") | map(select(. != ""))) as $u | ($disks | split("\n") | map(select(. != ""))) as $d |
      .[] | . as $r | ((.description // "") | (try fromjson catch {})) as $desc |
      select(
        (($desc | type) == "object" and ([$desc["kubernetes.io/service-name"], $desc["networking.gke.io/service-name"],
          $desc["kubernetes.io/created-for/pvc/namespace"], $desc["kubernetes.io/created-for/volumesnapshot/namespace"]]
          | map(select(. != null) | tostring | startswith($p)) | any))
        or ($kind == "network-endpoint-groups" and ($desc | type) == "object" and ($desc.namespace // "" | tostring | startswith($p)))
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
    */networkEndpointGroups/*) kind=network-endpoint-groups ;;
    */healthChecks/*) kind=health-checks ;;
    */firewalls/*) kind=firewall-rules ;;
    */addresses/*) kind=addresses ;;
    */disks/*) kind=disks ;;
    */snapshots/*) kind=snapshots ;;
    *) say "not a kind the sweep deletes: $uri"; return 1 ;;
  esac
  say "deleting $kind ${uri##*/}"
  retry gcloud 300 -- e2e_deadline gcloud compute "$kind" delete "$uri" --project "$fx_project" --quiet >/dev/null
}

# fx_azure_inventory prints the inventory of the fixture's node resource group, see azure_inventory in azure-guard.sh
# it fails when any of it cant be read
fx_azure_inventory() {
  local res lbs nsgs
  [[ -n ${fixture_node_rg:-} ]] || { say "the fixture's node resource group isn't known"; return 1; }
  res=$(e2e_deadline az resource list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  lbs=$(e2e_deadline az network lb list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  nsgs=$(e2e_deadline az network nsg list --subscription "$account" --resource-group "$fixture_node_rg" -o json) || return 1
  azure_inventory "$res" "$lbs" "$nsgs"
}

# fx_start_file takes the record file and prints the file the start inventory of its run is kept in, beside it in the run's folder
fx_start_file() { echo "${1%.txt}.azure-start.jsonl"; }

# fx_azure_start takes the record file and writes the start inventory, before the run makes anything
# an item there that looks like what an earlier run left would become part of what the run leaves as it found it, so the run refuses
# to start and names how to clean it, see azure_leftovers_check in azure-guard.sh, E2E_FIXTURE_ACCEPT_LEFTOVERS=1 keeps them as found
# it reads the cluster's Services, so the fixture's kubeconfig is in place first
fx_azure_start() {
  local file inv svc
  file=$(fx_start_file "$1")
  inv=$(fx_azure_inventory) || { say "FAILED: couldn't list the fixture's node resource group $fixture_node_rg"; return 1; }
  svc=$(kc get services -A -o json) || { say "FAILED: couldn't list the Services of $e2e_ctx to tell a leftover part from a live one"; return 1; }
  azure_leftovers_check <(printf '%s\n' "$inv") "$svc" || return 1
  printf '%s\n' "$inv" >"$file"
  say "$(grep -c . "$file") items in $fixture_node_rg at the start of run ${E2E_FIXTURE_RUN:-}, none of them is deleted or changed, the list is in $file"
}

# fx_azure_tied takes the record file and reads json lines of the inventory, and prints the ones tied to the run, each with tied set
# tied is a Service or claim namespace of the run in its tags, a load balancer part named a and the first 31 hex of a uid of
# the run's Services (k8s.io/cloud-provider's DefaultLoadBalancerName, which cloud-provider-azure uses, then -<protocol>-<port>),
# a security rule with an address of the run's Services among its destinations, since cloud-provider-azure names it k8s-azure-lb_<hash>
# for its protocol, sources and ports and shares it between Services, securityrule.go:44-71 of v1.37.7, or a disk named for a volume the run recorded
fx_azure_tied() {
  local rec=$1
  jq -c --arg p "$(fx_prefix)" --arg uids "$(fx_uids "$rec")" --arg disks "$(fx_disks "$rec")" --arg ips "$(fx_ips "$rec")" '
    ($uids | split("\n") | map(select(. != "") | "a" + .[0:31])) as $u | ($disks | split("\n") | map(select(. != ""))) as $d |
    ($ips | split("\n") | map(select(. != ""))) as $i |
    def runs($t): ($t // "" | split(",") | map(select(. != "") | startswith($p)) | any);
    . + {tied: (
      if .kind == "resource" then
        runs(.props.tags["k8s-azure-service"]) or runs(.props.tags["kubernetes.io-created-for-pvc-namespace"])
        or runs(.props.tags["kubernetes.io-created-for-volumesnapshot-namespace"])
        or ((.props.type == "microsoft.compute/disks" or .props.type == "microsoft.compute/snapshots") and ((.name | ascii_downcase) as $n | [$d[] | . == $n] | any))
      elif .kind == "nsg-rule" then [(.props.destinations // [])[] as $x | $i | index($x) != null] | any
      else .name as $n | [$u[] as $x | $n == $x or ($n | startswith($x + "-"))] | any end)}'
}

# fx_azure_found takes the record file and prints each item new since the start inventory and tied to the run, which the sweep may delete,
# and each security rule there at the start that holds an address of the run it didnt hold then, which the sweep takes back out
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
  # a shared security rule there at the start that holds an address of the run it didnt hold then, which the guard takes back out
  jq -r --slurpfile s "$start" --arg ips "$(fx_ips "$rec")" '($ips | split("\n") | map(select(. != ""))) as $i
    | ($s | map(select(.kind == "nsg-rule") | {(.key): (.props.destinations // [])}) | add // {}) as $k
    | select(.kind == "nsg-rule" and $k[.key] != null)
    | select([(.props.destinations // [])[] as $x | select(($i | index($x)) != null and ($k[.key] | index($x)) == null)] | length > 0)
    | "nsg-rule \(.id)|\(.name)"' <<<"$inv"
}

# fx_azure_matches takes the record file and succeeds when the node resource group matches the start inventory, nothing missing, changed or new
fx_azure_matches() {
  local left
  left=$(fx_azure_left "$1") || return 1
  [[ -z $left ]]
}

# fx_azure_left takes the record file and prints each difference from the start inventory, a new item tied to the run marked so
# it fails when the group or the start inventory cant be read, so a failed read never passes as clean
fx_azure_left() {
  local rec=$1 start inv d tied
  start=$(fx_start_file "$rec")
  [[ -f $start ]] || { say "there's no start inventory of run ${E2E_FIXTURE_RUN:-}, $start"; return 1; }
  inv=$(fx_azure_inventory) || return 1
  tied=$(jq -c --slurpfile s "$start" '($s | map({(.key): true}) | add // {}) as $k | select($k[.key] | not)' <<<"$inv" | fx_azure_tied "$rec" | jq -r 'select(.tied) | .key')
  d=$(azure_inventory_diff "$start" "$inv") || return 1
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
      [[ ${#ids[@]} -eq 0 ]] || fx_aws_enis "${ids[@]}" || return 1
      # what the run added to the security groups it shares with the fixture, found only, see fx_aws_sg_found
      fx_aws_sg_found "$rec" ${ids[@]+"${ids[@]}"} || return 1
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
  # while a namespace of the run is still going its Services and claims may still own what the cloud made, so nothing is swept yet
  if ! fx_no_namespaces; then
    say "SKIPPED: the cloud sweep, namespaces of run $E2E_FIXTURE_RUN are still terminating, the end check fails the run if anything stays"
    return 1
  fi
  left=$(fx_cloud_left "$rec") || { say "couldn't list the run's cloud resources"; return 1; }
  [[ -n $left ]] || { say "no cloud resource of run $E2E_FIXTURE_RUN left"; return 0; }
  case $fx_cloud in
    aws)
      # load balancers, then target groups, then security groups once the load balancers' interfaces are gone, then volumes and snapshots
      for kind in 'loadbalancer/' 'targetgroup/' 'security-group/|^sg-[0-9a-f]+$' 'volume/|^vol-' 'snapshot/|^snap-'; do
        for id in $(grep -E "$kind" <<<"$left" | grep -vE '^sg-(rule|new):' || true); do
          # a group of the run that a shared group still has a rule for cant go until the owner deletes that rule, so its not tried
          if [[ $kind == security-group/* ]] && grep -q "^sg-rule:[^|]*|${id##*/}\$" <<<"$left"; then
            say "STOP: ${id##*/} waits on a rule of a shared security group, which the owner deletes first"
            fails=$((fails + 1))
            continue
          fi
          [[ $kind == security-group/* ]] && e2e_wait_until 300 "the network interfaces of $id gone" fx_aws_no_enis "$id"
          fx_aws_delete "$id" >/dev/null || { say "WARNING: deleting $id failed"; fails=$((fails + 1)); }
        done
      done
      # what the run added to a shared security group is never deleted, the security group was there before or isnt the run's alone
      for id in $(grep -E '^sg-(rule|new):' <<<"$left" || true); do
        say "STOP: $id, the run added it to what it shares with the fixture, so the owner deletes it"
        fails=$((fails + 1))
      done
      ;;
    gcp)
      for kind in forwardingRules targetPools backendServices networkEndpointGroups healthChecks firewalls addresses disks snapshots; do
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
  # whatever the steps above dont handle, a kind or a form they dont know, is named and fails the run, never passed over in silence
  while read -r line; do
    [[ -n $line ]] || continue
    say "STOP: $line is a kind the sweep doesn't delete, the end check lists it"
    fails=$((fails + 1))
  done <<<"$(grep -vE "$(fx_swept_forms)" <<<"$left" || true)"
  ((fails == 0))
}

# fx_swept_forms prints the pattern of the leftovers the sweep of fx_cloud handles, by deleting them or by naming them for the owner,
# an AWS network interface goes with its load balancer, so it is handled by waiting for it
fx_swept_forms() {
  case $fx_cloud in
    aws) echo 'loadbalancer/|targetgroup/|security-group/|^sg-[0-9a-f]+$|volume/|^vol-|snapshot/|^snap-|^sg-(rule|new):|^eni-' ;;
    gcp) echo '/(forwardingRules|targetPools|backendServices|networkEndpointGroups|healthChecks|firewalls|addresses|disks|snapshots)/' ;;
    azure) echo '^nsg-rule |^lb-part [^|]*[|](rule|probe|frontend-ip)[|]|^resource ' ;;
  esac
}

# fx_aws_no_enis takes a security group ARN and succeeds when no network interface uses it
fx_aws_no_enis() {
  local out
  out=$(fx_aws_enis "$1") || return 1
  [[ -z $out ]]
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
