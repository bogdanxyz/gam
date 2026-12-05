# gam — git account manager

A terminal UI that shows all your GitHub and GitLab accounts as one tree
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

| Key | Action |
|-----|--------|
| `↑↓` / `jk` | move |
| `enter` / `→` | open or close an account or repo (opening fetches it in the background) |
| `←` | close / jump to parent |
| `p` | **push**: bring the same-named branch up to date on whichever side is behind (the mirror, or the remote from your local clone) |
| `m` | **merge**: mark a source branch, move to any target branch (any repo, any host), press `m` again → fast-forward |
| `r` / `R` | refresh this row / everything |
| `/` | filter repos and branches · `.` show archived repos and forks |
| `e` | show the error on a row marked `✗` or `!` |
| `?` | help · `q` quit |

Every push and merge shows a confirm dialog with the commits and SHAs before
anything happens.

### Badges

`⇄` is the mirror, meaning the repo with the same name on your other account
or host. `L` is your local clone.

| | meaning |
|---|---|
| `✓` | identical |
| `↑n` | this side is *n* commits ahead (`p` pushes it over) |
| `↓n` | the other side is *n* ahead (for `⇄`, `p` brings it here; for `L` you need to `git pull` yourself) |
| `⚠a/b` | diverged. gam refuses; resolve it in a terminal |
| `+` | the branch doesn't exist on the other side (`p` creates it on the mirror) |
| `—` | no mirror / no local clone |

Dimmed badges are from the cache and haven't been refreshed in this session yet.

## Configuration

`~/.config/gam/config.toml` is written by `gam login`. You can edit it by hand:

```toml
scan_roots = ["~/Projects", "~/work"]   # where to look for local clones (3 levels deep)

[[mirror]]                              # pair repos whose names differ
repos = ["github:alice/foo", "gitlab:alice/foo-mirror"]

[local]                                 # point a repo at a clone the scan can't find
"github:alice/bar" = "~/code/bar"
```

The cache lives in `~/.cache/gam/` and can be deleted at any time.

## Troubleshooting

- **`keyring: … secret service`**: no keyring is running. Install and start
  `gnome-keyring` (or `kwallet`), and make sure your session unlocks it at
  login. On a bare TTY or over SSH you can run
  `dbus-run-session -- sh -c 'echo -n pw | gnome-keyring-daemon --unlock; gam'`.
- **Pushing from a local clone fails with `Permission denied (publickey)`**:
  gam runs SSH in batch mode so it can't take over the screen with a
  passphrase prompt. Run `ssh-add` first.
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
