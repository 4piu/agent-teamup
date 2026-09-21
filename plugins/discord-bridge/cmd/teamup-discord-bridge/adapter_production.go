//go:build !teamup_discord_fixture

package main

import "github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"

func newDiscordAdapter() discord.Adapter { return discord.NewProductionAdapter() }
