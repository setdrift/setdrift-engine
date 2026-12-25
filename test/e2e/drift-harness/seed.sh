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
    dh_tool prep --dir "$dir" --namespace "$ns" --out "$file" "${stamp[@]+"${stamp[@]}"}" >>"$e2e_keep/objects.json"
    kc create namespace "$ns" --dry-run=client -o yaml | kc apply -f - >/dev/null
    say "applying set $set with ${delivery:-kubectl-apply} into $ns"
    dh_deliver "${delivery:-kubectl-apply}" "$ns" "$file" || say "WARNING: set $set didnt apply whole, its objects that did are still scored"
  done <"$e2e_keep/sets.txt"
}

# dh_kubectl is kubectl on the harness cluster without kc's retries, since a corpus object whose CRD is missing would retry for minutes
dh_kubectl() { kubectl --context "$context" --request-timeout=60s "$@"; }

# dh_deliver takes a delivery tag, a namespace and the set's file, and applies the file the way the tag says
# a set's file is already rendered, so kustomize and kubectl-apply both apply it with kubectl apply
dh_deliver() {
  local delivery=$1 ns=$2 file=$3 chart
  case $delivery in
    helm)
      chart=$work/chart-$ns
      rm -rf "$chart" && mkdir -p "$chart/templates"
      printf 'apiVersion: v2\nname: %s\nversion: 0.1.0\n' "$ns" >"$chart/Chart.yaml"
      # a manifest with template braces would be read as a template, so they are escaped
      sed 's/{{/{{"{{"}}/g' "$file" >"$chart/templates/all.yaml"
      helm --kube-context "$context" upgrade --install "$ns" "$chart" -n "$ns" --timeout 5m >/dev/null
      ;;
    argocd) dh_kubectl apply --server-side --force-conflicts --field-manager=argocd-controller -f "$file" >/dev/null ;;
    flux) dh_kubectl apply --server-side --force-conflicts --field-manager=kustomize-controller -f "$file" >/dev/null ;;
    terraform) dh_kubectl apply --server-side --force-conflicts --field-manager=Terraform -f "$file" >/dev/null ;;
    *) dh_kubectl apply -f "$file" >/dev/null ;;
  esac
}

# dh_seed_plan takes the seed and writes the changes and the answer key of the run from the objects applied
dh_seed_plan() {
  dh_tool plan --seed "$1" --objects "$e2e_keep/objects.json" --before "$e2e_keep/before.pb" --changes "${DH_CHANGES:-25}" \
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
