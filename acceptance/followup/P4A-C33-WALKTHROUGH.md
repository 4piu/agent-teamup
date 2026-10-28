# C-33 fixture walk-through after actor-expiry setup failure

Scope: TestP4aC28bFixedSizeAndC33Budget only. Read-only end-to-end source/evidence audit; no run. Task msg_ca8ms33fj4502hmnpdmk1dxksw. The slice-05 first trace remains unchanged: 10,000 POSTs completed, final agent read was rejected with401 after the agent's90s lease expired. That is an authenticated-actor precondition failure, not a slow summary query. The raw prior product marker is retained, with this disposition recorded separately.

| Stage | Eligible precondition / method | Bound / stop / oracle |
|---|---|---|
| Driver | Exact named test and pinned binary/core; no retries | Only C33 gets Go300s and outer315s; other12 retain90/105; fail-closed driver unchanged |
| Before setup | Check the caller's remaining Go deadline | Require at least population240s +30s; undersized caller fails setup immediately |
| Room | Existing newFixture installs pinned core, starts a fresh isolated room and registers cleanup | Existing scratch-only HOME/XDG; cleanup server-down is registered before init/install; no live state or native/model |
| Human sender | p4Room obtains an attached human operator session | Used for channel lookup and each API send; explicitly heartbeaten too |
| Agent reader | p4Actor enrolls and authenticates the same agent receiving all10k rows | No reconnect or identity change. Heartbeat renews the original session through POST /v1/session:heartbeat with an empty body |
| Initial eligibility | Synchronous heartbeat of both human and agent before population | Require200 and parse Teamup-Session-Expires-At as RFC3339Nano; expiry must extend beyond the next20s renewal. Failure uses P4A_SETUP_FAILURE |
| Population | Exactly10,000 p4Send calls/real POST /v1/messages, same global channel, agent recipient, normal priority, distinct volume-N text | Existing201 + admitted ID checks each row. No direct SQL seed, fixture DB mutation, shortened dataset or alternative actor. All dataset/index/receipt state still comes through normal API admission |
| Leases through setup | Before each next send, synchronously renew both actors if20s elapsed | Existing p4Request caps each call at5s, so renewal is checked frequently relative to90s lease. No background goroutine races or mutation of t from another goroutine. Failed renewal stops setup, never retries silently |
| Three-row checkpoint | Force both heartbeats immediately before reading the first summary | Same summary reader/route and fixed-shape sample. Renewal is outside any timed summary query |
| 3,000-row checkpoint | Force both heartbeats immediately before the larger fixed-shape sample | Existing numeric-normalized response-length equality is unchanged |
| Setup wall clock | Population timer includes the renewal calls and checkpoint reads | Same240s setup guard; failure occurs before Go alarm so registered cleanup can run. Population elapsed is logged separately |
| Final eligibility | After row10,000 and its setup log, force a fresh heartbeat of both original actors |200 plus future expiry positive controls run immediately before time.Now. No warm-up summary query is added and no reconnect changes the reader |
| Timed observable | Only then start the existing timer and call p4Summary(agent,0) once | Exact same HTTP/decode/shape path; count==10,000 and elapsed strictly<200ms. No renewal/authentication setup is included in that measurement; no delayed row is removed |
| Cleanup / reporting | Existing t.Cleanup stops only the owned room and retains first failed fixture evidence | Driver stops on setup/unclassified/panic/timeout/cleanup failure. Grant holder still verifies no surviving process, isolation fingerprints and disk/cleanup. No standalone runtime validation is claimed here |

No other actor is used by this case: no separate operator, connector, host or browser session. The human's POST traffic already renewed it during slice-05, but explicit paired heartbeat removes that implicit assumption. Heartbeats add no messages and do not change priority/recipient selection, fixed-shape counts, receipts or the timed summary route. Runtime validation still requires the next separately granted C33 run; no third setup pass is asserted to have occurred.
