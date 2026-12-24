# Cost guardrails for the AWS, Azure and GCP test accounts

SetDrift's end-to-end tests create real EKS, AKS and GKE clusters. These guardrails keep a forgotten cluster or a runaway test from running up the bill. On all three clouds the last line is the same freeze: past a monthly budget, new or changed resources are denied, nothing is deleted, and a person decides what to stop.

No cloud offers a true spending cap for a normal account. What each offers is a budget that can start automation, so the guardrails are built in layers, each catching what the one before it misses.

| Layer | AWS | Azure | GCP |
|---|---|---|---|
| Isolation | An account of its own | The e2e works only in the resource group `setdrift-e2e-testing-rg`. The SetDrift platform runs in the same subscription, and nothing here touches it | A project of its own |
| The guard that acts in hours | The reaper stack of [reaper.yaml](../reaper.yaml) deletes e2e cluster stacks idle past their limit, and what their controllers left | A reaper, every hour, deletes e2e resources in `setdrift-e2e-testing-rg` past their time to live, and orphaned `setdrift-e2e-node-*` groups | A reaper, every hour, deletes test GKE clusters past their time to live |
| Alerts | The budget `setdrift-usage-alerts`, set outside these scripts, emails at $50, $100 and $150 | The subscription's budgets, set outside these scripts | The budget `setdrift-usage-alerts`, set outside these scripts, emails the billing account's admins at $50, $100 and $150 |
| The kill switch | At $150 of the month's cost before credits, a budget action attaches the deny policy `setdrift-freeze` to the account's IAM users and the role the e2e's cluster stacks run as. It denies creating and changing resources and leaves read, stop and delete allowed. It deletes nothing, so what runs keeps running | A budget alert freezes the subscription: a policy denies every new or changed resource except in `setdrift-guard`, the four platform groups (`setdrift-platform-rg`, `setdrift-shared-rg`, `setdrift-fixtures-rg`, `setdrift-tfstate-rg`) and the node and `MA_` groups of their clusters and monitoring workspaces. If it can't read those groups, or Azure refuses them, it leaves out only `setdrift-guard` and the four platform groups, so it freezes more, never less. It deletes nothing, so what runs keeps running | At $150 of the month's cost before credits, a function attaches the IAM deny policy `setdrift-freeze` to every `setdrift-` project on the billing account. It denies creating and changing resources to every principal and leaves read, stop and delete allowed. If it can't read the account's projects, it freezes the ones known at setup. It deletes nothing and never touches billing |

All three report cost late. AWS updates budgets about three times a day, Azure once a day on cost data 8 to 24 hours old, and GCP several times a day with the first update possibly hours late. Spending can run past the point that fires the freeze, which is why the reaper is the guard that matters day to day.

GCP's old kill switch, which deleted the test clusters and disabled billing on the project at 75% of the budget, is gone. It stopped everything, and the freeze stops only what's new.

A GCP free trial account is never charged unless you upgrade it to a paid account. When the $300 credit or the 90 days run out, the trial ends and its resources stop. Keep the trial account as it is and the freeze is a second line, not the only one.

## AWS

You need the AWS CLI and `jq`, and credentials with admin rights in the test account (`AWS_PROFILE=setdrift`). The account must hold the stack `setdrift-reaper` of [reaper.yaml](../reaper.yaml); the script reads the role the e2e's cluster stacks run as from it, and refuses an account without it.

1. **Run the setup.** Use your own email for the action's alert. It's passed in the command and never written to the repository.

   ```sh
   ALERT_EMAIL=<your email> test/e2e/guardrails/aws/setup.sh setup
   ```

   It creates the managed policy `setdrift-freeze` from [freeze-policy.json](aws/freeze-policy.json), the role `setdrift-budget-action`, which only AWS Budgets of this account can assume and which can only attach and detach `setdrift-freeze` on the users and roles below, and the budget `setdrift-spend-guard`: $150 a month of cost, credits and refunds left out. Its action, at 100%, attaches `setdrift-freeze` to every IAM user of the account and to the cluster stack role. It starts waiting for approval, so reaching $150 only emails you. The budget `setdrift-usage-alerts` and its emails are left as they are. It's safe to run again, and it keeps the action armed if it was.
2. **Check it deletes nothing.** `test` runs [setup-test.sh](aws/setup-test.sh), which checks the policy and the action's role with a stand-in for the AWS CLI. It then asks IAM's policy simulator what the policy would deny and allow, and checks the published policy, the role and the action are this checkout's. AWS can't send a budget a pretend alert, so the simulator stands in for one. It fires nothing.

   ```sh
   test/e2e/guardrails/aws/setup.sh test
   ```

3. **Arm it.** From then on the action attaches the policy on its own at 100%.

   ```sh
   test/e2e/guardrails/aws/setup.sh arm
   ```

4. **Check on it any time.** `status` shows the budgets and the month's spend, the action's state, and whether the policy is attached to anyone.
5. **If the kill switch fires**, the users and the cluster stack role can't create or change resources: no new instances, clusters, node groups, load balancers, Auto Scaling groups, IAM roles, buckets or databases, and no starting a stopped instance. Stopping, deleting, reading and listing still work. Stop what costs money by hand, then lift it with `setup.sh remove-kill-switch`, which reverses the action and detaches the policy from anyone it's still on.

The freeze has gaps a person should know. Node groups that EKS manages scale through a service-linked role, which no policy can be attached to, so a running node group can still scale up within its limits; scaling one down needs `eks:UpdateNodegroupConfig`, which is denied, so delete it, or set its Auto Scaling group's desired capacity, which stays allowed. Sign-ins through IAM Identity Center use a role IAM can't change, so they aren't frozen.

## Azure

You need the Azure CLI (`brew install azure-cli`) and to be the Owner of the subscription.

The subscription also hosts the SetDrift platform. Nothing in these guardrails or in the e2e deletes anything outside `setdrift-e2e-testing-rg` and the `setdrift-e2e-node-*` groups of its runs' clusters.

1. **Check the subscription's name.** It must contain `setdrift`, and the setup script refuses any other subscription, since the kill switch freezes the subscription it guards. `aks.sh` runs only in `setdrift-mfs-sub`, by its exact name.
2. **Create the e2e resource group once.** In the Azure portal, open Resource groups, then Create. Name it `setdrift-e2e-testing-rg`, pick East US, and add the tags `setdrift-e2e-rg=true` and `setdrift-keep=true`. The setup script and `aks.sh` stop if it's missing or untagged. No script ever deletes it.
3. **Sign in.** Run `az login` in your terminal and sign in in the browser it opens. Never paste a password, key or token into a chat or a file in the repository.
4. **Run the setup.** Use your own email for the kill switch's alert. It's passed in the command and never written to the repository.

   ```sh
   AZURE_SUBSCRIPTION=<subscription id> ALERT_EMAIL=<your email> test/e2e/guardrails/azure/setup.sh setup
   ```

   It creates a resource group `setdrift-guard` holding an Automation account with the two runbooks, the hourly reaper schedule, the kill switch's webhook and the action group `setdrift-kill`. It gives the Automation account Contributor and Resource Policy Contributor on the subscription, and Role Based Access Control Administrator on `setdrift-e2e-testing-rg` only, so the reaper can delete the role assignments of e2e runs. It's safe to run again; each run makes a new webhook and gives it to `setdrift-kill`.
5. **Set the budgets.** The subscription's budgets are set in the portal, outside this script. Today they email at each $100 of the month's spend, fire the freeze at $500 through the action group `setdrift-kill`, and email at $600. The script creates no budget.
6. **Check the kill switch deletes nothing.** `test` reads both runbooks as published and fails unless each is byte for byte the one in your checkout, and fails if the kill switch deletes anything. With `pwsh` installed it also runs `kill-switch-test.ps1`, which checks the groups left out are exactly the ones above and the fallbacks. It fires nothing.

   ```sh
   AZURE_SUBSCRIPTION=<subscription id> test/e2e/guardrails/azure/setup.sh test
   ```

7. **Check on it any time.** `status` shows the budgets and the month's spend, whether the kill switch has fired, the e2e resources in `setdrift-e2e-testing-rg` with their age, and any `setdrift-e2e-node-*` groups.

   ```sh
   AZURE_SUBSCRIPTION=<subscription id> test/e2e/guardrails/azure/setup.sh status
   ```

8. **If the kill switch fires**, new or changed resources are denied everywhere but `setdrift-guard` and the platform's groups, `setdrift-e2e-testing-rg` included, and nothing is deleted. Stop what costs money by hand, then lift the policy with `setup.sh remove-kill-switch`.

The reaper reads these tags on resources in `setdrift-e2e-testing-rg`: `setdrift-e2e-run` with the run's id, `created-at` with the UTC time, and optionally `ttl-hours` (2 by default). [aks.sh](../aks.sh) sets them on everything it makes, with `ttl-hours` 3 so a matrix run's cluster outlives its run. One failed delete is written to the job's errors and the reaper goes on with the rest, and it deletes a role assignment or node group only once Azure answers not found for its resource or cluster. The reaper deletes a resource past its time to live along with the role assignments scoped to it, a role assignment in the group whose resource is gone, and a `setdrift-e2e-node-*` group whose managing cluster in `setdrift-e2e-testing-rg` is gone. It never deletes a resource group other than those node groups.

## GCP

You need the Google Cloud CLI (`brew install --cask google-cloud-sdk`), and to be an Organization Administrator of the organization the guard's project is in.

The freeze is an [IAM deny policy](https://cloud.google.com/iam/docs/deny-overview). Google lets Deny Admin, the role that attaches one, be granted only on an organization, so a project outside the organization can't be frozen. `status` names any such project.

1. **Sign in.** Run `gcloud auth login` and sign in in the browser it opens.
2. **Find your billing account.** Run `gcloud billing accounts list` and note its ID, like `0X0X0X-0X0X0X-0X0X0X`.
3. **Pick the guard's project.** It must contain `setdrift` in its ID and belong to the organization. The script refuses an e2e project (`setdrift-e2e-*`), since those hold nothing long-lived.
4. **Run the setup.**

   ```sh
   GCP_PROJECT=<guard project> BILLING_ACCOUNT=<billing account id> test/e2e/guardrails/gcp/setup.sh setup
   ```

   It enables the APIs it needs and creates the service accounts `setdrift-spend-guard`, which runs the function, and `setdrift-guard-build`, which builds it. It grants `setdrift-spend-guard` Deny Admin on the organization and Billing Account Viewer on the billing account, and you Service Account Token Creator on it, so you can lift the freeze. It creates the Pub/Sub topic `setdrift-spend-guard`, the function `setdrift-spend-guard` from [freeze/main.py](gcp/freeze/main.py), and the budget `setdrift-spend-guard`: $150 a month on the billing account, credits left out, sending its updates to the topic and no emails. The budget `setdrift-usage-alerts` keeps sending those. The function starts in a mode where it only logs what it would do. It's safe to run again, and it keeps the function armed if it was.
5. **Check it deletes nothing.** `test` runs [freeze/main_test.py](gcp/freeze/main_test.py), which checks the function with a stand-in for the Google APIs, and checks the deployed function is this checkout's. It then sends the function a budget update at 100% marked as simulated, so it only logs, even when armed. The log names each project it would freeze, and marks FAILED any it couldn't.

   ```sh
   GCP_PROJECT=<guard project> BILLING_ACCOUNT=<billing account id> test/e2e/guardrails/gcp/setup.sh test
   ```

6. **Arm it.** From then on it attaches the deny policy at 100% of the budget.

   ```sh
   GCP_PROJECT=<guard project> BILLING_ACCOUNT=<billing account id> test/e2e/guardrails/gcp/setup.sh arm
   ```

7. **Check on it any time.** `status` shows the budgets, the function's mode, and each `setdrift-` project, frozen or not.
8. **If the kill switch fires**, nobody can create or change resources in the `setdrift-` projects: no new instances, disks, addresses, forwarding rules, GKE clusters or node pools, buckets, functions or databases, and no starting a stopped instance. Stopping, deleting, reading and listing still work. A GKE node pool can't be resized while frozen, since that's a cluster update, so delete it or the cluster. Stop what costs money by hand, then lift it with `setup.sh remove-kill-switch`, which deletes the deny policy from each project as the guard's service account.

The reaper of the test project is deployed on its own, from [functions/main.py](gcp/functions/main.py). Test GKE clusters must carry the labels it reads, `setdrift-e2e=true` and optionally `ttl-hours`.

```sh
E2E_PROJECT=setdrift-e2e-<something unique> GCP_PROJECT=<guard project> BILLING_ACCOUNT=<billing account id> test/e2e/guardrails/gcp/setup.sh reaper
gcloud container clusters create-auto setdrift-e2e-gke --region us-central1 --labels setdrift-e2e=true,ttl-hours=2
```

## Settings

| Setting | AWS | Azure | GCP |
|---|---|---|---|
| The test account | `AWS_PROFILE` (the account must hold the stack `setdrift-reaper`) | `AZURE_SUBSCRIPTION` (its name must contain `setdrift`) | `GCP_PROJECT`, where the guard runs (its ID must contain `setdrift`), and `BILLING_ACCOUNT`, whose `setdrift-` projects it freezes |
| Where alerts go | `ALERT_EMAIL`, for the budget action | `ALERT_EMAIL`, for the kill switch's action group | The budget `setdrift-usage-alerts` emails the billing account's admins |
| The monthly budget | `BUDGET`, default `150` | Set in the portal, not by the script | `BUDGET`, default `150` |
| When the kill switch fires | At 100% of the budget | Set by the budget that names `setdrift-kill` | At 100% of the budget |
| Who it freezes | Every IAM user, the role in `setdrift-reaper`'s output `ClusterStackRoleArn`, and `EXTRA_ROLES` | Everything outside the groups it leaves out | Every principal, in every `setdrift-` project in the organization |
| Region | `REAPER_REGION`, default `us-east-2`, where `setdrift-reaper` is | `LOCATION`, default `eastus` | `REGION`, default `us-central1` |
