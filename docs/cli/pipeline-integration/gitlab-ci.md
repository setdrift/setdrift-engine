# GitLab CI

A GitLab CI job that applies with `kubectl`, `helm template | kubectl apply` included, shows as `kubectl` or the name it passes to `--field-manager`, and neither names the project, so SetDrift shows what the job deploys as applied by hand. A job that runs `helm install` or `helm upgrade` already shows as Helm. Set the `setdrift.io/source-repo` annotation from GitLab's own variables, and SetDrift shows those resources as your pipeline's.

## With no pipeline change

[Annotations in Git](annotations-in-git.md) works the same in a GitLab project. Commit the annotations next to your manifests and leave the jobs as they are.

## The annotations from GitLab's variables

GitLab sets these variables in every job, so each deploy can stamp where it came from.

| Annotation | Set it to |
|---|---|
| `setdrift.io/source-repo` | `$CI_PROJECT_URL` |
| `setdrift.io/source-path` | The directory you deploy, like `deploy/overlays/prod` |
| `setdrift.io/source-branch` | `${CI_COMMIT_BRANCH:-$CI_MERGE_REQUEST_SOURCE_BRANCH_NAME}`, since `$CI_COMMIT_BRANCH` is empty in merge request pipelines |
| `setdrift.io/source-tag` | `$CI_COMMIT_TAG`, set only in tag pipelines |
| `setdrift.io/source-revision` | `${CI_MERGE_REQUEST_SOURCE_BRANCH_SHA:-$CI_COMMIT_SHA}`, since in a merged results pipeline `$CI_COMMIT_SHA` is a temporary merge commit |
| `setdrift.io/deployed-by` | `$CI_JOB_URL` |

`source-repo` alone is enough to stop the resources showing as applied by hand. SetDrift reads `https://gitlab.com/acme/shop`, `gitlab.com/acme/shop` and `gitlab/acme/shop` as the same project. [Source annotations](source-annotations.md) says what each of the others is for.

## Add it to the deploy job

[`setdrift-annotate`](script-annotations.md) reads GitHub's variables only, so on GitLab pipe the rendered manifests through `kubectl annotate --local` instead, between rendering them and `kubectl apply`. `--local` changes only the manifests passed to it and never calls the cluster.

| How you deploy | Before | After |
|---|---|---|
| Kustomize | `kubectl apply -k deploy/overlays/prod` | `kubectl kustomize deploy/overlays/prod \| kubectl annotate --local --overwrite -f - -o yaml <annotations> \| kubectl apply -f -` |
| Plain manifests | `kubectl apply -f deploy/prod` | `kubectl create -f deploy/prod --dry-run=client -o yaml \| kubectl annotate --local --overwrite -f - -o yaml <annotations> \| kubectl apply -f -` |
| `helm template` | `helm template web ./charts/web \| kubectl apply -f -` | `helm template web ./charts/web --skip-tests \| kubectl annotate --local --overwrite -f - -o yaml <annotations> \| kubectl apply -f -` |
| kubectl commands in a script | `kubectl create namespace shop` | `kubectl create namespace shop --dry-run=client -o yaml \| kubectl annotate --local --overwrite -f - -o yaml <annotations> \| kubectl apply -f -` |

Here `<annotations>` is one `name=value` argument per annotation, as in the job below.

This puts the annotations on each object's own metadata and never on pod templates, so pods don't restart. Don't add them with kustomize's `commonAnnotations`. Kustomize copies those into every pod template, so `source-revision` and `deployed-by`, which change on every deploy, would restart every pod each time.

## A whole job

A `deploy-prod` job in `gitlab.com/acme/shop`'s `.gitlab-ci.yml`.

```yaml
deploy-prod:
  stage: deploy
  image: registry.gitlab.com/acme/platform/kubectl:1.34  # any image with kubectl and a shell
  script:
    # your cluster login goes here
    - |
      kubectl kustomize deploy/overlays/prod | kubectl annotate --local --overwrite -f - -o yaml \
        "setdrift.io/source-repo=$CI_PROJECT_URL" \
        "setdrift.io/source-path=deploy/overlays/prod" \
        "setdrift.io/source-branch=${CI_COMMIT_BRANCH:-$CI_MERGE_REQUEST_SOURCE_BRANCH_NAME}" \
        "setdrift.io/source-revision=${CI_MERGE_REQUEST_SOURCE_BRANCH_SHA:-$CI_COMMIT_SHA}" \
        "setdrift.io/deployed-by=$CI_JOB_URL" \
        | kubectl apply -f -
```

A failed render already fails the job. GitLab Runner turns on `pipefail` and `errexit` for each job's script wherever the shell has them, so the job needs no `shell:` setting like GitHub's.

## Many teams

Put the job in a CI/CD component or an `include:` template the platform team owns, and have each team's project include it. An included file is merged into the including project's pipeline before it runs, so its jobs get that project's variables, and `$CI_PROJECT_URL` names each team's own project, not the platform team's. [Many teams, one cluster](many-teams.md) has the other ways to roll it out.

## The GitLab agent for Kubernetes

The agent's CI access only gives the job a kube context. The job's own `kubectl` or `helm` still writes the resources, so they need the annotations like any other job's.

For GitOps, GitLab now uses Flux with the agent. Flux labels what it applies, so SetDrift shows those resources as `Flux <namespace>/<name>` with no annotations. The GitLab agent's own GitOps writes as `agentk`, so its resources show as applied by hand too.

## Check that it worked

After the next deploy, the resources carry the annotations.

```sh
kubectl get deployment web -n shop -o jsonpath='{.metadata.annotations}'
```

Export the cluster, and the summary counts them under `CI/CD` instead of `Unmanaged`.

```
  CI/CD      1  (deployed by a pipeline: setdrift.io/source-* annotations)
```

Each one shows as `CI/CD https://gitlab.com/acme/shop//deploy/overlays/prod`.

## See also

- [Pipeline resources showing as unmanaged](unmanaged-pipeline-resources.md)
- [Source annotations](source-annotations.md)
- [Script annotations](script-annotations.md), the same for GitHub Actions
- [Many teams, one cluster](many-teams.md)
