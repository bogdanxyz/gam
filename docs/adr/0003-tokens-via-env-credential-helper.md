# Tokens reach git through an inline credential helper and an env var

Remote-to-remote git commands run with `-c credential.helper=` followed by an inline helper that prints `$GAM_GIT_TOKEN`, rather than embedding tokens in URLs or writing them to git config. This keeps tokens out of process arguments, `.git/config` and the user's credential store, and the empty helper stops the user's own helpers from answering with the wrong account's credentials when several accounts share a host.
