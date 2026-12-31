# Handle secrets

`setdrift export` lists Secrets through the Kubernetes API with your credentials, so their values reach the machine running it. SetDrift holds each value in memory only and replaces it as the list arrives, before any other step sees it, so Secret values never reach an export, a snapshot, the terminal or an upload. Outside Secrets, it also replaces values that look like credentials. That second check is best effort. A credential it misses is kept as it is, so keep credentials in Secrets.

## What SetDrift replaces

| Where | What happens |
|---|---|
| A Secret's `data` and `stringData` | Every value becomes `SETDRIFT_REDACTED`, whatever it holds. The key names are kept |
| Keys only a controller wrote, like Argo CD's generated passwords | Left out, since the controller writes them again in a new cluster |
| Image pull secrets | Valid JSON placeholders that keep none of the value, not even the registry names |
| Service account tokens | Removed, as the token controller writes them |
| `last-applied-configuration` | Removed from every object |
| A value in any other object, in a known credential format | Replaced (see the list below) |
| A value in any other object, under a secret-like name | Replaced when the name holds a word like password, passwd, pwd, secret, token, apikey, credential, privatekey, passphrase, kubeconfig, bearer, authorization, pat, jwk or otp, seed as the last word, or a pair like api key, access key, private key or secret key |
| A field of protected settings in any other object, like `protectedParameters` or `protectedSettings` | Every value under the field is replaced, whatever its name. The key names are kept |
| A GKE BackendConfig's IAP client secret and Cloud CDN signing keys (`spec.iap.oauthclientCredentials.clientSecret`, `spec.cdn.signedUrlKeys[].keyValue`) | Replaced, whatever the value looks like, since the API holds them in plain text. The rest of the BackendConfig is kept |
| `aks.clusterconfig.azure.com` and `clusterconfig.azure.com` | Not read at all. Their ExtensionConfigs and FluxConfigs hold the protected settings and Git credentials Azure sends the cluster |
| `tap.linkerd.io` | Not read at all. It streams live requests, which aren't configuration |

The [agent](../agent/index.md) never reads Secrets, and redacts what it does read the same way before a snapshot leaves the cluster. SetDrift ingest checks each upload again with rules of its own. A value under a secret-like name is replaced before the snapshot is stored, and a value in a known credential format holds back the whole snapshot, which isn't stored.

### Known credential formats

Private keys (PEM), AWS access keys, JSON web tokens, URLs with a password or a token as the user name, GitHub tokens (classic and fine-grained), GitLab tokens, Slack tokens and webhook URLs, Google API keys, Stripe live keys, npm tokens, SendGrid keys, Anthropic and OpenAI API keys, SetDrift API tokens, Azure storage account keys, and a password, secret, token or key assigned in a config file.

### What it can miss

- A credential under a name without one of the words above
- A credential in a format that isn't on the list
- A credential inside binary data

A credential it misses is written as it is wherever the export or snapshot goes, whether that is your disk, your Git repository, your bucket, or SetDrift when the agent sends there.

A newer version can catch what an older one missed. To find the credentials left in exports and snapshots an older version wrote, run [`setdrift snapshot scan`](commands/snapshot-scan.md) on them.

If you find a credential SetDrift should have caught, report it as a security issue (see [SECURITY.md](https://github.com/setdrift/setdrift-engine/security/policy)).

### Keys that look like secrets

Some keys look like credentials themselves, like an annotation named with a long random token. SetDrift shows each such key as a stand-in, like `redacted-key-482913`, in everything it prints and in every README, RESTORE.md, report and finding it writes. The manifests keep the key as the cluster has it, so they still apply, and so do the files SetDrift reads back, like `translate-decisions.yaml` and `.setdrift-export`, which hide the key only in their text for people.

A stand-in is made from the cluster's name and its kube-system Namespace's ID. So one key has the same stand-in in a cluster's export, its translations and `setdrift verify`, and a different one in another cluster's. `setdrift diff` makes its stand-ins from both snapshots and when each was taken, so two diffs of different snapshots show one key with different stand-ins. When an export's `.setdrift-export` can't be read, the stand-ins are made from the cluster's directory name instead.

## What an export writes for Secrets

- Secrets, and any other resource holding what looks like a secret value (a password in an env var or a config file), are written under `redacted/` for reference only, with the values replaced by `SETDRIFT_REDACTED`. Applying them would overwrite the real values, so no `kustomization.yaml` lists them, and the `.yaml.redacted` extension keeps `kubectl apply -R`, Argo CD and Flux from picking them up. The export's README names the resources other than Secrets held back this way, and where their values are: move those values into Secrets, and the next export includes them.
- A workload whose only secret values are in its containers' env vars, command or args is still applied. Each value moves to a new Secret named `<workload>-<kind>-secrets`, written under `redacted/` with placeholders, and the workload reads it with `valueFrom.secretKeyRef` (an args item becomes `$(SETDRIFT_ARGS_<n>)` and a command item becomes `$(SETDRIFT_COMMAND_<n>)`, where `<n>` is the item's place in the list, counting from 0). Create that Secret before the workload's Pods start. RESTORE.md's command copies the values from the source workload straight to the new cluster. A value that uses `$(VAR)` or `$$` doesn't move, since Kubernetes expands those only in a literal value and not in one read from a Secret, so its workload is written under `redacted/` for reference only.
- Secret keys only a controller wrote (Argo CD's generated passwords, a webhook's certificate) are left out altogether: the controller writes them again in a new cluster.
- For each redacted Secret, `external-secrets/` has an ExternalSecret that has External Secrets Operator read the values from a secret manager, covering only the keys a person or tool wrote (merged into the Secret a controller creates, with `creationPolicy: Merge`). They use the `external-secrets.io/v1` API, which needs External Secrets Operator 0.16.0 or later. They reference a store named `secret-store`; its README has example stores for AWS, Azure Key Vault, Google Secret Manager and Vault. Which secret manager, and how remote keys are named: see [Secret managers](#secret-managers).
- SetDrift doesn't copy Secret values. You put them in your secret manager yourself. RESTORE.md lists each remote secret and its keys, and on AWS gives the commands that create them, with each value left for you to fill in.

## Secret managers

The ExternalSecrets name a store (`secret-store`, or `--secret-store`), not a provider, so they work with any secret manager External Secrets Operator supports. `--external-secrets` sets the rest:

| Value | Secret manager | Remote keys |
|---|---|---|
| `auto` (default) | AWS Secrets Manager on a cluster on AWS or EKS, else `generic` | as below |
| `generic` | Any: the store README has examples for Azure Key Vault, Google Secret Manager, HashiCorp Vault and AWS | `<cluster>/<namespace>/<name>` |
| `aws-secrets-manager` | AWS Secrets Manager | `<cluster>/<namespace>/<name>` |
| `aws-parameter-store` | AWS Systems Manager Parameter Store | `/<cluster>/<namespace>/<name>` (parameter names are paths) |
| `none` | No ExternalSecrets are written | |

`--secret-key-template` names the remote keys: a Go template with `.Cluster`, `.Namespace` and `.Name`, checked before anything is read.

> **Azure Key Vault and Google Secret Manager do not allow `/` in secret
> names**, so the default keys fail there. Use dashes:
>
> ```sh
> setdrift export --external-secrets generic --secret-key-template '{{.Cluster}}-{{.Namespace}}-{{.Name}}'
> ```
>
> Azure allows letters, digits and dashes only (no `_` or `.` in names);
> Google also allows underscores.
