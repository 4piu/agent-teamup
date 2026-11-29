# AT-356 permanent phone regression cases

## Changelog

- 2026-11-29: cases from PF-1..PF-5, including revised insecure bell and Settings sentence. Non-loopback fixture reused unchanged from Wanda's AT-355 tester patch.

B-1: At 390 with touch emulation, light and dark, open Channels then Members. Compare focus restoration with Close, reopen and tap outside. Require drawer close, the click target to be the scrim rather than the content underneath, and zero sent messages.

B-2: At a real non-loopback HTTP hostname (browser host resolver maps it to the isolated mock), verify isSecureContext=false. Tap Notifications: require the exact PF-2 sentence and tooltip. Outside tap dismisses it; reopening auto-dismisses within six seconds. Touch-only hides the keyboard hint and drops its aria-describedby.

B-3: Focus the composer at 390. Shrink the actual visual/layout viewport to 490 using CDP device metrics; composer bottom must equal visible bottom within 1px. Restore 844: conversation height grows back and the composer returns to the bottom. This is desktop browser CDP keyboard-height emulation, not a physical Android keyboard run.

B-4: At 1440 and 390 open Your status, select an Away after idle option and leave the closed select focused. One click outside closes the popover.

Execution: exact product 7d83774fa, plus tester-only overlay. No product assets rebuilt. Eight cases (B-1..B-3 both themes, B-4 both widths). Original results retained, no automatic retry; setup failures classified separately. Evidence under teamup-work/logs/at356/tess. Cleanup owned browser/mock, dependency link and output after retaining evidence; native sessions and live room untouched.
