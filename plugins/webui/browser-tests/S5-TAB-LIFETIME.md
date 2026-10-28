# S5 browser tab lifetime maintenance

Base487a3d23. Follow-up A30 replaces the old ordinary-reload expectation of a new tab with the same32hex tab ID persisted in sessionStorage. The case retains first-page event/presence/alive identity agreement and verifies that same agreement after reload. It captures actual first/reloaded IDs before the equality assertion; that assertion runs first so the old page's fail-first proves the requested A30 defect.

The previous exact alive body `{tab}` is retired by follow-up A31 and the approved S5 map's existing lease machinery row: both browser-presence and browser-session:alive carry `load`. After the A30 equality, the case requires two distinct valid32hex load nonces, each shared between its own events, presence and exact `{tab,load}` alive body. This preserves exact body checking for the current S5 shape; it does not admit arbitrary keys. The replaced-banner Reload/duplicate-tab cases remain W6-06/06b and are not replaced by this ordinary reload mock check.

Mock-only, one execution per desktop/390px width, zero retries. No other case, fixture, product, shipping asset or real room is changed.
