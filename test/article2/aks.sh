#!/usr/bin/env bash
# the names this file reads are set by run.sh, which sources it
# shellcheck disable=SC2154
# holds the AKS Standard and AKS Automatic steps of an article 2 run, sourced by run.sh with mode set to standard or auto
# both run on Ubuntu nodes with Azure CNI Overlay and Cilium, Standard tier, and a managed NAT gateway
# everything is made in the resource group setdrift-e2e-testing-rg, in its location, as test/e2e/aks.sh does
# the group stays between runs, only what a run makes in it comes and goes, since the SetDrift platform runs in the same subscription
# each run has an id, and everything it makes carries it in the tag setdrift-e2e-run and in its name, a2-<id>-<mode>
# the cleanup deletes only resources in the group tagged with the id of the run, however the run ends, and never a resource group
# AKS deletes the node resource group MC_... with the cluster, and Azure deletes the managed group MA_... with the metrics workspace
#
# AZURE_SUBSCRIPTION defaults to setdrift-mfs-sub, the only subscription the run accepts, checked by name before anything is created
# log in to it once with its own config folder, so the run never picks up another login:
#   export AZURE_CONFIG_DIR=~/.azure-mfs; az login
# the group setdrift-e2e-testing-rg must exist, tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md (PR 117)

sub=${AZURE_SUBSCRIPTION:-setdrift-mfs-sub}
# the one subscription and the one group the run works in, the run stops if either doesnt match
want_sub=setdrift-mfs-sub
rg=setdrift-e2e-testing-rg
# the location and subscription id are read by cloud_check with --apply, print-only mode shows these placeholders
location="<location of $rg>"
account="<subscription-id>"
size=Standard_D2as_v7
# the id is the date of the run and a random suffix, short because Azure cuts the names of the monitoring resources it names after the cluster at 43 characters
run=$(printf %s "$stamp" | cut -c3-8)$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
name=a2-$run-$mode
# the context keeps one name a mode, so the exports of every run name the cluster alike
context=setdrift-a2-aks-$mode
identity=$name-reader
logs=$name-logs
metrics=$name-metrics
# the tags of everything the run makes, the run id for the cleanup and the reaper, and the age the reaper reads as a backstop
tags=(setdrift-e2e-run="$run" setdrift-e2e=true created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours=3)
# the id of the role assignment feature_identity makes, recorded so the cleanup deletes it
assignment=
# the 3 customer nodes of Automatic are a static NodePool the placeholder names, Standard needs no selector
[[ $mode == auto ]] && export A2_NODE_SELECTOR='"karpenter.sh/nodepool": article2'
export A2_GATEWAY_CLASS=approuting-istio

# rid takes a provider path and prints the id of that resource in the group, so the cleanup knows each id even when the run stopped before making it
rid() { printf '/subscriptions/%s/resourceGroups/%s/providers/%s\n' "$account" "$rg" "$1"; }
cluster_id() { rid "Microsoft.ContainerService/managedClusters/$name"; }

# cloud_check selects the subscription, checks its name is setdrift-mfs-sub and the group exists with its tag, and reads the location of the group
# it runs with --apply before anything is created, and exits on any mismatch, so nothing is made outside the group
cloud_check() {
  az account set --subscription "$sub"
  [[ $(az account show --query name -o tsv) == "$want_sub" ]] ||
    { say "the subscription is not $want_sub, log in with AZURE_CONFIG_DIR=~/.azure-mfs az login"; exit 1; }
  account=$(az account show --query id -o tsv)
  [[ $rg == setdrift-e2e-testing-rg && $(az group show --name "$rg" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
    { say "resource group $rg is missing or not tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md"; exit 1; }
  location=$(az group show --name "$rg" --query location -o tsv)
  # checking the providers the run uses are registered, registering is a change to the whole subscription, so the run only reads and names any missing
  local ns missing=""
  for ns in Microsoft.ContainerService Microsoft.Compute Microsoft.Network Microsoft.Storage Microsoft.ManagedIdentity \
    Microsoft.OperationalInsights Microsoft.Insights Microsoft.Monitor Microsoft.AlertsManagement; do
    [[ $(az provider show --namespace "$ns" --query registrationState -o tsv 2>/dev/null) == Registered ]] || missing="$missing $ns"
  done
  # the namespaces hold no spaces, so splitting them on whitespace is safe
  # shellcheck disable=SC2086
  [[ -z $missing ]] || { say "register these providers once, then run again:$(printf ' az provider register --wait --namespace %s;' $missing)"; exit 1; }
}

# preflight lists the versions AKS offers in the location of the group and checks A2_MINOR is one of them, a read that changes nothing
# whether Automatic takes any offered minor or only its stable N-1 is checked on the dry run, the create fails if it doesnt
preflight() {
  local offered
  note "guard: the subscription is $want_sub and $rg exists tagged setdrift-e2e-rg=true, read from it: location, run $run"
  offered=$(xo versions az aks get-versions --location "$location" --query 'values[].version' -o tsv)
  if [[ $apply == 1 && $offered != *"$A2_MINOR"* ]]; then
    say "AKS doesn't offer $A2_MINOR in $location: $(echo "$offered" | tr '\n' ' ')"
    exit 1
  fi
}

# logs_workspace and metrics_workspace make the Log Analytics and Azure Monitor workspaces of the run in the group, tagged with it
logs_workspace() {
  x az monitor log-analytics workspace create --resource-group "$rg" --workspace-name "$logs" --location "$location" --tags "${tags[@]}" --output none
}
metrics_workspace() {
  x az monitor account create --resource-group "$rg" --name "$metrics" --location "$location" --tags "${tags[@]}" --output none
}

# claim tags with the run the data collection rules, endpoints and Prometheus rule groups Azure monitoring makes in the group for the cluster
# Azure names them after the cluster and leaves them untagged, and they outlive it, so without the tag the cleanup, which deletes only tagged resources, would leave them
# only those 3 types are claimed, and only by a2-<id>, whose random suffix no other run shares, and which survives Azure cutting a name from the end
# a run killed before a claim leaves them untagged, the sweep of a later run doesnt see them, so the owner deletes them by hand
claim() {
  local id types="type == 'Microsoft.Insights/dataCollectionRules' || type == 'Microsoft.Insights/dataCollectionEndpoints' || type == 'Microsoft.AlertsManagement/prometheusRuleGroups'"
  note "claim: tag the monitoring rules, endpoints and rule groups in $rg whose name holds a2-$run with the tags of the run"
  [[ $apply == 1 ]] || return 0
  for id in $(az resource list --resource-group "$rg" --query "[?($types) && contains(name, 'a2-$run') && tags.\"setdrift-e2e-run\" == null].id" -o tsv 2>/dev/null); do
    # the tags API, not az resource tag, since it works on every resource type
    az tag update --resource-id "$id" --operation Merge --tags "${tags[@]}" --output none ||
      say "WARNING: could not tag $id"
  done
}

# create makes the cluster with its create-time settings, tagged with the run, its node resource group left to AKS as MC_<group>_<cluster>_<location>
# setdrift export --cloud finds the group from that node resource group name, so the run keeps it
create() {
  # checking the mode, Standard gets every setting Automatic has by default, Automatic takes its defaults
  if [[ $mode == standard ]]; then
    x az aks create --resource-group "$rg" --name "$name" --location "$location" --tier standard --tags "${tags[@]}" \
      --kubernetes-version "$A2_MINOR" --node-count 3 --node-vm-size "$size" --node-osdisk-size 30 --os-sku Ubuntu \
      --network-plugin azure --network-plugin-mode overlay --network-dataplane cilium --network-policy cilium \
      --outbound-type managedNATGateway --no-ssh-key --output none
  else
    # Automatic turns on Container Insights and managed Prometheus at create, and given no workspace az makes DefaultResourceGroup-<region>
    # with default workspaces shared across the subscription, so the run makes its own in the group first and names them, which changes where data goes, not what is on
    logs_workspace
    metrics_workspace
    x az aks create --resource-group "$rg" --name "$name" --location "$location" --sku automatic --tags "${tags[@]}" \
      --kubernetes-version "$A2_MINOR" --no-ssh-key --output none \
      --workspace-resource-id "$(rid "Microsoft.OperationalInsights/workspaces/$logs")" \
      --azure-monitor-workspace-resource-id "$(rid "Microsoft.Monitor/accounts/$metrics")"
    claim
    # checking Container Insights writes to the workspace of the run, if not az picked another and the run stops so the owner can look
    local ws
    ws=$(xo logs-id az aks show --resource-group "$rg" --name "$name" --query addonProfiles.omsagent.config.logAnalyticsWorkspaceResourceID -o tsv)
    if [[ $apply == 1 && $(lower "$ws") != $(lower "$(rid "Microsoft.OperationalInsights/workspaces/$logs")") ]]; then
      say "AKS automatic sends logs to ${ws:-no workspace}, not $logs of the run"
      exit 1
    fi
  fi  # checking the settings the plan holds both clusters to, Automatic gets them by default, so the run stops if either differs
  local got want="Standard azure overlay cilium managedNATGateway"
  got=$(xo settings az aks show --resource-group "$rg" --name "$name" \
    --query '[sku.tier, networkProfile.networkPlugin, networkProfile.networkPluginMode, networkProfile.networkDataplane, networkProfile.outboundType]' -o tsv)
  if [[ $apply == 1 && $(echo "$got" | tr '\t\n' '  ' | xargs) != "$want" ]]; then
    say "AKS $mode was created with $got, the plan needs $want"
    exit 1
  fi
}

# credentials writes the kubeconfig of the run under the context name
credentials() {
  x az aks get-credentials --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
}

# pin makes the static NodePool of Automatic, 3 Standard_D2as_v7 nodes on Ubuntu, and caps the default pool at 0 CPUs so nothing else lands
pin() {
  [[ $mode == auto ]] || return 0
  kapply "$here/manifests/aks-nodepool.yaml"
  x kubectl --context "$context" patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}'
}

# hold sets the planned maintenance windows of both upgrade kinds to a weekday 3 days from now, outside the run
hold() {
  local day kind
  day=$(date -u -v+3d +%A 2>/dev/null || date -u -d '+3 days' +%A)
  for kind in aksManagedAutoUpgradeSchedule aksManagedNodeOSUpgradeSchedule; do
    x az aks maintenanceconfiguration add --resource-group "$rg" --cluster-name "$name" --name "$kind" \
      --schedule-type Weekly --day-of-week "$day" --interval-weeks 1 --start-time 00:00 --duration 4 --output none
  done
}

# already_on takes a feature and records that it was on at create, so measure 5 attributes it instead of diffing it
already_on() { note "$1 is on at create on AKS $mode, attributed, not diffed"; }

# the 7 features in the order run.sh calls them
feature_netpol() { already_on "network policy (Cilium)"; }
feature_csi() { already_on "Azure Disk CSI driver and its default StorageClass"; }
# feature_logging sends container logs to the Log Analytics workspace of the run, then tags the data collection rule and endpoints the addon made
feature_logging() {
  [[ $mode == auto ]] && { already_on "Container Insights logs"; return 0; }
  logs_workspace
  x az aks enable-addons --resource-group "$rg" --name "$name" --addons monitoring --output none \
    --workspace-resource-id "$(rid "Microsoft.OperationalInsights/workspaces/$logs")"
  claim
}
feature_secrets() {
  x az aks enable-addons --resource-group "$rg" --name "$name" --addons azure-keyvault-secrets-provider --output none
}
# the Job names the group and cluster, never the subscription id, since the Job is in export B
# feature_identity makes a managed identity the ServiceAccount of the run federates to, with Reader on the cluster, then a Job reads the cluster with it
# the role is scoped to the cluster, not the group, so the identity can read nothing else in the subscription, and its id is recorded for the cleanup
feature_identity() {
  local issuer client principal
  [[ $mode == standard ]] && x az aks update --resource-group "$rg" --name "$name" --enable-oidc-issuer --enable-workload-identity --output none
  [[ $mode == auto ]] && already_on "OIDC issuer and workload identity"
  issuer=$(xo issuer az aks show --resource-group "$rg" --name "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  x az identity create --resource-group "$rg" --name "$identity" --location "$location" --tags "${tags[@]}" --output none
  client=$(xo client-id az identity show --resource-group "$rg" --name "$identity" --query clientId -o tsv)
  principal=$(xo principal-id az identity show --resource-group "$rg" --name "$identity" --query principalId -o tsv)
  x az identity federated-credential create --name "$name" --identity-name "$identity" --resource-group "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:a2-identity:reader --audiences api://AzureADTokenExchange --output none
  assignment=$(xo assignment-id az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal \
    --role Reader --scope "$(cluster_id)" --query id -o tsv)
  export A2_SA_ANNOTATIONS="azure.workload.identity/client-id: $client" A2_POD_LABELS=', azure.workload.identity/use: "true"'
  export A2_IDENTITY_IMAGE=mcr.microsoft.com/azure-cli:2.94.1
  export A2_IDENTITY_CHECK="az login --service-principal -u \$AZURE_CLIENT_ID -t \$AZURE_TENANT_ID --federated-token \$(cat \$AZURE_FEDERATED_TOKEN_FILE) --output none && az aks show --resource-group $rg --name $name --query name -o tsv"
  kapply "$here/manifests/identity.yaml"
  x kubectl --context "$context" -n a2-identity wait --for=condition=complete job/reader --timeout=5m
}
feature_gateway() {
  [[ $mode == standard ]] && x az aks update --resource-group "$rg" --name "$name" --enable-gateway-api --enable-app-routing-istio --output none
  [[ $mode == auto ]] && already_on "Gateway API (application routing)"
  kapply "$here/manifests/gateway.yaml"
  x kubectl --context "$context" -n a2-gateway wait --for=condition=Programmed gateway/web --timeout=10m
}
# feature_prometheus sends metrics to the Azure Monitor workspace of the run, then tags the data collection rule, endpoint and rule groups it made
feature_prometheus() {
  [[ $mode == auto ]] && { already_on "Azure Monitor managed Prometheus"; return 0; }
  metrics_workspace
  x az aks update --resource-group "$rg" --name "$name" --enable-azure-monitor-metrics --output none \
    --azure-monitor-workspace-resource-id "$(rid "Microsoft.Monitor/accounts/$metrics")"
  claim
}

# autoscaler_setup prints the autoscaler and node provisioning settings AKS keeps for the cluster, a read
autoscaler_setup() {
  az aks show --resource-group "$rg" --name "$name" \
    --query '{sku: sku, autoScalerProfile: autoScalerProfile, nodeProvisioningProfile: nodeProvisioningProfile, agentPools: agentPoolProfiles[].{name: name, mode: mode, count: count, vmSize: vmSize, osSku: osSku, enableAutoScaling: enableAutoScaling}}' -o json
}

# lower takes a string and prints it in lower case, since Azure compares ids without case
lower() { printf %s "$1" | tr '[:upper:]' '[:lower:]'; }

# owned takes a resource id and prints present when its in the group and tagged with the id of this run, gone when it no longer exists
# anything else, another group, the group itself, another run or no tag, returns 1 with the reason, as guard_owned in test/e2e/azure-guard.sh of PR 117 does
owned() {
  local id=$1 prefix tag err
  prefix=$(lower "/subscriptions/$account/resourceGroups/$rg/providers/")
  if [[ -z $run || $id == *..* || $id == *[[:space:]]* || $(lower "$id") != "$prefix"?* ]]; then
    say "REFUSED: $id is not a resource in $rg"
    return 1
  fi
  err=$(mktemp)
  # reading the run tag, a resource that isnt there is gone, any other failure is refused
  if ! tag=$(az resource show --ids "$id" --query 'tags."setdrift-e2e-run"' -o tsv 2>"$err"); then
    if grep -qiE 'notfound|not found|could not be found' "$err"; then rm -f "$err"; echo gone; return 0; fi
    rm -f "$err"
    say "REFUSED: could not read the tags of $id"
    return 1
  fi
  rm -f "$err"
  [[ $tag == "$run" ]] || { say "REFUSED: $id is tagged setdrift-e2e-run=${tag:-<none>}, not $run"; return 1; }
  echo present
}

# drop takes a resource id and deletes it only when owned says its this run's, in print-only mode it prints the delete
drop() {
  local state
  [[ $apply == 1 ]] || { x az resource delete --ids "$1" --output none; return 0; }
  state=$(owned "$1") || return 1
  [[ $state == gone ]] && return 0
  say "deleting $1"
  az resource delete --ids "$1" --output none
}

# drop_assignment takes a role assignment id and deletes it only when its scope is a resource of this run, so one on the group or the subscription is refused
drop_assignment() {
  local lt lscope scope state
  [[ $apply == 1 ]] || { x az role assignment delete --ids "$1" --output none; return 0; }
  # an assignment id is the id of its scope followed by /providers/Microsoft.Authorization/roleAssignments/<name>
  lt=$(lower "$1")
  [[ $lt == */providers/microsoft.authorization/roleassignments/* ]] || { say "REFUSED: $1 is not a role assignment"; return 1; }
  lscope=${lt%/providers/microsoft.authorization/roleassignments/*}
  scope=${1:0:${#lscope}}
  state=$(owned "$scope") || return 1
  [[ $state == gone ]] && { say "REFUSED: the scope of $1 is gone, so it cant be checked as this run's"; return 1; }
  say "deleting role assignment $1"
  az role assignment delete --ids "$1" --output none
}

# gone_or_wait takes a resource group Azure made for a resource of the run and waits up to 10 minutes for Azure to delete it, the run never deletes a group itself
gone_or_wait() {
  local _
  for _ in $(seq 60); do
    [[ $(az group exists --name "$1") == false ]] && return 0
    sleep 10
  done
  return 1
}

# cleanup_cloud deletes what the run made in the group and nothing else, each delete checked by owned first
# the order is the role assignments on the cluster, the federated credential and the identity, the cluster, then every other resource tagged with the run
# it ends with a sweep that warns about anything still tagged with the run, anything untagged naming it, and either group Azure made for it
cleanup_cloud() {
  local cluster identity_id node_rg=MC_${rg}_${name}_${location} metrics_rg=MA_${metrics}_${location}_managed ids a id left state kind
  cluster=$(cluster_id)
  identity_id=$(rid "Microsoft.ManagedIdentity/userAssignedIdentities/$identity")
  note "teardown of run $run, only resources in $rg tagged setdrift-e2e-run=$run, $rg itself stays"
  claim
  # finding the role assignments on the cluster, the recorded one and any a stop kept from being recorded, such as the cluster admin role az gives on Automatic
  ids=$assignment
  if [[ $apply == 1 ]]; then
    ids="$ids $(az role assignment list --scope "$cluster" --query '[].id' -o tsv 2>/dev/null || true)"
  fi
  # the ids hold no spaces, so splitting them on whitespace is safe
  # shellcheck disable=SC2086
  for a in $(printf '%s\n' $ids | sort -fu); do
    drop_assignment "$a" || say "WARNING: role assignment $a was not deleted"
  done
  # checking if the identity is this run's, if so its federated credential is deleted before it
  state=present
  [[ $apply == 1 ]] && { state=$(owned "$identity_id") || state=refused; }
  if [[ $state == present ]]; then
    x az identity federated-credential delete --name "$name" --identity-name "$identity" --resource-group "$rg" --yes --output none ||
      say "WARNING: federated credential $name was not deleted"
  fi
  drop "$identity_id" || say "WARNING: identity $identity was not deleted"
  drop "$cluster" || say "WARNING: cluster $name was not deleted"
  note "wait up to 10 minutes for AKS to delete $node_rg"
  [[ $apply == 1 ]] && { gone_or_wait "$node_rg" || say "WARNING: $node_rg is still there 10 minutes after the cluster"; }
  # deleting the rest tagged with the run, rules and rule groups before the endpoints and workspaces they point at
  if [[ $apply == 1 ]]; then
    for kind in prometheusrulegroups datacollectionrules datacollectionendpoints ""; do
      for id in $(az resource list --resource-group "$rg" --query "[?tags.\"setdrift-e2e-run\" == '$run'].id" -o tsv 2>/dev/null); do
        [[ -z $kind || $(lower "$id") == */$kind/* ]] || continue
        drop "$id" || say "WARNING: $id was not deleted"
      done
    done
  else
    note "then every other resource in $rg tagged setdrift-e2e-run=$run, monitoring rules first, among them:"
    drop "$(rid "Microsoft.OperationalInsights/workspaces/$logs")"
    drop "$(rid "Microsoft.Monitor/accounts/$metrics")"
  fi
  note "sweep: warn about any resource in $rg tagged setdrift-e2e-run=$run or naming a2-$run, and about $node_rg or $metrics_rg"
  [[ $apply == 1 ]] || return 0
  gone_or_wait "$metrics_rg" || true
  left=$(az resource list --resource-group "$rg" --query "[?tags.\"setdrift-e2e-run\" == '$run' || contains(name, 'a2-$run')].id" -o tsv 2>/dev/null || true)
  [[ $(az group exists --name "$node_rg") == true ]] && left="$left $node_rg"
  [[ $(az group exists --name "$metrics_rg") == true ]] && left="$left $metrics_rg"
  if [[ -n ${left//[[:space:]]/} ]]; then
    say "WARNING: still left from run $run, delete each by hand once checked, the run deletes nothing untagged and no group:"
    # shellcheck disable=SC2086
    printf '    %s\n' $left >&2
  else
    say "deleted; nothing of run $run is left, and $rg stays"
  fi
  return 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
