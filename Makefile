.PHONY: dev build backfill backfill-force energy-backfill energy-backfill-dry wake-backfill wake-backfill-dry tenant-isolation import contract-generate contract-check web-install web-install-browsers web-dev web-check web-test-visual docker-build-backend docker-build-frontend docker-build-images test-container-images test-compatible-image-pair test-compatible-image-pair-negative test-release-contract-helpers test-production-routing-config test-production-traefik-rules docker-up docker-down test test-unit test-db-storage test-db-storage-shards check-storage-shards test-db-illness test-db-ui test-db-ui-fast test-db-energy test-db-energy-smoke test-db-readiness test-db-dashboard test-db-sleep-insights test-db-sleep-balance test-db-import test-db-security test-db smoke-health-post leak-guard

ADDR ?= :8080
.PHONY: test-db-insights-notifications test-db-macro-parity test-db-insight-light test-insight storage-deps check-storage-deps
PNPM ?= pnpm
BACKEND_IMAGE ?= health-backend:local
FRONTEND_IMAGE ?= health-frontend:local
BUILD_REVISION ?= $(shell git rev-parse --verify HEAD)
BACKEND_BUILD_REVISION ?= $(BUILD_REVISION)
FRONTEND_BUILD_REVISION ?= $(BUILD_REVISION)
IMAGE_VERSION ?= dev
API_CONTRACT_VERSION ?= $(shell python3 -c 'import json; print(json.load(open("contracts/openapi.json"))["info"]["version"])')

dev:
	DATABASE_URL=$(DATABASE_URL) ADDR=$(ADDR) go run ./cmd/server

build:
	CGO_ENABLED=0 go build -o bin/server ./cmd/server

backfill:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/backfill

backfill-force:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/backfill --force

# One-shot retrospective backfill for EnergyBank v2 snapshots. Optional
# vars: TZ (defaults to REPORT_TZ or UTC), FROM, TO, SCHEMA. See
# cmd/energy_backfill/main.go for the full flag set.
energy-backfill:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/energy_backfill \
		$(if $(TZ),--tz $(TZ),) \
		$(if $(FROM),--from $(FROM),) \
		$(if $(TO),--to $(TO),) \
		$(if $(SCHEMA),--schema $(SCHEMA),)

energy-backfill-dry:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/energy_backfill --dry-run \
		$(if $(TZ),--tz $(TZ),) \
		$(if $(FROM),--from $(FROM),) \
		$(if $(TO),--to $(TO),) \
		$(if $(SCHEMA),--schema $(SCHEMA),)

wake-backfill:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/wake_detection_backfill --apply \
		--from $(FROM) --to $(TO) \
		$(if $(TZ),--tz $(TZ),) \
		$(if $(SCHEMA),--schema $(SCHEMA),)

wake-backfill-dry:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/wake_detection_backfill \
		--from $(FROM) --to $(TO) \
		$(if $(TZ),--tz $(TZ),) \
		$(if $(SCHEMA),--schema $(SCHEMA),)

import:
	DATABASE_URL=$(DATABASE_URL) go run ./cmd/import --file $(FILE) --batch 500 --pause 150ms

tenant-isolation:
	go run ./cmd/tenant_isolation $(ARGS)

contract-generate:
	go run ./cmd/client_contract -out contracts/openapi.json

contract-check:
	go test ./internal/api -count=1
	go test ./internal/copylint ./experiments/dbt_metrics ./internal/ui -run 'TestMetricPresentation|TestCopylint' -count=1
	python3 scripts/check-client-routes.py $(if $(IOS_CHECKOUT),--ios "$(IOS_CHECKOUT)",)

web-install:
	$(PNPM) install --frozen-lockfile

web-install-browsers:
	$(PNPM) --dir apps/web exec playwright install chromium

web-dev:
	$(PNPM) web:dev

web-check:
	$(PNPM) web:check

web-test-visual: web-install-browsers
	$(PNPM) web:test:visual

docker-build-backend:
	docker build -f Dockerfile.backend \
		--build-arg BUILD_REVISION=$(BACKEND_BUILD_REVISION) \
		--build-arg IMAGE_VERSION=$(IMAGE_VERSION) \
		--build-arg API_CONTRACT_VERSION=$(API_CONTRACT_VERSION) \
		-t $(BACKEND_IMAGE) .

docker-build-frontend:
	docker build -f apps/web/Dockerfile \
		--build-arg BUILD_REVISION=$(FRONTEND_BUILD_REVISION) \
		--build-arg IMAGE_VERSION=$(IMAGE_VERSION) \
		--build-arg API_CONTRACT_VERSION=$(API_CONTRACT_VERSION) \
		-t $(FRONTEND_IMAGE) .

docker-build-images: docker-build-backend docker-build-frontend

test-container-images: docker-build-images
	BACKEND_IMAGE=$(BACKEND_IMAGE) \
	FRONTEND_IMAGE=$(FRONTEND_IMAGE) \
	BUILD_REVISION=$(BUILD_REVISION) \
	BACKEND_BUILD_REVISION=$(BACKEND_BUILD_REVISION) \
	FRONTEND_BUILD_REVISION=$(FRONTEND_BUILD_REVISION) \
	IMAGE_VERSION=$(IMAGE_VERSION) \
	API_CONTRACT_VERSION=$(API_CONTRACT_VERSION) \
	./scripts/test-container-images.sh

test-compatible-image-pair: docker-build-images
	BACKEND_IMAGE=$(BACKEND_IMAGE) \
	FRONTEND_IMAGE=$(FRONTEND_IMAGE) \
	BUILD_REVISION=$(BUILD_REVISION) \
	BACKEND_BUILD_REVISION=$(BACKEND_BUILD_REVISION) \
	FRONTEND_BUILD_REVISION=$(FRONTEND_BUILD_REVISION) \
	API_CONTRACT_VERSION=$(API_CONTRACT_VERSION) \
	./scripts/test-compatible-image-pair.sh

test-compatible-image-pair-negative: docker-build-images
	BACKEND_IMAGE=$(BACKEND_IMAGE) \
	FRONTEND_IMAGE=$(FRONTEND_IMAGE) \
	BUILD_REVISION=$(BUILD_REVISION) \
	BACKEND_BUILD_REVISION=$(BACKEND_BUILD_REVISION) \
	FRONTEND_BUILD_REVISION=$(FRONTEND_BUILD_REVISION) \
	API_CONTRACT_VERSION=$(API_CONTRACT_VERSION) \
	./scripts/test-compatible-image-pair-preflight.sh

test-release-contract-helpers:
	./scripts/test-release-contract-helpers.sh

leak-guard:
	python3 scripts/check-public-leaks.py

test-production-routing-config:
	./scripts/test-production-routing-config.sh

test-production-traefik-rules:
	./scripts/test-production-traefik-rules.sh

docker-up:
	docker compose up -d --build

docker-down:
	docker compose down

test-unit:
	HEALTH_DB_TESTS= CGO_ENABLED=0 go test ./...

test-db-storage:
	HEALTH_DB_TESTS=1 go test ./internal/storage -count=1 -timeout=90m

# The same package split across STORAGE_SHARDS processes, each on its own
# database of the server at STORAGE_SHARD_DSN (a disposable PostgreSQL 18 the
# user may create databases on, e.g.
# postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable). Logs and
# per-test durations land in a temp dir printed at the start.
STORAGE_SHARDS ?= 8
test-db-storage-shards:
	@test -n "$(STORAGE_SHARD_DSN)" || { echo "set STORAGE_SHARD_DSN to a disposable PostgreSQL server" >&2; exit 2; }
	python3 scripts/storage-test-shards.py run $(STORAGE_SHARDS) --dsn "$(STORAGE_SHARD_DSN)"

# Verify that the shards partition the storage test list (no DB needed).
check-storage-shards:
	python3 scripts/storage-test-shards.py check $(STORAGE_SHARDS)

# Every storage test that checks a dbt macro against its Go oracle, a golden
# fixture or its product rule. Keep in sync when adding such a test.
MACRO_PARITY_TESTS := \
	TestBriefingSectionsMacroMatchesGoScorers \
	TestChipDBTRecoverySleepFeatures \
	TestCompareOracleRowsDistinguishesNullZeroAbsent \
	TestCompareOracleRowsDuplicateKeysAreReported \
	TestCompareOracleRowsEqual \
	TestCompareOracleRowsFirstDivergingFieldInDeclaredOrder \
	TestCompareOracleRowsFloatTolerance \
	TestCompareOracleRowsMissingExtraAndOrder \
	TestCompareOracleRowsValueDivergenceBeatsLaterDuplicate \
	TestDailyDecisionIDUnchangedByMacroGuidance \
	TestDashboardCardCarryFollowsLatestValueRule \
	TestCompletedNightSleepKeepsOutlierSeparateFromCapture \
	TestDashboardQualityPrimarySQL \
	TestDataFreshnessMatchesGolden \
	TestDecisionBoundaryMacroMatchesGo \
	TestEnergyBankMacroMatchesGolden \
	TestEnergyBankMacroSeedConvergence \
	TestEnergyBankSQLStructuralZeroEdges \
	TestEnergyDisplayMacroParity \
	TestEnergyGuidanceHRVOnlyActiveRecoveryDoesNotBlameActivity \
	TestEnergyGuidanceMacroMatchesGolden \
	TestEnergyGuidanceReasonIsQualitative \
	TestEnergyLegacyMacroMatchesGolden \
	TestEnergyMissingRHRBriefing \
	TestEnergyObservedReserveWithoutLegacyVerdict \
	TestHRAwakeBaselineLateralMatchesSemiJoin \
	TestHeadlineMacroExplainsSteps \
	TestHeadlineMacroMatchesGolden \
	TestHeadlineMacroMatchesGoldenHealthFixtures \
	TestIllnessChannelMacroMatchesReference \
	TestIllnessClassificationReaders \
	TestIllnessClassificationShadow \
	TestIllnessDailyZScoreAtCodexBoundaryIsStrong \
	TestIllnessEvidenceBuildMatchesReference \
	TestIllnessEvidenceFailureIsAnError \
	TestIllnessEvidenceSurvivesNonFiniteActivity \
	TestIllnessHRLoadMacroMatchesReference \
	TestIllnessObjectivePatternUsesPersonalRHRForCurrentDate \
	TestIllnessPatternDaysMacroMatchesReference \
	TestIllnessSignatureSurvivesNonFiniteHistory \
	TestIllnessStressFlagsMacroMatchesReference \
	TestInsightDayV2PublishedFieldsAndBedtimeText \
	TestInsightPresentationBlockNamesTheOwnersBoundaries \
	TestInsightPresentationMacroMatchesLegacyDerivation \
	TestInsightPresentationMacroMatchesRenderOracle \
	TestInsightPresentationMacroSurvivesUnrepresentableNumbers \
	TestInsightUpdateFactsMacroMatchesUpdateReasonOracle \
	TestInsightWatchSilentMatchesPreB6Oracle \
	TestInsightSleepNeedAndWakeMacrosSurviveUnrepresentableNumbers \
	TestInsightSleepNeedParityWithGoOracle \
	TestInsightTypicalWakeParityWithGoOracle \
	TestLiveBriefingServesMacroHeadlineAndGuidance \
	TestMorningCapUsesPublishedTypicalWake \
	TestPhysicalStepParityThroughRefreshAndRebuild \
	TestReadinessBandMacroMatchesGoForEveryScore \
	TestReadinessEvidenceMacroKeepsDeepShareQuality \
	TestReadinessEvidenceMacroMatchesGo \
	TestReadinessEvidenceMacroMatchesGoRandomized \
	TestReadinessExplanationDecisionMacrosMatchGoldenFixtures \
	TestReadinessEvidenceMacroMatchesGolden \
	TestReadinessScoreMacroMatchesGolden \
	TestReadinessExplanationMacroMatchesGoOracle \
	TestRecoverySleepAssessmentSQLMatchesGoOracle \
	TestRolloutNodesListsSleep \
	TestShadowSleepEvidenceMatchesGoComponents \
	TestSleepComparisonActualDBTParity \
	TestSleepDurationBalanceSQLMatchesGolden \
	TestSleepNightAssessmentMatchesGoOracles \
	TestSleepOracleDiffNamesFirstDivergingField \
	TestTodayGuidanceMacroExplainsCaps \
	TestTodayGuidanceMacroMatchesGoResolver \
	TestTodayGuidanceMacroNamesReadinessCaps \
	TestWakeCandidateDBTParity \
	TestWakeConfirmationDBTParity \
	TestWakeWriterUsesSharedSQLCandidateAndConfirmation \
	TestWatchSilentUsesTheWatchGroup \
	TestWeeklyQualityIgnoresDateStyle \
	TestWeeklyQualityMatchesGolden \
	TestWeeklySleepSQLMatchesGoOnAlignedNights \
	TestWeeklySleepSQLMatchesGoldenOnReaderMetrics \
	TestWorkoutDBTParity
empty :=
space := $(empty) $(empty)

test-db-macro-parity:
	HEALTH_DB_TESTS=1 go test ./internal/storage ./internal/insight -run '^($(subst $(space),|,$(strip $(MACRO_PARITY_TESTS))))$$' -count=1 -timeout=600s

test-db-illness:
	HEALTH_DB_TESTS=1 go test ./internal/health -run '^(TestIllnessSignalMacros|TestIllnessMacro|TestSustainedHRLoadBoundary|TestProdromeBoundary|TestStaleEvidence)' -count=1 -timeout=120s
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestIllness(Channel|PatternDays|HRLoad|StressFlags)Macro|TestIllnessDailyZScore|TestIllnessEvidenceBuildMatchesReference|TestIllnessSignatureSurvivesNonFiniteHistory|TestIllnessEvidenceSurvivesNonFiniteActivity)' -count=1 -timeout=300s

test-db-ui:
	HEALTH_DB_TESTS=1 go test ./internal/ui -count=1 -timeout=480s

test-db-ui-fast:
	HEALTH_DB_TESTS=1 go test ./internal/ui -run "^TestAdminCheckinCoverage_JSONShape$$" -count=1 -timeout=60s

test-db-energy:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run "TestComputeUserVerdictBands" -count=1 -timeout=90s

test-db-energy-smoke:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run "^TestComputeUserVerdictBands_UsesCompatibleFormulaWarmup$$" -count=1 -timeout=30s

test-db-readiness:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestSaveNaiveBaseline_NilValueWithValidReasonPersists|TestVerifyReadinessRedesignSchema_DetectsReasonColumnDrift|TestRecomputeChipCalibrations_Integration_(RejectsCrossEpochLabels|PercentileP80|InsufficientData))$$' -count=1 -timeout=90s

test-db-security:
	HEALTH_DB_TESTS=1 go test ./internal/registry -count=1 -timeout=90s
	HEALTH_DB_TESTS=1 go test ./internal/tenants -count=1 -timeout=120s
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestVerifySchemaContractContextHonorsCancellation|TestEnsureSchemaContractContextHonorsCancellation|TestEnsureSchemaContractIgnoresImportHousekeepingFailure|TestVerifySchemaContractRejectsViewSpoofingRequiredTable|TestVerifySchemaContractRejectsWrongIndexDefinition|TestVerifySchemaContractRejectsWrongPartialIndexLiteralCase|TestVerifySchemaContractRejectsWrongRuntimeColumnShape|TestVerifySchemaContractRejectsWrongArrayElementType|TestVerifySchemaContractRejectsWrongCompositeConflictKey|TestVerifySchemaContractRejectsMalformedBootstrapTuple|TestVerifySchemaContractAcceptsProductionShapedSourceEpochs|TestEnsureTenantIdentityUpgradesLegacyMarker|TestRestoreTenantIdentityMarkerContractRetriesOlderVersion|TestEnsureTenantIdentityRejectsIdentityMismatch|TestEnsureTenantIdentityRejectsNonLegacyContractMismatch)$$' -count=1 -timeout=120s
	HEALTH_DB_TESTS=1 go test ./internal/mcpserver -run '^TestAccessMCPIsolatedTenantRoutingIntegration$$' -count=1 -timeout=120s

test-db-import:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestAppleHealthXMLImport|TestBeginAppleHealthXMLImport|TestHealthRecordProcessing|TestNotificationDelivery|TestQualityReclassification)' -count=1 -timeout=120s

# The whole ingest package: receipts, replay, history upload, sleep balance journal.
test-db-handler:
	HEALTH_DB_TESTS=1 go test ./internal/handler -count=1 -timeout=300s

# Insight light lane: the DB tests an insight wording, prompt, presentation
# or screen change can reach (scripts/insight-light-paths.sh). CI runs it
# instead of the four DB lanes and the storage shards when every Go path of a
# pull request is light; scripts/insight-light-tests.py selects the storage and
# ui tests from their files, so no list is kept by hand.
INSIGHT_LIGHT_PACKAGES := ./internal/ai/... ./internal/insight/... ./internal/conclusion/... ./internal/copylint/... ./internal/screens/... ./cmd/internal/insightprobe/...

test-db-insight-light:
	regex=$$(python3 scripts/insight-light-tests.py regex storage) && HEALTH_DB_TESTS=1 go test ./internal/storage -run "$$regex" -count=1 -timeout=600s
	regex=$$(python3 scripts/insight-light-tests.py regex ui) && HEALTH_DB_TESTS=1 go test ./internal/ui -run "$$regex" -count=1 -timeout=600s
	HEALTH_DB_TESTS=1 go test ./internal/notify $(INSIGHT_LIGHT_PACKAGES) -count=1 -timeout=600s
	$(MAKE) test-db-insights-notifications

# Local loop for insight experiments: build, vet, then the light lane on a
# local PostgreSQL 18 (or on READINESS_TEST_DSN / PG* when set).
test-insight:
	./scripts/test-insight.sh

# Module directories the storage tests compile from; the classifier skips the
# storage shards for a pull request that touches none of them.
storage-deps:
	./scripts/storage-deps.sh write

check-storage-deps:
	./scripts/storage-deps.sh check

test-db-insights-notifications:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestInsightCanonicalSleepPolicy|TestAIInsightBackground|TestAIInsightOverall|TestAIInsightGenerationStatus|TestMorning|TestArchived|TestReportHistory|TestProactive|TestEnsureSchemaContractDoesNotCreatePartial)' -count=1 -timeout=120s
	HEALTH_DB_TESTS=1 go test ./internal/notify -run '^(TestMorningDelivery|TestArchived|TestDaytime|TestProactive)' -count=1 -timeout=120s
	HEALTH_DB_TESTS=1 go test ./internal/ui -run '^(TestReportHistory|TestDaytimeSettings)' -count=1 -timeout=120s

test-db: test-db-illness test-db-macro-parity test-db-ui-fast test-db-energy-smoke test-db-readiness test-db-dashboard test-db-sleep-insights test-db-sleep-balance test-db-sleep-eligibility

test-db-sleep-eligibility:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^TestSleepEligibility' -count=1 -timeout=360s
	HEALTH_DB_TESTS=1 go test ./cmd/sleep_rollout_eligibility -count=1 -timeout=120s

test-db-dashboard:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^TestGetDashboardServesOnlyAnAtomicallyCompletedSnapshot$$' -count=1 -timeout=60s

test-db-sleep-insights:
	HEALTH_DB_TESTS=1 go test ./internal/storage -run '^(TestCompletedNightSleepRequiresCommittedRawPointAndFinalizes|TestEnsureSchemaContractDoesNotCreatePartialSleepFeatureSchema|TestSleepDurationComparisonSnapshots|TestAcceptedNightIngest.*)$$' -count=1 -timeout=60s

test-db-sleep-balance:
	HEALTH_DB_TESTS=1 go test ./internal/ui -run '^TestSleepGoal(AndBalance_ManualGoalPersistsWithHonestIncompleteBalance|_RejectsOutOfRangeGoal)$$' -count=1 -timeout=60s

test:
	$(MAKE) smoke-health-post

smoke-health-post:
	curl -s -X POST http://localhost$(ADDR)/health \
		-H "Content-Type: application/json" \
		-H "automation-name: Test" \
		-H "automation-id: test-001" \
		-H "session-id: sess-001" \
		-d '{"data":{"metrics":[{"name":"step_count","units":"count","data":[{"date":"2026-03-04 00:00:00 +0000","qty":8234,"source":"iPhone"}]}]}}' \
		| python3 -m json.tool
