//go:build acceptance

package followup

type catalogRow struct {
	Case  string
	Tests []string // executable tests; empty rows describe their disposition in Stage
	Stage string
}

// Every follow-up case id from the independent case list (notes 5564e47).
// Rows without tests record planned work or documentation review; installed cases exercise released binaries.
var catalog = []catalogRow{
	{"FUC-1a..1i,1k..1m", []string{"TestOverrideReachesOnlyItsMember", "TestDefaultChangeRespectsOverrideUntilRemoval", "TestInvalidOverrideAppliesNothing", "TestHandEditBlocksWriteUntilReload", "TestOverridePersistsAcrossRestart", "TestRemovalDeletesTheOverride", "TestOneReloadOneEventPerClient", "TestDismissedMembersFileIsRepaired", "TestUnknownMemberFile", "TestStartOrder", "TestNeverStartedProjectCreatesNoDatabase"}, "S3 slice (1k..1m: A21 Q4 and A22; 1m settings.json half); 1j is S4"},
	{"FUC-1e start, 1m member-file half", []string{"TestDefectiveOverrideAtStartIsLeftOut", "TestMemberFileProblemsNeverRefuseStart"}, "S4 startup arms (A9); run with FU_STAGE=S4; skipped in S3"},
	{"FUC-2a", []string{"TestNoSendRateLimit"}, "S1 piece (baseline fail-first run: old chat limiter, 429 on send 20)"},
	{"FUC-2b", []string{"TestTwoMembersAtOnce"}, "S1 piece"},
	{"FUC-2c", []string{"TestOtherChatCommandsNeverRateRefused", "TestBridgeCreateNeverRateRefused"}, "S1 piece (charged arm: question-batch submit; unchanged arms: reactions, status, acknowledge; bridge create: TestBridgeCreateNeverRateRefused)"},
	{"FUC-2d", []string{"TestRateRefusalNamesItsSettings"}, "S1: the negative control is FUC-11a"},
	{"FUC-2e,2f", []string{"TestSendsDuringBackup", "TestCommandLineShowsNoRetryText", "TestConnectorShowsNoRetryText"}, "S1 piece (2f: command-line and connector arms; the page arm is planned)"},
	{"FUC-3a,3b", []string{"TestMinimumProtocolOnEveryRoute"}, "S2 (coded, not this phase)"},
	{"FUC-3d", []string{"TestProtocolFieldShapes"}, "S2 (coded, not this phase)"},
	{"FUC-3g", []string{"TestClientRefusesARoomBelowItsMinimum", "TestConnectorJoinRefusalLeavesOneOfflineMember", "TestMissingFieldIsProtocolOne", "TestRefusingClientClosesItsSession", "TestLauncherRefusesOlderRoomWithoutRetry"}, "S2 slice: CLI, connector and launcher-to-room arms; launcher needs no old page (A17/A18)"},
	{"FUC-3c,3e,3f", []string{"TestIntegrationProtocolClientRefusalDirections", "TestIntegrationProtocolUpgradeRunningClients", "TestIntegrationProtocolCodexNativeConsumer", "TestIntegrationProtocolClaudeNativeConsumer", "TestIntegrationProtocolGeneratedConsumers"}, "S2 integration: real rooms and shipping Go clients, both native MCP consumers, unmodified generated OpenCode/Copilot consumers, supported running-client upgrade; fresh/carried provenance in the integration handoff"},
	{"FUC-3h", nil, "S2 page refusal arms: web tester lane, recorded separately"},
	{"FUC-4a,4b", []string{"TestTabsCoexistAndReplaceOnlyThemselves"}, "S5 (coded, not this phase)"},
	{"FUC-4i", []string{"TestInvalidTabRefused"}, "S5 (coded, not this phase)"},
	{"FUC-4c,4d,4e,4j,4l; FUC-10", []string{"TestSameTabDifferentClientsCoexist", "TestReplacedHandleLifetime", "TestOneTabLostOtherLives", "TestConnectionIDIsStoredNowhere", "TestClientAndTabArePairedOrAbsent", "TestTabChurnIsBounded", "TestCrashResidueIsSweptAfterRestart"}, "S5 slice (room routes and database; operator stand-in); 4f,4g,4h,4k, launcher/page/revoke/Duplicate Tab are browser-lane or integration"},
	{"FUC-5a,5c,5d,5e", []string{"TestRetiredRestartKey", "TestHostRestartPolicyIsValidated", "TestRoomCarriesNoRestartPolicy"}, "S4 slice; 5b (A29 on/off/last_state after a room restart), 5f, 5g, 5h need a real worker on the old host: integration, deferred unchanged"},
	{"FUC-6a..6d,6f", []string{"TestBadTemplateIsRefused", "TestValidTemplateChangeApplies", "TestCoreHasNoAppList", "TestNoHostDeclaresTemplates", "TestBrokenSchemaDoesNotRefuseStart"}, "S4 slice; 6b Create part, 6e, 6g need a real host: integration, deferred unchanged"},
	{"FUC-7a", []string{"TestHostRecordsLiveInData"}, "S1 piece (old P3 A3 oracle kept at the single database path)"},
	{"FUC-7b", []string{"TestStatePathKeyIsRefused", "TestStatePathInSettingsFileIsNotHonoured"}, "S1 piece: plugin section arm; standalone arm is TestStatePathInSettingsFileIsNotHonoured"},
	{"FUC-7c", []string{"TestBackupCoversHostDatabase"}, "S1 piece"},
	{"FUC-7d", []string{"TestHostStoreWrongSchemaRefused"}, "S1 piece (old P3 A7 oracle kept)"},
	{"FUC-7e", []string{"TestCodexAttachUsesTheSingleDatabasePath"}, "S1 piece"},
	{"FUC-8a..8d", nil, "documentation review: docs-review.md FUC-8c; the other arms are not S1"},
	{"FUC-9a..9g", nil, "installed smoke, separately authorized, P8 stage; not coded here"},
	{"FUC-10a..10h", nil, "S5: planned (handles and presence; sessions are memory only after current-settings)"},
	{"FUC-11a", []string{"TestRateRefusalNamesItsSettings"}, "S1 piece"},
	{"FUC-11b,11c,11d", []string{"TestFUC11bcOversizedBatchIsRefusedAtOnce"}, "S1 piece (includes the configured-burst boundary and the raise by setting)"},
	{"FUC-11b default 500/501", []string{"TestDefaultBurstHasNoHiddenCap"}, "S1 piece (A13 D6)"},
	{"FUC-11e", []string{"TestNoSendRateLimit"}, "S1: chat sends stay unlimited; covered by 2a on the same room kind"},
}
