# gam doubles as a git credential helper

`gam credential get` answers git's HTTPS credential requests with the token gam already holds, picking the account by the URL's owner (`credential.useHttpPath`) when one host has several accounts. Clones made by gam are configured to use it, and `gam setup-git` can enable it globally. We chose this over asking users to set up SSH keys per host and account because SSH cannot pick between two accounts on the same host without per-host aliases, while the path-based helper can — and the tokens are already in the keyring.

## Considered Options

- SSH only — needs a key uploaded per account and `Host` aliases in `~/.ssh/config` for multiple accounts on one host.
- Writing tokens into remote URLs — leaks them into `.git/config` and shell history.
