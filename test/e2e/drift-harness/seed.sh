#!/usr/bin/env bash
# the seed mode of the drift harness, sourced by drift-harness.sh
# it picks sets from the static corpus with test/corpus/pick.sh, applies each the way its delivery tag says,
# then plans changes from the templates of score/main.go per applied object, with the answer key that scores them
# the same seed on the same corpus makes the same picks, changes and key, so a failure is replayed with --seed
# the caller sets context, work, e2e_ctx, e2e_root and e2e_keep, and has sourced e2e-lib.sh and apps.sh
#
# Argo CD and Flux sets are applied as those tools write, with their field manager and tracking label, not through a Git source,
# since the corpus is a local folder, so a seed run tests provenance and drift but never a self-heal
# it needs test/corpus/pick.sh from the corpus tools, and a fetched corpus (test/corpus/fetch.sh), or pick.sh's committed sample
# DH_PICK names another pick.sh, DH_PICK_TAGS adds its --tag filters, like "--tag shape=app-stack"

dh_pick=${DH_PICK:-$e2e_root/test/corpus/pick.sh}

# dh_tool runs the harness's Go tool, the scorer and planner in score/
dh_tool() { (cd "$e2e_root" && go run ./test/e2e/drift-harness/score "$@"); }

# dh_seed_apply takes a seed and a count, picks that many sets and applies each into its own namespace sd-c-<set>
# pick.sh prints a line per set, its name, directory and tags, tab separated
dh_seed_apply() {
  local seed=$1 count=$2 set dir tags delivery ns file stamp
  [[ -x $dh_pick ]] || { say "no $dh_pick, the seed mode needs the corpus tools of test/corpus"; return 1; }
  # shellcheck disable=SC2086 # DH_PICK_TAGS is meant to split into flags
  "$dh_pick" --seed "$seed" --count "$count" ${DH_PICK_TAGS:-} >"$e2e_keep/sets.txt"
  say "seed $seed picked $(cut -f1 "$e2e_keep/sets.txt" | tr '\n' ' ')"
  : >"$e2e_keep/objects.json"
  while IFS=$'\t' read -r set dir tags; do
    [[ -n $set ]] || continue
    delivery=$(tr ',' '\n' <<<"$tags" | sed -n 's/^delivery=//p' | head -1)
    ns=sd-c-$(printf %s "$set" | tr -c 'a-z0-9-' '-' | cut -c1-50 | sed 's/-*$//')
    file=$work/corpus-$ns.yaml
    stamp=()
    case $delivery in
      argocd) stamp=(--argocd "$ns") ;;
      flux) stamp=(--flux "$ns") ;;
    esac
    # what the cluster serves and holds now, after the sets before this one, so prep leaves out what cant apply
    # prep logs each object it leaves out and why, kept in left-out.txt too
    dh_served >"$work/served.txt"
    dh_existing >"$work/exists.txt"
    dh_tool prep --dir "$dir" --namespace "$ns" --out "$file" --crds "$file.crds" \
      --served "$work/served.txt" --exists "$work/exists.txt" "${stamp[@]+"${stamp[@]}"}" >>"$e2e_keep/objects.json" \
      2> >(tee -a "$e2e_keep/left-out.txt" >&2)
    kc create namespace "$ns" --dry-run=client -o yaml | kc apply -f - >/dev/null
    say "applying set $set with ${delivery:-kubectl-apply} into $ns"
    dh_deliver "${delivery:-kubectl-apply}" "$ns" "$file" || say "WARNING: set $set didnt apply whole, its objects that did are still scored"
  done <"$e2e_keep/sets.txt"
}

# dh_served prints every version of every kind the cluster serves, apiVersion and Kind a line, like "apps/v1 Deployment"
# each group version is read on its own, so an aggregated API that doesnt answer leaves out only its own kinds
dh_served() {
  local gv path
  for gv in $(dh_kubectl api-versions 2>/dev/null || true); do
    if [[ $gv == */* ]]; then path=/apis/$gv; else path=/api/$gv; fi
    dh_kubectl get --raw "$path" 2>/dev/null | jq -r --arg gv "$gv" '.resources[] | select(.name | contains("/") | not) | "\($gv) \(.kind)"' 2>/dev/null || true
  done | sort -u
}

# dh_existing prints the cluster-scoped objects of the kinds prep leaves where they are, Kind/name a line
# each type is read on its own, so a type the cluster doesnt serve leaves out only itself
dh_existing() {
  local t
  for t in namespaces clusterroles clusterrolebindings customresourcedefinitions storageclasses priorityclasses persistentvolumes ingressclasses \
    validatingwebhookconfigurations mutatingwebhookconfigurations runtimeclasses validatingadmissionpolicies validatingadmissionpolicybindings; do
    dh_kubectl get "$t" -o jsonpath='{range .items[*]}{.kind}/{.metadata.name}{"\n"}{end}' 2>/dev/null || true
  done
}

# dh_kubectl is kubectl on the harness cluster without kc's retries, since a corpus object whose CRD is missing would retry for minutes
dh_kubectl() { kubectl --context "$context" --request-timeout=60s "$@"; }

# dh_deliver takes a delivery tag, a namespace and the set's file, and applies the file the way the tag says
# a set's file is already rendered, so kustomize and kubectl-apply both apply it with kubectl apply
# the set's CRDs, in file.crds, come first, a helm chart's in its crds folder, so the custom objects that need them map
dh_deliver() {
  local delivery=$1 ns=$2 file=$3 chart rc=0
  # a CRD that fails, or isnt served in time, leaves its own objects to fail in the main apply, and the set's other objects still apply
  if [[ $delivery != helm && -s $file.crds ]]; then
    dh_deliver_crds "$delivery" "$file.crds" || { say "WARNING: the CRDs of $ns didnt all apply or get served, the main apply goes on"; rc=1; }
  fi
  case $delivery in
    helm)
      chart=$work/chart-$ns
      rm -rf "$chart" && mkdir -p "$chart/templates"
      printf 'apiVersion: v2\nname: %s\nversion: 0.1.0\n' "$ns" >"$chart/Chart.yaml"
      if [[ -s $file.crds ]]; then mkdir -p "$chart/crds" && cp "$file.crds" "$chart/crds/crds.yaml"; fi
      # a manifest with template braces would be read as a template, so they are escaped
      sed 's/{{/{{"{{"}}/g' "$file" >"$chart/templates/all.yaml"
      # prep left out Helm tests and hook Jobs and Pods, and took the hook annotations off the rest, so the release has no hooks to wait on
      helm --kube-context "$context" upgrade --install "$ns" "$chart" -n "$ns" --timeout 5m >/dev/null || rc=1
      ;;
    argocd) dh_kubectl apply --server-side --force-conflicts --field-manager=argocd-controller -f "$file" >/dev/null || rc=1 ;;
    flux) dh_kubectl apply --server-side --force-conflicts --field-manager=kustomize-controller -f "$file" >/dev/null || rc=1 ;;
    terraform) dh_kubectl apply --server-side --force-conflicts --field-manager=Terraform -f "$file" >/dev/null || rc=1 ;;
    *) dh_kubectl apply -f "$file" >/dev/null || rc=1 ;;
  esac
  return "$rc"
}

# dh_deliver_crds applies a set's CRDs server-side, with the set's writer, and waits for them to be served
# server-side, since a big CRD is over the size of the last-applied annotation a client-side apply writes
dh_deliver_crds() {
  local delivery=$1 crds=$2 manager=kubectl rc=0
  case $delivery in
    argocd) manager=argocd-controller ;;
    flux) manager=kustomize-controller ;;
    terraform) manager=Terraform ;;
  esac
  dh_kubectl apply --server-side --force-conflicts --field-manager="$manager" -f "$crds" >/dev/null || rc=1
  dh_kubectl wait --for condition=Established --timeout 60s -f "$crds" >/dev/null || rc=1
  return "$rc"
}

# dh_seed_plan takes the seed and writes the changes and the answer key of the run from the objects applied
dh_seed_plan() {
  dh_tool plan --seed "$1" --objects "$e2e_keep/objects.json" --before "$e2e_keep/before.pb" --changes "${DH_CHANGES:-25}" ${DH_MIN_HELD:+--min-held "$DH_MIN_HELD"} \
    --key "$e2e_keep/answer-key.yaml" --script "$e2e_keep/changes.sh"
}

# dh_seed_drift makes the planned changes, a change that fails is logged and the rest still run
dh_seed_drift() {
  # shellcheck disable=SC1091
  set +e
  source "$e2e_keep/changes.sh"
  set -e
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
