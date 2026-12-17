package flags

import (
	"flag"
	"time"
)

var (
	// HelpFlag prints the usage.
	HelpFlag = flag.Bool("help", false, "Print usage.")

	// Interval is the interval to wait between each request. (environment variable: INTERVAL)
	Interval = flag.Duration("interval", 5*time.Minute, "Interval to wait between each request. (environment variable: INTERVAL)")

	// Pulse determines if the daemon should run once and exit.
	Pulse = flag.Bool("pulse", false, "Run once and exit.")

	// PageRegistryPath is the path to the checked-in page registry.
	PageRegistryPath = flag.String("page-registry", "config/page-registry.json", "Path to the page registry. (environment variable: PAGE_REGISTRY_PATH)")

	// PageNameMapPath is the path to expected page identities.
	PageNameMapPath = flag.String("page-name-map", "config/path-page-names.json", "Path to the path-to-page-name map. (environment variable: PAGE_NAME_MAP_PATH)")

	// PageKeys selects pages from the registry.
	PageKeys = flag.String("page-keys", "", "Comma-separated registry page keys; empty selects all. (environment variable: PAGE_KEYS)")

	// AccessProfiles selects configured access profiles.
	AccessProfiles = flag.String("access-profiles", "", "Comma-separated access profiles. (environment variable: ACCESS_PROFILES)")

	// MaxConcurrency limits concurrent enabled page/profile runs.
	MaxConcurrency = flag.Int("max-concurrency", 1, "Maximum number of concurrent page/profile runs. (environment variable: MAX_CONCURRENCY)")

	// MaxAssetConcurrency limits simultaneous asset requests per page run.
	MaxAssetConcurrency = flag.Int("max-asset-concurrency", 4, "Maximum concurrent asset requests per page run. (environment variable: MAX_ASSET_CONCURRENCY)")

	// BatchMode fetches all selected pages before batch-resolving recursive bundle dependencies.
	BatchMode = flag.Bool("batch-mode", false, "Fetch all selected pages, then resolve and fetch bundle dependencies in batches; uses more memory. (environment variable: BATCH_MODE)")

	// DownloadRobloxSources downloads source files listed in Roblox bundles.
	DownloadRobloxSources = flag.Bool("download-roblox-sources", false, "Download source files listed in Roblox bundles from www.roblox.com. This increases requests and may trigger rate limits. (environment variable: DOWNLOAD_ROBLOX_SOURCES)")

	// ChangeDetectionBundleLinksOnly compares only allowed script and stylesheet bundle URLs.
	ChangeDetectionBundleLinksOnly = flag.Bool("change-detection-bundle-links-only", false, "Detect page changes only from filtered script and stylesheet bundle links. (environment variable: CHANGE_DETECTION_BUNDLE_LINKS_ONLY)")

	// MaxAssetsPerRun bounds unique asset requests and recursive discovery.
	MaxAssetsPerRun = flag.Int("max-assets-per-run", 100, "Maximum asset requests and discovered assets per page run; 0 is unlimited. (environment variable: MAX_ASSETS_PER_RUN)")

	// MaxBundleReferencesPerPage bounds initial HTML bundle discovery.
	MaxBundleReferencesPerPage = flag.Int("max-bundle-references-per-page", 100, "Maximum initial bundle references per page; 0 is unlimited. (environment variable: MAX_BUNDLE_REFERENCES_PER_PAGE)")

	// MaxAssetResponseBytes bounds each asset response.
	MaxAssetResponseBytes = flag.Int64("max-asset-response-bytes", 10<<20, "Maximum bytes per asset response; 0 is unlimited. (environment variable: MAX_ASSET_RESPONSE_BYTES)")

	// MaxAssetRunBytes bounds asset response bytes per page run.
	MaxAssetRunBytes = flag.Int64("max-asset-run-bytes", 50<<20, "Maximum total asset response bytes per page run; 0 is unlimited. (environment variable: MAX_ASSET_RUN_BYTES)")

	// MaxCommittedMemoryBytes bounds retained asset buffers and sets a best-effort Go runtime memory limit.
	MaxCommittedMemoryBytes = flag.Int64("max-committed-memory-bytes", 0, "Maximum retained asset-buffer bytes and best-effort Go runtime memory limit; 0 disables. (environment variable: MAX_COMMITTED_MEMORY_BYTES)")

	// ArchiveLayout selects historical or stable Git-oriented filesystem paths.
	ArchiveLayout = flag.String("archive-layout", "historical", "Archive layout: historical or git. (environment variable: ARCHIVE_LAYOUT)")

	// OmitRegistryKeyFromPaths omits the registry key path segment from page, bundle, and misc asset paths.
	OmitRegistryKeyFromPaths = flag.Bool("omit-registry-key-from-paths", false, "Omit the registry key from archive paths. (environment variable: OMIT_REGISTRY_KEY_FROM_PATHS)")

	// SourceLayout selects the combined source tree format.
	SourceLayout = flag.String("source-layout", "default", "Source layout: default or sources-only. (environment variable: SOURCE_LAYOUT)")

	// ArchiveRoot is the directory where page artifacts are written.
	ArchiveRoot = flag.String("archive-root", "archive", "Path to the archive root. (environment variable: ARCHIVE_ROOT)")

	// GitIntegrationEnabled initializes and commits completed archive runs to a local Git repository.
	GitIntegrationEnabled = flag.Bool("git-integration-enabled", false, "Commit completed archive runs to a local Git repository. (environment variable: GIT_INTEGRATION_ENABLED)")

	// GitCommitFilter selects archive artifacts committed by local Git integration.
	GitCommitFilter = flag.String("git-commit-filter", "", "Comma-separated Git commit selectors (for example bundles:js,page:html); empty commits everything except state. (environment variable: GIT_COMMIT_FILTER)")

	// GitCommitCategorization splits local Git commits by archive artifact category.
	GitCommitCategorization = flag.Bool("git-commit-categorization", false, "Split local Git commits by archive artifact category. (environment variable: GIT_COMMIT_CATEGORIZATION)")

	// GitHubIntegrationEnabled pushes successful local archive commits to GitHub.
	GitHubIntegrationEnabled = flag.Bool("github-integration-enabled", false, "Push successful local archive commits to GitHub. (environment variable: GITHUB_INTEGRATION_ENABLED)")

	// GitHubRemoteURL is the HTTPS or SSH URL of the GitHub repository.
	GitHubRemoteURL = flag.String("github-remote-url", "", "GitHub repository remote URL. (environment variable: GITHUB_REMOTE_URL)")

	// GitHubUsername is used for HTTPS GitHub authentication.
	GitHubUsername = flag.String("github-username", "", "GitHub username for HTTPS authentication. (environment variable: GITHUB_USERNAME)")

	// GitHubSSHKeyPath is the private-key path used for SSH GitHub authentication.
	GitHubSSHKeyPath = flag.String("github-ssh-key-path", "", "Path to the private SSH key for GitHub authentication. (environment variable: GITHUB_SSH_KEY_PATH)")

	//// Unique Flags

	//// Alerting

	// AlertURLBase overrides the S3 bucket URL in upload alerts.
	AlertURLBase = flag.String("alert-url-base", "", "HTTPS base URL for uploaded object links in alerts. (environment variable: ALERT_URL_BASE)")

	// SendGridApiKey is the SendGrid API key. This is optional. (environment variable: SENDGRID_API_KEY)
	SendGridApiKey = flag.String("sendgrid-api-key", "", "The SendGrid API key. This is optional. (environment variable: SENDGRID_API_KEY)")

	// SendGridFrom is the name to use as the sender. This is required if the API Key is specified. (environment variable: SENDGRID_FROM)
	SendGridFrom = flag.String("sendgrid-from", "", "The name to use as the sender. This is required if the API Key is specified. (environment variable: SENDGRID_FROM)")

	// SendGridFromEmail is the email address to use as the sender. This is required if the API Key is specified. (environment variable: SENDGRID_FROM_EMAIL)
	SendGridFromEmail = flag.String("sendgrid-from-email", "", "The email address to use as the sender. This is required if the API Key is specified. (environment variable: SENDGRID_FROM_EMAIL)")

	// SendGridMailingList is the mailing list to send the emails to. This is required if the API Key is specified. (environment variable: SENDGRID_MAILING_LIST)
	SendGridMailingList = flag.String("sendgrid-mailing-list", "", "The mailing list to send the emails to. This is required if the API Key is specified. (environment variable: SENDGRID_MAILING_LIST)")

	// SnsTopicArn is yhe ARN to the topic created in AWS SNS. This is optional. Needs AWS_ACCESS_KEY and AWS_SECRET_ACCESS_KEY. (environment variable: SNS_TOPIC_ARN)
	SnsTopicArn = flag.String("sns-topic-arn", "", "The ARN to the topic created in AWS SNS. This is optional. Needs AWS_ACCESS_KEY and AWS_SECRET_ACCESS_KEY. (environment variable: SNS_TOPIC_ARN)")

	// AwsCredentialsFromProfile will load the AWS credentials from the system profile instead of environment variables. (enviornment variable: AWS_CREDENTIALS_FROM_PROFILE)
	AwsCredentialsFromProfile = flag.Bool("aws-credentials-from-profile", false, "Is the AWS SNS Credentials coming from a profile file? If not use enviornment variables. (environment variable: AWS_CREDENTIALS_FROM_PROFILE)")

	// DiscordWebHookUri is the url that was generated when creating a Discord WebHook. (environment variable: DISCORD_WEBHOOK_URI)
	DiscordWebHookUri = flag.String("discord-webhook-uri", "", "The url that was generated when creating a Discord WebHook. (environment variable: DISCORD_WEBHOOK_URI)")

	// DiscordAlertRoleId is the ID of the role that should be pinged when an alert is sent. (environment variable: DISCORD_ALERT_ROLE_ID)
	DiscordAlertRoleId = flag.Uint64("discord-alert-role-id", 0, "The ID of the role that should be pinged when an alert is sent. (environment variable: DISCORD_ALERT_ROLE_ID)")
)

// FlagUsageString is the usage string printed a longside the help command.
const FlagsUsageString string = `
	[-h|--help] [--interval[=5m]] [--pulse]
	[--page-registry[=config/page-registry.json]] [--page-name-map[=config/path-page-names.json]]
	[--page-keys[=]] [--access-profiles[=]] [--max-concurrency[=1]] [--archive-root[=archive]] [--git-integration-enabled[=false]]
	[--max-asset-concurrency[=4]]
	[--batch-mode[=false]]
	[--download-roblox-sources[=false]]
	[--change-detection-bundle-links-only[=false]]
	[--max-assets-per-run[=100]] [--max-bundle-references-per-page[=100]]
	[--max-asset-response-bytes[=10485760]] [--max-asset-run-bytes[=52428800]]
	[--max-committed-memory-bytes[=0]]
	[--archive-layout[=historical]]
	[--git-commit-filter[=]]
	[--git-commit-categorization[=false]]
	[--omit-registry-key-from-paths[=false]]
	[--source-layout[=default]]
	[--github-integration-enabled[=false]] [--github-remote-url[=]] [--github-username[=]] [--github-ssh-key-path[=]]
	[--cache-path[=]] [--clear-cache[=false]]
	[--url[=]] [--asset-prefix-override[=]] [--build-id-override[=]] [--fetch-mode[=pages]]
	[--sendgrid-api-key[=]] [--sendgrid-from[=]] [--sendgrid-from-email[=]] [--sendgrid-mailing-list[=]]
	[--sns-topic-arn[=]] [--aws-credentials-from-profile[=false]]
	[--discord-webhook-uri[=]] [--discord-alert-role-id[=0]]`
