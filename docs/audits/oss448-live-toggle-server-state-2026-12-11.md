# OSS-448: World View terrain Live default (11 December 2026)

[PR #979](https://github.com/carbon-mine/carbonpanel/commit/259f44ee6abd1f6a1953d543b491889230761c24)
addressed a mismatch: a stopped server could still have a native map, so
renderer availability alone could start periodic terrain checks. This was a
change to the initial toggle state, not to the refresh interval.

## What the tests distinguish

- The [server-page contract](../../web/carbon-panel/src/routes/servers/scheduling-ui.contract.test.ts)
  checks both the preview and the dialog. They set `serverRunning` to true for
  `RUNNING` or `STARTING`.
- The [workspace test](../../web/carbon-panel/src/lib/components/worldview/WorldViewWorkspace.native-dimension.dom.test.ts)
  checks that an explicit `false` starts Live off. The direct map route
  `/worlds/[server]/[world]` passes no inventory state. There the workspace
  derives its default from map status, not a confirmed running server.
- The [viewport tests](../../web/carbon-panel/src/lib/components/worldview/NativeMapViewport.dom.test.ts)
  check explicit `true` and `false` values. The [test host](../../web/carbon-panel/test/fixtures/native-map-viewport-host.svelte)
  defaults `initialServerRunning` to `true` and passes it to the viewport.
  Even the default case therefore supplies `serverRunning`; it does not test
  omitting the viewport prop or changing server state after mount.
- Live off does not mean no requests. The [loader tests](../../web/carbon-panel/src/lib/features/worldview/native-map-loader.test.ts)
  distinguish complete saved tiles from incomplete ones that need a recheck.

## Evidence limits

The original review did not exercise manual refresh with Live off through
settled viewport tiles, or compare real server save cadences. The
[60 versus 120 second question](../plans/live-terrain-and-save-flow.md#open-questions)
needs that evidence; initial-state tests cannot settle it.
