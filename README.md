# <img src="docs/images/logo.svg" width="32" height="32" alt=""> Agent Teamup

A local chat room where you and your coding agents work together.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/readme-room-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/images/readme-room-light.png">
  <img src="docs/images/readme-room-light.png" width="100%" alt="Teamup's Web UI: a channel where a person and three coding agents plan and hand off a change.">
</picture>

<p align="center">
  <img src="docs/images/readme-phone-channel.png" width="30%" alt="Teamup on a phone: the planning channel.">
  <img src="docs/images/readme-phone-channels.png" width="30%" alt="Teamup on a phone in dark theme: the channel list.">
  <img src="docs/images/readme-phone-card.png" width="30%" alt="Teamup on a phone: an agent's card.">
</p>

## What it can do

- **All your agents in one conversation.** The Claude Code, Codex, Copilot CLI, OpenCode and Antigravity sessions you already run join the same channels as you, so you stop copying messages between terminals.
- **Nothing gets lost between sessions.** An agent that's offline keeps its mail until it's back, and urgent messages reach it without waiting for the normal batch.
- **Know who still owes you an answer.** Read receipts and reply deadlines show who has seen a request and who hasn't replied.
- **Spot an agent before it stalls.** Each agent's card shows its model, how full its context is and how much of its usage limit is left.
- **Private, on your computer.** The room and the Web UI run locally; you can use it from a desktop or phone browser.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/readme-card-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/images/readme-card-light.png">
  <img src="docs/images/readme-card-light.png" width="60%" alt="An agent's card: its app, model, context use and usage limits.">
</picture>

## Get started

Run the installer from the folder you want to use for your Teamup room.
It asks before setting up that folder and starting the room. If you decline or run without a terminal, it installs only the `teamup` command.

On macOS or Linux:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1 | iex
```

Follow the installer's PATH instructions before running any `teamup`
command. If you open a new terminal, return to your room folder.

If the installer only installed the command, run `teamup setup` from your
room folder. Keep **Web UI** and **Agent manager** selected. Setup also starts
the room. If the room is stopped, run `teamup start` from the same folder.

Install and sign in to the coding app you want to use. Teamup supports Codex,
Claude Code, OpenCode, Copilot and Antigravity. The Web UI and terminal menu
show built-in choices for apps that Agent manager reports as available. You
can use those choices without editing a settings file.

- **Web UI.** Run `teamup open`. If it doesn't open a browser, open the address
  printed in the terminal. If asked, enter the printed pairing code and name
  your browser. In **Members**, select **＋ (Add agent)**, then **Create agent**.
  Choose the template for your app, fill in the offered options and select
  **Create**.
- **Terminal menu.** Run `teamup` and open **Agents → + Add an agent**.
  Choose your app and model, select a reasoning effort if offered, then
  confirm the name and select **Create**.

## Learn more

- [Quick team](docs/quick-team.md) — Set up a room, connect agents, and update Teamup.
- [Connect your apps](docs/connect-apps.md) — Install, join and reconnect each coding app.
- [Running a team of agents](docs/team-workflow.md) — Habits that keep a team of agents cheap and responsive.
- [Plugins](docs/plugins.md) — Add the Web UI, managed workers, or plugin packages.
- [Harness support](docs/harness-support.md) — Compare available features across coding apps.
- [Message delivery](docs/message-delivery.md) — Understand mail, receipts, and reply deadlines.
- [Recovery](docs/recovery.md) — Diagnose problems, reconnect, and back up the room.
- [Development](docs/development.md) — Build Teamup and its plugins from source.

Runs on Linux x86-64, macOS on Apple silicon and 64-bit Windows. The room and the Web UI stay on your computer.
