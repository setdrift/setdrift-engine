#!/usr/bin/env bash
# holds the steps of a translation e2e, sourced by aks.sh, gke.sh or translate.sh once the target cluster is up
# they translate the export for the target and follow the RESTORE.md of the translation, the CRDs and controllers of the export first, then the overlay
# then they check the result with verify and prove it with diff through the translation, against the snapshot of the export, so the source cluster can be gone
#
# the caller sets context to the kubeconfig context of the target, E2E_EXPORT to the export to translate, and E2E_TO to eks, aks or gke
# the export is copied first, so it stays as it was
# the caller has also sourced cloud-run.sh for say and check
# E2E_SOURCE_CONTEXT names the context of the source while its still there, for its Helm values, without it a release gets the defaults of its chart
# E2E_ACCEPT_UNENFORCED=1 lets a target that doesnt enforce NetworkPolicies pass, said loudly
# E2E_POLICY_KINDS is a choice like leave-out, written into the decision of every other policy kind
# E2E_LB_CLASS is the load balancer class choice for an EKS target, auto-mode, standard or none
# when its not set, auto-mode is chosen only when the target has Auto Mode's NodeClass API, else the steps stop and ask for it
# E2E_BUILTIN_CLASS is the choice for a StorageClass named like one the target comes with, leave-out, its only option; with none set and one asked, the steps stop and ask for it
# E2E_KEEP_DIR is where the results go

# steps_run takes the settings above, translates the export, restores it on the target, verifies and diffs it
# it returns 1 when a step or check failed, so the run of the caller fails
steps_run() {
  local started out exp root tdir snap
  started=$(date +%s)
  say "building setdrift"
  # invoking make to build setdrift from this checkout, the target is defined in the Makefile
  make -C "$e2e_root" build >/dev/null
  # copying the export into a folder of results for this run, so the original stays as it was
  out=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/translate-to-$E2E_TO-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$out"
  cp -R "$E2E_EXPORT" "$out/export"
  exp=$out/export

  say "translating for $E2E_TO"
  local accept=()
  # checking if unenforced network policies are accepted, if so translate gets the flag for it
  [[ ${E2E_ACCEPT_UNENFORCED:-} == 1 ]] && accept=(--accept-unenforced-network-policies)
  # checking if a mode is given, like source-floor, if so translate gets it
  [[ -n ${E2E_MODE:-} ]] && accept+=(--mode "$E2E_MODE")
  # invoking setdrift translate for the target with --unmatched keep-source
  # checking if it failed, if so its log is printed and the steps stop
  if ! "$setdrift" translate "$exp" --to "$E2E_TO" --unmatched keep-source ${accept[@]+"${accept[@]}"} >"$out/translate.log" 2>&1; then
    local dec
    dec=$(ls "$exp"/clusters/*/translations/t*2"${E2E_TO:0:1}"/translate-decisions.yaml 2>/dev/null || true)
    # checking if it asked about a default StorageClass, if so add-default is chosen, what translate did before it asked, and translate runs again
    # --unmatched doesnt answer it, and the e2e targets are treated as clusters with no default class
    if [[ -n $dec ]] && grep -q "^- feature: default-class" "$dec"; then
      say "choosing add-default for the claims that name no StorageClass"
      awk '/^- feature: default-class/{f=1} f && /^  choose:/{sub(/choose:.*/, "choose: add-default"); f=0} {print}' "$dec" >"$out/decisions.yaml" && cp "$out/decisions.yaml" "$dec"
    fi
    # checking if it asked about the load balancer class, if so E2E_LB_CLASS is chosen and translate runs again
    # without it, the target's own kind of cluster says: Auto Mode's NodeClass API means auto-mode, and anything else stops, since a class the cluster doesn't serve leaves Services Pending
    if [[ -n $dec ]] && grep -q "^- feature: load-balancer-class" "$dec"; then
      local lb=${E2E_LB_CLASS:-}
      if [[ -z $lb ]] && kubectl --context "$context" get crd nodeclasses.eks.amazonaws.com >/dev/null 2>&1; then
        lb=auto-mode
      fi
      if [[ -z $lb ]]; then
        say "FAILED: translate asks for the load balancer class, and the target isn't Auto Mode. Set E2E_LB_CLASS to standard or none for this cluster"
        return 1
      fi
      say "choosing $lb for the load balancer class"
      awk -v c="$lb" '/^- feature: load-balancer-class/{f=1} f && /^  choose:/{sub(/choose:.*/, "choose: " c); f=0} {print}' "$dec" >"$out/decisions.yaml" && cp "$out/decisions.yaml" "$dec"
    fi
    # checking if it asked about a class named like one the target comes with, if so E2E_BUILTIN_CLASS is chosen for each and translate runs again
    # without it the steps stop, nothing is chosen for a class without being told
    if [[ -n $dec ]] && grep -q "^- feature: builtin-class/" "$dec"; then
      if [[ ${E2E_BUILTIN_CLASS:-} != leave-out ]]; then
        say "FAILED: translate asks about $(grep "^- feature: builtin-class/" "$dec" | sed 's/^- feature: //' | paste -sd, -), named like the target's own classes. Set E2E_BUILTIN_CLASS=leave-out to leave them out"
        return 1
      fi
      say "choosing leave-out for the classes named like the target's own"
      awk '/^- feature: builtin-class\//{f=1} f && /^  choose:/{sub(/choose:.*/, "choose: leave-out"); f=0} {print}' "$dec" >"$out/decisions.yaml" && cp "$out/decisions.yaml" "$dec"
    fi
    if [[ -z $dec ]] || ! "$setdrift" translate "$exp" --to "$E2E_TO" --unmatched keep-source ${accept[@]+"${accept[@]}"} >>"$out/translate.log" 2>&1; then
      cat "$out/translate.log" >&2
      say "FAILED: translate"
      return 1
    fi
  fi
  root=$(ls -d "$exp"/clusters/*)
  # finding the translation for this target, its code ends in the first letter of the target, like te2a for AKS
  tdir=$(ls -d "$root"/translations/t*2"${E2E_TO:0:1}")
  say "translation $(basename "$tdir"), its decisions in $tdir/translate-decisions.yaml"
  # checking if a choice was given for the other policy kinds, if so its written into each of their decisions and translate runs again
  if [[ -n ${E2E_POLICY_KINDS:-} ]] && grep -q "feature: network-policy-enforcement/" "$tdir/translate-decisions.yaml"; then
    say "choosing $E2E_POLICY_KINDS for the other policy kinds"
    awk -v c="$E2E_POLICY_KINDS" '/feature: network-policy-enforcement\//{f=1} f && /^  choose:/{sub(/choose:.*/, "choose: " c); f=0} {print}' \
      "$tdir/translate-decisions.yaml" >"$out/decisions.yaml" && cp "$out/decisions.yaml" "$tdir/translate-decisions.yaml"
    # checking if translate fails with the choices written in, if so its log is printed and the steps stop
    if ! "$setdrift" translate "$exp" --to "$E2E_TO" --unmatched keep-source ${accept[@]+"${accept[@]}"} >>"$out/translate.log" 2>&1; then
      cat "$out/translate.log" >&2
      say "FAILED: translate with the policy kinds chosen"
      return 1
    fi
    check "the decisions chose $E2E_POLICY_KINDS" grep -q "choose: $E2E_POLICY_KINDS" "$tdir/translate-decisions.yaml"
  fi

  say "following RESTORE.md: the export's CRDs and controllers"
  # running the steps of the export for these, the RESTORE.md of the translation points to them by name
  # the Helm values of the source cant be read once its gone, so a release whose values cant be read gets the defaults of its chart
  # the local chart of the fixture has no repository, so its generated again as populate.sh made it
  helm create "$out/chart" >/dev/null
  sed -i.bak 's#repository: nginx#repository: public.ecr.aws/nginx/nginx#; s#tag: ""#tag: "1.27"#' "$out/chart/values.yaml"
  # pulling the sh blocks of the CRD and controller sections out of RESTORE.md into a script
  # the script points at the generated chart, and its get values lines lose their comment and may fail
  awk '/^## [0-9]+\. /{f = /\. (CustomResourceDefinitions|Controllers to install first)$/} f' "$root/RESTORE.md" |
    awk '/^```sh$/{c=1;next} /^```$/{c=0} c' |
    sed -E "s#<repo>/chart#$out/chart#; /get values/{s/[[:space:]]+#.*\$//; s/\$/ || true/;}" >"$out/restore-steps.sh"
  # checking if the script fails when run from the export with SRC and DST set, if so the end of its log is printed and the steps stop
  if ! (cd "$root" && SRC=${E2E_SOURCE_CONTEXT:-gone} DST=$context e2e_bash -e "$out/restore-steps.sh") >"$out/restore.log" 2>&1; then
    tail -20 "$out/restore.log" >&2
    say "FAILED: the export's CRDs and controllers"
    return 1
  fi

  say "applying the translation"
  local applied=0
  # trying the apply up to five times, 20 seconds apart, since a webhook that isnt serving yet refuses some objects and the apply is idempotent
  for _ in 1 2 3 4 5; do
    # checking if the apply worked, if so the loop stops
    if kubectl --context "$context" apply --server-side -k "$tdir" >"$out/apply.log" 2>&1; then
      applied=1
      break
    fi
    sleep 20
  done
  check "the translation applies" test "$applied" = 1

  say "verifying"
  check "verify passes on the target" e2e_sd e2e_fresh "$out/verify" "$setdrift" verify --context "$context" -o "$out/verify" "$exp"

  say "diffing through the translation, against the export's snapshot"
  # diffing the target with the snapshot through the translation, printing the in both section and checking it found no real differences
  snap=$(ls "$exp"/snapshots/*.pb | head -1)
  e2e_sd "$setdrift" diff "$snap" "context:$context" --translation-dir "$tdir" >"$out/diff.txt" 2>&1 || true
  sed -n '/in both/,/^$/p' "$out/diff.txt" >&2
  check "diff finds no real differences" grep -q "No real differences" "$out/diff.txt"

  say "results in $out, $(( ($(date +%s) - started) / 60 )) minutes"
  # checking if any check failed, if so the count is printed and the steps fail
  [[ $fails == 0 ]] || { say "$fails checks failed"; return 1; }
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
