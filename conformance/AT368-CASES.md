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

## A-3 — defaults and rename-driven initials

- Enrol a fresh agent and attach a person with neither picture field set. The
  agent's Edit details dialog selects **Robots**, the person's Edit profile
  dialog selects **Initials**, and each default choice is the picture shown for
  that member.
- Rename the person without choosing a picture. The save sends the name only,
  keeps both picture fields unset, and the person's displayed default initials
  change to match the new name.
- An already chosen family and seed are not replaced by either kind-based
  default when the member is renamed.

## A-4 — family choice, persistence and default

- Edit a fresh agent. The Picture field exposes exactly the eight family tabs
  in the specified order; changing tabs changes the seven shown choices without
  saving anything.
- Choose a non-default **Pixel art** picture and Save. Exactly one member PATCH
  carries the current revision plus `avatar_family: "pixel"` and the chosen
  non-empty `avatar_seed` together.
- The chosen picture appears for that member in the roster, their conversation
  message and their member card. Reloading keeps the same picture and reopens
  Edit details with **Pixel art** and the current choice selected.
- Choose **Default picture** and Save. Exactly one PATCH clears both picture
  fields with empty strings; the stored member has both values unset and the
  agent returns to its Robots default.

## Touched-screen acceptance

- At desktop and phone widths, in light and dark themes, scan Edit details, the
  roster, a conversation containing the member and the open member card for
  layout-bounds and WCAG accessibility findings. The family strip follows the
  existing SR-2a overflow behavior, all choices remain operable, and no screen
  gains an overflow, overlap, clipping or accessibility finding.

A-5 is Vera's page-unit case. A-6 is install smoke. A-1's live-room-copy
migration rehearsal and visual verification are separate from this
synthetic-copy test.
