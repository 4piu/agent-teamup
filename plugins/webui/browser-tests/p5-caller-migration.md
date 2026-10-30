# P5 caller migration

Changelog: 2026-10-30 — migrate tester-owned callers to the landed P5 interface under Dave’s grant `msg_mj1qgn9aqcjsmpdkej4xz6vcqm`. Product and shipping assets are outside this commit.

Authority: `dev-notes/implementation/2026-10-27-p5-replies-contract-claude.md`, R-14, R-22, R-23, R-28, R-33, R-34, R-35, R-40 and `interfaces/p5.yaml`. Original failures and exact-base discriminators remain in `teamup-work/logs/P5/acceptance-d56fb4c3/`, including raw Playwright logs/results. The original whole-suite run is retained unchanged; affected reruns are separate evidence.

| Caller | Conversion and retained intent |
| --- | --- |
| Mock admission, question reply, presentation ledger | Canonical ReadState fields; replace removed inbox:acknowledge with inbox:seen. Emit one envelope only for a first Seen change, preserve its first time, return not_found for a missing receipt, remove Seen entries from the canonical inbox projection. No compatibility route. |
| feedback / for-you | Preserve hidden-own filtering, other readers, Removed warning, loaded older pages, preview non-presentation and deliberate opening. Seed a genuinely unseen receipt; observe the new Seen ledger. |
| receipt-display / seen | Preserve visibility preference, live fetching, reader count, exact first time, Escape/focus, pictures and axe. Read/acknowledgment is obsolete under R-22. The extra Seen-to-Read arm is deleted with a citation. A live update adds a recipient’s first Seen fact; it never overwrites that fact. |
| Removed receipt fixture | R-14 retained member document is independent of the active-only snapshot. Exact Removed warnings replace the removed per-message closed-state field. |
| unread-navigation / keyboard | Canonical null Seen facts and unseen inbox counts, with loaded history consistent with the inbox. Keep captured boundary, scrolling, focus, retry, request-count and navigation assertions. |
| no-silent-failures | Move only presentation/receipt fixture and fault injection to Seen; preserve original warning, retry and raw-error suppression assertions. Other existing error-copy failures remain untouched. |
| reply-deadline | Canonical Seen field; preserve independent reply_state/replied_at facts and every deadline/text/geometry oracle (R-40). |
| room | Preserve read avatars, unseen badge, presentation write and no Clear pending. Notice rendering/dismissal is deleted as obsolete under R-23; retain an explicit assertion that the Notices region is absent. |
| real-room | Preserve exact admission and live envelope reread against a real core. Assert the complete landed ReadState and Seen response shape, rather than a removed acknowledgment response. |
| reactions | Keep the negative passive-write guard and use the current Seen route. No reaction oracles are changed. |

Exact-message fault/response matching now compares the URL pathname, retaining the exact message ID while accepting existing tab/load query metadata. The old matcher failure is reproduced on the base; it is a test-method correction, not a product regression or a relaxed UI assertion. The same predicate is used to register and remove a fault route. Presentation fault/hold observers likewise match the exact caller Seen pathname: the retained first trace records a successful Seen POST with tab/load query metadata that the previous terminal glob missed. Both request identity and the original fault/count/ordering assertions remain exact.

The added exact first-time assertions compare the DOM’s canonical ISO timestamp (`new Date(seed).toISOString()`); the instant remains exact. The initial unnormalized Z-versus-.000Z failures are retained separately as tester-method errors.

No P6 capability/host fixture repairs, product changes, native probes or integration skips are included. All original genuine failures remain in the packet; this document does not assert runtime success.
