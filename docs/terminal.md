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
bridge sends `SIGHUP` to the shell's process group and closes the PTY. A reload
of the browser tab closes the WebSocket and with it the shell.

**Leaving the page.** The page keeps the shell's stream and its xterm terminal
when it is left for another page (`keptShell`, `keep` in
`useXtermStreamTerminal`). The stream's handlers stay bound, so the shell goes
on writing to that terminal, and a return puts the same terminal back on the
page: the screen, the scrollback and the modes (bracketed paste, a full-screen
program) are as the shell left them. Nothing is replayed, which would cut
characters and escape sequences at an arbitrary byte and make the terminal
answer a program's old queries again. A terminal whose shell ends while it is
kept, or whose connection goes, is disposed of at once, and the next visit
starts a new shell in a new one. An agent sign-in runs in a terminal of its
own beside the kept one.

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
- A URL in the output opens in a new tab on a click of the left button that
  selects nothing (`@xterm/addon-web-links`): not on a middle-button paste, the
  menu, or a selection made inside the URL. The tab gets no opener and no
  referrer. Only a URL written out is a link, so what is read is what opens.
- Wide characters take the widths of Unicode 11 (`@xterm/addon-unicode11`).
  xterm's own table is Unicode 6, under which an emoji in a prompt is one cell
  to the terminal and two to the shell, and the cursor drifts.
- The search field above the terminal looks through the screen and the
  scrollback (`@xterm/addon-search`): the match nearest the latest output
  first, Enter for the one before, Shift+Enter for the one after. Ctrl+Shift+F
  in the terminal goes to the field, Escape clears it and then returns to the
  terminal. The container shell has links and widths, and no search field.

## The container shell

Escape belongs to the shell while the terminal has the focus (vi, less, a
readline in vi mode); the Close button closes the dialog. When the shell ends
the dialog says so and the terminal gives up the focus, so Escape closes the
dialog again: `exit`, then Escape, is the way out with the keyboard alone.

## Known limits

- The terminal draws with xterm's DOM renderer, not the WebGL one: its text is
  in the page, where the browser's own find and the browser tests read it.
- An account whose shell is not in `/etc/shells` cannot sign in at all
  (`pam_shells` in LinuxIO's PAM files), so the bash fallback is for accounts
  outside `/etc/passwd`.
- An account that is not in `/etc/passwd` (LDAP, SSSD) gets bash, not its own
  shell.
- A reload of the browser tab ends the shell; `tmux` or `screen` keep work
  across one.
- The kept terminal lives in the page's memory: a reload, or a second browser
  tab, starts a new shell.
- A shell that prints without pause is parsed by its kept terminal on whatever
  page is open; nothing is drawn, but the work is the browser tab's.
