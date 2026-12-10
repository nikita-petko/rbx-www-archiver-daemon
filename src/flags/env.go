package flags

func applyEnvironmentVariableFlags() {
	getEnvironmentVariableOrFlag("INTERVAL", Interval)
	getEnvironmentVariableOrFlag("PAGE_REGISTRY_PATH", PageRegistryPath)
	getEnvironmentVariableOrFlag("PAGE_NAME_MAP_PATH", PageNameMapPath)
	getEnvironmentVariableOrFlag("PAGE_KEYS", PageKeys)
	getEnvironmentVariableOrFlag("ACCESS_PROFILES", AccessProfiles)
	getEnvironmentVariableOrFlag("MAX_CONCURRENCY", MaxConcurrency)
	getEnvironmentVariableOrFlag("MAX_ASSET_CONCURRENCY", MaxAssetConcurrency)
	getEnvironmentVariableOrFlag("BATCH_MODE", BatchMode)
	getEnvironmentVariableOrFlag("DOWNLOAD_ROBLOX_SOURCES", DownloadRobloxSources)
	getEnvironmentVariableOrFlag("MAX_ASSETS_PER_RUN", MaxAssetsPerRun)
	getEnvironmentVariableOrFlag("MAX_BUNDLE_REFERENCES_PER_PAGE", MaxBundleReferencesPerPage)
	getEnvironmentVariableOrFlag("MAX_ASSET_RESPONSE_BYTES", MaxAssetResponseBytes)
	getEnvironmentVariableOrFlag("MAX_ASSET_RUN_BYTES", MaxAssetRunBytes)
	getEnvironmentVariableOrFlag("ARCHIVE_LAYOUT", ArchiveLayout)
	getEnvironmentVariableOrFlag("OMIT_REGISTRY_KEY_FROM_PATHS", OmitRegistryKeyFromPaths)
	getEnvironmentVariableOrFlag("SOURCE_LAYOUT", SourceLayout)
	getEnvironmentVariableOrFlag("ARCHIVE_ROOT", ArchiveRoot)
	getEnvironmentVariableOrFlag("GIT_INTEGRATION_ENABLED", GitIntegrationEnabled)
	getEnvironmentVariableOrFlag("GIT_COMMIT_FILTER", GitCommitFilter)
	getEnvironmentVariableOrFlag("GITHUB_INTEGRATION_ENABLED", GitHubIntegrationEnabled)
	getEnvironmentVariableOrFlag("GITHUB_REMOTE_URL", GitHubRemoteURL)
	getEnvironmentVariableOrFlag("GITHUB_USERNAME", GitHubUsername)
	getEnvironmentVariableOrFlag("GITHUB_SSH_KEY_PATH", GitHubSSHKeyPath)

	getEnvironmentVariableOrFlag("ALERT_URL_BASE", AlertURLBase)
	getEnvironmentVariableOrFlag("SEND_GRID_API_KEY", SendGridApiKey)
	getEnvironmentVariableOrFlag("SEND_GRID_FROM", SendGridFrom)
	getEnvironmentVariableOrFlag("SEND_GRID_FROM_EMAIL", SendGridFromEmail)
	getEnvironmentVariableOrFlag("SEND_GRID_MAILING_LIST", SendGridMailingList)

	getEnvironmentVariableOrFlag("SNS_TOPIC_ARN", SnsTopicArn)
	getEnvironmentVariableOrFlag("AWS_CREDENTIALS_FROM_PROFILE", AwsCredentialsFromProfile)

	getEnvironmentVariableOrFlag("DISCORD_WEBHOOK_URI", DiscordWebHookUri)
	getEnvironmentVariableOrFlag("DISCORD_ALERT_ROLE_ID", DiscordAlertRoleId)
}
