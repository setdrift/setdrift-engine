#!/usr/bin/env bash
# checks the output of setdrift-annotate against the manifests it was given, for the annotate workflow test
# the first argument is the annotated output, the second the manifests before annotating
# the values it expects come from EXPECT_REPO, EXPECT_PATH, EXPECT_REF_KEY, EXPECT_REF, EXPECT_REVISION and EXPECT_DEPLOYED_BY
# it fails if a resource lacks an annotation, holds a wrong value, carries any other setdrift.io key, or changed in any other way
# TO_JSON turns yaml into one json document per line, yq on the runner
set -euo pipefail

out=$1
in=$2
to_json=${TO_JSON:-yq -o=json -I=0 .}

# converting both to json first, so a conversion that fails stops the check
dir=$(mktemp -d)
$to_json "$out" > "$dir/out.json"
$to_json "$in" > "$dir/in.json"

expected=$(jq -cn \
  --arg repo "$EXPECT_REPO" --arg path "$EXPECT_PATH" --arg refkey "$EXPECT_REF_KEY" --arg ref "$EXPECT_REF" \
  --arg revision "$EXPECT_REVISION" --arg deployedby "$EXPECT_DEPLOYED_BY" \
  '{"setdrift.io/source-repo": $repo, "setdrift.io/source-path": $path, ("setdrift.io/" + $refkey): $ref,
    "setdrift.io/source-revision": $revision, "setdrift.io/deployed-by": $deployedby}')

# every resource carries exactly the expected setdrift.io annotations
jq -s --argjson want "$expected" -e '
  length > 0 and all(.[];
    ((.metadata.annotations // {}) | with_entries(select(.key | startswith("setdrift.io/")))) == $want)
' "$dir/out.json" >/dev/null || {
  echo "the setdrift.io annotations dont match, want $expected" >&2
  jq -c '{kind, name: .metadata.name, annotations: .metadata.annotations}' "$dir/out.json" >&2
  exit 1
}

# with those annotations taken off, the manifests match the input exactly, pod templates included
strip='[.[] | .metadata.annotations |= ((. // {}) | with_entries(select(.key | startswith("setdrift.io/") | not)))
  | if .metadata.annotations == {} then del(.metadata.annotations) else . end]'
if ! diff <(jq -S -s "$strip" "$dir/out.json") <(jq -S -s "$strip" "$dir/in.json"); then
  echo "setdrift-annotate changed more than the setdrift.io annotations" >&2
  exit 1
fi
echo "every resource carries the expected annotations, nothing else changed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
