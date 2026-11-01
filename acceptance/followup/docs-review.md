# Follow-up documentation acceptance

Changelog: 2026-11-01 — replace runtime source-text matching in FUC-8c with a documentation review oracle.

## FUC-8c: backup boundary

Review `docs/recovery.md` against these user-visible requirements:

- A project backup includes databases of hosts running on this machine.
- A remote host requires its own backup procedure.
- Both facts appear in the backup instructions where a user will find them.

Equivalent wording and heading changes are permitted. A runtime test that searches one literal sentence cannot establish documentation accuracy. Record the document head and review verdict with the acceptance evidence. This change preserves both facts; it does not count a keyword search as a review.
