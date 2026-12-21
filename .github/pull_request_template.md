<!-- Thanks for the pull request. CONTRIBUTING.md has the setup and what a pull request needs. -->

## What changed

<!-- What changed, as someone using setdrift sees it. A paragraph, or a list
     when it's several separate changes. -->

## Why

<!-- What was wrong or missing. For a bug, where it was found, or "Fixes #N". -->

## How it's proven

<!-- The test, and whether it failed on the old code, or the run it was
     measured on. -->

## What breaks

<!-- What breaks, and what to do about it. Otherwise what doesn't change:
     "No behavior change", "Output is unchanged, except ...". -->

## Related

<!-- How it relates: held for vX.Y.Z, builds on #N, pairs with setdrift.io #N,
     from main (#N) for vX.Y, replaces #N, what's still to come. Delete if none. -->

## Checklist

- [ ] `make test` and `make lint` pass
- [ ] Output changed on purpose: I ran `make golden` and read the diff
- [ ] A flag or command changed: I ran `make docs` and filled in each part it marked
- [ ] A change people see: its page in `docs/` is updated
- [ ] No secret values, personal data or account, subscription, tenant or project IDs
- [ ] SetDrift still never changes a cluster and never stores, prints or moves a secret value
