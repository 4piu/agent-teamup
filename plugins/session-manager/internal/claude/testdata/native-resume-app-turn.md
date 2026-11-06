# native-resume-app-turn.jsonl

Provenance: lines 22-32 of `teamup-work/logs/F-STOP/native-resume-stdout.jsonl`
(Claude Code 2.1.302, F-STOP probe, 2026-11-05), SHA-256
`06713476f90bf226aa138af4086fc89e8f468e295e1d1b02bd6f07f39dfe6deb`.
They are the app-started turn after the caller's turn (line 20 is the
caller's result, line 21 its closing `command_lifecycle completed`): a
`control_response`, the task frames, `system init`, three `thinking_tokens`,
two `assistant` frames and the `result` without `user_message_uuid`.
There is no `command_lifecycle started` in them.

Bytes are verbatim except one normalisation: the recorded session ID
`6a6a6978-3311-4c17-8972-05a17a43a64a` is replaced by the test's session ID
(`scriptedSession`), because the controller refuses frames of another session.
