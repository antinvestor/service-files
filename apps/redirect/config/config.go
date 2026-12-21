package config

import (
	"fmt"
	"strings"
	"time"

	fconfig "github.com/pitabwire/frame/v3/config"
)

type RedirectConfig struct {
	fconfig.ConfigurationDefault

	// OpenObserve ingest. Blank BaseURL keeps the handler silent —
	// local dev and preview envs don't need telemetry plumbing.
	AnalyticsBaseURL  string `env:"ANALYTICS_BASE_URL" envDefault:""`
	AnalyticsOrg      string `env:"ANALYTICS_ORG" envDefault:"default"`
	AnalyticsUsername string `env:"ANALYTICS_USERNAME" envDefault:""`
	AnalyticsPassword string `env:"ANALYTICS_PASSWORD" envDefault:""`

	// Dead-link CTA target — used on the /r/{slug} page we render
	// when the link is no longer active. Per-deploy because the jobs
	// service could in principle be accessible on a custom domain.
	JobsBaseURL string `env:"JOBS_BASE_URL" envDefault:"https://jobs.stawi.org/"`

	// LinkExpiredWebhooks is a comma-separated list of HTTP URLs to
	// POST when the liveness probe flips a link to EXPIRED. Each
	// subscriber receives a small JSON body and decides (by inspecting
	// affiliate_id) whether the signal is theirs. The primary consumer
	// today is stawi-jobs-candidates, which flips canonical_jobs.status
	// and emails saved-job bookmarkers.
	LinkExpiredWebhooks []string `env:"LINK_EXPIRED_WEBHOOKS" envSeparator:"," envDefault:""`

	// ClickHashSalt is the HMAC key for IP and user-agent hashes. Required
	// whenever the process serves traffic. See RETENTION.md.
	ClickHashSalt string `env:"CLICK_HASH_SALT" envDefault:""`

	// ClickRetention is how long hashed click rows are kept. Default 180 days.
	ClickRetention time.Duration `env:"CLICK_RETENTION" envDefault:"4320h"`
	// ClickPIIBackupRetention is how long the pre-hash backup of raw IP and
	// user agent is kept after the live row has been hashed. Default 30 days.
	ClickPIIBackupRetention time.Duration `env:"CLICK_PII_BACKUP_RETENTION" envDefault:"720h"`

	QueueClicksName string `env:"QUEUE_CLICKS_NAME" envDefault:"redirect_clicks"`
	QueueClicksURL  string `env:"QUEUE_CLICKS_URL" envDefault:"mem://redirect_clicks"`
	QueueProbesName string `env:"QUEUE_PROBES_NAME" envDefault:"redirect_probes"`
	QueueProbesURL  string `env:"QUEUE_PROBES_URL" envDefault:"mem://redirect_probes"`
}

// ValidateRuntime rejects a secure process that would drop clicks or store
// unsalted client data. Local tests leave secure mode off and may use mem://.
func (c RedirectConfig) ValidateRuntime() error {
	if !c.IsRunSecurely() {
		return nil
	}
	if strings.TrimSpace(c.ClickHashSalt) == "" {
		return fmt.Errorf("CLICK_HASH_SALT is required")
	}
	if strings.HasPrefix(c.QueueClicksURL, "mem://") || strings.HasPrefix(c.QueueProbesURL, "mem://") {
		return fmt.Errorf("QUEUE_CLICKS_URL and QUEUE_PROBES_URL must be a durable broker, not mem://")
	}
	return nil
}
