# Accessibility

LinuxIO is a web interface for administering a Linux server. Anyone who
administers a server should be able to use it, whether they use a mouse, a
keyboard alone, a screen reader, the system's high-contrast colours or reduced
motion.

## Commitment

We work towards [WCAG 2.2](https://www.w3.org/TR/WCAG22/) level AA. LinuxIO
has not been audited against it, so we do not claim that it conforms.

## Supported environments

- **Browsers:** the automated browser tests run in desktop Chromium. Other
  current browsers are not tested automatically.
- **Language:** the interface is in English only.
- **Themes:** light and dark. In forced-colours (high-contrast) mode, keyboard
  focus stays visible.
- **Motion:** many animations follow the system's reduced-motion setting. No
  automated test checks this yet.

## What is tested

CI runs the unit tests and the source guard on every pull request. The
browser test runs locally, not in CI.

- **Shared controls:** a browser test checks that each one can be reached with
  Tab, shows a visible focus outline and responds to Enter and Space. It also
  checks that a tooltip appears when keyboard focus lands on an icon-only
  control.
- **Dialogs:** a dialog takes its accessible name from its title, Escape
  closes it, and focus returns to the control that opened it.
- **Source guard:** a native control or button role outside the shared
  components needs a reviewed exception.

Beyond these tests:

- The file tree works with the arrow keys, Home, End, Enter, Space and type to
  find.
- Dashboard cards can be reordered with the keyboard: focus a card, press
  Space, then use the arrow keys.
- The code editor does not capture Tab, so keyboard users can move out of it.

## Known limitations

- **Screen readers:** LinuxIO has not been tested with a screen reader (NVDA,
  JAWS, VoiceOver or Orca).
- **Automated audit:** no automated audit, such as axe, runs in CI.
- **VM console:** the virtual machine console (noVNC) shows the guest's screen
  as an image, which a screen reader cannot read. Use the guest's own remote
  access, such as SSH, instead.
- **Terminal:** the Terminal page and the container terminal (xterm.js) run
  without xterm.js's screen reader mode, so a screen reader may not read their
  output.
- **Live charts:** the CPU, memory and network charts are drawn on a canvas
  with no text alternative.

## Report a barrier

Open an issue with the bug report form at
<https://github.com/mordilloSan/LinuxIO/issues/new/choose>. Say which page you
were on, what you were trying to do, and which browser and assistive
technology you use, with their versions. A barrier that stops you from
finishing a task is a bug.
