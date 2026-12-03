# Shared Page Components

The folders under `frontend/src/components/` that more than one page builds on: cards, the tab strip, hold-to-reorder card grids, loaders, gauges, the settings-section kit, the widget error boundary, the virtual card grid, the path picker and the code editor. A page uses these instead of writing its own, so a card, a loading state or a picker looks and behaves the same everywhere.

Routing (how a tab strip is wired to routes, which loader or error page the router shows) is in [TanStack Router](./tanstack-router.md); this doc covers what the components do. Styling goes through the `--app-*` variables and the `components/ui` controls, as the frontend rules in `AGENTS.md` say.

## Cards (`components/cards`)

`FrostedCard.tsx` is the one card surface: a `div` with the `frosted-card` class. Colour, gradient, blur and shadow come from theme variables that `AppThemeProvider` writes once (`FrostedCard.css`), so the card reads nothing from the theme in JS. Two props change it:

- `hoverLift` raises the card on hover (lift only, no scale, because these cards are large enough that scaling reads as a wobble).
- `accent` draws a 3px line along the bottom edge. The line is the hold-to-reorder indicator: while a card is held, it brightens (see Reorder below). Its width never changes, so the card's box does not move mid-gesture.

`--fc-accent` and `--fc-lift-shadow` are the two variables a page sets inline to show a selected card (full-strength line, held lift shadow); `DockerResourceCard` does this.

A `FrostedCard` is not interactive. `test/guards/shared-ui-adoption.test.ts` fails on a `<FrostedCard onClick=...>`. A card that opens details uses `SelectableCard`; a card with one control uses `cardBodyToggleProps`.

### SelectableCard

`SelectableCard.tsx` wraps a card so the whole card opens its details: it renders an `AppButton` labelled "Open `<label>` details". Pass no `onOpen` and it renders a static `div` instead. A page passes no `onOpen` for the focused card and while layout mode is open (`UpdateList` does the second), so the card's own buttons are never nested inside the card button and a drag does not open a card. Use it for cards in a list that open a details view (Docker resources, Updates, Storage pools). Do not use it when the card's body is not one action: put the buttons in a plain `FrostedCard`.

### cardBodyToggle

`cardBodyToggle.ts` makes a settings card's body a click target for the one control it carries, the way a `<label>` extends a checkbox. `cardBodyToggleProps` is for a switch, `cardBodyCycleProps` for a pill group with two or more values (the body advances to the next value). It adds a class and a click handler and nothing else: no role, no tab stop, no key handler, so the switch inside stays the only tab stop and the only thing a screen reader announces. A click on a control inside the card, or one that ends a text selection, is left alone (`clickTargetsRowBody` from the tables, the same line it draws for rows). Both return nothing while disabled. Give a body this only if the card lifts, since the lift is what tells a pointer the body is clickable. A caller with its own `className` joins `CARD_BODY_TOGGLE_CLASS` itself.

### Headers and rows

- `CardIconHeader.tsx`: icon box, title, optional subtitle, a `titleSuffix` and a `right` slot. `headingVariant` picks one of three looks: `default` (truncating subtitle1), `compact` (subtitle2, dense side panels) and `section` (an `h3`, where the title and subtitle wrap). `iconTint` tints the icon box.
- `HardwareCard.tsx` and `SummaryRowsList`: a lifting accent card with a header and label/value rows. Used by the Hardware history cards and the Users and Groups cards.
- `EntityCardKit.tsx`: the pieces of the Storage and VM overview cards. `EntityCard` is a collapsible region (open by default, with a labelled expand button), `StatusLine` and `STATUS_COLOR` give a status its icon and colour, and `KeyValues`, `PillToggle`, `Throughput` and `Tile` fill it.
- `UnitLogsCard.tsx`: a card that follows a log stream with a Live switch (on by default). By default it follows the systemd unit `unitName`; `createStream` replaces that for another source. It is keyed on `unitName`, so a different unit starts a fresh stream. Used for service, container and network interface logs.
- `sensorGroupHelpers.ts`: sensor-reading formatting for the Hardware page's sensor group cards and the Dashboard motherboard card. It keeps a per-session latch of fan channels that have read above zero, so a fan that never reports shows a dash and only one that has reported shows "Off".

### ResourceDetailsLayout

`ResourceDetailsLayout.tsx` is the focused-resource view: the resource's own card (`summary`) beside a details panel with a title and a close button labelled "Close `<resourceLabel>` details", and optional full-width `below` content such as logs. Below the `md` breakpoint it stacks. `summaryWidth` is `share` (a third of the row), `content` (its own width) or a `calc()` width, such as one column of the grid it came from. Docker lists, Services, Updates, Storage pools and VMs use it, so selecting a card looks the same on every page.

## Tab strip (`components/tabbar`)

`RoutedTabContainer.tsx` holds the strip; its exports are `RoutedTabLayout`, `RoutedTabActions` and `RoutedTabSearch`. `makeTabLayout(tabs)` in `tabLayoutFactory.ts` builds a layout out of `RoutedTabLayout` and an `Outlet`; the wiring is in [TanStack Router](./tanstack-router.md). What the components do:

- A tab is a `Link` with `role="tab"`. `matchChildren` keeps its pill selected while a child route is open; leave it off for leaf tabs. Search parameters do not count toward the match.
- A `RoutedTabGroup` (`{ label, items }`) is one pill that opens a menu. While one of its routes is open the pill is selected and reads "`<group>`: `<item>`". Closing the menu or choosing an item returns focus to the pill.
- `RoutedTabActions` and `RoutedTabSearch` portal a child route's toolbar buttons and search field into the strip, which stays mounted while the child route changes. The portal hosts live as long as the layout, so moving between child routes does not reset state held by the header controls. Without a parent layout they render in place.
- Below the `sm` breakpoint the actions and the search collapse behind one "Actions" icon button (search opens in a popover and focus returns to the button when it closes). The button is placed in the app header's action slot when there is one. `RoutedTabSearch active` tints the collapsed icons so a filtered list is not mistaken for the whole one.
- The strip is memoized and a sibling of the panel, so polling inside the active route does not rebuild the tab links (`RoutedTabRenderBoundary.test.tsx` holds this).

`TabSelector.tsx` is the same pill strip as a plain controlled component (`value`, `onChange`, `options`) for tabs inside a page or dialog that are not routes (Settings, Disk overview, Btrfs, Pool details, the shared-folder and plugin dialogs). `getTabSelectorThemeVars` is shared by both so the two strips cannot drift apart.

## Reorder (`components/reorder`)

A list can be rearranged by holding one of its cards or rows; there is no toolbar button for it.

`useReorderableSurface({ surface, items, getId, disabled?, resolveDragEnd? })` returns the `surface` that `ReorderableCardGrid` (and the tables, through `dndContextProps`) consume. Rules:

- **Opening layout mode.** The hold is dnd-kit's own delay constraint: `REORDER_HOLD_MS` (2000 ms) with `REORDER_HOLD_TOLERANCE_PX` (8 px) of slack (`reorder/constants.ts`). By the time layout mode opens the held item is already moving, and dnd-kit swallows the trailing click, so the hold cannot double as a click. Once the mode is open, further drags start on movement alone. The mouse and touch sensors need the hold; the keyboard sensor is the way in without one (focus a card, press Space, use the arrows).
- **Leaving it.** Layout mode is not a setting. It closes after `REORDER_IDLE_EXIT_MS` (5000 ms) without pointer, wheel or key activity, never during a drag, and at once on Escape unless an overlay is open or the key was already handled.
- **What is saved.** The new order is written to the user's config under `layoutOrders[surface]` (a list of ids) when a drag ends on a different item. `surface` is the same id `useViewMode` uses (such as `docker.containers`), is the saved key, and so must stay stable across releases. A saved order is merged with the live list: items the server no longer reports drop out, items never positioned go to the end, and neither writes config. A data refresh that keeps the id order keeps the same `ids` array, so the drag providers do not re-render every row.
- **`disabled`** leaves the surface unarmed. Use it where another order is in charge (an active column sort) or the list is read-only.
- **`resolveDragEnd`** maps a drag onto a new order for composite sortables, such as a stack band whose id stands for a block of member ids; returning null keeps the single-id move.

`ReorderableCardGrid` always wraps its grid in a live `DndContext`, because the hold has to be seen before the mode exists; there is no unarmed variant. It is the one place a card is armed through `SortableCard`, so a page never wires that itself. Props a page chooses:

- `size` (breakpoint spans per card) or `columns` (equal columns, one per card); `getItemSize` mixes sizes in one grid, and `dense` backfills the gaps a wide item leaves.
- `fillAvailable`: the grid scrolls inside its panel (a route's whole surface) rather than growing the page (one section among others). Every call site states which; `test/guards/ReorderableCardGrid.usage.test.ts` fails otherwise. When it scrolls, the grid reserves room inside its scrollport for the hover lift and hands it back with negative margins, so cards do not move.
- `items` shows a filtered slice while the saved order still spans the whole list.
- `renderDragOverlay` previews a drag by reflowing the grid with a provisional order (for variable-width items) instead of dnd-kit strategy transforms; `animateLayout` slides resting cards on that reflow and `suspendLayoutAnimation` parks it while layout mode is open.
- `virtualized` renders through `AppVirtualGrid` (below) for long lists such as Services. Only mounted cards are drop targets, so a long list is rearranged in steps. `getId` and `renderItem` must keep their identity across renders, because the virtual grid's hand-memoized cells rely on it.

`SortableCard` (in `cards`) is the wrapper. It applies the translation half of dnd-kit's transform only, since the scale half squashes cards in a grid that mixes sizes. In layout mode it shows a drag overlay with a grab cursor and drag icon over the card. While the card is held, `--reorder-hold-ms` and `--reorder-hold-color` are set on the wrapper: a card with an accent line fills that line, any other card shows a ring (`reorder.css`); both honour `prefers-reduced-motion`. Only the wrapper itself starts a keyboard drag, so keys inside the card go to the controls there.

Tables reorder rows through the same surface; see [Table Row Gestures](./table-row-gestures.md).

## Loaders (`components/loaders`)

| Component | Use |
|---|---|
| `PageLoader` | Three dots with `role="status"` and an `aria-label` (default "Loading"). The router's pending component; its `.page-loader` class is what `BootstrapLoaderReady` watches. |
| `WidgetLoader` | A `PageLoader` centred in a box of `minHeight` (default 180). The Suspense fallback of a widget, sized to the widget so the page does not jump. Pass `label` to say what is loading (the Assistant does). |
| `ComponentLoader` | A centred spinner for a dialog body or a section that is fetching its data. |
| `BootstrapLoaderReady` | Removes the HTML splash (`#app-bootstrap-loader`) and the `aria-busy` and `inert` attributes on `#root` once no `.page-loader` is in the tree. |

`BootstrapLoaderReady` watches `#root` with a `MutationObserver` and finishes on the next task after the last page loader is gone, so a loader that mounts in an effect right after a render does not let the splash drop early. Authenticated pages get it through `MainLayout`; a new top-level terminal route renders it itself (see [TanStack Router](./tanstack-router.md)).

## Gauges (`components/gauge`)

- `GradientCircularGauge` (`CircularGauge.tsx`): a ring of up to 100 short arcs, coloured along `gradientColors` (default: the theme's chart colour, warning, error), with the rounded percentage in the middle (`showPercentage`). `value` is clamped to 0-100. It interpolates real hex strings, so it reads the resolved theme through `useAppTheme()` and is one of the files `test/guards/styling-boundary.test.ts` allows to do so. Used by the Dashboard Memory card.
- `MetricBar`: a labelled linear bar with an optional icon, a right-hand label and a tooltip. The caller passes the colour as a CSS value (`--_lp-color`). Used by the Dashboard GPU and Filesystem cards, the VM and container cards, the Docker dashboard and sensor groups.

## Settings sections (`components/settings`)

Two files hold the pieces every settings page is built from.

`SettingsSectionForm.tsx` holds the draft-form pieces of a section that is saved as a whole (Indexer, Monitoring, Docker folders, Docker daemon, Docker auto-update):

- `useSettingsDraft(savedDraft, mergeDraft?, isEqual?)` keeps a sparse patch over the saved config. `draft` is the saved value with the patch applied. `isDirty` compares by value (JSON by default, `isEqual` where the saved shape has a canonical form, such as normalised paths), so setting a key back to its saved value clears it. `patchKey` sets one key and clears the restart-required flag; `reset` drops the patch, the errors and that flag; `resetSaved(sent)` clears the patch after a save only if it is still the patch that was sent, so edits made while the save ran are kept. The domain logic (`toDraft`, `toPatchPayload`, `validateDraft`) stays in each section.
- `SettingsSaveFooter` is the Reset and Save pair. Both are disabled while the draft is clean or the section is `busy`; Save is also disabled by `saveDisabled` (the Indexer section passes it while any field has an error) and reads "Saving..." while `saving`.
- `SettingsSectionShell` (title, subtitle, refresh button) and `SettingsGrid` (an auto-fit grid, 220 px minimum column) lay the section out.

`SettingsSectionPrimitives.tsx` holds the display pieces: `SectionCard` (an icon header with an optional collapse that starts open unless `defaultCollapsed`), `ToggleCard` (one label, one description, one switch, using `cardBodyToggleProps` and lifting only while enabled), `StatusMetric` (`default`, `compact` and `stat` variants), `StatusGroupLabel` and `SettingsNote`.

## Widget error boundary (`components/errors`)

`ErrorBoundary` isolates one optional widget. It shows `fallback` if given, otherwise "Something went wrong in this widget." with a "Retry widget" button (`role="alert"`). Retry resets the failed React Query error through `useQueryErrorResetBoundary` and then remounts the children, so a Suspense query that threw refetches. It logs the error to the console. Use it only where partial failure is deliberate: Dashboard cards, Hardware panels, the Settings page (keyed on the active tab), the footer items. A whole-route failure is the router's `RouteError`; the two tiers are described in [TanStack Router](./tanstack-router.md). The usual widget shape is `ErrorBoundary` around `Suspense` with a `WidgetLoader` or skeleton fallback.

## Virtual grid (`components/grid`)

`AppVirtualGrid` virtualizes a grid of equal cells by rows (TanStack Virtual). The column count comes from `minItemWidth` (default 260), `gap` and `padding` through `useGridColumnCount`; `estimateItemHeight` (default 88) is only the first guess, since rows are measured. It is `role="grid"` with `role="row"` and `role="gridcell"`, shows `emptyMessage` when there are no items, and `scrollToIndex` brings an item into view.

- It declares its viewport: `fillAvailable` (default true) fills and scrolls inside the parent; `height`, `maxHeight` or `scrollElementRef` give it another scrollport. Every call site states one; `test/guards/AppVirtualGrid.usage.test.ts` fails otherwise.
- It reserves `HOVER_LIFT_HEADROOM` above the first row inside the scrollport and cancels it with a negative margin, so a lifted card in the first row is not clipped and nothing moves.
- The React Compiler skips it (`"use no memo"`) because TanStack Virtual returns unstable functions. Its hand-written memoization is load-bearing, which is the exception `AGENTS.md` makes for `*Virtual*` files. `renderItem` must keep its identity or every cell redraws on scroll.
- Only `ReorderableCardGrid` (`virtualized`) uses it in a route today (Services).

## Path picker (`components/pathpicker`)

`PathPickerField` is a text field that opens a folder tree in a popover. It is used where a setting names a folder or a file on the host: the Docker settings, Rsync, Shares, Schedules, Btrfs subvolumes, Trash restore, VM creation and the Assistant composer.

- By default the field is read-only and acts like a select (`role="combobox"`, `aria-haspopup="tree"`): a click, Enter, Space or ArrowDown opens it. With `editable` the user types a path and a folder button opens the tree.
- `DirectoryTree` lists one level at a time with `filebrowser.directory_children` (names only; files only when `includeFiles`). It opens with the root (`browsePath`, default `/`) expanded and the folders leading to the current value expanded too. A new root remounts the tree.
- What can be picked is `selectableTypes` (default folders only). A click on a row that cannot be picked opens or closes the folder instead. `includeFiles` with `selectableTypes={["file"]}` makes a file picker (folders stay navigable); `fileFilter` filters the file rows only.
- A folder that cannot be listed stays closed and shows the reason after its name. The listing query is marked `silent`, so no toast repeats it, and the folders leading to the current value would otherwise raise one just by the picker opening. Activating the row again retries. Folders are never requested for path parts the parent did not list.
- Choosing a row calls `onChange` and closes the picker. Escape, a click outside or Tab closes it without choosing, and focus returns to the field. `onBrowsePathChange` reports the folder a user opens; `onPickerClose` reports the close.
- Keyboard: Up, Down, Home and End move, Right opens a folder or steps into it, Left closes it or steps out, Enter and Space do what a click does, and typed letters move to the next row starting with them. These keys press the same controls a pointer would, so the keyboard cannot do what a click cannot.
- The tree is built for folders of thousands of entries: each folder's rows are their own component (`FolderRows`, which returns a fragment so the React Compiler caches them), opening a folder is a transition, and the one tab stop moves on the rows themselves instead of through state, so an arrow key redraws nothing. A folder gets its query only when first opened.

## Editor (`components/editor`)

`FileEditor` is a CodeMirror editor for one file at a time: the file browser, the Compose editor dialog and the code-editor fixture use it.

- **Language** is chosen from the file name's extension (`getEditorLanguageName`; unknown is `text`). Units, mounts and `.conf` files use the INI mode. Each language module is a dynamic import in `languageLoaders.ts`, loaded when a file of that language opens, so the editor stack stays out of the initial chunk; a failed load logs to the console and leaves the editor plain. `languageNames.ts` has no CodeMirror imports for the same reason: Markdown rendering uses `languageForFence` to map a code fence (`js`, `bash title=x`) to a language and loads it through the same loaders for the Assistant transcript's highlighting.
- **Draft and source.** The editor keeps its own draft. A background refetch that changes `initialContent` or `initialVersion` replaces the text only while the editor is clean; a dirty draft is kept. A different `filePath` starts a new draft. `onDirtyChange` fires only when the dirty state flips.
- **Saving.** `onSave(content, expectedVersion)` returns true or nothing to mark the editor clean, or false to keep it dirty; a throw also leaves it dirty, with the error left to the parent. Ctrl or Cmd+S saves unless `isSaving` or `readOnly`. When two editors share a dialog, only one sets `enableSaveShortcut`, and each takes its own `editorName` as its DOM id. A parent drives the editor through the `ref` handle: `getContent`, `isDirty`, `reset` and `save`.
- Tab is not captured (`indentWithTab` is off) so keyboard users can leave the editor; selection colour comes from a CodeMirror theme because a stylesheet rule only wins on specificity.

## Tests

Unit tests, next to the code:

| File | Covers |
|---|---|
| `components/cards/InteractiveCards.test.tsx` | Keyboard activation of the Docker stat, WireGuard, drive and Network interface card triggers |
| `components/cards/CardIconHeader.test.tsx` | A header's title stays stable while live header content changes |
| `components/cards/ResourceDetailsLayout.test.tsx` | A responsive summary with a closable details panel |
| `components/cards/UnitLogsCard.test.tsx`, `UnitLogsCard.stream.test.tsx` | The card shell stays out of live log updates; the stream lifecycle |
| `components/cards/cardQueryOwnership.test.ts` | Which card components own React Query hooks and polling (an AST guard) |
| `components/tabbar/RoutedTabContainer.test.tsx`, `RoutedTabRenderBoundary.test.tsx` | Tab links, child matching, the mobile action slot, and that tab links do not rerender |
| `components/reorder/useReorderableSurface.test.ts`, `ReorderableCardGrid.test.tsx` | Saved-order merge, persistence per surface, hold and idle exit, Escape, grid spacing and columns |
| `components/loaders/PageLoader.test.tsx`, `BootstrapLoaderReady.test.tsx` | Loader labels, the splash waiting for page loaders |
| `components/errors/ErrorBoundary.test.tsx` | Retry resets a failed suspense query |
| `components/grid/AppVirtualGrid.test.tsx` | Virtualizer updates and measured rows |
| `components/pathpicker/PathPickerField.test.tsx` | Selecting, errors, keyboard, focus and invalidation |
| `components/editor/FileEditor.test.tsx` | Language loading, dirty and save flow, draft preservation, read-only |
| `test/guards/ReorderableCardGrid.usage.test.ts`, `AppVirtualGrid.usage.test.ts` | A viewport strategy at every call site |
| `test/guards/shared-ui-adoption.test.ts` | No `onClick` on `FrostedCard` |

The Chromium specs in `frontend/src/test/browser` run against the fixture app: `tab-strip.spec.ts` (strip position and filling panels), `mobile-search.spec.ts` (focus returns to the Actions trigger), `virtual-grid.spec.ts` (geometry), `path-picker.spec.ts` (a long folder opens focused and in view and walks with the arrow keys), `code-editor.spec.ts` (load, edit, save and Tab) and `file-editor-history.spec.ts` (Back with a clean and a dirty editor).

Run `make test-frontend` for the unit tests, `make check-frontend-quiet` for the full frontend check, and `make test-frontend-browser-quiet` for the browser specs.
