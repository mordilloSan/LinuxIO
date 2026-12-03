# Live and History Charts

The frontend draws two kinds of chart. Live charts scroll in real time on a
canvas (smoothie) and keep their samples in a store that outlives the page.
History charts are SVG area charts over stored monitoring history, grouped in
cards that share a time range and a crosshair. Both read their data from the
monitoring agent; see [Monitoring](./monitoring.md) for where it comes from.

The code is in
[`frontend/src/components/charts`](../frontend/src/components/charts) and
[`frontend/src/constants/liveCharts.ts`](../frontend/src/constants/liveCharts.ts).

## Where they are used

| Kind | Page | Charts |
|---|---|---|
| Live | Dashboard | CPU usage, disk read/write, network rx/tx (`-dashboard/ProcessorGraph.tsx`, `DriveGraph.tsx`, `NetworkGraph.tsx`) through `LiveChart` |
| Live | Network | Per-interface traffic, mirrored around zero (`NetworkTrafficGraph.tsx`), which builds its own `SmoothieChart` on the same store and hover overlay |
| History | Hardware | CPU, memory, disk I/O and network cards in one `HistoryHoverProvider` |
| History | Network | One traffic card per interface, with its own range |
| History | Docker (Containers) | CPU and memory stacks per container |

## Live charts

### Where samples come from

Two sources feed one buffer.

- Live samples. The page polls `monitoring.get_live` every
  `DASHBOARD_REFETCH_FAST_MS` (1 s) and passes the latest reading to
  `LiveChart` as `value`. `LiveChart` appends that value to the series every
  second from its own timer (`appendLiveSample`), so sampling does not follow
  React's render cycle. The Network page does the same from
  `NetworkInterfaceList.tsx`.
- History backfill. A buffer with no usable data is seeded once from the
  monitoring history (`get_cpu_history`, `get_diskio_history`,
  `get_network_history`). The caller passes a `fetchHistory` function that
  turns the history rows into points per series id. It runs one-shot with no
  cache entry, because the request carries a rolling `from_ms`.

### The series store

`liveSeriesStore.ts` is a module-level registry of smoothie `TimeSeries`, keyed
by an id such as `cpu:usage` or `network:rx:<interface>`. A chart gets its
buffer with `getLiveSeries(id)`, which is idempotent and safe to call during
render. The buffers outlive the components that draw them, so leaving the
Dashboard and coming back keeps the line. A hard refresh starts empty; the
backfill covers that gap.

Two charts that use the same id share one buffer. The store does not cap the
number of samples itself.

Staleness. `useLiveSeries` calls `resetStaleLiveSeries` in an effect. A buffer
whose newest live sample is older than `LIVE_STALE_AFTER_MS` (20 s) is cleared,
so the chart does not draw a line across the time nobody was sampling. A buffer
that is empty or was just cleared is backfilled. The store records the time of
the last live append only; the effect, not render, does the clearing, so render
stays pure.

Hidden or unmounted pages. When a chart unmounts, its timer is cleared and
smoothie is stopped, and the buffer stays in the registry. Nothing in these
files reacts to a hidden tab. The only protection against a gap is the 20 s
staleness rule on the next mount.

### Backfill

`useLiveSeries(ids, fetchHistory)` returns the `TimeSeries` for `ids` in order.
When a buffer needs seeding it makes one request for all of a chart's series:
`resolution: "1m"`, `from_ms: now - LIVE_BACKFILL_WINDOW_MS` (90 s) and
`limit: 40`. `backfillLiveSeries` drops points newer than now, so a skewed
server clock cannot put samples in the future. A failed fetch is ignored and the
chart fills from live samples. A response that arrives after the effect was
cleaned up is discarded.

The history routes are privileged. The hook skips the backfill unless the
`monitoringAvailable` capability is on and the session is privileged
(`useAuth().privileged`), so a session without sudo starts empty and fills from
live samples. See [Privilege pattern](./privilege_pattern.md).

### Constants

`constants/liveCharts.ts` is the one place for the numbers the store, the hover
overlay and the graphs share.

| Constant | Value | Meaning |
|---|---|---|
| `LIVE_MILLIS_PER_PIXEL` | 50 | Scroll speed, about 18 s across a 350 px canvas. Smoothie quantizes scrolling to whole pixels, so a high value makes the pan step; 50 ms/px advances 20 times a second and still looks continuous |
| `LIVE_BACKFILL_WINDOW_MS` | 90 000 | How far back a backfill reaches |
| `LIVE_STALE_AFTER_MS` | 20 000 | Idle time after which a buffer is cleared and re-seeded |
| `DASHBOARD_REFETCH_FAST_MS` | 1 000 | Polling interval for the live gauges and charts; other pages (VM, Hardware) use it for their fast polls too |

### The chart

`LiveChart` owns the whole lifecycle: the buffers, the backfill, the sampler,
the `SmoothieChart` and the hover overlay. A caller describes only its series
(`id`, `color`, `format`, optional `label`, `value`), an optional fixed
`maxValue` (otherwise the y-axis scales to the data with a 15% margin) and
`streamDelayMs`, smoothie's render delay. The chart starts at zero, draws
a bezier line with a faint fill, and shows no axis labels. `legend` adds a
"label: value" line per series under the canvas. The effect rebuilds the chart
only when a colour, `maxValue`, the series list or the delay changes, and its
cleanup clears the timer, stops smoothie and detaches the series.

## Hover and tooltip

Smoothie's own tooltip is off. `LiveChartHover` draws a crosshair and a tooltip
over the canvas, so one pointer position can drive every chart.

- The position is stored as pixels from the canvas's right edge. All live
  charts scroll at `LIVE_MILLIS_PER_PIXEL`, so the same offset is the same
  moment on every chart, and hovering one chart shows the crosshair on all.
- The hovered time is `now - delayMs - offset * LIVE_MILLIS_PER_PIXEL`. The
  store keeps the clock the overlays use, and a single shared ticker refreshes
  it every second while a hover is active, so values follow the samples
  scrolling under a fixed crosshair. Components read the clock from the store,
  never from `Date.now()` in render.
- When the last overlay unsubscribes (a route change in the middle of a hover,
  where `pointerleave` never fires) the store stops the ticker and clears the
  position.
- Values come from `sampleLiveSeries`, which finds the nearest sample by binary
  search and returns nothing when none is within 10 s. A moment with no value
  for any series shows no tooltip.
- The tooltip sits on the side of the crosshair that has more room and shows
  the time with seconds (`formatChartClockWithSeconds`), then a row per series:
  a colour chip, the formatted value and the label. `liveTooltip.ts` defines
  the row shape.

## History charts

### Ranges

`historyRanges.ts` lists the windows every history card offers. A card picks the
range; the card's group shares it so the charts stay synchronized.

| Range | Resolution | Rolled-up resolution | Poll | Window |
|---|---|---|---|---|
| 1 Hour | `1m` | `1m` | 15 s | 1 h |
| 12 Hours | `1m` | `10m` | 60 s | 12 h |
| 24 Hours | `1m` | `20m` | 60 s | 24 h |
| 7 Days | `60m` | `60m` | 5 min | 7 d |
| 30 Days | `60m` | `60m` | 5 min | 30 d |

`historyRequest(range)` builds the request: `resolution`, `window_ms` set to the
range's window, and `limit` 6000. The limit covers a day of minute rows at the
shortest collector interval and still bounds the 30-day range. With
`{ rollup: true }` the request reads `rollupResolution` instead. The Docker
container cards use that, because a day of minute rows for dozens of containers
would pass the bridge's 16 MiB response frame. The tiers themselves are
described in [Monitoring](./monitoring.md), "History store".

The cards poll with TanStack Query at the range's `refetchMs` and keep the
previous data while a new range loads.

### Access and empty states

`useHistoryAccess` needs the `monitoringAvailable` capability and a privileged
session; without sudo it returns the reason "Historical monitoring requires a
privileged session." and the card sends no request. `historyCardMessage` picks
what the card body shows instead of a chart: the unavailable reason, the error,
"Loading history…", or "Historical data not available." when there are no
points.

### The chart

`HistoryAreaChart` renders SVG sized by a `ResizeObserver`. It takes series of
`{ t, v }` points and these options.

- `windowMs` fixes the x-axis span, anchored at the newest data point. If the
  data covers less, the left side stays empty. Without it the axis spans the
  data.
- `yMax` fixes the y-axis (for example 100 for percentages); otherwise the
  maximum is rounded up to a clean value in 1024-based units. Four divisions
  are drawn with the tick labels on the right. The first and last timestamps
  label the x-axis.
- `stacked` draws cumulative bands, first series at the bottom. The tooltip
  still shows each series' own value, top band first.
- `dimmed` series are drawn faintly and left out of the crosshair dots and the
  tooltip, so a filter can focus a few bands of a large stack without changing
  the stack's total.

Gaps. A `v` of `null` is an unavailable sample and draws as a gap. The line is
split into segments at each null, and in a stacked chart a null in either band
breaks that band. Downsampling never averages across a null, so it cannot
reconnect the two sides; a measured zero stays a value.

Smoothing. The chart keeps about one point per 4 px of plot width (at least 40).
Beyond that it averages runs of consecutive samples, which is what makes the
line read as smooth, and draws a monotone cubic path through them, so the line
never suggests a peak the data does not have.

### Synchronized hover

`HistoryHoverProvider` creates a `HistoryHoverStore` for a group of cards, and
`SynchronizedHistoryAreaChart` reads and writes the hovered timestamp through
it. Only the chart leaf re-renders as the crosshair moves. A chart outside a
provider throws. A chart given no `onHoverTimeChange`, such as the Network
page's single card, keeps its own local hover.

The crosshair snaps to the nearest sample. The chart takes focus (`tabIndex` 0,
`role="img"`) and the left and right arrow keys move the crosshair one sample;
focus starts at the newest sample and blur clears it. The tooltip shows the
formatted timestamp, then a row per visible series: chip, value, the point's
optional `detail` and the series label (when there is more than one series). It
splits into two columns above eight rows.

### Time formatting

`timeFormat.ts` holds the shared `Intl.DateTimeFormat` formatters, in the
browser's locale.

| Use | Format |
|---|---|
| History ranges up to 24 hours (`useHistoryTimestampFormatter`) | hours and minutes |
| History 7 Days and 30 Days | short month and day |
| Live tooltip | hours, minutes and seconds |

## Colours

Both kinds of chart take their colours from the theme's `chart` entries (`rx`,
`tx`, `neutral`) and the primary colour; a saved theme can override the three
chart colours.

- Live charts draw on a canvas, and canvas strokes cannot read CSS variables.
  `LiveChart` maps each series' `color` (`rx`, `tx` or `primary`) to the
  resolved value through `useAppTheme()`, and derives the grid and fill with
  `alpha()`. `NetworkTrafficGraph` does the same. The chart is rebuilt when a
  resolved colour changes.
- History charts are SVG. Callers pass colours as CSS variables
  (`var(--app-chart-rx)`, `var(--app-palette-primary-main)`) or computed `hsl()`
  strings for stack bands. `alpha()` turns a `var(...)` into a `color-mix`, so
  fills keep their opacity. Grid, axis text and the crosshair use the resolved
  `chart.neutral`.
- The tooltip, live and history, is plain HTML styled by `chart-tooltip.css`
  from `--app-*` variables, so both kinds look the same.

This is why charts are exempt from the styling rule that keeps colour
computation inside `components/ui` and `theme/`. In
`test/guards/styling-boundary.test.ts` the whole `components/charts/` directory
is on the list of paths that the theme owns, so none of the guard's patterns
apply to it. `components/charts/LiveChart.tsx` and
`routes/_authenticated/network/-components/NetworkTrafficGraph.tsx` are also
named in the list of resolved-colour readers, with the reason "smoothie canvas
strokes take resolved colours". The guard fails if a listed file stops needing
one.

## Tests

The unit tests beside the code:

- `LiveChart.test.tsx` checks that timers are released on unmount, that buffers
  keep their samples across remounts (also under `StrictMode`), that the latest
  value is sampled each second, and that the legend renders.
- `useLiveSeries.test.tsx` checks that the backfill is requested only in a
  session with sudo.
- `useHistoryAccess.test.tsx` checks the same rule for the history cards.
- `HistoryAreaChart.test.ts` checks that downsampling keeps gaps and zeros.
- `HistoryCard.test.ts` checks that the hover store notifies subscribers only
  when the timestamp changes.

`test/guards/styling-boundary.test.ts` holds the colour rule above.

`make test-frontend` runs the unit tests, and `make check-frontend-quiet` runs
the whole frontend check.

## Known limits

- `sampleLiveSeries` reads the `data` array of smoothie's `TimeSeries`, which
  smoothie does not type, so a smoothie upgrade can break the tooltip lookup
  without a type error.
