//go:build teamup_discord_fixture

package main

import "github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"

// This selector exists only in the explicitly tagged conformance binary. The
// normal distributed binary has no runtime switch away from Discord.
func newDiscordAdapter() discord.Adapter { return discord.NewFixtureWireAdapter() }
