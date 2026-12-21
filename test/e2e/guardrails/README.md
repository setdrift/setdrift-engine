# Cost guardrails for the Azure and GCP test accounts

SetDrift's end-to-end tests create real AKS and GKE clusters. These guardrails keep a forgotten cluster or a runaway test from running up the bill. On GCP they stop all spending in the test project at about $100 a month. On Azure, where the SetDrift platform shares the subscription, they freeze new resources and never delete anything outside the e2e's own resource group.

Neither cloud offers a true spending cap for a normal account. Azure pay-as-you-go subscriptions can't have a spending limit at all, and a GCP budget only sends alerts. What both offer is a budget that can start automation, so the guardrails are built in layers, each catching what the one before it misses.

| Layer | Azure | GCP |
|---|---|---|
| Isolation | The e2e works only in the resource group `setdrift-e2e-testing-rg`. The SetDrift platform runs in the same subscription, and nothing here touches it | A project of its own |
| The guard that acts in hours | A reaper, every hour, deletes e2e resources in `setdrift-e2e-testing-rg` past their time to live, and orphaned `setdrift-e2e-node-*` groups | A reaper, every hour, deletes test GKE clusters past their time to live |
| Alerts | The subscription's budgets, set outside these scripts | Emails to the billing account's admins at 25%, 75% and 100% |
| The kill switch | A budget alert freezes the subscription: a policy denies every new or changed resource except in `setdrift-guard`, the four platform groups (`setdrift-platform-rg`, `setdrift-shared-rg`, `setdrift-fixtures-rg`, `setdrift-tfstate-rg`) and the node and `MA_` groups of their clusters and monitoring workspaces. If it can't read those groups, or Azure refuses them, it leaves out only `setdrift-guard` and the four platform groups, so it freezes more, never less. It deletes nothing, so what runs keeps running | At 75% of the budget, deletes the test clusters and disables billing on the project, which stops everything in it |

Both clouds report cost late. Azure evaluates budgets once a day, on cost data 8 to 24 hours old, so spending can run a day or two past the point that fires the freeze. GCP sends budget updates several times a day, with the first one possibly hours late, hence 75%. Neither is a guarantee, which is why the reaper is the guard that matters day to day.

A GCP free trial account is never charged unless you upgrade it to a paid account. When the $300 credit or the 90 days run out, the trial ends and its resources stop. Keep the trial account as it is and the kill switch is a second line, not the only one.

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

You need the Google Cloud CLI (`brew install --cask google-cloud-sdk`).

1. **Sign in.** Run `gcloud auth login` and sign in in the browser it opens.
2. **Find your billing account.** Run `gcloud billing accounts list` and note the ID of the free trial account, like `0X0X0X-0X0X0X-0X0X0X`.
3. **Create a project only for SetDrift tests, and link it to that account.** Its ID must contain `setdrift`, and project IDs are unique across all of Google Cloud, so add something of your own.

   ```sh
   gcloud projects create setdrift-e2e-<something unique>
   gcloud billing projects link setdrift-e2e-<something unique> --billing-account=<billing account id>
   ```

4. **Run the setup.** It enables the APIs it needs, creates a service account with only the roles it needs, the two Pub/Sub topics, the two functions, the reaper's hourly schedule and the budget. The kill switch starts in a mode where it only logs what it would do.

   ```sh
   GCP_PROJECT=setdrift-e2e-<something unique> BILLING_ACCOUNT=<billing account id> test/e2e/guardrails/gcp/setup.sh setup
   ```

5. **Test the kill switch.** It sends the kill switch a budget update at the kill point and shows its log, which should end with `SIMULATE: would disable billing`.

   ```sh
   GCP_PROJECT=setdrift-e2e-<something unique> test/e2e/guardrails/gcp/setup.sh test
   ```

6. **Arm it.** From then on it really disables billing at 75% of the budget.

   ```sh
   GCP_PROJECT=setdrift-e2e-<something unique> test/e2e/guardrails/gcp/setup.sh arm
   ```

7. **If the kill switch fires**, billing on the project is off and everything in it stops, and some resources may be deleted for good. To use the project again, re-enable billing on it by hand in the console.

Test GKE clusters must carry the labels the reaper reads, `setdrift-e2e=true` and optionally `ttl-hours`.

```sh
gcloud container clusters create-auto setdrift-e2e-gke --region us-central1 --labels setdrift-e2e=true,ttl-hours=2
```

## Settings

| Setting | Azure | GCP |
|---|---|---|
| The test account | `AZURE_SUBSCRIPTION` (its name must contain `setdrift`) | `GCP_PROJECT` (its ID must contain `setdrift`) |
| Where alerts go | `ALERT_EMAIL`, for the kill switch's action group | The billing account's admins |
| The monthly budget | Set in the portal, not by the script | `BUDGET`, default `100` |
| When the kill switch fires | Set by the budget that names `setdrift-kill` | `KILL_PERCENT`, default `75` |
| Region | `LOCATION`, default `eastus` | `REGION`, default `us-central1` |
