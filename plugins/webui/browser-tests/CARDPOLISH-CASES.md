# AT-323 CARDPOLISH browser cases

Changelog: 2026-11-18 — adopted Alice's addd44e B-2 owner-run-agent ruling; corrected visible-popup sampling; tester-first cases and migrations from main 007b7fe3.

Authority: `dev-notes/implementation/2026-11-18-cardpolish-worker-card-polish-contract-claude.md`, Alice's freeze 3084408.

`cardpolish.spec.ts` is collected by the default sharded runner in desktop and phone projects, with no retries. B-1, B-3, B-4 and B-5 control page input via the existing P6 wire fixture; these are geometry/text/style proofs, not real-room integration acceptance. B-2 uses WorkerviewRoom, real core, Web UI plugin, session manager, its Claude adapter and the shared model-free app, with private homes, scratch rooms and ports. No model account or live room is used.

| Case | Observable | Method |
| --- | --- | --- |
| B-1 | Idle and busy workers with 60-character names: avatar/block centres within 1 px (top aligned if taller); badge/name left edge within 1 px; one-line ellipsis/title; full-width description after header; no edit controls; value/label vertical overlap; desktop 28 px minimum and phone 44 x 44 px minimum; Arrow Down first value focus | DOM geometry, computed styles, accessible controls, keyboard |
| B-1 person | Full long person name wraps without clipping or ellipsis | Text range line geometry |
| B-2 | Idle/busy Model and Auto-compact open existing dialogs; standalone role confirmation; Cancel returns trigger focus; actual profile PUT; readback and new Make a worker item; desktop right-click omits moves; phone long press includes both moves | Shared scratch room/real host; observe page request and real room readback |
| B-3 | Exactly one foot, Conversation selection and both tabs; host offline Actions-only; empty/error texts and Try again | P6 fixture; real page rendering and fault read |
| B-4 | Hover transfers into popover, leave closes after 200 ms +/-100 ms; click pins; Escape focuses gauge; phone tap toggles; 390 px bounds; open row updates preserve meter node | Browser clock at pointerleave and removal; DOM and focus |
| B-5 | Desktop/phone, motion/reduced: card, member menu, usage popup, panel duration matches token or <=1 ms; first rendering opportunity has current text; instant dismissal; manual tool-group height/opacity animation and <=1 px final button displacement | MutationObserver and first requestAnimationFrame computed styles; group geometry |

B-2's edit arm uses an owner-run agent under Alice's in-place correction addd44e (reply msg_q432080qs06ffza83pwhegfa10). The real room has exactly one human, and Web UI acts as that human; CP-6's self-exclusion is unchanged. Person presentation remains B-1. The owner-run enrollment uses the real /v1/sessions/agent:join route without a model.

Migrations retain existing non-obsolete assertions: shared cardEdit uses value buttons or the member menu; WORKERUI keeps description, facts, keyboard walk, menus, command read/retry, conversation layout and grouping. Its old two-foot-button path now selects Actions from Conversation. Its role-with-edit-draft case is replaced by a standalone confirmation with failure and focus return (CP-6 removed the underlying edit dialog). W3/W3b, Plainwords, restructure, UI polish and catalog entry paths/texts move to CP-2/3/4/6. No screenshot baselines are retaken in step 1. Step 2 owns C-1 and G-1 at Dave's reviewed exact composition.


Fail-first proof is retained at `~/Documents/Project/teamup-work/logs/cardpolish/step1/summary.json` and `HANDOFF.md`. Product source and shipping assets are unchanged from main 007b7fe3 throughout. The initial 18-key run is at 948ec2d8; the visible-menu observer correction is proven only by the two reduced-motion keys at 3095fd67; the two newly ruled B-2 edit keys are at 826307d0. Other entry failures are carried without rerunning them. Later fixture/selector corrections only affect assertions beyond those first failures; group duration checks are tightened to the exact fast token. This is failing-on-base evidence, not candidate acceptance. Step 2 must exercise all downstream assertions on the reviewed composition.
