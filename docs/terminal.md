# Terminal

The Terminal page runs the signed-in user's shell on the server, and the
Containers page opens a shell inside a container. Both are a PTY relayed over a
duplex stream (`backend/bridge/internal/streamrelay`) to xterm.js in the page.

| Route | Privileged | What it starts |
|-------|------------|----------------|
| `terminal.open` | no | The session user's login shell, or an Assistant agent's sign-in command (see [AI Assistant](./AI-assistant.md)). |
| `container.open` | yes | `docker exec` of a shell in a container, as the container's own user. |
| `terminal.list_shells` | yes | Which of `bash`, `sh`, `zsh`, `ash`, `dash` a container has. |

## The host shell

**Which shell.** `usercmd.Shell` reads the user's line in `/etc/passwd` and
uses its shell when that is an absolute path to a program that is not `nologin`
or `false`. Otherwise it is bash when installed, otherwise sh. The Terminal
page starts it as a login shell the way `login(1)` and `sshd` do, with a
leading dash in `argv[0]` (`-zsh`), which every shell reads; `-l` is not a flag
of all of them.

**Which shell runs LinuxIO's own snippets.** The PATH probe and the agent
sign-in pass a POSIX snippet with `-i -l -c`. They use the user's shell when it
is bash or zsh, so a PATH set in `~/.zshrc` is the one the Assistant finds, and
bash (or sh) for every other shell: sh and dash read no `~/.bashrc`, where
version managers add themselves, and fish and nu have a syntax of their own.
The probe prints the PATH on a marked line and reads that line back, so what a
start-up or logout file prints does not end up in it.

**As whom.** Every process started for the session user goes through
`usercmd.Command`. In an administrator's session the bridge is root with no
groups, so the command switches to the user's uid, gid and group list (what
`initgroups` gives a login); without the list the shell would be in no
supplementary group and files reached through one would be refused. A
non-administrator's bridge already runs as the user.

**Environment.** `HOME`, `USER`, `LOGNAME`, `SHELL` (the shell's full path),
`TERM=xterm-256color`, `COLORTERM=truecolor`, and `XDG_RUNTIME_DIR` when
`/run/user/<uid>` exists, which `systemctl --user` and rootless containers
need. `HISTFILE` is left to the shell: a preset one would send zsh's history
into bash's file.

**Lifetime.** The PTY lives as long as its stream. When the stream ends the
bridge sends `SIGHUP` to the shell's process group and closes the PTY. The page
keeps the stream when it is left for another page and attaches to it again on
return; a reload of the browser tab closes the WebSocket and with it the shell.

## The page

- Output goes to xterm as bytes. xterm decodes UTF-8 across writes, so a
  character cut by a frame boundary arrives whole, and it follows the output
  only while the view is at the bottom.
- A paste from the menu goes through xterm's own paste, like Ctrl+Shift+V: a
  shell that asked for bracketed paste inserts the lines and does not run them.
  The item is off where the page has no clipboard to read (no TLS).
- A resize reaches the shell only when the grid of columns and rows changed.
- When the shell ends the terminal says so; Reset terminal starts a new one,
  which ends whatever the old one was running.

## The container shell

Escape belongs to the shell while the terminal has the focus (vi, less, a
readline in vi mode); the Close button closes the dialog. When the shell ends
the dialog says so and the terminal gives up the focus, so Escape closes the
dialog again: `exit`, then Escape, is the way out with the keyboard alone.

## Known limits

- An account whose shell is not in `/etc/shells` cannot sign in at all
  (`pam_shells` in LinuxIO's PAM files), so the bash fallback is for accounts
  outside `/etc/passwd`.
- An account that is not in `/etc/passwd` (LDAP, SSSD) gets bash, not its own
  shell.
- A reload of the browser tab ends the shell; `tmux` or `screen` keep work
  across one.
- Returning to the page replays the last 64 KiB of output into a new xterm, so
  older scrollback is gone and a full-screen program redraws only at its next
  output.
