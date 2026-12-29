# checks the GCP spend guard in main.py, what it denies, which projects it freezes, and that it fails closed and deletes nothing
# the Google libraries and APIs are stand-ins defined here, so it never reaches Google Cloud
#   python3 test/e2e/guardrails/gcp/freeze/main_test.py
import base64
import importlib
import json
import os
import sys
import types
import unittest

# stand-ins of the libraries main.py imports, so it loads without them installed
ff = types.ModuleType("functions_framework")
ff.cloud_event = lambda f: f
auth = types.ModuleType("google.auth")
auth.default = lambda scopes=None: (object(), "p")
requests_mod = types.ModuleType("google.auth.transport.requests")
requests_mod.AuthorizedSession = lambda creds: None
google = types.ModuleType("google")
google.auth = auth
sys.modules.update({"functions_framework": ff, "google": google, "google.auth": auth,
                    "google.auth.transport": types.ModuleType("google.auth.transport"), "google.auth.transport.requests": requests_mod})
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))


# Resp is a stand-in HTTP response with a status and a JSON body
class Resp:
    def __init__(self, status=200, body=None):
        self.status_code, self.body = status, body or {}
        self.ok = status < 400

    def json(self):
        return self.body

    def raise_for_status(self):
        if not self.ok:
            raise RuntimeError(f"HTTP {self.status_code}")


# Session is a stand-in of AuthorizedSession, answering from the projects, permissions and existing policies of each case, recording every call
class Session:
    def __init__(self, projects=(), list_fails=False, allowed=(), existing=(), refuse=()):
        self.projects, self.list_fails, self.allowed = list(projects), list_fails, set(allowed)
        self.existing, self.refuse, self.calls = set(existing), set(refuse), []

    def get(self, url, params=None):
        self.calls.append(("GET", url))
        if "cloudbilling" in url:
            if self.list_fails:
                return Resp(429)
            return Resp(body={"projectBillingInfo": [{"projectId": p, "billingEnabled": True} for p in self.projects]})
        return Resp(body={"etag": "e1"})

    def post(self, url, params=None, json=None):
        self.calls.append(("POST", url))
        if url.endswith(":testIamPermissions"):
            p = url.split("/projects/")[1].split(":")[0]
            return Resp(body={"permissions": json["permissions"]} if p in self.allowed else {})
        p = url.split("projects%2F")[1].split("/")[0]
        if p in self.refuse:
            return Resp(403)
        return Resp(409) if p in self.existing else Resp(body={"name": "operations/x"})

    def put(self, url, json=None):
        self.calls.append(("PUT", url, json.get("etag")))
        return Resp(body={"name": "operations/y"})


# load takes environment settings and a session, and returns main.py loaded with them and that session
def load(session, **env):
    os.environ.update({"BILLING_ACCOUNT": "0X0X0X-0X0X0X-0X0X0X", "FREEZE_PROJECTS": "", "SIMULATE": "false", **env})
    main = importlib.reload(importlib.import_module("main"))
    main.AuthorizedSession = lambda creds: session
    return main


# event takes a cost, a budget and extra fields and returns a Pub/Sub budget notification
def event(cost, budget, **extra):
    data = base64.b64encode(json.dumps({"budgetDisplayName": "setdrift-spend-guard", "costAmount": cost, "budgetAmount": budget,
                                        "currencyCode": "USD", **extra}).encode())
    return types.SimpleNamespace(data={"message": {"data": data}})


# writes takes a session and returns the calls that changed something
def writes(session):
    return [c for c in session.calls if c[0] in ("PUT", "DELETE", "PATCH") or (c[0] == "POST" and "testIamPermissions" not in c[1])]


class FreezeTest(unittest.TestCase):
    def test_denies_only_creating_and_changing(self):
        main = load(Session())
        for p in main.DENIED_PERMISSIONS:
            verb = p.rsplit(".", 1)[1]
            self.assertRegex(verb, r"^(create|start|resume|update|setMachineType|setScheduling|attachDisk|addAccessConfig)$", p)
        for p in ["compute.googleapis.com/instances.create", "compute.googleapis.com/disks.create", "compute.googleapis.com/addresses.create",
                  "compute.googleapis.com/forwardingRules.create", "container.googleapis.com/clusters.create",
                  "container.googleapis.com/clusters.update", "storage.googleapis.com/buckets.create"]:
            self.assertIn(p, main.DENIED_PERMISSIONS)
        self.assertEqual(main.DENIED_PRINCIPALS, ["principalSet://goog/public:all"])
        self.assertEqual(len(main.deny_policy()["rules"]), 1)
        self.assertNotIn("exceptionPrincipals", main.deny_policy()["rules"][0]["denyRule"])

    def test_under_the_budget_does_nothing(self):
        s = Session(projects=["setdrift-a"])
        load(s).freeze(event(149.99, 150))
        self.assertEqual(s.calls, [])

    def test_at_the_budget_freezes_only_setdrift_projects(self):
        s = Session(projects=["setdrift-e2e-x", "other-project", "setdrift-fixtures-y"])
        load(s).freeze(event(150, 150))
        posted = sorted(c[1].split("projects%2F")[1].split("/")[0] for c in writes(s))
        self.assertEqual(posted, ["setdrift-e2e-x", "setdrift-fixtures-y"])

    def test_the_platform_project_is_never_frozen(self):
        s = Session(projects=["setdrift-platform-infra", "setdrift-e2e-x"])
        load(s, FREEZE_PROJECTS="setdrift-platform-infra").freeze(event(150, 150))
        posted = sorted(c[1].split("projects%2F")[1].split("/")[0] for c in writes(s))
        self.assertEqual(posted, ["setdrift-e2e-x"])

    def test_simulate_changes_nothing(self):
        s = Session(projects=["setdrift-a", "setdrift-b"], allowed=["setdrift-a"])
        load(s, SIMULATE="true").freeze(event(200, 150))
        self.assertEqual(writes(s), [])

    def test_simulate_in_the_notification_overrides_armed(self):
        s = Session(projects=["setdrift-a"], allowed=["setdrift-a"])
        load(s).freeze(event(200, 150, simulate=True))
        self.assertEqual(writes(s), [])

    def test_simulate_reports_projects_it_cant_freeze(self):
        main = load(Session())
        got = main.freeze_projects(Session(allowed=["setdrift-a"]), ["setdrift-a", "setdrift-b"], True)
        self.assertEqual(got["setdrift-a"], "SIMULATE: would deny")
        self.assertIn("FAILED", got["setdrift-b"])

    def test_a_failed_lookup_freezes_the_fixed_projects(self):
        s = Session(list_fails=True)
        load(s, FREEZE_PROJECTS="setdrift-e2e-x,not-ours").freeze(event(150, 150))
        self.assertEqual([c[1].split("projects%2F")[1].split("/")[0] for c in writes(s)], ["setdrift-e2e-x"])

    def test_the_fixed_projects_are_always_frozen(self):
        main = load(Session(), FREEZE_PROJECTS="setdrift-fixed")
        self.assertEqual(main.find_projects(Session(projects=["setdrift-new"])), ["setdrift-fixed", "setdrift-new"])

    def test_an_existing_policy_is_replaced_under_its_etag(self):
        s = Session(projects=["setdrift-a"], existing=["setdrift-a"])
        load(s).freeze(event(150, 150))
        self.assertEqual([c for c in s.calls if c[0] == "PUT"][0][2], "e1")

    def test_one_failure_doesnt_stop_the_rest(self):
        s = Session(projects=["setdrift-a", "setdrift-b"], refuse=["setdrift-a"])
        with self.assertRaises(RuntimeError):
            load(s).freeze(event(150, 150))
        self.assertTrue(any("setdrift-b" in c[1] for c in writes(s)))

    def test_nothing_deleted_and_billing_untouched(self):
        s = Session(projects=["setdrift-a"], existing=["setdrift-a"])
        load(s).freeze(event(500, 150))
        for c in s.calls:
            self.assertNotEqual(c[0], "DELETE")
            self.assertTrue(c[0] == "GET" or "cloudbilling" not in c[1], c)
        with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "main.py")) as f:
            source = f.read()
        for word in ["session.delete", "billingInfo", "updateBillingInfo", "delete_cluster"]:
            self.assertNotIn(word, source)


if __name__ == "__main__":
    unittest.main()


# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
