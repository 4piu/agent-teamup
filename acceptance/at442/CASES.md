# AT-442 acceptance cases

The frozen contract is `dev-notes/implementation/at442-command-names-and-help.md`.

- **C-1 — help index.** With `NO_COLOR=1`, `teamup help` is byte-for-byte the
  frozen grouped index.
- **C-2 — complete help.** The developer-owned closed-list unit test derives
  every public command and subcommand from the dispatch tables and proves that
  `help --all` lists each exactly once. The acceptance runner also rejects
  duplicate command lines and hidden commands in the rendered page.
- **C-3 — command moves.** Existing acceptance, conformance and browser
  fixtures invoke the new names; their behavioral assertions are otherwise
  unchanged.
- **C-4 — removed names.** Every removed top-level name and the three removed
  `server` subcommands exit 2 with the exact unknown-command line.
- **C-5 — setup.** A new folder succeeds, a repeat reports completed steps,
  and an install failure leaves initialization complete so a rerun resumes.
- **C-6 — plain command.** Non-terminal `teamup` prints the exact not-set-up,
  stopped and running states and exits 0.
- **C-7 — plumbing.** The existing session-manager, connector bootstrap and
  Web UI `server ensure` cases remain behaviorally unchanged.
- **C-8 — shipped text.** The runner scans the frozen shipped-text scope for
  old command spellings.
- **C-9 — page text.** `ui-primitives.spec.ts` checks the gallery's runtime
  notice, and `pluginpage.real.spec.ts` keeps the release-notice command text
  current. They run with the focused browser batch at the final head.
- **C-10 — menu argv.** The developer-owned AT-441 menu unit cases exercise
  the renamed argv.

