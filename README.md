# gam — git account manager

A terminal UI (and CLI) that shows all your GitHub, GitLab and Gitea/Codeberg accounts as one tree
(**account → repo → branch**), shows whether each branch matches its **mirror**
on the other host and your **local clone**, and fast-forwards branches with one
key, including from GitHub to GitLab and back. It never force-pushes.

```
gam  2 accounts   ? help
▾ github.com/alice  2 repos
  ▾ alice/foo  ⇄ gitlab.com:alice/foo  L ~/Projects/foo
        main     183f2c2  2h    ⇄ ↑1      L ✓
      ◆ feat     bf93bde  3d    ⇄ +       L ↑2
  ▸ alice/dotfiles
▾ gitlab.com/alice  1 repo
  ▸ alice/foo  ⇄ github.com:alice/foo  L ~/Projects/foo
```

Design and decisions: [DESIGN.md](DESIGN.md) · vocabulary: [GLOSSARY.md](GLOSSARY.md) · [ADRs](docs/adr/).

## Install (Arch Linux)

```bash
makepkg -si
```

Needs `git`, plus a Secret Service keyring for tokens: **gnome-keyring** (GNOME
and most other desktops) or **kwallet** (KDE). Without a desktop session, see
[Troubleshooting](#troubleshooting).

## Add your accounts

Each account is signed in once. Repeat `gam login` for every account, for
example two GitHub accounts and one GitLab account. Every account then shows
in the tree together; there's no switching between them.

### Option A: browser login (OAuth device flow)

This needs a one-time OAuth app per host. It's free, takes about 2 minutes,
and no secret is involved.

**GitHub:** go to <https://github.com/settings/applications/new>
- Application name `gam`, Homepage URL `https://github.com`, callback URL `http://127.0.0.1/` (not used)
- tick **Enable Device Flow** → Register → copy the **Client ID**

**GitLab:** go to <https://gitlab.com/-/user_settings/applications> → Add new application
- Name `gam`, Redirect URI `http://127.0.0.1/` (not used)
- **untick Confidential**
- scopes `read_api`, `read_user`, `write_repository` → Save → copy the **Application ID**

Then sign in:

```bash
gam login github --client-id <Client ID>
```

```bash
gam login gitlab --client-id <Application ID>
```

gam opens the login page and shows a code. Sign in **as the account you want
to add**, enter the code, and approve. The client ID is saved, so later
accounts only need `gam login github`. To add a second GitHub account, sign
out of the first one in your browser (or use a private window), then run
`gam login github` again.

### Option B: personal access token

```bash
gam login github --token
```

```bash
gam login gitlab --token
```

Token scopes:
- **GitHub:** classic token with `repo` and `workflow`. A fine-grained token
  needs Contents read/write and Metadata read.
- **GitLab:** `read_api`, `read_user` and `write_repository`.

For self-hosted GitLab, add `--base-url https://gitlab.example.com`.

### Manage accounts

```bash
gam accounts
```

```bash
gam logout github.com/alice
```

Tokens live only in your keyring, under the service name `gam`. The config
file `~/.config/gam/config.toml` never contains them.

## Use it

```bash
gam
```

The keys that work for the selected row are always listed at the bottom of
the screen (hide the list in settings). Press `?` for all of them.

**Moving around**

| Key | Action |
|-----|--------|
| `↑↓` / `jk`, `pgup/pgdn`, `g/G` | move |
| `enter` / `→` | open or close an account or repo (opening fetches it in the background) |
| `←` | close / jump to parent |
| `/` | filter repos and branches |
| `.` | show archived repos and forks |
| `!` | show only repos that **need attention** (press `F` first to fetch everything) |
| `r` / `R` / `F` | refresh this row / refresh everything / fetch every repo |
| `d` | **details**: the commits that differ from the mirror and your clone, plus recent history |
| `o` / `y` | open in the browser / copy the clone URL |
| `e` | show the error on a row marked `✗` or `!` |
| `S` | **settings**: show hidden repos, fetch on start, hotkey legend, new-mirror visibility, clone folder, scanned folders, which repos each account lists |
| `?` / `q` | help / quit |

**Changing things.** Every action shows a confirm dialog first, and gam only
ever fast-forwards.

| Key | Action |
|-----|--------|
| `p` | **push**: bring the same-named branch up to date on whichever copy is behind (the mirror, or the remote from your local clone) |
| `u` | **pull**: fast-forward the branch in your local clone (uncommitted work is kept) |
| `m` | **merge**: mark a source branch, move to any target branch (any repo, any host), press `m` again |
| `s` | **sync**: push every branch of the repo and its mirror in one go; diverged branches are skipped and listed |
| `M` | **mirror**: create the repo on another account (private if the original is) and push every branch |
| `c` | **clone** into `clone_dir` over HTTPS, authenticated through gam (no SSH key needed) |
| `b` | create a **new branch** on the remote from the selected one |
| `D` | **delete** the remote branch. Never the default branch; warns about commits not on it |
| `v` | make the repo **private or public** (each repo row says which it is) |

### Badges

`⇄` is the mirror, meaning the repo with the same name on your other account
or host. `L` is your local clone.

| | meaning |
|---|---|
| `✓` | identical |
| `↑n` | this side is *n* commits ahead (`p` pushes it over) |
| `↓n` | the other side is *n* ahead (for `⇄`, `p` brings it here; for `L`, press `u`) |
| `⚠a/b` | diverged. gam refuses; resolve it in a terminal |
| `+` | the branch doesn't exist on the other side (`p` creates it on the mirror) |
| `—` | no mirror / no local clone |
| `≠n` (on a repo) | *n* branches need attention |

Dimmed badges are from the cache and haven't been refreshed in this session yet.

## Command line and scripts

Everything in the TUI also works as a command. A repo can be named as
`github:owner/name`, `owner/name` or a unique name, and `@branch` defaults to
the default branch. Add `-y` to skip the confirmation (for scripts).

```bash
gam status --fetch --dirty            # what needs attention, live
gam status --json                     # machine-readable
gam push gma@main                     # update whichever copy is behind
gam pull gma@main                     # fast-forward ~/Projects/gma
gam merge github:me/app@feat gitlab:me/app@main
gam sync --all -y                     # level every mirrored repo
gam mirror gma codeberg.org/me        # create + push a third copy
gam clone dotfiles
gam branch gma@main release/1.0
gam delete-branch gma@old-experiment
gam open gma@main
gam visibility gma private
gam doctor                            # check tools, tokens and SSH keys
```

### Plain git over HTTPS with gam's tokens

gam is also a git credential helper. Clones made with `c` / `gam clone`
already use it. To make every HTTPS `git push` and `git pull` for your
accounts' hosts use gam's tokens, without SSH keys, run:

```bash
gam setup-git --apply
```

With several accounts on one host, gam picks the account whose username
matches the repo's owner in the URL. Run `gam setup-git` without `--apply` to
see the exact git config first.

## Configuration

`~/.config/gam/config.toml` is written by `gam login`. You can edit it by hand:

```toml
scan_roots = ["~/Projects", "~/work"]   # where to look for local clones (3 levels deep)
clone_dir  = "~/Projects"               # where `c` clones to (default: first scan root)
ignore     = ["github:me/old-*", "gitlab:me/scratch"]   # hide repos (glob patterns)

[[account]]
id = "github.com/me"
# ...
include = "all"     # also list collaborator, organisation and group repos (default: "owned")

[[mirror]]          # pair repos whose names differ
repos = ["github:me/foo", "gitlab:me/foo-mirror"]

[local]             # point a repo at a clone the scan can't find
"github:me/bar" = "~/code/bar"
```

The cache lives in `~/.cache/gam/` and can be deleted at any time.

### Gitea, Forgejo and Codeberg

```bash
gam login gitea --token                                   # codeberg.org
gam login gitea --token --base-url https://git.example.com
```

Create the token under *Settings → Applications* with **repository: Read and
Write** and **user: Read**.

## Troubleshooting

Start with:

```bash
gam doctor
```

It checks git, the keyring, every token, and whether each host accepts your
SSH key, and it says how to fix whatever it finds.

- **`keyring: … secret service`**: no keyring is running. Install and start
  `gnome-keyring` (or `kwallet`), and make sure your session unlocks it at
  login. On a bare TTY or over SSH you can run
  `dbus-run-session -- sh -c 'echo -n pw | gnome-keyring-daemon --unlock; gam'`.
- **Pushing from a local clone fails with `Permission denied (publickey)`**:
  either the host doesn't have your SSH key (`gam doctor` links the page to
  add it), or the key has a passphrase and isn't loaded. gam runs SSH in batch
  mode so it can't take over the screen with a prompt, so run `ssh-add` first.
  Alternatively, switch the clone to HTTPS and run `gam setup-git --apply`.
- **GitLab says 403 when creating a mirror (`M`)**: the token needs the `api`
  scope to create projects. Make a new token with `api` added and run
  `gam login gitlab --token`, or create the project in the browser and press
  `p`/`s`.
- **Account shows `✗ re-login needed`**: the token was revoked or expired. Run
  `gam login github` (or `gitlab`) again.
- **GitHub rejects a push that touches `.github/workflows`**: the token needs
  the `workflow` scope. The OAuth login requests it; a personal token must
  include it.

## Development

```bash
go test ./...
```

The git layer and sync logic are tested against temporary bare repositories;
no network access is needed.
