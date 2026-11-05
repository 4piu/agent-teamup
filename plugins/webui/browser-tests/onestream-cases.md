# ONESTREAM tester cases

2026-11-05: first cases, at assignment main 9e257d3b; current frozen O-2 includes the 32efc3f ruling. This is a tester-owned case list; no product source or assets are edited.

- A-1 / O-3, O-4: actual Chromium HTTP/1.1 pool, one context, four ready desktop tabs. A peer in the real room sends; all four render within 1 s. Fifth tab shows the exact modal/status text, no button, no activation or room traffic. Each ready tab has one pending room stream, `/api/v1/events`. Close tab two; fifth renders the message within 2 s. HTTP traffic/pending requests attach on failure, including a fourth tab that cannot load.
- A-2 / O-1: a maintained transparent room seam records real POST /v1/activity without replacing responses. One ready tab remains open 60 s; record at-once/~3.3 s pulses, close it, observe through 185 s after close, require none from 180 s. Real wall clock, no product clock replacement.
- A-3 / O-2: a second independently paired browser revokes the first through Settings/Access. Observe actual event-stream completion and denied overlay, <=1 s. Administrator stays usable. Desktop and phone.
- A-4 / O-3, O-4: two phone tabs, actual composer/send; the other receives within 1 s, both stay usable without overlay.
- A-5 remains developer-owned launcher unit evidence, including the reviewer's stale-renewal ordering regression; never replaced by browser checks.

Invocation: run-onestream.py --head <exact-product-head> --binaries <private-teamup/core/webui-directory> --scratch <fresh-short-own-path> --evidence <own-path> --node-modules <maintained-dependencies>. Optional --grep and --project bound fail-first or affected acceptance. Runner uses pinned Playwright 1.63.0 image, 4 CPUs/8 GB, own homes/rooms/outputs, dynamic launcher ports, no 4179; checks load/RAM/disk floors throughout. Each case records Playwright duration, setup and binary/asset hashes; supervisor records wall and resources. Main failure proof and candidate proof remain separate. Generated assets are accepted exactly as committed.

Cleanup: test harness closes every extra browser/proxy; real room fixture tears down its own launcher/core and records cleanup. The task packet verifies remaining containers and scratch resources before claiming cleanup.

2026-11-05 fail-first: tester a3049077 on main 9e257d3b, command logged under logs/AT130/base9e/a1/command.json. A-1 fails at fourth tab navigation (10 s timeout), with three real pages each holding browser-presence + api/v1/events and the fourth document request pending. 14.002 s supervisor / private 4 CPU, 8 GB container; no resource abort. This proves the six-connection failure at its first blocked hop. Failure screenshot/trace/native request inventory retained. A subsequent method correction selects the waiting overlay by its specified role=status (rather than assuming it is a dialog); it is after the failing fourth-tab hop and does not change the base proof.
