#!/usr/bin/env bash
# holds the AWS steps of fixture.sh, sourced once fx_config aws has named the fixture, sd-aws-fixture-eks in us-east-2
# the run makes nothing in AWS itself, only the cluster does, for its Services and claims, which the sweep in fixture-cloud.sh finds by their tags
# export --cloud reads with the same login, FIXTURE_AWS_PROFILE or the AWS CLI's own chain
#
# fixture.sh sets run, name and context first

account=""
[[ -z $fx_profile ]] || export AWS_PROFILE=$fx_profile
export AWS_REGION=$fx_region

# fixture_login reads the account of the login, which the cluster profile must find, and never prints it
fixture_login() {
  account=$(retry aws 120 -- fx_aws sts get-caller-identity --query Account --output text) ||
    { say "can't sign in to AWS${fx_profile:+ with the profile $fx_profile}, sign in with aws sso login${fx_profile:+ --profile $fx_profile}"; return 1; }
  [[ $account =~ ^[0-9]{12}$ ]] || { say "the AWS login gave no account"; return 1; }
  # the login must outlast the run and its cleanup, else the cleanup's deletes and the down fail with the nodes billing
  fx_aws_login_lasts $(( ${E2E_RUN_DEADLINE:-10800} + 3600 )) ||
    { say "the AWS sign-in ends before the run and its cleanup could, sign in again first: aws sso login${fx_profile:+ --profile $fx_profile}"; return 1; }
  # export_flags is read by cloud_run in cloud-run.sh
  # shellcheck disable=SC2034
  export_flags=(--cloud)
}

# fx_aws_login_lasts takes a number of seconds and fails when the AWS SSO sign-in in ~/.aws/sso/cache ends sooner, the latest one of them,
# a token with a refresh token, of an sso-session, renews itself, and a login that isn't SSO is renewed by the CLI's chain, so both pass
fx_aws_login_lasts() {
  python3 -I - "$1" <<'PY'
import datetime, glob, json, os, sys
need = int(sys.argv[1])
best = None
for f in glob.glob(os.path.expanduser("~/.aws/sso/cache/*.json")):
    try:
        d = json.load(open(f))
    except Exception:
        continue
    if "accessToken" not in d or "expiresAt" not in d:
        continue
    if d.get("refreshToken"):
        sys.exit(0)
    t = datetime.datetime.strptime(d["expiresAt"].replace("UTC", "").replace("Z", "").strip()[:19], "%Y-%m-%dT%H:%M:%S")
    t = t.replace(tzinfo=datetime.timezone.utc)
    best = t if best is None or t > best else best
if best is None:
    sys.exit(0)
sys.exit(0 if (best - datetime.datetime.now(datetime.timezone.utc)).total_seconds() >= need else 1)
PY
}

# fixture_cleanup has nothing to remove, the run made nothing in AWS itself
fixture_cleanup() { return 0; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
