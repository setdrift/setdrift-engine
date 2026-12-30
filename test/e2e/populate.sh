#!/usr/bin/env bash
# fills the e2e cluster with what the export has to handle
# that is Argo CD, Flux and External Secrets Operator with real apps, a Helm release, and objects written by client-side apply, server-side apply and imperative kubectl
# it adds a CRD with a custom resource, finished and running Jobs, bare Pods, and an object stuck in deletion
# its safe to run again
#
# on a fixture run, E2E_FIXTURE_RUN set by fixture.sh, the cluster stays and runs other things, so populate works only in what is the run's own
# the fixtures' namespaces are sd-e2e-<run>-<name>, every object applied carries the label setdrift.io/e2e-run=<run>, and nothing is applied
# over an object that exists without it (fx_apply in fixture-lib.sh)
# a tool the fixture runs itself, like the Argo CD and External Secrets Operator of the Azure fixture, is left alone, with the fixtures that need it
set -euo pipefail

# reading the context and region, the EKS cluster of cluster.sh by default
here=$(cd "$(dirname "$0")" && pwd)
context=${E2E_CONTEXT:-$("$here/cluster.sh" context)}
region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
# platform picks which fixtures of a cloud apply, eks, aks or gke, cloud-run.sh sets it
platform=${E2E_PLATFORM:-eks}
# sourcing e2e-lib.sh for retry, kc, the gates and diag_dump
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# shellcheck source=fixture-lib.sh
source "$here/fixture-lib.sh"
e2e_ctx=$context
# the folder of the run, given by aks.sh and gke.sh, or one of its own for EKS, where diagnostics go when populate fails
if [[ -n ${E2E_RUN_DIR:-} ]]; then e2e_keep=$E2E_RUN_DIR; else e2e_keep_dir "$platform-populate"; fi
# k takes kubectl arguments and runs them against the context of the cluster, retried on transient API errors
k() { kc "$@"; }
# touch_cluster records use of the EKS cluster for its reaper
# the AKS and GKE runs in aks.sh and gke.sh delete their cluster themselves and set E2E_NO_TOUCH, so it skips them
touch_cluster() { [[ -n ${E2E_NO_TOUCH:-} ]] || "$here/cluster.sh" touch; }
# on_exit writes the diagnostics when populate fails, so a failure is understood from this run
on_exit() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  ((rc == 0)) || diag_dump populate
  e2e_raw_tidy "$rc"
  exit "$rc"
}
trap on_exit EXIT

# tool takes a name, a namespace and its CRDs, and succeeds when the run may install it, always off a fixture run
# on a fixture run a tool the fixture already runs is skipped, and named in skipped.txt of the run's folder
tool() {
  local what=$1
  shift
  [[ -n ${E2E_FIXTURE_RUN:-} ]] || return 0
  fx_free "$@" && return 0
  say "NOTE: the fixture runs its own $what, so this run neither installs it nor applies the fixtures that need it"
  echo "$what" >>"$e2e_keep/skipped.txt"
  return 1
}
# apply_fixture takes a fixture file and the flags of kubectl apply, and applies it as fx_apply does, as before off a fixture run
apply_fixture() { fx_apply "$@" >/dev/null; }
# fixture_stdin takes a manifest on stdin and applies it as apply_fixture does
fixture_stdin() {
  local f rc=0
  f=$(mktemp)
  cat >"$f"
  apply_fixture "$f" || rc=$?
  rm -f "$f"
  return "$rc"
}

# invoking touch_cluster so the reaper counts the run as use, its defined above
touch_cluster
# invoking e2e_fetch_inputs for the manifests and chart below, cached and checked, so nothing installs from the internet now, its defined in e2e-lib.sh
e2e_fetch_inputs
# checking the API holds steady before the heaviest load a fresh API server sees, the CRDs of Argo CD and Flux
gate_api "$context"

# installing the GitOps tools from the checked files, applied server-side and retried, so an API blip means another try
e2e_chaos_point crds
argo=""
flux=""
eso=""
crds=()
tool "Argo CD" argocd applications.argoproj.io applicationsets.argoproj.io appprojects.argoproj.io && argo=1
tool Flux flux-system gitrepositories.source.toolkit.fluxcd.io kustomizations.kustomize.toolkit.fluxcd.io && flux=1
tool "External Secrets Operator" external-secrets externalsecrets.external-secrets.io clustersecretstores.external-secrets.io && eso=1
if [[ -n $argo ]]; then
k create namespace argocd --dry-run=client -o yaml | fixture_stdin
# on kind, Argo CD's public.ecr.aws images keep the copy kind.sh loaded into the nodes, as a pull policy of Always pulls again and public.ecr.aws answers GitHub's runners with 429
argocd=$e2e_inputs/argocd-$e2e_argocd_version.yaml
if [[ $platform == kind ]]; then
  argocd=$(mktemp)
  sed '/image: public\.ecr\.aws\//{n;s/imagePullPolicy: Always/imagePullPolicy: IfNotPresent/;}' "$e2e_inputs/argocd-$e2e_argocd_version.yaml" >"$argocd"
fi
apply_fixture "$argocd" -n argocd --server-side --force-conflicts -- -n argocd
[[ $platform != kind ]] || rm -f "$argocd"
crds+=(applications.argoproj.io)
fi
if [[ -n $flux ]]; then
  apply_fixture "$e2e_inputs/flux-$e2e_flux_version.yaml" --server-side --force-conflicts
  crds+=(gitrepositories.source.toolkit.fluxcd.io kustomizations.kustomize.toolkit.fluxcd.io)
fi
# building setdrift if its missing and installing the setdrift-chart-repo plugin if helm doesnt have it
export PATH="$here/../../bin:$PATH"
[[ -x $here/../../bin/setdrift ]] || make -C "$here/../.." build >/dev/null
# reading the plugin list into a variable first, since grep -q ending a pipe early fails it under pipefail
plugins=$(helm plugin list 2>/dev/null || true)
grep -q '^setdrift-chart-repo' <<<"$plugins" || helm plugin install "$here/../../contrib/helm/setdrift-chart-repo" >/dev/null

# eso_install installs or upgrades External Secrets Operator from the cached chart through the setdrift-chart-repo post-renderer, so the export can name the chart repository
# a release an earlier try left failed or pending is uninstalled first, since helm refuses to upgrade it
# it doesnt wait for the operator, the poll below does, so retry only ever repeats a short call
# sd-chart below isnt installed that way, so RESTORE.md shows the hints of its chart instead
eso_install() {
  local state
  state=$(helm --kube-context "$context" status external-secrets -n external-secrets -o json 2>/dev/null | jq -r '.info.status' || true)
  # checking if an earlier try left the release failed or pending, if so its removed before installing again
  case $state in
    failed | pending-*) helm --kube-context "$context" uninstall external-secrets -n external-secrets --wait --timeout 5m >/dev/null || return 1 ;;
  esac
  helm --kube-context "$context" upgrade --install external-secrets "$e2e_inputs/external-secrets-$e2e_eso_chart_version.tgz" \
    --post-renderer setdrift-chart-repo --post-renderer-args --chart-repo=https://charts.external-secrets.io \
    -n external-secrets --create-namespace --timeout 5m >/dev/null || return 1
  # on a fixture run every object of the release is labeled as the run's, its CRDs and webhooks too, so the cleanup finds them
  [[ -z ${E2E_FIXTURE_RUN:-} ]] || helm --kube-context "$context" get manifest external-secrets -n external-secrets | fx_label_live
}
if [[ -n $eso ]]; then
  # on a fixture run the namespace is made first with the run's label
  [[ -z ${E2E_FIXTURE_RUN:-} ]] || k create namespace external-secrets --dry-run=client -o yaml | fixture_stdin
  retry helm 900 -- eso_install
  e2e_wait_until 600 "External Secrets Operator available" e2e_all_available "$context" external-secrets
  crds+=(clustersecretstores.external-secrets.io)
fi

# crds_established takes CRD names and succeeds when every one is established
crds_established() {
  local crd
  for crd in "$@"; do
    [[ $(kubectl --context "$context" --request-timeout=20s get "crd/$crd" -o jsonpath='{.status.conditions[?(@.type=="Established")].status}') == True ]] || return 1
  done
}
# waiting until the CRDs of the tools are established and every webhook serves, so the fixtures that use them apply
[[ ${#crds[@]} -eq 0 ]] || e2e_wait_until 120 "the CRDs of the GitOps tools and ESO established" crds_established "${crds[@]}"
gate_api "$context"

# applying the fixtures, the StorageClass and the external secrets store only on EKS
e2e_chaos_point fixtures
# on EKS with the provisioner the cluster runs, see e2e_eks_ebs_provisioner, and on a fixture run as a class of the run's own, never a default,
# which the run's claims name, see fx_eks_storage in fixture-lib.sh, so the fixture's default class stays as it was
if [[ $platform == eks ]]; then
  ebs=$(e2e_eks_ebs_provisioner "$context")
  if [[ -n ${E2E_FIXTURE_RUN:-} ]]; then
    fx_eks_storage "$here/fixtures/05-storage-eks.yaml" "$ebs" | fixture_stdin
    FX_STORAGE_CLASS=$(fx_storage_class)
    export FX_STORAGE_CLASS
  else
    sed "s|^provisioner: ebs.csi.eks.amazonaws.com|provisioner: $ebs|" "$here/fixtures/05-storage-eks.yaml" | fixture_stdin
  fi
fi
apply_fixture "$here/fixtures/10-cluster.yaml"
# waiting for the CRDs from 10-cluster.yaml before the objects that use them
e2e_wait_until 60 "the fixture CRDs established" crds_established widgets.example.com buckets.s3.services.k8s.aws
apply_fixture "$here/fixtures/20-apps.yaml"
# on an EKS fixture run, waiting for the run's claims to be bound, so their volumes are made and the cleanup's volume delete and sweep run on them
if [[ $platform == eks && -n ${E2E_FIXTURE_RUN:-} ]]; then
  e2e_wait_until 600 "the claims of run $E2E_FIXTURE_RUN bound" e2e_claims_bound "$context" "$(e2e_ns sd-apps)" scratch data-db-0
fi
# checking if the platform has its own objects, kind has none
# on EKS the NLB's class is the one the cluster serves, see e2e_eks_nlb_class in e2e-lib.sh, so the cloud builds it and a fixture run's sweep has a load balancer to find
if [[ $platform == eks ]]; then
  nlb_class=$(e2e_eks_nlb_class "$context")
  sed "s|loadBalancerClass: eks.amazonaws.com/nlb|loadBalancerClass: $nlb_class|" "$here/fixtures/20-apps-eks.yaml" | fixture_stdin
elif [[ -f $here/fixtures/20-apps-$platform.yaml ]]; then apply_fixture "$here/fixtures/20-apps-$platform.yaml"; fi
apply_fixture "$here/fixtures/25-cloud-resources.yaml"
apply_fixture "$here/fixtures/30-ssa.yaml" --server-side
[[ -z $argo ]] || apply_fixture "$here/fixtures/40-argocd.yaml"
[[ -z $flux ]] || apply_fixture "$here/fixtures/50-flux.yaml"
if [[ $platform == eks && -n $eso ]]; then sed "s/REGION/$region/" "$here/fixtures/60-external-secrets.yaml" | fixture_stdin; fi
# checking if Cilium serves its own policy kind, if so its fixture is applied
if kubectl --context "$context" --request-timeout=20s get crd ciliumnetworkpolicies.cilium.io >/dev/null 2>&1; then
  apply_fixture "$here/fixtures/70-cilium.yaml"
fi

# imperative objects, with no last-applied annotation and one field manager per command
ns=$(e2e_ns sd-imperative)
# made takes an object and the kubectl command that makes it, and runs the command only when the object is missing
# a create the server made before an API blip cut its answer comes back as already exists, which counts as made
made() {
  local obj=$1 out
  shift
  k -n "$ns" get "$obj" >/dev/null 2>&1 && return 0
  # E2E_RETRY_STDERR gives back kubectl's own words for the check, see retry in e2e-lib.sh, they stay in out and the raw file
  out=$(E2E_RETRY_STDERR=1 k -n "$ns" "$@" 2>&1) || grep -q 'already exists' <<<"$out" || {
    # kubectl's words can hold the object's values, so they go to a raw file the terminal only names
    local f
    f=$(e2e_raw made) && printf '%s\n' "$out" >"$f"
    say "couldn't make $obj in $ns, kubectl's output is in ${f:-no file}"
    return 1
  }
}
# restarted takes a namespace and a Deployment and succeeds when it has been through kubectl rollout restart
restarted() {
  [[ -n $(k -n "$1" get deployment "$2" -o jsonpath='{.spec.template.metadata.annotations.kubectl\.kubernetes\.io/restartedAt}') ]]
}
made deployment/hello create deployment hello --image=public.ecr.aws/nginx/nginx:1.27 --replicas=2
made service/hello expose deployment hello --port 80
made configmap/flags create configmap flags --from-literal=beta=true
made secret/api-key create secret generic api-key --from-literal=key=imperative-test-value
made pod/toolbox run toolbox --image=public.ecr.aws/docker/library/busybox:1.36 --restart=Never -- sleep infinity
# each change below is repeatable, so a populate cut short does the rest when run again
k -n $ns scale deployment hello --replicas=3 >/dev/null
k -n $ns set image deployment/hello nginx=public.ecr.aws/nginx/nginx:1.27.3 >/dev/null
k -n $ns label deployment hello tier=frontend --overwrite >/dev/null
k -n $ns annotate deployment hello owner=team-a --overwrite >/dev/null
k -n $ns set env deployment/hello MODE=prod >/dev/null
# checking if hello hasnt been restarted, if so it is, once
restarted $ns hello || k -n $ns rollout restart deployment/hello >/dev/null
# editing a client-side-applied object afterwards
apps=$(e2e_ns sd-apps)
k -n "$apps" scale deployment web --replicas=3 >/dev/null
restarted "$apps" web || k -n "$apps" rollout restart deployment/web >/dev/null

# deleting the stuck ConfigMap without waiting, so it stays in deletion behind its finalizer
k -n "$apps" delete configmap stuck --wait=false --ignore-not-found

# sd_chart installs the sd-chart Helm release from a local chart with no repository, removing a release an earlier try left failed first
sd_chart() {
  local state chart
  local hns
  hns=$(e2e_ns sd-helm)
  state=$(helm --kube-context "$context" status sd-chart -n "$hns" -o json 2>/dev/null | jq -r '.info.status' || true)
  case $state in
    deployed) return 0 ;;
    failed | pending-*) helm --kube-context "$context" uninstall sd-chart -n "$hns" --wait --timeout 5m >/dev/null || return 1 ;;
  esac
  chart=$(mktemp -d)
  helm create "$chart/chart" >/dev/null
  sed -i.bak 's#repository: nginx#repository: public.ecr.aws/nginx/nginx#; s#tag: ""#tag: "1.27"#' "$chart/chart/values.yaml"
  helm --kube-context "$context" upgrade --install sd-chart "$chart/chart" -n "$hns" --create-namespace --timeout 5m >/dev/null || { rm -rf "$chart"; return 1; }
  rm -rf "$chart"
}
retry helm 600 -- sd_chart

# podinfo_ready succeeds when Flux has applied podinfo
podinfo_ready() {
  [[ $(kubectl --context "$context" --request-timeout=20s -n flux-system get kustomization/podinfo -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}') == True ]]
}
# waiting until Flux has applied podinfo, so the export holds what Flux will make on the target
[[ -z $flux ]] || e2e_wait_until 600 "Flux applying podinfo" podinfo_ready

# invoking touch_cluster again, so the end of the run counts as use
touch_cluster
echo "Populated $context"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
