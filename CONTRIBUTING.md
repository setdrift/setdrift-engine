# Contributing

Thanks for helping with the SetDrift CLI. Bug reports, ideas, docs fixes and code are all welcome. Everyone who takes part follows the [code of conduct](CODE_OF_CONDUCT.md).

## Where to start

| You have | Do this |
|---|---|
| A bug | Open an issue with the **Something's wrong** form. Give the `setdrift version`, the platform and the command you ran. |
| An idea or a new feature | Open an issue with the **An idea** form first, so the approach is agreed before you write code. |
| A security problem | Report it privately, never in an issue. See [SECURITY.md](.github/SECURITY.md). A secret value in SetDrift's output counts. |
| A docs fix or a small bug fix | Open a pull request. |

## What SetDrift never does

Two rules hold for every change, and a pull request that breaks either can't merge.

- **It never changes a cluster -** The CLI only reads. `setdrift verify` applies with server-side dry-run, and export's one create call is a SelfSubjectRulesReview, a question about its own permissions that the API server doesn't store.
- **It never stores, prints or moves a secret value -** A Secret's data is dropped right after it is read. See [Secrets](docs/cli/secrets.md).

## Set up

You need Go (the version in [go.mod](go.mod)), make, git, and [gitleaks](https://github.com/gitleaks/gitleaks) for the secret scan (`brew install gitleaks`).

```sh
git clone https://github.com/setdrift/setdrift-engine.git
cd setdrift-engine
make hooks   # the secret scan before every commit and push, once per clone
make build   # bin/setdrift
make test
```

The module path is `setdrift.io/setdrift-engine`, not the GitHub path. See [Go import path](docs/contributing/vanity-import.md).

## Make a change

| After you change | Run |
|---|---|
| Any code | `make test` and `make lint` |
| Output on purpose | `make golden`, then read the diff of `testdata/` to check only what you meant changed |
| A flag or a command | `make docs`, then fill in each part it marks `<!-- write this -->` in `docs/cli/commands/` |
| `proto/` | `make generate` |
| A dependency | `make notices` |

[Development](docs/contributing/development.md) has every make target, the golden and race tests, and how the secret scan works.

## What a pull request needs

- **A test -** One that fails on the old code. A normalization rule or a bug in what an export holds gets a golden case in `testdata/corpus/`.
- **One change -** A small pull request is reviewed sooner. Split a refactor from the change that needs it.
- **Docs -** A change people see updates its page in `docs/` in the same pull request. Docs use sentence case and American spelling, and examples use realistic names like `github.com/acme/shop` and the `shop` namespace, never placeholders like foo and bar.
- **No secrets or personal data -** Credentials, email addresses, account, subscription, tenant and project IDs never go in code, tests or docs. Use the placeholders the secret scan allows, like `111122223333` and `example.com`. Commits need a GitHub no-reply address, `git config user.email ID+username@users.noreply.github.com`.
- **Code comments -** Each file starts with a comment saying what it's there for and ends with the license footer, which `make lint` checks. Copy them from a file beside yours.
- **The template -** Fill in the pull request template. It asks what changed as someone using `setdrift` sees it, why, and how it's proven.

CI runs the tests, the linters, the secret scan and govulncheck on every pull request, and the installers on Linux, macOS and Windows. A maintainer reviews and merges it, and it ships in the next release. See [Releasing](docs/contributing/releasing.md).

## License

SetDrift is under the [Apache License 2.0](LICENSE). By section 5 of that license, what you contribute is under it too.
