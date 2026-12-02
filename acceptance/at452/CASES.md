# AT-452 acceptance cases (terminal and scan)

The frozen contract is `dev-notes/implementation/at452-one-word-per-thing.md`
(T-1, T-3, W-1, A-1). Runner: `acceptance/at452/run.py` with
`AT452_ENTRY` (the built `teamup`), `AT452_CHECKOUT` (the checkout it was
built from) and `AT452_SCRATCH` (a scratch folder the runner owns). It starts a
real room in a scratch project (`teamup setup --from <checkout> --connect none`)
and stops it afterwards.

- **C-1 — room catalog (T-1).** `config show --json` has the new label and
  description of the five changed keys, byte for byte; a settings file that
  names the two removed wake keys makes `config reload` print their new texts.
- **C-2 — help texts (T-3).** The changed lines of `help send`, `help
  dismiss`, `help agent` and each `help agent <command>`, `help init`, `help
  delete`, `help check`, `help connector`, and the `agent hosts` line of
  `help --all`, read as the contract says (whitespace-normalised substrings).
- **C-3 — outputs and errors (T-3), real room.** `seen <unknown id>`, `agent
  stop <unknown name>`, `agent start` with no name, the sent line with its
  `retry key`, a message over the size limit, and `connector claude install`
  / `uninstall` read as the contract says.
- **C-4 — one word (A-1, W-1).** A closed scan, with the W-1 words and the
  exceptions listed in the runner (flag names, command names, the plumbing
  commands' error prefixes, `/mcp`), over: (a) every help page and the
  `config show` text and JSON of the real room; (b) the string literals of the
  terminal's Go source (`internal/cli`, `cmd/teamup`) and of
  `internal/configprovider/keys.go`; (c) the string literals and JSX text of
  the page source (`plugins/webui/frontend/src`, not tests). It passes when it
  finds none; each finding is changed by the developer or, if it is outside
  the spec's list, added to the exceptions by the design PM's ruling (never by
  the developer).
- **Not in this runner:** the menu's own texts and the agent manager disable
  prompt are checked by the developer's unit and PTY cases and by C-4(b);
  `agent list`'s badges, the operator-inbox error, the key-generation
  failures and the agent manager launch errors are produced only by unit
  cases (no scratch room reaches them).
