# Leads as their own user on macOS (`leads.user`)

A project's lead is a Claude Code session on fleetd's machine. Without `leads.user` it runs as fleetd's own user, and
can do anything fleetd can: read the operator's token, write `fleet.db` directly, and see what fleetd runs. fleetd
warns about this on every start and in `fleetctl status`. With `leads.user`, each lead runs as an OS user of its own
that can reach none of it.

Everything fleetd does for a lead then runs as that user through `sudo -n -u <user> -H`:

- the lead's pane command, in a login shell of that user's, with that user's `HOME`, no `TMUX` (the desk's tmux server
  is fleetd's and its socket is not theirs to reach), and only the lead's own environment;
- finding the lead's Claude Code session, in that user's `~/.claude/sessions`;
- a message to the lead: the relay's one-shot `claude -p` runs as that user, from their home, so it reaches their
  sessions and only theirs;
- installing the `fleet-lead` skill, into that user's `~/.claude/skills`.

The names below are examples: fleetd runs as `op`, whose home is `/Users/op`, and the lead's user is `fleet-lead`.

## 1. Create the user

As an administrator:

```sh
sudo sysadminctl -addUser fleet-lead -fullName "Fleet lead" -shell /bin/zsh -home /Users/fleet-lead -password -
sudo createhomedir -c -u fleet-lead
sudo chmod 700 /Users/fleet-lead
```

`-password -` asks for the password on the terminal. The user never logs in at the login window; hide it with
`sudo dscl . create /Users/fleet-lead IsHidden 1`. Do not make it an administrator.

## 2. Let fleetd's user run as it, and only as it

```sh
sudo visudo -f /etc/sudoers.d/fleet-lead
```

with exactly:

```
Defaults:op use_pty
op ALL=(fleet-lead) NOPASSWD: ALL
```

`op` is fleetd's user. The rule lets `op` run anything as `fleet-lead`, never as root or anyone else. Check it:

```sh
sudo -n -u fleet-lead -H -- /bin/sh -c 'id -un; echo $HOME'   # as op: prints fleet-lead and /Users/fleet-lead
```

fleetd runs the same check at startup and refuses to start when it fails.

## 3. The lead's own Claude login

The lead uses its own subscription login, kept in its own home. Install Claude Code for it and log in once, as it:

```sh
sudo -u fleet-lead -H -i
curl -fsSL https://claude.ai/install.sh | bash        # installs to ~/.local/bin
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.profile
. ~/.profile && claude /login
exit
```

The lead's pane runs `claude` from a `/bin/sh` login shell, which reads `~/.profile`: `claude` must be on the `PATH`
set there. `fleetctl` must be too (copy it to `/usr/local/bin`, or into `~/.local/bin` of the user).

## 4. File permissions

fleetd refuses to start if `fleet-lead` can read any of these, so make them `op`'s alone:

```sh
chmod 700 ~/.karmax/fleet                        # the state dir, with fleet.db
chmod 600 ~/.karmax/fleet/fleet.db ~/.karmax/.env
chmod 600 ~/.karmax/fleet/operator.token
```

Every user `sysadminctl` makes is in the group `staff`, so the two get a group of their own:

```sh
sudo dseditgroup -o create fleet-code
sudo dseditgroup -o edit -a op -t user fleet-code
sudo dseditgroup -o edit -a fleet-lead -t user fleet-code
```

The leads' tokens go in `leads.token_dir`, which fleetd writes and the lead's user reads (each file is mode 0640,
group-readable):

```sh
sudo mkdir -p /Users/Shared/fleet-leads
sudo chown op:fleet-code /Users/Shared/fleet-leads
sudo chmod 750 /Users/Shared/fleet-leads
```

The lead works in the project's repo under fleetd's code directory, so it needs to read and write there, in the same
group, keeping new files in it:

```sh
sudo chgrp -R fleet-code /Users/op/code/shop
chmod -R g+rwX /Users/op/code/shop
find /Users/op/code/shop -type d -exec chmod g+s {} +
git -C /Users/op/code/shop config core.sharedRepository group
sudo -u fleet-lead -H git config --global --add safe.directory /Users/op/code/shop
```

`/Users/op` must let the lead's user through to the code directory (`chmod o+x /Users/op`, or `+a` an ACL for
`fleet-lead` with `search`), but nothing else in it: keep `~/.karmax`, `~/.ssh` and `~/.claude` at 700.

## 5. fleet.yaml

```yaml
leads:
  user: fleet-lead
  token_dir: /Users/Shared/fleet-leads
```

Restart fleetd. Its log has no `leads run as fleetd's user` warning, and `fleetctl status` shows none. A gate
approved from the terminal then needs no code from the chat.

## What it does not cover

- The lead's pane is in the desk's tmux server, which is fleetd's: the operator attaches to it as always. When the
  lead's `claude` exits, the pane's shell after it is fleetd's user's, as for any desk session.
- The lead can read what its user can: the project's repo, its own token, and anything world-readable. Keep secrets
  out of world-readable files.
