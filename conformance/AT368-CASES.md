# AT-368 room acceptance

Base: `13cd04d70053e7b826465202ac1829e3aba3cb81`. Spec:
`dev-notes/implementation/at368-picture-families.md`; PATCH interface:
`dev-notes/implementation/interfaces/p7-w1-w2.yaml` at notes `5ce760b`.

- A-1: create a synthetic room at schema 0052 with chosen agent and human
  seeds plus an unchosen agent. VACUUM INTO a private copy; apply the actual
  migration 0053. Chosen seeds stay byte-for-byte and acquire `thumbs`;
  the unchosen member stays NULL; revisions stay unchanged. The source and
  its 52-entry migration ledger stay unchanged. Check stored-family bounds.
- A-2 document: GET member, member list and snapshot include `avatar_family`
  explicitly as null on an unset member, rather than omitting it.
- A-2 PATCH: save family, seed, name and description together with exactly
  one revision bump; read back; reject a stale revision; omit family and
  retain it; clear family without changing seed; save unknown valid family;
  clear family and seed together for default choice. Accept 1 and 32
  characters and a future family id. Reject uppercase, whitespace, 33
  characters, underscore and non-ASCII with the exact 400 code/text, without
  changing any field or revision.

Wanda: A-3 defaults/rename and A-4 family tabs/choice/save/default/reload,
focused browser on Edit details, roster, conversation and member card,
including the page-change bounds and accessibility checks. A-5 is Vera's
page-unit case. A-6 is install smoke. A-1's live-room-copy migration rehearsal
and visual verification are separate from this synthetic-copy test.
