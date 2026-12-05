# gam — git account manager (v1 design)

A terminal UI for Arch Linux that shows all of your GitHub and GitLab accounts as
one navigable tree (**account → repo → branch**), shows how each branch is in sync
with its mirror on the other host and with your local clone, and lets you
fast-forward branches, including across GitHub and GitLab.

This document records the decisions from the design interview (2026-12-05).

## Decisions

| # | Topic | Decision |
|---|-------|----------|
| 1 | Meaning of "merge" | A **local git fast-forward**: the target branch is moved to the source commit and pushed. If the target is not an ancestor of the source, gam refuses. Works across hosts. No conflict handling, no PR/MR creation in v1. |
| 2 | Interface | **Interactive full-screen TUI** (Bubble Tea). |
| 3 | Sync status | Two badges per branch: **mirror** (same-named branch in the same-named repo on another account/host) and **local** (your local clone). Computed from a local git cache, not host APIs. |
| 4 | Sign-in | **OAuth device flow** per account (`gam login github`), any number of accounts. Tokens in the **system keyring** (Secret Service: GNOME Keyring / KWallet). GitLab tokens refreshed automatically. Fallback: `gam login --token` (hidden prompt, PAT). Only repos each account **owns** are listed. |
| 5 | Stack | **Go + Bubble Tea + Lip Gloss**, shelling out to system `git`. Binary `gam`. PKGBUILD for `makepkg -si`. |
| 6 | Push vs merge | `p` = push the branch **under the same name** to whichever side is behind: the mirror, or the remote (from your local clone). `m` = mark source, move to target, `m` again → fast-forward target. **Never force-push.** Every action shows a confirm dialog with SHAs and commit count. Local→remote pushes use your normal git setup (SSH keys etc.); remote→remote moves use stored tokens. |
| 7 | Freshness | Cached first, refreshed in background. Repo lists cached on disk; branches are read from the cache store instantly and re-fetched when a repo is expanded (max 4 fetches at once). `r` refresh node, `R` refresh everything. Stale badges drawn dimmed. Cache in `~/.cache/gam/`. Affected repo re-fetched after every action. |
| 8 | Local clones | Scan `scan_roots` (default `~/Projects`, depth 3) and match **every** remote URL (SSH or HTTPS) to your repos. Manual `[local]` mappings override. Duplicate clones: first wins, row shows "2 clones". gam never clones. |
| 9 | Tree | Top level = accounts. Mirrored repos appear under both accounts. Archived repos and forks hidden; `.` toggles. Repos sorted by last push; default branch first, then by commit date. `/` live filter, `?` help, `q` quit, no mouse. |
| 10 | Quality | Git layer and sync logic built test-first against temporary bare repos (`file://`). Host APIs behind a `Host` interface with fakes; real clients smoke-tested manually. Errors never crash: per-repo `✗` (`e` shows reason), push rejections shown in the status bar, expired accounts flagged "re-login needed". |

## Badges

Badges are always relative to the row's own branch.

| Badge | Mirror column (`⇄`) | Local column (`L`) |
|-------|---------------------|--------------------|
| `✓` | identical on the mirror | local clone identical |
| `↑n` | this side is *n* commits ahead of the mirror → `p` pushes here → mirror | local clone is *n* ahead of this remote → `p` pushes local → remote |
| `↓n` | mirror is *n* ahead → `p` pushes mirror → here | remote is *n* ahead of local (gam does not pull) |
| `⚠` | diverged (refused) | diverged (refused) |
| `+` | branch missing on the mirror → `p` creates it | branch missing locally |
| `—` | no mirror repo | no local clone |

## Config

`~/.config/gam/config.toml` (written by `gam login`, editable by hand):

```toml
scan_roots = ["~/Projects"]

[oauth]                       # OAuth client IDs (public, not secrets) per host
"github.com" = "Ov23li..."
"gitlab.com" = "a1b2c3..."

[[account]]
id = "github.com/alice"
kind = "github"               # github | gitlab
base_url = "https://github.com"
user = "alice"

[[mirror]]                    # optional: pair repos whose names differ
repos = ["github.com:alice/foo", "gitlab.com:alice/foo-mirror"]

[local]                       # optional: override clone discovery
"github.com:alice/bar" = "~/code/bar"
```

Tokens are **never** in this file; they live in the keyring under service `gam`,
key = account id.

## Architecture

```
cmd/gam             entry point: TUI (default), login, logout, accounts
internal/config     TOML config load/save, repo refs
internal/auth       device flow, PAT login, keyring token store, refresh
internal/hosts      Host interface; GitHub + GitLab REST clients (owned repos, whoami)
internal/gitstore   git runner, per-group bare cache stores, fetch, ahead/behind, push
internal/localscan  remote-URL normalisation and clone discovery
internal/core       engine: accounts, repos, mirror groups, badges, action planning/execution
internal/tui        Bubble Tea model
```

**Cache stores.** Each mirror group (repos with the same name, or a `[[mirror]]`
entry) gets one bare repo at `~/.cache/gam/stores/<group>.git`. Each member repo
is fetched with an explicit URL and refspec into its own namespace
`refs/gam/<repo-key>/heads/*`; the local clone goes into `refs/gam/local/heads/*`.
Because all sides share one object database, ancestry checks and remote→remote
pushes need no extra downloads. A merge across groups first fetches the source
branch into the target's store. Each store has a lock; different stores fetch in
parallel.

**Credentials for git.** Remote→remote operations run git with
`-c credential.helper=` (disables your helpers) and an inline helper that reads
the token from the `GAM_GIT_TOKEN` environment variable — tokens never appear in
process arguments, on disk, or in `~/.gitconfig`. `GIT_TERMINAL_PROMPT=0` always.
Pushes from local clones use your own git config; SSH runs with `BatchMode=yes`
(unless you set `GIT_SSH_COMMAND`) so a passphrase prompt can't hijack the TUI —
load your key into `ssh-agent` first.

**Safety.** Every push is a plain (non-force) push of an explicit SHA, after gam
has checked `merge-base --is-ancestor`; the server rejects anything that raced.

## v0.2 additions (2026-12-05)

Built on the same rules: everything is a fast-forward, nothing is ever force-pushed,
and every change goes through a confirm dialog (or `-y` on the CLI).

| Feature | TUI | CLI |
|---|---|---|
| Sync a whole repo with its mirror (diverged branches skipped) | `s` | `gam sync REPO` / `--all` |
| Create a mirror repo on another account and push every branch | `M` | `gam mirror REPO ACCOUNT` |
| Clone over HTTPS, authenticated through gam | `c` | `gam clone REPO` |
| Fast-forward the local clone from the remote | `u` | `gam pull REPO@BRANCH` |
| Create a remote branch from another | `b` | `gam branch REPO@FROM NEW` |
| Delete a remote branch (never the default; warns about unmerged commits) | `D` | `gam delete-branch REPO@BRANCH` |
| Branch details: commits that differ from mirror and clone | `d` | `gam status --json` |
| Fetch everything, "needs attention" filter and counts | `F`, `!` | `gam status --fetch --dirty` |
| Open in browser / copy clone URL | `o`, `y` | `gam open REPO[@BRANCH]` |
| Scriptable status | — | `gam status [--json]` |
| Gitea / Forgejo / Codeberg accounts (token login) | — | `gam login gitea` |
| Collaborator, organisation and group repos | — | `include = "all"` per account |
| Hide repos by pattern; choose where clones go | — | `ignore = [...]`, `clone_dir` |
| git credential helper using gam's tokens (ADR 0004) | — | `gam credential`, `gam setup-git` |
| Health check: tools, tokens, SSH keys per host | — | `gam doctor` |

## Still out of scope (candidates)

Real merges with conflict resolution · PR/MR creation · force push ·
comparison with the default branch · mouse support · GitHub Enterprise device login.
