# AT-391 tester cases

Frozen spec: `dev-notes/implementation/at391-antigravity-conversation.md`
(61d660e). Control: `a253054c5cec354c81185849fc9528f6490b5291`.
Only `acceptance/at391/` is tester-owned. No conformance or other page suites.

- **A-1, rows and pairing:** Read the redacted native sample. Assert all six
  item IDs in order, prompt/reply text, tool kind, first-line summary, compact
  typed JSON input, done/failed/running status, output and call timestamp.
  System and unmatched result rows produce no item. Malformed/non-object and
  missing-type rows do not hide a valid tail; an unknown status remains readable.
- **A-2, paging:** Seed 120 expected items in prompt/two-call groups. Walk newest,
  then before to the start. Compare every ID in order exactly once, enforce
  the 100-item/192-KiB bounds, and require both calls with their paired outputs
  on the same page. Never accept a result-only item. Also walk a single 120-call
  group over the item/JSON budget using item-index continuation. Per Alice's
  a01a78e amendment, a three-result group over 8 MiB must yield exactly one
  gap, ID s50, with the exact size text (9.0 MB).
- **A-3, live tail:** Read a two-call open group. Append one result and read
  after Newer; the same IDs return done/running. Append the second result;
  the same IDs return done/done with their outputs.
- **A-4, rewritten transcript:** Test both a cursor past a shorter rewritten
  file's EOF and a cursor now inside a line. Both return the newest replacement
  with Replaced true.
- **A-5, real route:** Start an isolated real room, host and committed shipping
  page, with a disposable HOME. Create a managed Antigravity worker through
  the real adapter using a model-free ACP fixture. It implements recorded ACP
  shapes and rejects all prompts. Put the redacted sample at the native path,
  open the Conversation tab, and check prompt/reply text plus the tool output
  received through the unchanged room route. Remove the file and reopen:
  require the exact missing-history message. Reads must leave the transcript
  bytes/mtime and worker state unchanged, and make no extra native ACP calls.
- **A-6** belongs to the authorized install smoke: read Gina's actual history
  and check unchanged file size and worker state. This runner never reads it.

`sample.jsonl` is a tester snapshot of Bob's redacted recorded sample (read-only
from his worktree), not a fabricated native-format alternative. A-1..A-4 also
exercise the public adapter seam independently of developer unit tests.

Run from this tester checkout (or its exact committed successor):

```sh
python3 acceptance/at391/run.py --head a253054c5cec354c81185849fc9528f6490b5291 --scratch /var/tmp/at391-control --evidence /home/foo/Documents/Project/teamup-work/logs/at391/tess/control --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules
```

The runner records product/tester heads, commands and file hashes. Browser runs acquire
heavy.lock once, checks load <8/RAM >=4 GB/disk >=5 GB, and removes only its own
lock. A busy lock exits immediately. It archives the product head and stages
only this acceptance directory and two temporary browser files. No source
build modifies shipping assets. A-5 is one Chromium case, retries disabled.
Original failures and setup failures remain in separate evidence directories.
`--only reader` is a scoped, model-free helper check and does not take the heavy
lock; `--only browser` runs A-5 alone after the reader proof.
