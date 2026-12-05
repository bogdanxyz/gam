# Merge means fast-forward only, done locally

"Merge" in gam moves the target branch forward to the source commit and pushes it; if the target is not an ancestor of the source, gam refuses. We do this locally (not through the GitHub/GitLab merge APIs) because only a local git operation can move commits between GitHub and GitLab, and we restrict it to fast-forwards so v1 never has to resolve conflicts or create merge commits.

## Considered Options

- Opening a PR/MR via the host API — cannot cross hosts.
- Server-side merge via API — cannot cross hosts either.
- Full local merge with conflict resolution — deferred to v2.
