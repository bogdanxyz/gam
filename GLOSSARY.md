# gam

gam shows every **Account** you have on GitHub, GitLab and Gitea-style hosts as one tree and moves **Branches** between hosts without ever rewriting history.

## Language

### Where things live

**Host**:
A git hosting service instance, identified by its domain (github.com, gitlab.com, codeberg.org, or a self-hosted GitLab/Gitea/Forgejo).
_Avoid_: provider, forge, server

**Account**:
One signed-in identity on a **Host**; several **Accounts** may exist on the same **Host**.
_Avoid_: user, profile, login

**Repo**:
A repository an **Account** owns (or, with `include = "all"`, can access), named `<host>:<owner>/<name>`.
_Avoid_: project, repository (in UI text)

**Branch**:
A named head inside a **Repo**.
_Avoid_: ref, head

**Local clone**:
A checkout on disk whose remotes point at a **Repo**.
_Avoid_: working copy, checkout

### Sync

**Mirror group**:
The set of **Repos** on different **Accounts** that are meant to hold the same history, matched by name unless paired explicitly.
_Avoid_: pair, twin

**Mirror**:
The other **Repo** in a **Repo**'s **Mirror group**.

**Sync status**:
How a **Branch** relates to the same-named **Branch** in its **Mirror** and in its **Local clone**: identical, ahead, behind, diverged, or missing.
_Avoid_: diff, state

**Needs attention**:
A **Repo** with at least one **Branch** whose **Sync status** is not identical (ignoring branches simply not checked out locally).
_Avoid_: dirty, out of date

**Diverged**:
Both sides have commits the other lacks; gam refuses to act on a diverged **Branch**.
_Avoid_: conflicted

### Actions

**Push**:
Bringing the same-named **Branch** on the side that is behind up to date — on the **Mirror** or on the **Repo** from the **Local clone**.
_Avoid_: mirror (as a verb)

**Pull**:
Fast-forwarding a **Branch** in the **Local clone** to the **Repo**'s copy.
_Avoid_: update, fetch

**Sync**:
A **Push** of every **Branch** of a **Repo** and its **Mirror** at once; **Diverged** branches are left out.
_Avoid_: mirror (as a verb), replicate

**Merge**:
Fast-forwarding a chosen target **Branch** to a chosen source **Branch**, on any **Repos** and **Hosts**; never creates a merge commit.
_Avoid_: PR, MR, merge request
