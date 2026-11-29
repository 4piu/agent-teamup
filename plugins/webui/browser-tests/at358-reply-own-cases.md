# AT-358 browser cases and run plan

Frozen spec (amended notes b0aecb7): dev-notes/implementation/2026-11-29-at358-reply-own-keeps-recipient-claude.md, RO-1 / RO-2.
Base: main 84731641f0cf476e20cd5da596e216599ae3d2ac.

- B-1 (RO-1), desktop and phone: make the room contain exactly one person (the caller) and one active agent; put that agent in #ops. Explicitly address and send a message to the agent through the composer. Verify the admitted channel and recipient, and find the resulting sent message by its unique text. Reply through the sent message's action. The composer must quote that message and show exactly the agent pill, with no Everyone pill.
- Existing reply/composer/recipient regressions (RO-2): composer-reply.spec.ts, replycaret.spec.ts, recipient-picker.spec.ts and recipient-picker-retention.spec.ts. These cover reply targets and cancellation, editing/focus, explicit recipients, Everyone and retained recipient selections. Confirm the final selection against the candidate source diff.
- Layout bounds and accessibility walks, restricted to affected surfaces: room-global, room-reply-chain, room-message-actions, room-eight-recipients, recipient-picker, composer-reply and composer-reply-all. Shared Reply actions also reach For you and Search; include room-for-you and search-results. Bounds uses its existing 1440/900/390 widths and themes; accessibility uses its existing 1440/390 widths, themes and accents.

## Expected fail-before (source evidence, browser proof pending)

On base 84731641f, composition.ts replyRecipients receives an own message with kept=[mem_claude] and audience less self={mem_claude}. Its own/audience branch permits others.size > 0 and equal sets, returning ["*"]. prepareReply therefore selects the aggregate Everyone pill. B-1 must fail at the final named-agent pill assertion with Everyone in # ops as the actual text. This is a prediction, not a browser result.

## Execution and evidence

Run B-1 against the committed main shipping assets with this tester overlay first. Preserve the first command, exact head, output and unexpected case keys. Then run B-1 and the selected existing cases/walks against the reviewed candidate with tester commits first and committed shipping assets unchanged. Do not rebuild assets. Record fresh versus carried proof in one manifest under teamup-work/logs/at358/tess. Start each isolated container only with load < 8 and at least 4 GB available RAM. No full browser suite or catalog run is selected.

Cleanup: retain the tester worktree and branch until landing; retain evidence until install smoke. Remove temporary typecheck configuration before commit.

## Preserved setup correction

The first control run stopped before Reply: /test/last-message returns the admission input, which has no sender_member_id or id. Both projects failed the invalid sender assertion. Retain that original output as setup-first-results; locate the actual sent row by its unique text instead. This does not change the recipient oracle.

## Amended RO-1 coverage

The spec now names the sole member in every display path. B-1 also checks the default name and Remove control before sending, Cancel reply restore, a draft kept across a channel round trip, and the picker offering that member without Everyone (1). The earlier corrected control proved the own-reply failure on both projects; retain it. Run the extended case on the same main control as well (expected first failure: default named pill shows Everyone), then on the newly composed reviewed product head.
