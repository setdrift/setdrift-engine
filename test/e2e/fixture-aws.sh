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

# fx_aws_login_lasts takes a number of seconds and fails when the AWS SSO sign-in of the profile, AWS_PROFILE or default, ends sooner,
# the token of its own sso-session or start URL, or of its source_profile, one with a refresh token renews itself,
# and a login that isn't SSO is renewed by the CLI's chain, so both pass
fx_aws_login_lasts() {
  python3 -I - "$1" <<'PY'
import configparser, datetime, hashlib, json, os, sys
need = int(sys.argv[1])
name = os.environ.get("AWS_PROFILE")
# keys in the environment come before the default profile
if not name and os.environ.get("AWS_ACCESS_KEY_ID"):
    sys.exit(0)
name = name or "default"
config = configparser.RawConfigParser()
config.read(os.path.expanduser(os.environ.get("AWS_CONFIG_FILE") or "~/.aws/config"))
seen, key = set(), None
while name and name not in seen:
    seen.add(name)
    section = "profile " + name
    if not config.has_section(section):
        section = name
    if not config.has_section(section):
        break
    profile = dict(config.items(section))
    key = profile.get("sso_session") or profile.get("sso_start_url")
    name = None if key else profile.get("source_profile")
if not key:
    sys.exit(0)
try:
    # the CLI names a token's file by the SHA-1 of its session's name or start URL
    with open(os.path.expanduser("~/.aws/sso/cache/%s.json" % hashlib.sha1(key.encode()).hexdigest())) as f:
        token = json.load(f)
    # a refresh token renews the access token only until the IAM Identity Center session ends, which the cache doesn't hold,
    # so a run can still meet a sign-in that ends partway, a limit of this check
    if token.get("refreshToken"):
        sys.exit(0)
    ends = datetime.datetime.strptime(token["expiresAt"].replace("UTC", "").replace("Z", "").strip()[:19], "%Y-%m-%dT%H:%M:%S")
except (OSError, ValueError, KeyError):
    sys.exit(1)
left = ends.replace(tzinfo=datetime.timezone.utc) - datetime.datetime.now(datetime.timezone.utc)
sys.exit(0 if left.total_seconds() >= need else 1)
PY
}

# fixture_cleanup has nothing to remove, the run made nothing in AWS itself
fixture_cleanup() { return 0; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
