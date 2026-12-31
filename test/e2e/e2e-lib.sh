#!/usr/bin/env bash
# holds what every e2e script shares, sourced by aks.sh, gke.sh, populate.sh, cloud-run.sh, cluster.sh, restore.sh and preflight.sh
# it retries a call only on the transient errors of its class and fails at once on anything else, like quota, policy, stockout or auth
# it gates a fresh cluster before any load, keeps one folder per run, dumps diagnostics when a phase fails and tears down in order
# every global it sets starts with e2e_, and its locals never take a name a script uses, like name, context, nodes, started or config
# a local named like a global of the caller hides it from every function the caller passes in, which is how phase once broke aks.sh
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# a script sets e2e_ctx to its kubeconfig context and e2e_keep to its folder (e2e_keep_dir makes one) before the gates and diagnostics
#
# it is a loader, the code is in e2e-lib/, one file per concern, so two changes to different concerns don't touch one file
# the lint of a script here, in a folder under this one, like groundtruth, or in one beside it, like test/article2, finds the parts
# by the paths below, which stand before the first command so they hold for the whole file
# shellcheck source-path=SCRIPTDIR source-path=SCRIPTDIR/.. source-path=SCRIPTDIR/../.. source-path=SCRIPTDIR/../e2e

e2e_lib_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# the parts' folder, found with builtins only, so the library loads on a PATH without dirname, as the tests of a missing tool run it
if [[ ${BASH_SOURCE[0]} == */* ]]; then e2e_lib_parts=${BASH_SOURCE[0]%/*}/e2e-lib; else e2e_lib_parts=e2e-lib; fi

# the parts in order, each defines functions and globals only, so the order matters only for a global one part reads from another at load
# CI lints them through this file with shellcheck -a, which knows the globals each part sets for the others
# shellcheck source=e2e-lib/phase.sh
source "$e2e_lib_parts/phase.sh"
# shellcheck source=e2e-lib/cloud.sh
source "$e2e_lib_parts/cloud.sh"
# shellcheck source=e2e-lib/fixtures.sh
source "$e2e_lib_parts/fixtures.sh"
# shellcheck source=e2e-lib/retry.sh
source "$e2e_lib_parts/retry.sh"
# shellcheck source=e2e-lib/deadline.sh
source "$e2e_lib_parts/deadline.sh"
# shellcheck source=e2e-lib/claim.sh
source "$e2e_lib_parts/claim.sh"
# shellcheck source=e2e-lib/cleanup.sh
source "$e2e_lib_parts/cleanup.sh"
# shellcheck source=e2e-lib/gate.sh
source "$e2e_lib_parts/gate.sh"
# shellcheck source=e2e-lib/capture.sh
source "$e2e_lib_parts/capture.sh"
# shellcheck source=e2e-lib/findings.sh
source "$e2e_lib_parts/findings.sh"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
