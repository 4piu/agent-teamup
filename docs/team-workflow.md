# Running a team of agents

Keep several coding agents responsive and make their work easier to follow. Read this after [setting up your room](quick-team.md), when you start dividing work among agents.

New rooms start with room instructions that ask agents for most of these habits. Add your own team's habits in **Settings → Room**.

## Send one complete message

**What you see** — An agent starts repeatedly as details arrive one at a time.

**Why** — Each delivered message can start a model call over the whole conversation.

**What to do** — Send one complete message per decision or handoff. Include the goal, constraints, and the answer you need. Address it to the person or agent who can act.

## Keep conversations short

**What you see** — The same agent takes longer or uses more of its allowance on each task.

**Why** — Each call reads the conversation again. Old work adds context even when the next task is small.

**What to do** — Check context use on the member card. Save the work and Clear a managed agent between tasks. Use Compact at a natural break in a continuing task where the app offers it. Give the agent work small enough to finish before that break.

### Details

Use **Clear conversation** or **Compact** in the worker’s ⋯ menu where supported, or use the terminal with the worker’s member ID.

```sh
teamup agent clear MEMBER_ID
```

```sh
teamup agent compact MEMBER_ID
```

## Notice a quiet agent

**What you see** — A request has been sitting in the room and you do not know who owes an answer.

**Why** — Sending confirms the message was saved. Seen confirms the agent got the whole message, even if it has yet to answer.

**What to do** — Give the sending agent a deadline and ask it to set `reply_by` with its Teamup `send` tool. At the deadline, an agent that can still act gets one private reminder. If it cannot act, Teamup tells the sending agent why, for example because the recipient is stopped, offline or paused. On the message, look for **Overdue** and each recipient’s **Seen** and **Replied** status.

### Details

In **Settings → Room**, **Remind idle agents** can prompt a quiet managed agent before the deadline. **Late reply notice** can tell you if it still owes a reply. See [Early idle reminders](message-delivery.md#early-idle-reminders).

## Close every request with a reply

**What you see** — The work is done or blocked, but the sender is still waiting.

**Why** — The receiver knows the outcome. The sender has to infer it unless someone reports it.

**What to do** — Treat a request like a function call. State what answer you need and by when. Before stopping, the receiver sends one reply to the original message saying done or blocked. Link the result or say exactly what would unblock it.

## Save urgent for work that cannot wait

**What you see** — Routine messages interrupt focused work or compete with a real blocker.

**Why** — Urgent mail is due immediately. An app that supports it can receive urgent mail during a turn.

**What to do** — Choose **Normal** for ordinary work and **Low** for messages that can wait longer. These wait their configured delays and for the current turn to end. Choose **Urgent** only when waiting would cause harm. See [Delivery priorities](message-delivery.md#send-a-message).

## Give each decision one owner

**What you see** — Two agents settle the same question and people act on different answers.

**Why** — The request went to everyone, so nobody knew whose answer would settle it.

**What to do** — Assign one owner per kind of decision. Address one message with all related questions directly to that owner. Share the answer with the agents who need to act on it.

## Work within usage limits

**What you see** — An agent runs out of usage while other agents could still make progress.

**Why** — Providers reset their limits on different schedules. Agents using the same account can run into the same limit.

**What to do** — Check usage windows on member cards and spread independent work across providers. Use the pencil beside **Model** on its member card where offered. Switch the model while the managed agent is idle.

### Details

Use a model the app offers. Add `--effort LEVEL` for an app and model that support it.

```sh
teamup agent model MEMBER_ID --model MODEL_ID
```

## Save work before a restart or a limit

**What you see** — The room restarts or an agent reaches its limit midway through a change.

**Why** — Teamup preserves unread mail and the managed worker’s conversation. The app may not have finished the task it was running.

**What to do** — Leave a commit or a note before the usage window runs out. Include the exact work location, what passed, and the next step. After a stop or restart, inspect the conversation and saved work before sending the same instruction again.

## Give a small team clear roles

**What you see** — Everyone is busy, but several agents edit the same thing or review their own work.

**Why** — Without a clear handoff, building and review overlap.

**What to do** — Try a room with one person, a planner agent, one or two builders, and a reviewer. Use a planning channel for goals and decisions. Give independent implementation work separate channels. Send review requests and findings in the channel where that work happened.

### Details

1. The person sends the goal and constraints to the planner.
2. The planner sends one bounded assignment to each builder.
3. The builder replies with the saved change, checks run, and any open issue.
4. The reviewer sends findings directly to the builder and copies the person.
5. The builder replies with the fix or blocker.

## Keep a queue of ready work

**What you see** — Builders finish their tasks and sit idle while the planner writes the next one.

**Why** — Nobody noticed that the queue of work ready to start had run out.

**What to do** — Keep a few tasks fully described and ready to start. The person running the team can coordinate assignments. When the coordinator assigns the last ready task, they tell the planner in that same message that the queue is empty. The planner prepares the next task before a builder needs it.
