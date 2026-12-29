# holds the reaper of the GCP test project, a Cloud Run function setup.sh reaper deploys
# the spend guard is in ../freeze, the kill switch that was here, which deleted clusters and disabled billing, is gone
#
# reap runs every hour from Cloud Scheduler, and deletes each GKE cluster labeled setdrift-e2e=true that is older than its ttl-hours label (default 2)
import datetime
import os

import functions_framework
from google.cloud import container_v1

# the project, and whether the reaper only logs, SIMULATE is on unless set to false
PROJECT = os.environ["GOOGLE_CLOUD_PROJECT"]
SIMULATE = os.environ.get("SIMULATE", "true").lower() != "false"


# test_clusters lists the GKE clusters of the project in every location and gives back the client and the ones labeled setdrift-e2e=true
def test_clusters():
    client = container_v1.ClusterManagerClient()
    clusters = client.list_clusters(parent=f"projects/{PROJECT}/locations/-").clusters
    return client, [c for c in clusters if c.resource_labels.get("setdrift-e2e") == "true"]


# delete takes the client, a cluster and the reason, and deletes the cluster, or only logs it under SIMULATE
def delete(client, cluster, why):
    name = f"projects/{PROJECT}/locations/{cluster.location}/clusters/{cluster.name}"
    # checking if its simulating, if so the deletion is only logged
    if SIMULATE:
        print(f"SIMULATE: would delete {name} ({why})")
        return
    print(f"deleting {name} ({why})")
    client.delete_cluster(name=name)


@functions_framework.cloud_event
# reap takes the scheduler event and deletes each test cluster older than its ttl-hours label, 2 hours by default
def reap(event):
    now = datetime.datetime.now(datetime.timezone.utc)
    client, clusters = test_clusters()
    for c in clusters:
        created = datetime.datetime.fromisoformat(c.create_time.replace("Z", "+00:00"))
        ttl = float(c.resource_labels.get("ttl-hours", "2"))
        age = (now - created).total_seconds() / 3600
        # checking if the cluster is past its ttl, if so its deleted
        if age >= ttl:
            delete(client, c, f"{age:.1f} hours old, ttl {ttl}")


# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
