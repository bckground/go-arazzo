# Caching strategy

The `actions/cache` action does partial cache key matches. According to the docs, these are the rules:

> The cache action first searches for cache hits for key and the cache version in the branch containing the workflow
> run. If there is no hit, it searches for restore-keys and the version. If there are still no hits in the current
> branch, the cache action retries same steps on the default branch.

GitHub also imposes restrictions on accessing caches:

> Workflow runs can restore caches created in either the current branch or the default branch (usually main). If a
> workflow run is triggered for a pull request, it can also restore caches created in the base branch, including base
> branches of forked repositories.

We have the `main` branch create a new cache on every commit. This means a new cache is created on every merged PR. We
then have all other branches restoring those caches through partial cache key matches. While most caching strategies
focus on caching go modules, the build cache is severely more expensive to rebuild from scratch.
