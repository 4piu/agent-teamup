//go:build acceptance

package followup

type catalogRow struct {
	Case  string
	Tests []string // executable tests; empty rows describe their disposition in Stage
	Stage string
}

// Every follow-up case id from the independent case list (notes 5564e47).
// Rows without tests record planned work or documentation review; installed FUC-9 is P8-stage.
var catalog = []catalogRow{
	{"FUC-1a..1i,1k..1m", []string{"TestFUC1aOverrideReachesOnlyItsMember", "TestFUC1cdDefaultMovesAndOverrideRemoved", "TestFUC1eInvalidOverrideAppliesNothing", "TestFUC1fHandEditBlocksWriteUntilReload", "TestFUC1gOverridePersistsAcrossRestart", "TestFUC1hRemovalDeletesTheOverride", "TestFUC1iOneReloadOneEventPerClient", "TestFUC1kDismissedMembersFileIsRepaired", "TestFUC1lUnknownMemberFile", "TestFUC1mStartOrder", "TestFUC1mNeverStartedProjectCreatesNoDatabase"}, "S3 slice (1k..1m: A21 Q4 and A22; 1m settings.json half); 1j is S4"},
	{"FUC-1e start, 1m member-file half", []string{"TestFUC1eDefectiveOverrideAtStartIsLeftOut", "TestFUC1mMemberFileProblemsNeverRefuseStart"}, "S4 startup arms (A9); run with FU_STAGE=S4; skipped in S3"},
	{"FUC-2a", []string{"TestFUC2aNoSendRateLimit"}, "S1 piece (baseline fail-first run: old chat limiter, 429 on send 20)"},
	{"FUC-2b", []string{"TestFUC2bTwoMembersAtOnce"}, "S1 piece"},
	{"FUC-2c", []string{"TestFUC2cOtherChatCommandsNeverRateRefused", "TestFUC2cBridgeCreateNeverRateRefused"}, "S1 piece (charged arm: question-batch submit; unchanged arms: reactions, status, acknowledge; bridge create: TestFUC2cBridgeCreateNeverRateRefused)"},
	{"FUC-2d", []string{"TestFUC11aRateRefusalNamesItsSettings"}, "S1: the negative control is FUC-11a"},
	{"FUC-2e,2f", []string{"TestFUC2eSendsDuringBackup", "TestFUC2fCommandLineShowsNoRetryText", "TestFUC2fConnectorShowsNoRetryText"}, "S1 piece (2f: command-line and connector arms; the page arm is planned)"},
	{"FUC-3a,3b", []string{"TestFUC3aMinimumProtocolOnEveryRoute"}, "S2 (coded, not this phase)"},
	{"FUC-3d", []string{"TestFUC3dProtocolFieldShapes"}, "S2 (coded, not this phase)"},
	{"FUC-3g", []string{"TestFUC3gClientRefusesARoomBelowItsMinimum", "TestFUC3gConnectorJoinRefusalLeavesOneOfflineMember", "TestFUC3gMissingFieldIsProtocolOne", "TestFUC3gRefusingClientClosesItsSession", "TestFUC3gLauncherRefusesOlderRoomWithoutRetry"}, "S2 slice: CLI, connector and launcher-to-room arms; launcher needs no old page (A17/A18)"},
	{"FUC-3c,3e,3f", []string{"TestIntegrationProtocolClientRefusalDirections", "TestIntegrationProtocolUpgradeRunningClients", "TestIntegrationProtocolCodexNativeConsumer", "TestIntegrationProtocolClaudeNativeConsumer", "TestIntegrationProtocolGeneratedConsumers"}, "S2 integration: real rooms and shipping Go clients, both native MCP consumers, unmodified generated OpenCode/Copilot consumers, supported running-client upgrade; fresh/carried provenance in the integration handoff"},
	{"FUC-3h", nil, "S2 page refusal arms: web tester lane, recorded separately"},
	{"FUC-4a,4b", []string{"TestFUC4TabsCoexistAndReplaceOnlyThemselves"}, "S5 (coded, not this phase)"},
	{"FUC-4i", []string{"TestFUC4iInvalidTabRefused"}, "S5 (coded, not this phase)"},
	{"FUC-4c,4d,4e,4j,4l; FUC-10", []string{"TestFUC4cSameTabDifferentClientsCoexist", "TestFUC4dReplacedHandleLifetime", "TestFUC4eOneTabLostOtherLives", "TestFUC4jConnectionIDIsStoredNowhere", "TestFUC4lClientAndTabArePairedOrAbsent", "TestFUC10TabChurnIsBounded", "TestFUC10CrashResidueIsSweptAfterRestart"}, "S5 slice (room routes and database; operator stand-in); 4f,4g,4h,4k, launcher/page/revoke/Duplicate Tab are browser-lane or integration"},
	{"FUC-5a,5c,5d,5e", []string{"TestFUC5aRetiredRestartKey", "TestFUC5cHostRestartPolicyIsValidated", "TestFUC5eRoomCarriesNoRestartPolicy"}, "S4 slice; 5b (A29 on/off/last_state after a room restart), 5f, 5g, 5h need a real worker on the old host: integration, deferred unchanged"},
	{"FUC-6a..6d,6f", []string{"TestFUC6aBadTemplateIsRefused", "TestFUC6bValidTemplateChangeApplies", "TestFUC6cCoreHasNoAppList", "TestFUC6dNoHostDeclaresTemplates", "TestFUC6fBrokenSchemaDoesNotRefuseStart"}, "S4 slice; 6b Create part, 6e, 6g need a real host: integration, deferred unchanged"},
	{"FUC-7a", []string{"TestFUC7aHostRecordsLiveInData"}, "S1 piece (old P3 A3 oracle kept at the single database path)"},
	{"FUC-7b", []string{"TestFUC7bStatePathKeyIsRefused", "TestFUC7bStatePathInSettingsFileIsNotHonoured"}, "S1 piece: plugin section arm; standalone arm is TestFUC7bStatePathInSettingsFileIsNotHonoured"},
	{"FUC-7c", []string{"TestFUC7cBackupCoversHostDatabase"}, "S1 piece"},
	{"FUC-7d", []string{"TestFUC7dHostStoreWrongSchemaRefused"}, "S1 piece (old P3 A7 oracle kept)"},
	{"FUC-7e", []string{"TestFUC7eCodexAttachUsesTheSingleDatabasePath"}, "S1 piece"},
	{"FUC-8a..8d", nil, "documentation review: docs-review.md FUC-8c; the other arms are not S1"},
	{"FUC-9a..9g", nil, "installed smoke, separately authorized, P8 stage; not coded here"},
	{"FUC-10a..10h", nil, "S5: planned (handles and presence; sessions are memory only after AT-222)"},
	{"FUC-11a", []string{"TestFUC11aRateRefusalNamesItsSettings"}, "S1 piece"},
	{"FUC-11b,11c,11d", []string{"TestFUC11bcOversizedBatchIsRefusedAtOnce"}, "S1 piece (includes the configured-burst boundary and the raise by setting)"},
	{"FUC-11b default 500/501", []string{"TestFUC11DefaultBurstHasNoHiddenCap"}, "S1 piece (A13 D6)"},
	{"FUC-11e", []string{"TestFUC2aNoSendRateLimit"}, "S1: chat sends stay unlimited; covered by 2a on the same room kind"},
}
