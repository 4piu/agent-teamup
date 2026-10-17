# AT-56 Web UI memory evidence

## Run

Chromium headless ran for 60 minutes against the existing mock room using:

```sh
node plugins/webui/browser-tests/mock-server.mjs
node experiments/2026-10-17-webui-memory/run-soak.mjs
```

The harness sent one message every three seconds across `global`, `webui`, and `ops`, changed reactions/read state/presence, added a PNG every two minutes, changed channels every 30 seconds, and interrupted the core stream every ten minutes. Measurements followed forced GC every five minutes. Native Safari/Web Inspector was unavailable on this Linux host; no Safari confirmation is claimed.

## Growth curve

The complete curve is in `evidence/metrics.json`. Forced-GC JS heap was 7.63 MB at minute 5, peaked at 8.73 MB at minute 35, and ended at 8.48 MB. From minute 20 through 60 it stayed within 8.38–8.73 MB. DOM nodes ended at 2,704 versus 2,907 at minute 5; listeners ended at 733 versus 1,037. Documents stayed at 7. Instrumented live blob URLs and intervals stayed at zero; pending timeouts stayed between 2 and 4. EventSource count alternated between 1 and 2 around reconnect sampling and did not trend upward. The rendered channel list stayed bounded at 40–47 messages when a populated channel was selected.

Heap snapshots at minutes 5 and 60 contained 2,115 and 2,150 nodes with nonzero V8 `detachedness` respectively (+35, no monotonic DOM/listener growth). Aggregate self-size diff is recorded in the two summary JSON files. The largest increase was 3,196,800 bytes in `blink::NetworkResourcesData::ResourceData`, Chromium's inspected network-resource cache; this did not appear in `JSHeapUsedSize` and is not an application retainer path. Code/JIT structures were the next largest increases. No growing application collection appeared among the top aggregate self-size classes.

## Suspect verdicts

- **Message store/history:** no unbounded rendered-list or forced-GC heap growth was observed. The visible list stayed bounded, including after channel switches.
- **Image previews/lightbox:** no live instrumented `blob:` URL survived a measurement. The exercised attachment path did not leak object URLs.
- **Reconnects:** EventSources oscillated between one and two during reconnect convergence and did not accumulate; documents and listeners were flat after minute 20.
- **Timers:** two to four timeouts remained; intervals were zero at every sample. No accumulation was observed.
- **Notifications:** the headless run did not grant notification permission, so retained `Notification` instances were not exercised. This remains unproven by this run.
- **Avatars:** no application-cache class showed material growth in the heap summaries; the stable forced-GC plateau supplies negative evidence, not a formal cache bound.

## Recommendation

The prescribed Chromium workload does not reproduce unbounded Web UI memory growth. Do not ship a speculative production fix from this evidence. A follow-up on macOS should run the same workload under Safari Web Inspector and enable notifications, because those two paths remain unconfirmed. If Chromium resource-cache growth matters in longer tooling sessions, repeat without DevTools heap capture or with cache disabled to separate inspection overhead from page memory.

The process printed a rejected API request after the minute-60 artifacts were complete because an async traffic callback overlapped harness teardown. This is a harness shutdown race and did not affect the twelve measurements or final snapshot.
