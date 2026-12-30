#!/usr/bin/env bash
# Removes each exposure safety layer on its own and expects the tests to fail.
# Run from the repository root: test/mutation/exposure.sh
# Each mutation is file @@ old @@ new @@ tests, and old must occur exactly once in file.
# The file is put back after each one, even on interrupt.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

mutations=(
  # the GKE add-on's Ingress decision, internal by default
  'pkg/translate/classes.go@@Options: []string{Internal, External}, Default: Internal, Basis@@Options: []string{Internal, External}, Default: External, Basis@@TestLBProbeMatrix|TestLBProbeLayers'
  # target-access, internal by default, never as-written
  'pkg/translate/access.go@@Options: []string{Internal, AsWritten, DropKeys}, Default: Internal,@@Options: []string{Internal, AsWritten, DropKeys}, Default: AsWritten,@@TestLBProbeMatrix|TestLBProbeLayers'
  # keys held as text are left out by default
  'pkg/translate/exposuregenerated.go@@def = LeaveOut@@def = AcceptPublic@@TestLBProbeMatrix|TestLBProbeLayers'
  # target-defaults never makes an internal one public
  'pkg/translate/modes.go@@if exp == "internal" {@@if false {@@TestLBProbeMatrix|TestLBProbeLayers'
  # keepInternal leaves out what still reads public
  'pkg/translate/exposureoverride.go@@if bad == "" && (got == Internal || got == exposureNone) {@@if true {@@TestLBProbeMatrix|TestLBProbeLayers'
  # target-defaults leaves a target-access internal as decided
  'pkg/translate/translate.go@@!decided && t.mode == ModeTargetDefaults && forced != Internal {@@!decided && t.mode == ModeTargetDefaults {@@TestLBProbeMatrix|TestLBProbeLayers|TestTargetDefaultsKeepsForced'
  'pkg/translate/classes.go@@if t.mode == ModeTargetDefaults && forced != Internal {@@if t.mode == ModeTargetDefaults {@@TestLBProbeMatrix|TestLBProbeLayers|TestTargetDefaultsKeepsForced'
  # a Gateway's controller SetDrift doesn't know may read either map
  'pkg/translate/exposuregenerated.go@@return []map[string]string{stringsOf(infra), stringsOf(own), ownFirst, infraFirst}@@return []map[string]string{ownFirst}@@TestLBProbeMatrix|TestLBProbeLayers'
  # Istio reads its own annotations only where its infrastructure's aren't set
  'pkg/translate/exposuregenerated.go@@case reads == readsInfra, reads == readsIstio && set:@@case reads == readsInfra:@@TestLBProbeMatrix|TestLBProbeLayers'
  # an Ingress of a class the export can't show, marked internal, is asked about
  'pkg/translate/exposureoverride.go@@if by, marked := t.unshownMarked(src.Object, out, facts); marked {@@if by, marked := "", false; marked {@@TestLBProbeMatrix|TestLBProbeLayers'
)

backup=$(mktemp -d)
current=
restore() {
  if [ -n "$current" ]; then
    cp "$backup/file" "$current"
  fi
  rm -rf "$backup"
}
trap restore EXIT

caught=0
survived=0
for m in "${mutations[@]}"; do
  file=${m%%@@*}; rest=${m#*@@}
  old=${rest%%@@*}; rest=${rest#*@@}
  new=${rest%%@@*}; tests=${rest#*@@}
  n=$(grep -cF -- "$old" "$file" || true)
  if [ "$n" != 1 ]; then
    echo "$file: '$old' occurs $n times, want 1" >&2
    exit 2
  fi
  cp "$file" "$backup/file"
  current=$file
  OLD=$old NEW=$new perl -0pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/' "$file"
  if go test ./pkg/translate -count=1 -run "^($tests)\$" >/dev/null 2>&1; then
    echo "SURVIVED $file: $old"
    survived=$((survived + 1))
  else
    echo "caught   $file: $old"
    caught=$((caught + 1))
  fi
  cp "$backup/file" "$file"
  current=
done

echo "caught $caught of $((caught + survived)), survived $survived"
[ "$survived" = 0 ]

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
