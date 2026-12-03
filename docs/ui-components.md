# UI Components and Theme

The frontend styles itself in one direction. `AppThemeProvider` turns the
selected theme into `--app-*` CSS variables on `:root`, the shared components in
`frontend/src/components/ui` read those variables from CSS files beside them,
and pages compose those components. A source guard keeps pages from reading the
theme in JavaScript. Dialog chrome is described in
[Dialog styling](./dialog-styling.md) and is not repeated here.

## Theme

`frontend/src/theme` holds the theme model and everything that turns it into CSS.

- `frontend/src/theme/variants.ts` defines two variants, `LIGHT` and `DARK`.
  Each one lists the colours the page needs (palette, header, sidebar, card,
  dialog, code block, charts, file browser). Their values repeat the defaults
  in `backend/bridge/internal/userconfig/themecolors.go`, and
  `frontend/src/theme/variants.test.ts` compares the two.
- `frontend/src/theme/appTheme.ts` holds `buildAppTheme(themeName, primaryColorToken,
  themeColors)`. It picks the variant by name (an unknown name logs a warning
  and falls back to `LIGHT`), sets the primary colour from the saved colour
  name, applies the user's per-scheme colour overrides (`ThemeColorsByMode`) and
  derives the rest, such as the code inset and the pane picture background. The
  result is an `AppTheme` with `colorScheme` set to `light` or `dark`.
- `frontend/src/theme/AppThemeProvider.tsx` receives that `AppTheme`. In an
  insertion effect it sets `data-app-theme` and `data-app-color-scheme` on
  `<html>` and writes every variable through `applyCssVariables`. While it
  writes, it adds a style element that turns all transitions off and removes it
  after two animation frames, so a theme change does not animate. It also wraps
  the app in `MotionConfig reducedMotion="user"` and provides `useAppTheme()`.
- The signed-in app builds the theme in `AuthedThemeShell`
  (`frontend/src/routes/_authenticated/-components/AuthenticatedRuntimeProvider.tsx`)
  from the saved `theme`, primary colour and colour overrides. The sign-in page
  uses a fixed `buildAppTheme("DARK")` in
  `frontend/src/routes/sign-in/-components/AuthLayout.tsx`.
- `frontend/src/theme/bootThemeHint.ts` saves four colours (scheme, background,
  text, primary) in `localStorage` after each signed-in theme build. The inline
  script in `frontend/index.html` paints them before the app loads, except on
  `/sign-in`, which is always dark. Without a hint it uses the OS colour scheme.
  The script accepts only plain colour values. The app never reads the hint
  back, so the bridge's settings stay the only configuration. Sign-out clears it.

### The variables

- `frontend/src/theme/cssVariables.ts` (`getThemeCssVariables`) lists the
  variables that depend on the theme: `--app-color-scheme`, fonts, the base
  radius, motion tokens, the `--app-palette-*` colours (including RGB channel
  forms such as `--app-palette-primary-mainChannel` for `rgba(var(...) / alpha)`),
  header, sidebar, panel, code block, chart and file browser colours, and the
  accent aliases. Light and dark differences (hover shades, shadows, banner
  colours) are decided here, once per theme.
- `frontend/src/theme/surfaces.ts` adds the card and dialog surface variables
  (`--app-card-*`, `--app-dialog-surface-*`, `--app-divider-subtle`).
  `getDialogSurfaceStyles` returns the dialog paper as `var(...)` references,
  shared with the settings sheet.
- `frontend/src/theme/constants.ts` holds the motion tokens (`MOTION_CSS_VARS`
  becomes `--app-easing-*` and `--app-transition-duration-*`), spacing and grid
  numbers, table row heights and icon sizes. `frontend/src/theme/breakpoints.ts`
  is the one viewport scale; stylesheets mirror its values by hand because media
  queries cannot read variables.
- `frontend/src/theme/variables.css` holds what does not depend on the theme:
  the spacing scale (`--app-space-*`), radii, the z-index tiers (`--app-z-*`),
  floating-surface and tile shadows, elevation shadows, scrollbar colours, the
  hover-lift utilities and the global focus ring. Its `color-scheme` follows
  `--app-color-scheme`.
- `frontend/src/theme/colors.ts` holds fixed colour tokens and brand colours;
  `frontend/src/theme/colorUtils.ts` holds the colour maths (`alpha`, `lighten`,
  `darken`, HSL helpers). `frontend/src/theme/index.ts` is the public surface.

A component consumes the theme through its stylesheet, for example
`frontend/src/components/ui/app-button.css` reads `var(--app-palette-primary-main)`
and the transition tokens. Where a stylesheet needs a different rule per colour
scheme it selects `:root[data-app-color-scheme="dark"]`. A component never needs
to know the colour values.

## The styling boundary

Outside `frontend/src/components/ui/` and `frontend/src/theme/`, code does not:

- call `useAppTheme()`,
- import from `@/theme/colorUtils` (`alpha`, `darken`, `lighten`),
- branch on `palette.mode`,
- write a hex colour literal,
- set `fontSize` inline.

Pages style through the shared components and `var(--app-*)` references. The
reason is that one place decides how a colour or size changes with the theme.
A page that reads the theme in JavaScript or restates a colour or the type scale
stops following the user's theme colours and the light/dark switch, and each
copy has to be found again when a token changes.

`frontend/src/test/guards/styling-boundary.test.ts` enforces it. It scans every
non-test `.ts` and `.tsx` file under `frontend/src` (generated code is skipped)
and skips the folders `components/ui/`, `theme/`, `components/charts/`,
`components/terminal/`, `icons/` and `test/`. For each of the five patterns
above it expects no file outside the allow-list to match. The allow-list
(`RESOLVED_COLOUR_READERS`) names the files that must hand a browser API a
resolved colour, each with its reason:

| File | Reason |
|---|---|
| `components/docker/TerminalDialog.tsx` | xterm's theme option takes resolved colours |
| `components/gauge/CircularGauge.tsx` | the gradient is interpolated from resolved hex values |
| `routes/_authenticated/-components/dock/Dock.tsx`, `dockPalette.ts` | dock tile gradients are colour maths |
| `routes/_authenticated/filebrowser/-components/fileTypeColors.ts` | fixed hues that identify a kind of file |
| `routes/_authenticated/settings/-components/ThemeColorsSection.tsx` | the colour editor previews and edits resolved colours |
| `routes/_authenticated/settings/-components/DockAccentGradientEditor.tsx` | a hex colour editor |
| `components/charts/LiveChart.tsx`, `routes/_authenticated/network/-components/NetworkTrafficGraph.tsx` | smoothie canvas strokes take resolved colours |
| `routes/_authenticated/terminal/-components/Terminal.tsx` | xterm's theme option and ANSI palette |

A second test fails when a listed file no longer matches any pattern, so the
list holds only files that still need a resolved colour. Adding a file to it
needs a reason of the same kind. Two neighbouring guards cover related rules:
`frontend/src/test/guards/colorMix.usage.test.ts` requires transparency mixes
to be written `color-mix(in srgb, X, transparent N%)`, and
`frontend/src/test/guards/dialogStyleOwnership.test.ts` keeps dialog chrome in
the shared dialog components.

## Control sizes

Fields (`AppTextField`, `AppSearchField`, `AppSelect`, `AppAutocomplete`), chips
(`AppChip`) and `AppActionIconButton` default to `small`. Pages do not pass
`size` to them; the sign-in page passes `size="medium"` to its two text fields.
The props still exist so that exception can be made, and `AppChip` also has
`xsmall`.

Buttons (`AppButton`, `AppLinkButton`, `AppRouterLinkButton`) default to
`medium`. A button is medium in a dialog footer, in a form's Reset and Save pair
and as a view's one main action. It is `size="small"` wherever it is secondary
or repeated: in a card, a row, an alert or a toolbar, or as an "add" inside a
form. Switches (`AppSwitch`) default to `medium`, which is right for the control
of a settings or dialog form row. They are `size="small"` in a toolbar, a table
cell, a list row or a page card. Controls side by side share a size.

## Component groups

All paths are under `frontend/src/components/ui/`. Each component imports its
own `app-*.css`.

- **Text and value inputs.** `AppTextField.tsx`, `AppSearchField.tsx` (a text
  field with the search style), `AppSelect.tsx` (a select with a portaled list), `AppAutocomplete.tsx`, `AppSlider.tsx` (a native range input
  with `onChange` for each step and `onCommit` when the drag ends),
  `AppCheckbox.tsx`, `AppRadio.tsx`, `AppSwitch.tsx`, `AppFormControlLabel.tsx`.
- **Buttons and links.** `AppButton.tsx` (variants `text`, `outlined`,
  `contained`; colours from `app-button-colors.ts`), `AppLinkButton.tsx` and
  `AppRouterLinkButton.tsx` (the same look as an anchor or a router link),
  `AppIconButton.tsx`, `AppActionIconButton.tsx` (an icon button with a
  tooltip, a loading state and an accessible name from its label),
  `AppCopyIconButton.tsx`, `ViewModeToggle.tsx` (card/table switch).
- **Feedback and progress.** `AppAlert.tsx`, `AppChip.tsx`, `StatusDot.tsx`,
  `AppCircularProgress.tsx`, `AppLinearProgress.tsx`, `AppSkeleton.tsx`
  (a text skeleton can take its size from an `AppTypography` variant),
  `AppTopologyEdge.tsx` (a connection drawn with moving streams by rate).
- **Overlays and menus.** `AppDialog.tsx` and `AppFullscreenDialog.tsx` (see
  [Dialog styling](./dialog-styling.md)), `AppConfirmDialog.tsx`,
  `AppUnsavedChangesDialog.tsx`, `AppMenu.tsx`, `AppMobileActionsMenu.tsx`,
  `AppPopover.tsx`, `AppTooltip.tsx`.
- **Layout and typography.** `AppTypography.tsx`, `AppPaper.tsx`,
  `AppCardContent.tsx`, `AppDivider.tsx`, `AppGrid.tsx` (a 12-column grid that
  uses `BASE_SPACING_UNIT`), `AppCollapse.tsx`, `InfoRow.tsx` (label and value
  rows in `inline`, `list` and `detail` layouts).
- **Page header pieces.** `HeaderActions.tsx`, `AppHeaderSearch.tsx`,
  `SectionHeader.tsx` (a collapsible section title).
- **Logs.** `LogViewport.tsx`.
- **Copy feedback.** `useCopyResult.ts`, `AppCopyResult.tsx`,
  `AppCopyIconButton.tsx`.

## Shared behaviour

**Overlays.** `overlay.ts` exports `OVERLAY_ROOT_SELECTOR`, the selector of the
two dialog roots (`.app-dialog-root`, `.app-fullscreen-dialog-root`). Code that
handles document-level keys checks it to stay quiet while a dialog is open;
`AppHeaderSearch` and several page hooks do. `useOverlayEscape.ts` closes an
overlay on Escape only when its root is the last overlay in DOM order, so a
stack of dialogs closes one at a time; it ignores an Escape another handler
already handled. `bodyScrollLock.ts` keeps a count of open owners. The first
sets `overflow: hidden` on `<body>` and remembers the old value, the last
restores it, and each release function is safe to call twice.
`useDialogFocusRestore.ts` remembers the focused element when a dialog opens and
focuses it again on close or unmount, but only if it is still in the document,
because a dialog's own action often deletes the row it came from. Both dialogs
use all three.

**Copy result.** `useCopyResult` copies text and holds `copied` or `failed` for
two seconds, so a button says "Copied" only after the clipboard has the text.
Empty text is not a result. `AppCopyResultIcon` cross-fades the copy icon to a
tick or a warning. `AppCopyResultStatus` is a `role="status"` span next to the
button, so a screen reader hears the result while the button keeps its name.
`AppCopyIconButton` combines them and reads its text only on click.

**`LogViewport`.** The live log surface for log cards and log dialogs, in a
`card` or a `dialog` variant. It shows a loader, an error, the text, or "No
logs available." The `dialog` variant shows an error as an `AppAlert` instead of
inside the box. The caller owns the scroll container ref that `useLogStream`
keeps at the newest line.

**`HeaderActions`.** Takes a route's header icons by slot name and renders them
in one fixed order, `options`, `maintenance`, `bulk`, `refresh`, `create`,
`view`, with the card/table toggle last. A given position holds the same kind of
icon on every route, and tab order follows the screen order.

**`AppConfirmDialog`.** A form dialog with Cancel and a confirm button. Enter
confirms; the confirm button has focus. `destructive` makes it an error button.
While `isPending` it shows the progress message and is held: Escape, the
backdrop and Cancel do nothing. With `closeWhilePending` (for a long job) it can
be closed and Cancel reads "Close", since the task tray keeps the progress. A
`secondaryAction` leads to a question of its own and never does the work.

**`AppUnsavedChangesDialog`.** Asks Keep Editing, Discard and Exit, or Save and
Exit. Keep Editing is also the close action. All three buttons are disabled
while `isSaving`.

## Tests

Unit tests sit beside the components and the theme:

- `frontend/src/components/ui/*.test.tsx`: `AppAlert`, `AppButton`, `AppChip`,
  `AppCollapse`, `AppConfirmDialog`, `AppCopyIconButton`, `AppHeaderSearch`,
  `AppIconButton`, `AppLinkButton`, `AppMenu`, `AppMobileActionsMenu`,
  `AppPopover`, `AppSelect`, `AppTextField`, `AppTooltip`, `InfoRow`,
  `SectionHeader`, `ViewModeToggle`, and the dialog tests
  (`AppDialog.accessibility`, `.focus-restore`, `.keyboard`, `.motion`,
  `.scroll-lock`, `AppFullscreenDialog.motion`).
- `frontend/src/theme/*.test.ts`: `bootThemeHint`, `colorUtils`, `cssVariables`,
  `font-loading`, `variants`.
- Guards in `frontend/src/test/guards/`: `styling-boundary.test.ts`,
  `colorMix.usage.test.ts`, `dialogStyleOwnership.test.ts` and
  `shared-ui-adoption.test.ts` (native controls and button roles outside the
  shared components need a reviewed exception).

`make test-frontend` runs the unit tests and guards. `make check-frontend-quiet`
runs lint, typecheck and the unit tests.
