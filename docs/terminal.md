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

**Lifetime.** The Terminal page names its shell (`id` in the request), and a
named shell outlives its stream: the bridge keeps it (`shells`,
`backend/bridge/handlers/terminal/shells.go`), one set per sign-in. A reload
of the browser tab, or a connection that drops, leaves the shell running with
whatever it runs, and the next open with the same name gets it back. It ends
when:

- it exits;
- the page closes the stream on purpose with a close or abort frame, which is
  what Reset terminal does. A stream that just goes away is not that;
- no page has come back for it in an hour, the span of a sign-in nobody uses;
- the bridge ends, at sign-out or when the sign-in expires.

Ending it is `SIGHUP` to its process group and the close of its PTY. A sign-in
holds at most 16 named shells. A seventeenth takes the place of the one no
page has had for the longest, a closed tab's as a rule, which is ended; with a
page on every one, the open is refused with 409 and the page says why. A shell
with no name (the agent sign-in) ends with its stream, as before.

**The name.** The page makes one up and keeps it in session storage
(`linuxio-terminal-shell`), which a reload keeps and another tab does not
share: each tab has its own shell. Reset terminal takes a new name, since the
shell it ended may not be gone yet. The name is no secret: only the sign-in's
own bridge knows it, and whoever holds that sign-in can open a shell anyway.

**Getting a shell back.** One page has a shell at a time, and the newest one
wins: the stream that had it is closed, and only the page that has a shell
can end it with a close frame. That is what lets a reloaded page take its
shell before the bridge has seen the old connection close; a duplicated tab,
which copies the name, takes the shell from its original the same way, and the
original is told so in a progress frame, `{"notice":"..."}`, whose text it
prints in place of "The shell has ended". The notice waits its turn behind a
write of the shell's output under way, for a second at most on a stream that
takes no writes.
The page that comes back is a new terminal, so the bridge shows it what it
missed, between two progress frames, `{"replay":true}` and
`{"replay":false}`:

- the terminal modes the shell is in that the recorded output does not set,
  having been set before it (`modes.go`): the alternate screen, application
  cursor keys and keypad, cursor visibility, mouse reporting and its
  encodings, focus reports, bracketed paste. They go first, so the output is
  drawn on the screen it was printed on;
- then the last 256 KiB the shell printed, from the start of a line (or of a
  carriage return or sequence) when the beginning was cut off, since the cut
  can fall inside a character or an escape sequence. It ends where the output
  did, so what the shell prints next follows on, even in mid-sequence.

Between the two frames the page's terminal sends nothing (`disableStdin`): a
question in old output, such as where the cursor is, was answered when it was
asked, and a second answer would be typed into the shell. After the replay the
bridge sets the size the page asked for and sends `SIGWINCH` to the terminal's
foreground process group, when that group is of the shell's own session,
because recorded output cannot rebuild the screen of
a full-screen program, which paints over what it drew, and the kernel sends no
signal for a size that did not change. While no page has the shell its output
is only recorded, so a job never waits for a reader.

**Leaving the page.** The page keeps the shell's stream and its xterm terminal
when it is left for another page (`keptShell`, `keep` in
`useXtermStreamTerminal`). The stream's handlers stay bound, so the shell goes
on writing to that terminal, and a return puts the same terminal back on the
page: the screen, the scrollback and the modes (bracketed paste, a full-screen
program) are as the shell left them. Nothing is replayed, which would cut
characters and escape sequences at an arbitrary byte and make the terminal
answer a program's old queries again. A terminal whose shell ends while it is
kept, or whose connection goes, is disposed of at once; the next visit opens a
new terminal, on a new shell or on the one the bridge kept. An agent sign-in runs in a terminal of its
own beside the kept one.

## The page

- Output goes to xterm as bytes. xterm decodes UTF-8 across writes, so a
  character cut by a frame boundary arrives whole, and it follows the output
  only while the view is at the bottom.
- A paste from the menu goes through xterm's own paste, like Ctrl+Shift+V: a
  shell that asked for bracketed paste inserts the lines and does not run them.
  The item is off where the page has no clipboard to read (no TLS).
- A resize reaches the shell only when the grid of columns and rows changed.
- The terminal takes the keyboard focus when it is set up. The app's page is
  inert while the app starts (`#root` in `index.html`), where a focus asked
  for is dropped, so a terminal that is ready first, as after a quick reload,
  asks again when the page is let go.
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

## Tests

Two specs of the test VM work the terminals against a real bridge
([Development](./development/development.md#browser-specs)):

- `terminal.spec.ts` types into the Terminal page: the shell's groups,
  `XDG_RUNTIME_DIR` and name against the VM's own, the same shell with its
  output after a reload, a full-screen program drawn again, and Reset
  terminal ending the old shell.
- `docker-objects.spec.ts` opens the container shell from a container's card
  (`container.open`): what is typed writes a file that `docker exec` then
  reads, the shell's answer shows in the dialog, and after `exit` the dialog
  says the shell has ended and no shell is left in the container.

`make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=terminal.spec.ts` runs one of
them on one VM.

## Known limits

- The terminal draws with xterm's DOM renderer, not the WebGL one: its text is
  in the page, where the browser's own find and the browser tests read it.
- An account whose shell is not in `/etc/shells` cannot sign in at all
  (`pam_shells` in LinuxIO's PAM files), so the bash fallback is for accounts
  outside `/etc/passwd`.
- An account that is not in `/etc/passwd` (LDAP, SSSD) gets bash, not its own
  shell.
- A shell is kept for an hour without a page and no longer than the sign-in;
  `tmux` or `screen` keep work past that. The tab that had it is the only one
  that can get it back, and closing that tab leaves it running until then.
- What a returning page is shown is the last 256 KiB, not the whole
  scrollback, and a full-screen program is redrawn by the program itself. A
  mode outside the tracked ones, or one a soft reset (`CSI ! p`) changed, is
  not restored.
- The kept terminal lives in the page's memory: after a reload the page gets
  its shell back from the bridge, in a new terminal.
- A shell that prints without pause is parsed by its kept terminal on whatever
  page is open; nothing is drawn, but the work is the browser tab's.
