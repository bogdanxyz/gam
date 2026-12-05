# One bare cache store per mirror group

Sync status and remote-to-remote pushes are computed from bare git repos in `~/.cache/gam/stores/`, one per mirror group, with each member repo fetched by URL into its own `refs/gam/<repo-key>/` namespace (never `git remote add`). Sharing one object database per group makes ahead/behind counts and cross-host pushes free of extra downloads, while separate stores per group let fetches run in parallel without fighting over the same lock files.

## Considered Options

- Host compare APIs — cannot compare commits across GitHub and GitLab.
- One global store — simplest, but every fetch contends for the same `packed-refs` lock.
- One store per repo — cross-host comparisons would need copying objects between stores.
