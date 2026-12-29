# freezes the SetDrift projects of a GCP billing account, a Cloud Run function a budget notification starts through Pub/Sub
# at FREEZE_FRACTION of the budget it attaches the IAM deny policy setdrift-freeze to each project whose id starts with setdrift-
# the policy denies creating or changing resources to every principal, and leaves read, stop and delete allowed
# it deletes nothing and never touches billing, what runs keeps running, so a person decides what to stop
# the projects are the setdrift- ones on the billing account when it fires, and always the ones in FREEZE_PROJECTS, set by setup.sh
# it fails closed, when the billing account cant be read it freezes FREEZE_PROJECTS, and a project it cant freeze doesnt stop the rest
# with SIMULATE=true, or "simulate": true in the notification, it only logs what it would do, which is how setup.sh deploys it until setup.sh arm
# remove-kill-switch in setup.sh lifts it, main_test.py checks it with a stand-in for the Google APIs
import base64
import json
import os
import urllib.parse

import functions_framework
import google.auth
from google.auth.transport.requests import AuthorizedSession

# the billing account, the prefix of the projects it freezes, the ones it always freezes, the fraction of the budget that fires it and whether it only logs
BILLING_ACCOUNT = os.environ.get("BILLING_ACCOUNT", "")
PREFIX = "setdrift-"
FIXED_PROJECTS = [p for p in os.environ.get("FREEZE_PROJECTS", "").split(",") if p]
# the platform's own projects are never frozen, as on Azure, where the guard leaves the platform groups alone
EXEMPT_PROJECTS = [p for p in os.environ.get("EXEMPT_PROJECTS", "setdrift-platform-infra").split(",") if p]
FREEZE_FRACTION = float(os.environ.get("FREEZE_FRACTION", "1.0"))
SIMULATE = os.environ.get("SIMULATE", "true").lower() != "false"
POLICY_ID = "setdrift-freeze"

# every principal, service agents included, so nothing in the project creates or changes a resource
DENIED_PRINCIPALS = ["principalSet://goog/public:all"]
# creating, starting and changing what costs money, each one a permission Google supports in deny policies
# deleting, stopping, reading and listing arent here, so they stay allowed
DENIED_PERMISSIONS = [
    "compute.googleapis.com/instances.create",
    "compute.googleapis.com/instances.start",
    "compute.googleapis.com/instances.resume",
    "compute.googleapis.com/instances.update",
    "compute.googleapis.com/instances.setMachineType",
    "compute.googleapis.com/instances.setScheduling",
    "compute.googleapis.com/instances.attachDisk",
    "compute.googleapis.com/instances.addAccessConfig",
    "compute.googleapis.com/instanceTemplates.create",
    "compute.googleapis.com/instanceGroupManagers.create",
    "compute.googleapis.com/instanceGroupManagers.update",
    "compute.googleapis.com/instanceGroups.create",
    "compute.googleapis.com/instanceGroups.update",
    "compute.googleapis.com/autoscalers.create",
    "compute.googleapis.com/autoscalers.update",
    "compute.googleapis.com/disks.create",
    "compute.googleapis.com/disks.update",
    "compute.googleapis.com/images.create",
    "compute.googleapis.com/snapshots.create",
    "compute.googleapis.com/machineImages.create",
    "compute.googleapis.com/addresses.create",
    "compute.googleapis.com/globalAddresses.create",
    "compute.googleapis.com/forwardingRules.create",
    "compute.googleapis.com/forwardingRules.update",
    "compute.googleapis.com/globalForwardingRules.create",
    "compute.googleapis.com/globalForwardingRules.update",
    "compute.googleapis.com/backendServices.create",
    "compute.googleapis.com/backendServices.update",
    "compute.googleapis.com/regionBackendServices.create",
    "compute.googleapis.com/regionBackendServices.update",
    "compute.googleapis.com/targetPools.create",
    "compute.googleapis.com/urlMaps.create",
    "compute.googleapis.com/targetHttpProxies.create",
    "compute.googleapis.com/targetHttpsProxies.create",
    "compute.googleapis.com/sslCertificates.create",
    "compute.googleapis.com/firewalls.create",
    "compute.googleapis.com/firewalls.update",
    "compute.googleapis.com/networks.create",
    "compute.googleapis.com/networks.update",
    "compute.googleapis.com/subnetworks.create",
    "compute.googleapis.com/subnetworks.update",
    "compute.googleapis.com/routers.create",
    "compute.googleapis.com/routers.update",
    "compute.googleapis.com/vpnGateways.create",
    "compute.googleapis.com/vpnTunnels.create",
    "compute.googleapis.com/reservations.create",
    "compute.googleapis.com/commitments.create",
    "compute.googleapis.com/nodeGroups.create",
    "container.googleapis.com/clusters.create",
    "container.googleapis.com/clusters.update",
    "storage.googleapis.com/buckets.create",
    "cloudfunctions.googleapis.com/functions.create",
    "cloudfunctions.googleapis.com/functions.update",
    "run.googleapis.com/services.create",
    "run.googleapis.com/services.update",
    "run.googleapis.com/jobs.create",
    "run.googleapis.com/jobs.update",
    "cloudbuild.googleapis.com/builds.create",
    "cloudsql.googleapis.com/instances.create",
    "cloudsql.googleapis.com/instances.update",
    "file.googleapis.com/instances.create",
    "file.googleapis.com/instances.update",
    "artifactregistry.googleapis.com/repositories.create",
    "pubsub.googleapis.com/topics.create",
    "pubsub.googleapis.com/subscriptions.create",
    "iam.googleapis.com/serviceAccounts.create",
    "iam.googleapis.com/serviceAccountKeys.create",
    "iam.googleapis.com/roles.create",
]


# deny_policy returns the body of the deny policy setdrift-freeze
def deny_policy():
    return {
        "displayName": "SetDrift spend guard: deny new or changed resources",
        "rules": [
            {
                "description": "denies creating and changing resources past the monthly budget, leaves read, stop and delete allowed",
                "denyRule": {"deniedPrincipals": DENIED_PRINCIPALS, "deniedPermissions": DENIED_PERMISSIONS},
            }
        ],
    }


# policies_url takes a project id and returns the URL of its deny policies
def policies_url(project):
    attachment = urllib.parse.quote(f"cloudresourcemanager.googleapis.com/projects/{project}", safe="")
    return f"https://iam.googleapis.com/v2/policies/{attachment}/denypolicies"


# ours takes a project id and says whether it is one of SetDrift's to freeze, by its id's prefix, leaving out EXEMPT_PROJECTS
def ours(project):
    return project.startswith(PREFIX) and project not in EXEMPT_PROJECTS


# find_projects takes a session and returns the SetDrift projects on the billing account, with FREEZE_PROJECTS always among them
# a failed read returns FREEZE_PROJECTS with a warning, so a failing lookup freezes the projects known at setup, not none
def find_projects(session):
    found = []
    try:
        url = f"https://cloudbilling.googleapis.com/v1/billingAccounts/{BILLING_ACCOUNT}/projects"
        token = None
        # reading the account's projects page by page, until there is no next page
        while True:
            resp = session.get(url, params={"pageToken": token} if token else None)
            resp.raise_for_status()
            body = resp.json()
            found += [i.get("projectId", "") for i in body.get("projectBillingInfo", [])]
            token = body.get("nextPageToken")
            if not token:
                break
    except Exception as e:  # noqa: BLE001, any failure falls back to the fixed list
        print(f"WARNING: couldnt read the projects of the billing account, freezing only {', '.join(FIXED_PROJECTS)}: {e}")
        found = []
    return sorted({p for p in found + FIXED_PROJECTS if ours(p)})


# can_freeze takes a session and a project id and says whether this function may create and update deny policies on it
# a project outside a Google Cloud organization never can, since Deny Admin is only granted on an organization
def can_freeze(session, project):
    want = ["iam.denypolicies.create", "iam.denypolicies.update"]
    resp = session.post(f"https://cloudresourcemanager.googleapis.com/v1/projects/{project}:testIamPermissions", json={"permissions": want})
    return resp.ok and set(resp.json().get("permissions", [])) == set(want)


# apply takes a session and a project id and attaches the deny policy, updating it when one of its name is already there
def apply(session, project):
    url = policies_url(project)
    body = deny_policy()
    resp = session.post(url, params={"policyId": POLICY_ID}, json=body)
    # checking if the policy is there already, if so its replaced with this one under its etag
    if resp.status_code == 409:
        current = session.get(f"{url}/{POLICY_ID}")
        current.raise_for_status()
        body["etag"] = current.json().get("etag", "")
        resp = session.put(f"{url}/{POLICY_ID}", json=body)
    resp.raise_for_status()


# freeze_projects takes a session, the project ids and whether to only log, and returns what happened on each
# one that fails is reported and the rest still get frozen
def freeze_projects(session, projects, simulate):
    results = {}
    for p in projects:
        try:
            # checking if its simulating, if so it reports whether it could freeze the project and changes nothing
            if simulate:
                ok = can_freeze(session, p)
                results[p] = "SIMULATE: would deny" if ok else "SIMULATE: FAILED, no permission to attach deny policies (is it outside the organization?)"
                continue
            apply(session, p)
            results[p] = "denied"
        except Exception as e:  # noqa: BLE001, one project failing doesnt stop the others
            results[p] = f"FAILED: {e}"
    return results


@functions_framework.cloud_event
# freeze takes a budget notification from Pub/Sub, and at FREEZE_FRACTION of the budget attaches the deny policy to the SetDrift projects
def freeze(event):
    # decoding the notification and logging the cost against the budget
    data = json.loads(base64.b64decode(event.data["message"]["data"]).decode())
    cost, budget = float(data["costAmount"]), float(data["budgetAmount"])
    simulate = SIMULATE or bool(data.get("simulate"))
    print(f"budget {data.get('budgetDisplayName')}: {cost} of {budget} {data.get('currencyCode')}")
    # checking if the cost is still under the fraction of the budget, or theres no budget, if so it stops here
    if budget <= 0 or cost < FREEZE_FRACTION * budget:
        return
    session = AuthorizedSession(google.auth.default(scopes=["https://www.googleapis.com/auth/cloud-platform"])[0])
    projects = find_projects(session)
    print(f"freezing {', '.join(projects) or 'no project'}, cost {cost} reached {FREEZE_FRACTION:.0%} of {budget}")
    results = freeze_projects(session, projects, simulate)
    for p, r in results.items():
        print(f"{p}: {r}")
    print(f"denied: {len(DENIED_PERMISSIONS)} permissions to {', '.join(DENIED_PRINCIPALS)}; nothing deleted")
    failed = [p for p, r in results.items() if "FAILED" in r]
    if failed and not simulate:
        raise RuntimeError(f"couldnt freeze {', '.join(failed)}")


# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
