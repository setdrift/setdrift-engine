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
  # export_flags is read by cloud_run in cloud-run.sh
  # shellcheck disable=SC2034
  export_flags=(--cloud)
}

# fixture_cleanup has nothing to remove, the run made nothing in AWS itself
fixture_cleanup() { return 0; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
