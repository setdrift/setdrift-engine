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
# every az call names the subscription, so another shell switching the default of the az login can't move the run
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
# cloud_ready is set once cloud_check passes, the cleanup does nothing in the cloud before that
cloud_ready=0
size=Standard_D2as_v7
# the id is the date of the run and a random suffix, short because Azure cuts the names of the monitoring resources it names after the cluster at 43 characters
run=$(printf %s "$stamp" | cut -c3-8)$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
# checking the id is 6 digits and 6 hex characters, an empty or odd id would match resources of other runs
[[ $run =~ ^[0-9]{6}[0-9a-f]{6}$ ]] || { say "the run id '$run' isn't 6 digits and 6 hex characters, check stamp"; exit 1; }
name=a2-$run-$mode
# the context keeps one name a mode, so the exports of every run name the cluster alike
context=setdrift-a2-aks-$mode
identity=$name-reader
logs=$name-logs
metrics=$name-prom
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

# lower takes a string and prints it in lower case, since Azure compares ids without case
lower() { printf %s "$1" | tr '[:upper:]' '[:lower:]'; }

# notfound takes a file of az errors and checks it holds an ARM not-found code, so a local failure such as a missing extension never reads as gone
notfound() { grep -qE '\b(ResourceNotFound|ResourceGroupNotFound|ParentResourceNotFound)\b' "$1"; }

# in_group takes a resource id and checks its a resource under the providers of the group in the subscription of the run, so the group itself and every other group fail
# a space is allowed, Azure names two Prometheus rule groups "UXRecordingRulesRuleGroup - -<cluster>", a tab or newline is not
in_group() {
  local prefix
  prefix=$(lower "/subscriptions/$account/resourceGroups/$rg/providers/")
  [[ $1 != *..* && $1 != *$'\t'* && $1 != *$'\n'* && $(lower "$1") == "$prefix"?* ]]
}

# cloud_check reads the subscription without selecting it, checks its name is setdrift-mfs-sub and the group exists with its tag, and reads the location of the group
# it runs with --apply before anything is created, and exits on any mismatch, so nothing is made outside the group and the default of the az login is never changed
cloud_check() {
  local got ns missing=""
  got=$(az account show --subscription "$sub" --query '[name, id]' -o tsv 2>/dev/null) ||
    { say "can't read subscription $sub, log in with AZURE_CONFIG_DIR=~/.azure-mfs az login"; exit 1; }
  [[ $(sed -n 1p <<<"$got") == "$want_sub" ]] ||
    { say "the subscription is not $want_sub, log in with AZURE_CONFIG_DIR=~/.azure-mfs az login"; exit 1; }
  account=$(sed -n 2p <<<"$got")
  [[ $account =~ ^[0-9a-fA-F-]{36}$ ]] || { say "the id az gave for $want_sub isn't a subscription id"; exit 1; }
  [[ $rg == setdrift-e2e-testing-rg && $(az group show --subscription "$account" --name "$rg" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
    { say "resource group $rg is missing or not tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md"; exit 1; }
  location=$(az group show --subscription "$account" --name "$rg" --query location -o tsv)
  [[ $location =~ ^[a-z0-9]+$ ]] || { say "can't read the location of $rg"; exit 1; }
  # checking the providers the run uses are registered, registering is a change to the whole subscription, so the run only reads and names any missing
  # Automatic needs Microsoft.PolicyInsights for its deployment safeguards, Standard doesnt, so the check names it only for Automatic
  for ns in Microsoft.ContainerService Microsoft.Compute Microsoft.Network Microsoft.Storage Microsoft.ManagedIdentity \
    Microsoft.OperationalInsights Microsoft.Insights Microsoft.Monitor Microsoft.AlertsManagement $([[ $mode == auto ]] && echo Microsoft.PolicyInsights); do
    [[ $(az provider show --subscription "$account" --namespace "$ns" --query registrationState -o tsv 2>/dev/null) == Registered ]] || missing="$missing $ns"
  done
  # the namespaces hold no spaces, so splitting them on whitespace is safe
  # shellcheck disable=SC2086
  [[ -z $missing ]] || { say "register these providers once, then run again:$(printf ' az provider register --wait --namespace %s;' $missing)"; exit 1; }
  cloud_ready=1
}

# preflight lists the versions AKS offers in the location of the group and checks A2_MINOR is one of them, a read that changes nothing
# whether Automatic takes any offered minor or only its stable N-1 is checked on the dry run, the create fails if it doesnt
preflight() {
  local offered
  note "guard: the subscription is $want_sub and $rg exists tagged setdrift-e2e-rg=true, read from it: location, run $run"
  offered=$(xo versions az aks get-versions --subscription "$account" --location "$location" --query 'values[].version' -o tsv)
  if [[ $apply == 1 && $offered != *"$A2_MINOR"* ]]; then
    say "AKS doesn't offer $A2_MINOR in $location, it offers $(printf '%s\n' "$offered" | e2e_raw_list "AKS versions")"
    exit 1
  fi
}

# logs_workspace and metrics_workspace make the Log Analytics and Azure Monitor workspaces of the run in the group, tagged with it
logs_workspace() {
  x az monitor log-analytics workspace create --subscription "$account" --resource-group "$rg" --workspace-name "$logs" --location "$location" --tags "${tags[@]}" --output none
}
metrics_workspace() {
  x az monitor account create --subscription "$account" --resource-group "$rg" --name "$metrics" --location "$location" --tags "${tags[@]}" --output none
}

# list takes a JMESPath query and prints the ids of the resources in the group it selects, returning 1 when az fails, so a failed list never reads as an empty one
# what az says on stderr goes to the raw folder's stderr.log, see e2e_raw_log in e2e-lib.sh
list() { az resource list --subscription "$account" --resource-group "$rg" --query "$1" -o tsv 2>>"$(e2e_raw_log)"; }

# claim tags with the run the data collection rules, endpoints and Prometheus rule groups Azure monitoring makes in the group for the cluster
# Azure names them after the cluster and leaves them untagged, and they outlive it, so without the tag the cleanup, which deletes only tagged resources, would leave them
# only those 3 types are claimed, and only by a2-<id>, whose random suffix no other run shares, and which survives Azure cutting a name from the end
# a run killed before a claim leaves them untagged, the sweep of a later run doesnt see them, so the owner deletes them by hand
# it returns 1 when the list or a tag fails
claim() {
  local id ids rc=0 types="type == 'Microsoft.Insights/dataCollectionRules' || type == 'Microsoft.Insights/dataCollectionEndpoints' || type == 'Microsoft.AlertsManagement/prometheusRuleGroups'"
  note "claim: tag the monitoring rules, endpoints and rule groups in $rg whose name holds a2-$run with the tags of the run"
  [[ $apply == 1 ]] || return 0
  ids=$(list "[?($types) && contains(name, 'a2-$run') && tags.\"setdrift-e2e-run\" == null].id") || { say "WARNING: claim couldn't list $rg"; return 1; }
  while IFS= read -r id; do
    [[ -n $id ]] || continue
    in_group "$id" || { say "REFUSED: $id is not a resource in $rg"; rc=1; continue; }
    # the tags API, not az resource tag, since it works on every resource type
    az tag update --resource-id "$id" --operation Merge --tags "${tags[@]}" --output none 2>>"$(e2e_raw_log)" ||
      { say "WARNING: could not tag $id, az's output is in $(e2e_raw_log)"; rc=1; }
  done <<<"$ids"
  return "$rc"
}

# default_groups lists the DefaultResourceGroup-<region> groups az makes for monitoring given no workspace, so the run can tell if a create made one
default_groups() { xo default-groups az group list --subscription "$account" --query "[?starts_with(name, 'DefaultResourceGroup-')].name" -o tsv; }

# create makes the cluster with its create-time settings, tagged with the run, its node resource group left to AKS as MC_<group>_<cluster>_<location>
# setdrift export --cloud finds the group from that node resource group name, so the run keeps it
create() {
  # checking the mode, Standard gets every setting Automatic has by default, Automatic takes its defaults
  if [[ $mode == standard ]]; then
    x az aks create --subscription "$account" --resource-group "$rg" --name "$name" --location "$location" --tier standard --tags "${tags[@]}" \
      --kubernetes-version "$A2_MINOR" --node-count 3 --node-vm-size "$size" --node-osdisk-size 30 --os-sku Ubuntu \
      --network-plugin azure --network-plugin-mode overlay --network-dataplane cilium --network-policy cilium \
      --outbound-type managedNATGateway --no-ssh-key --output none
  else
    # Automatic turns on Container Insights and managed Prometheus at create, and given no workspace az makes DefaultResourceGroup-<region>
    # with default workspaces shared across the subscription, so the run makes its own in the group first and names them, which changes where data goes, not what is on
    local before after ws dcr amw
    logs_workspace
    metrics_workspace
    before=$(default_groups)
    # the system pool is asked for as Microsoft-managed, the plan's setup, since in some regions the default is a billed VMSS of a size AKS picks in MC_
    x az aks create --subscription "$account" --resource-group "$rg" --name "$name" --location "$location" --sku automatic --tags "${tags[@]}" \
      --kubernetes-version "$A2_MINOR" --enable-hosted-system --no-ssh-key --output none \
      --workspace-resource-id "$(rid "Microsoft.OperationalInsights/workspaces/$logs")" \
      --azure-monitor-workspace-resource-id "$(rid "Microsoft.Monitor/accounts/$metrics")"
    claim || true
    # checking no DefaultResourceGroup-<region> appeared, if one did az ignored a workspace, the run stops and the owner deletes it, since the run never deletes a group
    after=$(default_groups)
    if [[ $apply == 1 && $after != "$before" ]]; then
      say "WARNING: the create made a default monitoring group, now $(printf '%s\n' "$after" | e2e_raw_list "DefaultResourceGroup groups"), delete it by hand once checked"
      exit 1
    fi
    # checking Container Insights writes to the logs workspace of the run, and managed Prometheus, through the data collection rule az made for it, to its metrics workspace
    ws=$(xo logs-id az aks show --subscription "$account" --resource-group "$rg" --name "$name" --query addonProfiles.omsagent.config.logAnalyticsWorkspaceResourceID -o tsv)
    if [[ $apply == 1 && $(lower "$ws") != $(lower "$(rid "Microsoft.OperationalInsights/workspaces/$logs")") ]]; then
      say "AKS automatic sends logs to $(printf '%s\n' "${ws:-no workspace}" | e2e_raw_list "logs workspaces"), not $logs of the run"
      exit 1
    fi
    dcr=$(xo prom-rule az resource list --subscription "$account" --resource-group "$rg" --resource-type Microsoft.Insights/dataCollectionRules \
      --query "[?starts_with(name, 'MSProm-') && contains(name, 'a2-$run')].id | [0]" -o tsv)
    amw=$(xo prom-workspace az resource show --ids "$dcr" --query 'properties.destinations.monitoringAccounts[0].accountResourceId' -o tsv)
    if [[ $apply == 1 && $(lower "$amw") != $(lower "$(rid "Microsoft.Monitor/accounts/$metrics")") ]]; then
      say "AKS automatic sends metrics to $(printf '%s\n' "${amw:-no workspace}" | e2e_raw_list "metrics workspaces"), not $metrics of the run"
      exit 1
    fi
  fi
  # checking the settings the plan holds both clusters to, Automatic gets them by default, so the run stops if either differs
  local got want="Standard azure overlay cilium managedNATGateway"
  got=$(xo settings az aks show --subscription "$account" --resource-group "$rg" --name "$name" \
    --query '[sku.tier, networkProfile.networkPlugin, networkProfile.networkPluginMode, networkProfile.networkDataplane, networkProfile.outboundType]' -o tsv)
  if [[ $apply == 1 && $(echo "$got" | tr '\t\n' '  ' | xargs) != "$want" ]]; then
    say "AKS $mode was created with other settings, $(printf '%s\n' "$got" | e2e_raw_list "settings read"), the plan needs $want"
    exit 1
  fi
}

# credentials writes the kubeconfig of the run under the context name
credentials() {
  x az aks get-credentials --subscription "$account" --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
}

# rbac_in_effect succeeds when the login may get, create and patch every kind the run writes, cluster-wide and in the a2 namespaces
# the cluster admin role az gives at create reaches the API unevenly, one kind can be allowed minutes before another
rbac_in_effect() {
  local verb kind
  for verb in get create patch; do
    for kind in namespaces storageclasses nodepools.karpenter.sh aksnodeclasses.karpenter.azure.com validatingwebhookconfigurations.admissionregistration.k8s.io \
      clusterroles.rbac.authorization.k8s.io gatewayclasses.gateway.networking.k8s.io; do
      [[ $(kubectl --context "$context" auth can-i "$verb" "$kind" 2>/dev/null) == yes ]] || return 1
    done
    for kind in deployments.apps services configmaps serviceaccounts pods jobs.batch networkpolicies.networking.k8s.io \
      gateways.gateway.networking.k8s.io httproutes.gateway.networking.k8s.io; do
      [[ $(kubectl --context "$context" auth can-i "$verb" "$kind" -n a2-placeholder 2>/dev/null) == yes ]] || return 1
      [[ $(kubectl --context "$context" auth can-i "$verb" "$kind" -n a2-tests 2>/dev/null) == yes ]] || return 1
    done
  done
}

# pin makes the static NodePool of Automatic, 3 Standard_D2as_v7 nodes on Ubuntu, and caps the default pool at 0 CPUs so nothing else lands
pin() {
  [[ $mode == auto ]] || return 0
  # waiting until Azure RBAC lets the login write every kind the run uses, the cluster admin role az gives at create reaches the API minutes later
  note "wait up to 10 minutes for the cluster admin role to reach the API for every kind the run writes"
  [[ $apply == 1 ]] && e2e_wait_until 600 "the cluster admin role in effect" rbac_in_effect
  kapply "$here/manifests/aks-nodepool.yaml"
  x kubectl --context "$context" patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}'
}

# hold sets the planned maintenance windows of both upgrade kinds to a weekday 3 days from now, outside the run
hold() {
  local day kind
  day=$(date -u -v+3d +%A 2>/dev/null || date -u -d '+3 days' +%A)
  for kind in aksManagedAutoUpgradeSchedule aksManagedNodeOSUpgradeSchedule; do
    x az aks maintenanceconfiguration add --subscription "$account" --resource-group "$rg" --cluster-name "$name" --name "$kind" \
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
  x az aks enable-addons --subscription "$account" --resource-group "$rg" --name "$name" --addons monitoring --output none \
    --workspace-resource-id "$(rid "Microsoft.OperationalInsights/workspaces/$logs")"
  claim || true
}
# feature_secrets turns on the Key Vault secrets provider addon on Standard, Automatic has it on at create
feature_secrets() {
  [[ $mode == auto ]] && { already_on "Key Vault secrets provider"; return 0; }
  x az aks enable-addons --subscription "$account" --resource-group "$rg" --name "$name" --addons azure-keyvault-secrets-provider --output none
}
# assignment_visible takes the identity's principal and succeeds when ARM lists its role assignment on the cluster
assignment_visible() {
  [[ -n $(az role assignment list --subscription "$account" --scope "$(cluster_id)" --assignee-object-id "$1" --query '[0].id' -o tsv 2>/dev/null) ]]
}

# feature_identity makes a managed identity the ServiceAccount of the run federates to, with Reader on the cluster, then a Job reads the cluster with it
# the role is scoped to the cluster, not the group, so the identity can read nothing else in the subscription, and its id is recorded for the cleanup
# the Job names the group and cluster, never the subscription id, since the Job is in export B
feature_identity() {
  local issuer client principal
  [[ $mode == standard ]] && x az aks update --subscription "$account" --resource-group "$rg" --name "$name" --enable-oidc-issuer --enable-workload-identity --output none
  [[ $mode == auto ]] && already_on "OIDC issuer and workload identity"
  issuer=$(xo issuer az aks show --subscription "$account" --resource-group "$rg" --name "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  x az identity create --subscription "$account" --resource-group "$rg" --name "$identity" --location "$location" --tags "${tags[@]}" --output none
  client=$(xo client-id az identity show --subscription "$account" --resource-group "$rg" --name "$identity" --query clientId -o tsv)
  principal=$(xo principal-id az identity show --subscription "$account" --resource-group "$rg" --name "$identity" --query principalId -o tsv)
  x az identity federated-credential create --subscription "$account" --name "$name" --identity-name "$identity" --resource-group "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:a2-identity:reader --audiences api://AzureADTokenExchange --output none
  assignment=$(xo assignment-id az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal \
    --role Reader --scope "$(cluster_id)" --query id -o tsv)
  export A2_SA_ANNOTATIONS="azure.workload.identity/client-id: $client" A2_POD_LABELS=', azure.workload.identity/use: "true"'
  export A2_IDENTITY_IMAGE=mcr.microsoft.com/azure-cli:2.94.1
  # the login is tried for up to 3 minutes, a role assignment just made takes a while to reach ARM, and until then az finds no subscription
  export A2_IDENTITY_CHECK="i=0; until az login --service-principal -u \$AZURE_CLIENT_ID -t \$AZURE_TENANT_ID --federated-token \$(cat \$AZURE_FEDERATED_TOKEN_FILE) --output none; do i=\$((i + 1)); [ \$i -ge 12 ] && exit 1; sleep 15; done; az aks show --resource-group $rg --name $name --query name -o tsv"
  # waiting until ARM shows the role assignment before the Job logs in with it, since reads lag the write (B1)
  note "wait up to 5 minutes for the role assignment to show to ARM reads"
  [[ $apply == 1 ]] && e2e_wait_until 300 "the role assignment visible" assignment_visible "$principal"
  kapply "$here/manifests/identity.yaml"
  kwait 600 a2-identity job/reader Complete
}
feature_gateway() {
  [[ $mode == standard ]] && x az aks update --subscription "$account" --resource-group "$rg" --name "$name" --enable-gateway-api --enable-app-routing-istio --output none
  # checking the mode, Automatic has the application routing Istio implementation on at create but not the managed Gateway API CRDs
  if [[ $mode == auto ]]; then
    already_on "the application routing Istio Gateway implementation"
    x az aks update --subscription "$account" --resource-group "$rg" --name "$name" --enable-gateway-api --output none
  fi
  [[ $apply == 1 ]] && { e2e_wait_until 300 "the Gateway CRD" k get crd gateways.gateway.networking.k8s.io || return 1; }
  kapply "$here/manifests/gateway.yaml"
  kwait 900 a2-gateway gateway/web Programmed
}
# feature_prometheus sends metrics to the Azure Monitor workspace of the run, then tags the data collection rule, endpoint and rule groups it made
feature_prometheus() {
  [[ $mode == auto ]] && { already_on "Azure Monitor managed Prometheus"; return 0; }
  metrics_workspace
  x az aks update --subscription "$account" --resource-group "$rg" --name "$name" --enable-azure-monitor-metrics --output none \
    --azure-monitor-workspace-resource-id "$(rid "Microsoft.Monitor/accounts/$metrics")"
  claim || true
}

# autoscaler_setup prints the autoscaler and node provisioning settings AKS keeps for the cluster, a read
autoscaler_setup() {
  az aks show --subscription "$account" --resource-group "$rg" --name "$name" \
    --query '{sku: sku, autoScalerProfile: autoScalerProfile, nodeProvisioningProfile: nodeProvisioningProfile, agentPools: agentPoolProfiles[].{name: name, mode: mode, count: count, vmSize: vmSize, osSku: osSku, enableAutoScaling: enableAutoScaling}}' -o json
}

# owned takes a resource id and prints present when its in the group and tagged with the id of this run, gone when ARM says it doesnt exist
# anything else, another group, the group itself, another run or no tag, returns 1 with the reason, as guard_owned in test/e2e/azure-guard.sh of PR 117 does
owned() {
  local id=$1 tag err
  in_group "$id" || { say "REFUSED: $id is not a resource in $rg"; return 1; }
  # what az says goes to a raw file of the run, which a refusal names, since it holds the cloud's values
  err=$(e2e_raw az-resource-show) || { say "REFUSED: the raw folder for reading the tags of $id couldnt be made"; return 1; }
  # reading the run tag, a resource ARM doesnt find is gone, any other failure is refused
  if ! tag=$(az resource show --ids "$id" --query 'tags."setdrift-e2e-run"' -o tsv 2>"$err"); then
    if notfound "$err"; then rm -f "$err"; echo gone; return 0; fi
    say "REFUSED: could not read the tags of $id, az's output is in $err"
    return 1
  fi
  rm -f "$err"
  [[ $tag == "$run" ]] || { say "REFUSED: $id is tagged setdrift-e2e-run=${tag:-<none>}, not $run"; return 1; }
  echo present
}

# drop takes a resource id and deletes it only when owned says its this run's, in print-only mode it prints the delete
# a delete ARM refuses while another operation runs, such as a create a stop cut short, is tried again every minute for 10 minutes
drop() {
  local state err i
  [[ $apply == 1 ]] || { x az resource delete --ids "$1" --output none; return 0; }
  state=$(owned "$1") || return 1
  [[ $state == gone ]] && return 0
  say "deleting $1"
  err=$(e2e_raw az-resource-delete) || { say "FAILED: the raw folder for the delete of $1 couldnt be made"; return 1; }
  for i in $(seq 10); do
    az resource delete --ids "$1" --output none 2>"$err" && { rm -f "$err"; return 0; }
    notfound "$err" && { rm -f "$err"; return 0; }
    # checking if ARM refused because another operation runs, if not, or on the last try, the delete failed
    if ! grep -qE 'AnotherOperationInProgress|OperationNotAllowed|Conflict' "$err" || ((i == 10)); then break; fi
    say "ARM is busy with $1, trying again in a minute"
    sleep 60
  done
  say "FAILED: the delete of $1 after $i tries, az's output is in $err"
  return 1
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
  az role assignment delete --ids "$1" --output none 2>>"$(e2e_raw_log)" || { say "role assignment delete exited $?, az's output is in $(e2e_raw_log)"; return 1; }
}

# gone_or_wait takes a resource group Azure made for a resource of the run and waits up to 10 minutes for Azure to delete it, the run never deletes a group itself
# it returns 1 when the group is still there, and 2 at once when az cant say, so a failed read never reads as gone
gone_or_wait() {
  local _ out
  for _ in $(seq 60); do
    out=$(az group exists --subscription "$account" --name "$1" 2>/dev/null) || return 2
    [[ $out == false ]] && return 0
    sleep 10
  done
  return 1
}

# cleanup_cloud deletes what the run made in the group and nothing else, each delete checked by owned first
# the order is the role assignments on the cluster, the federated credential and the identity, the cluster, then every other resource tagged with the run
# it ends with a sweep that warns about anything still tagged with the run, anything untagged naming it, and either group Azure made for it
# it returns 1 when anything is left or any read failed, so run.sh never reports a leak as a clean run
cleanup_cloud() {
  local cluster identity_id node_rg=MC_${rg}_${name}_${location} metrics_rg=MA_${metrics}_${location}_managed
  local out ids a id scope left state kind err query failed=0
  # checking if the guard passed, if not the run made nothing and the subscription isnt known to be the right one, so nothing is read or deleted
  if [[ $apply == 1 && $cloud_ready != 1 ]]; then
    say "the guard didn't pass, the run made nothing in Azure, so the teardown deletes nothing"
    return 0
  fi
  cluster=$(cluster_id)
  identity_id=$(rid "Microsoft.ManagedIdentity/userAssignedIdentities/$identity")
  note "teardown of run $run, only resources in $rg tagged setdrift-e2e-run=$run, $rg itself stays"
  claim || failed=1
  ids=$assignment
  if [[ $apply == 1 ]]; then
    # reading the node resource group AKS gave the cluster, the formula stands in when the cluster is already gone
    out=$(az aks show --subscription "$account" --resource-group "$rg" --name "$name" --query nodeResourceGroup -o tsv 2>/dev/null) && [[ -n $out ]] && node_rg=$out
    # finding the role assignments made right at the cluster, the recorded one and any a stop kept from being recorded, such as the cluster admin role az gives on Automatic
    # az lists only those at the scope, and the scope is checked again here, so one on the group or the subscription never reaches drop_assignment
    err=$(e2e_raw az-role-assignment-list) || err=/dev/null
    if out=$(az role assignment list --subscription "$account" --scope "$cluster" --query '[].[id, scope]' -o tsv 2>"$err"); then
      while IFS=$'\t' read -r id scope; do
        [[ -n $id && $(lower "$scope") == $(lower "$cluster") ]] && ids="$ids $id"
      done <<<"$out"
    elif ! notfound "$err"; then
      say "WARNING: couldn't list the role assignments on $name, az's output is in $err"
      err=""
      failed=1
    fi
    [[ -z $err || $err == /dev/null ]] || rm -f "$err"
  fi
  # the ids hold no spaces, so splitting them on whitespace is safe
  # shellcheck disable=SC2086
  for a in $(printf '%s\n' $ids | sort -fu); do
    drop_assignment "$a" || { say "WARNING: role assignment $a was not deleted"; failed=1; }
  done
  # checking if the identity is this run's, if so its federated credential is deleted before it, deleting the identity would remove it anyway, so a failure only warns
  state=present
  [[ $apply == 1 ]] && { state=$(owned "$identity_id") || state=refused; }
  if [[ $state == present ]]; then
    x az identity federated-credential delete --subscription "$account" --name "$name" --identity-name "$identity" --resource-group "$rg" --yes --output none ||
      say "the federated credential $name was not deleted on its own, it goes with the identity"
  fi
  drop "$identity_id" || { say "WARNING: identity $identity was not deleted"; failed=1; }
  drop "$cluster" || { say "WARNING: cluster $name was not deleted"; failed=1; }
  # claiming again, monitoring resources a create cut short can finish after the first claim
  claim || failed=1
  note "wait up to 10 minutes for AKS to delete $node_rg"
  [[ $apply == 1 ]] && { gone_or_wait "$node_rg" || say "WARNING: $node_rg is still there 10 minutes after the cluster, or az couldn't say"; }
  # deleting the rest tagged with the run, rules and rule groups before the endpoints and workspaces they point at
  if [[ $apply == 1 ]]; then
    # the three monitoring types claim tags are also picked by name, in case a claim missed one, drop still deletes only what owned finds tagged with the run
    for kind in prometheusrulegroups datacollectionrules datacollectionendpoints ""; do
      query="[?tags.\"setdrift-e2e-run\" == '$run'].id"
      [[ -z $kind ]] || query="[?tags.\"setdrift-e2e-run\" == '$run' || contains(name, 'a2-$run')].id"
      ids=$(list "$query") || { say "WARNING: couldn't list $rg"; failed=1; break; }
      while IFS= read -r id; do
        [[ -n $id ]] || continue
        [[ -z $kind || $(lower "$id") == */$kind/* ]] || continue
        drop "$id" || { say "WARNING: $id was not deleted"; failed=1; }
      done <<<"$ids"
    done
  else
    note "then every other resource in $rg tagged setdrift-e2e-run=$run, monitoring rules first, among them:"
    drop "$(rid "Microsoft.OperationalInsights/workspaces/$logs")"
    drop "$(rid "Microsoft.Monitor/accounts/$metrics")"
  fi
  note "sweep: warn about any resource in $rg tagged setdrift-e2e-run=$run or naming a2-$run, and about $node_rg or $metrics_rg"
  [[ $apply == 1 ]] || return 0
  gone_or_wait "$metrics_rg" || true
  left=$(list "[?tags.\"setdrift-e2e-run\" == '$run' || contains(name, 'a2-$run')].id") || { say "WARNING: the sweep couldn't list $rg"; failed=1; }
  for a in "$node_rg" "$metrics_rg"; do
    out=$(az group exists --subscription "$account" --name "$a" 2>/dev/null) || { say "WARNING: the sweep couldn't read $a"; failed=1; continue; }
    [[ $out == false ]] || left="$left"$'\n'"$a"
  done
  if [[ -n ${left//[[:space:]]/} ]]; then
    # one id a line, some names Azure gives hold spaces, kept in a raw file the terminal only names
    say "WARNING: still left from run $run, $(printf '%s\n' "$left" | sed '/^$/d' | e2e_raw_list "resources and groups"), delete each by hand once checked, the run deletes nothing untagged and no group"
    return 1
  fi
  if [[ $failed == 1 ]]; then
    say "WARNING: a read or delete of the teardown failed, check $rg for resources tagged setdrift-e2e-run=$run"
    return 1
  fi
  say "deleted; nothing of run $run is left, and $rg stays"
  return 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
