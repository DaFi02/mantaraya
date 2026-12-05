// Package config loads the finance-agent settings from the environment.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Environment variable names read by LoadConfig.
const (
	envDataDir          = "FINANCE_AGENT_DATA_DIR"
	envGmailCredentials = "FINANCE_AGENT_GMAIL_CREDENTIALS"
	envGmailToken       = "FINANCE_AGENT_GMAIL_TOKEN"
	envMonths           = "FINANCE_AGENT_MONTHS"
	envLLMBaseURL       = "FINANCE_AGENT_LLM_BASE_URL"
	envLLMAPIKey        = "FINANCE_AGENT_LLM_API_KEY"
	envLLMModel         = "FINANCE_AGENT_LLM_MODEL"
	envCronHours        = "FINANCE_AGENT_CRON_HOURS"
	envCronMaxResults   = "FINANCE_AGENT_CRON_MAX_RESULTS"
	// envDashToken protects the dashboard page and its event stream.
	envDashToken = "FINANCE_AGENT_DASH_TOKEN"
	// envDatabaseURL is the finance-agent specific database variable. It wins
	// over envDatabaseURLLegacy, the generic variable a hosting platform
	// injects.
	envDatabaseURL       = "FINANCE_AGENT_DATABASE_URL"
	envDatabaseURLLegacy = "DATABASE_URL"
	// envDBPath is the SQLite file on the persistent volume. It is the third
	// storage mode, behind the PostgreSQL URL and ahead of the local files.
	envDBPath = "FINANCE_AGENT_DB_PATH"
	// envTimezone is the display location of the dashboard dates.
	envTimezone = "FINANCE_AGENT_TZ"
)

// Defaults used when the matching environment variable is unset or empty.
const (
	defaultDataDir          = "./data"
	defaultGmailCredentials = "./credentials.json"
	defaultGmailToken       = "./token.json"
	defaultMonths           = 2
	defaultCronMaxResults   = 200
	defaultTimezone         = "America/Lima"
)

// Config holds every runtime setting of finance-agent.
//
// LLM settings have no default: commands that talk to the model fail when they
// are missing, while auth/fetch/report keep working without them.
type Config struct {
	// DataDir is where the local JSON store keeps fetched messages.
	DataDir string
	// GmailCredentials is the OAuth2 client credentials file (desktop flow).
	GmailCredentials string
	// GmailToken is the cached OAuth2 token file.
	GmailToken string
	// Months is the lookback window, in months, for fetching emails.
	Months int
	// LLMBaseURL is the OpenAI-compatible API root, e.g. https://host/v1.
	LLMBaseURL string
	// LLMAPIKey is the bearer token sent to the LLM API (may be empty for
	// local servers).
	LLMAPIKey string
	// LLMModel is the model name sent in each chat-completion request.
	LLMModel string
	// CronHours is how often, in hours, the scheduler of "serve" runs a
	// fetch+analyze tick. It accepts fractions (0.5 is every 30 minutes) and 0
	// disables the scheduler, which is the default.
	CronHours float64
	// CronMaxResults caps how many new messages one scheduler tick fetches.
	CronMaxResults int
	// DashToken is the dashboard access token (FINANCE_AGENT_DASH_TOKEN). When
	// it is set, the page and its event stream require it; empty leaves the
	// dashboard open for local development.
	DashToken string
	// DatabaseURL is the PostgreSQL connection string (FINANCE_AGENT_DATABASE_URL,
	// falling back to DATABASE_URL). Empty keeps the SQLite or file mode.
	DatabaseURL string
	// HasDatabase reports whether DatabaseURL is set, so a command chooses
	// between the PostgreSQL store and the other storage modes.
	HasDatabase bool
	// DBPath is the SQLite database file (FINANCE_AGENT_DB_PATH), e.g.
	// /data/mantaraya.db on the persistent volume. Empty disables SQLite, which
	// is the default. DatabaseURL wins over it: when both are set the SQLite
	// path is cleared, so the precedence rule DATABASE_URL > DB_PATH > files
	// lives in one place.
	DBPath string
	// Timezone is the location every user-facing date is rendered in
	// (FINANCE_AGENT_TZ, default America/Lima). LoadConfig always sets it.
	Timezone *time.Location
}

// LoadConfig builds a Config from the environment, applies defaults and
// validates the result.
func LoadConfig() (Config, error) {
	cfg := Config{
		DataDir:          envOr(envDataDir, defaultDataDir),
		GmailCredentials: envOr(envGmailCredentials, defaultGmailCredentials),
		GmailToken:       envOr(envGmailToken, defaultGmailToken),
		LLMBaseURL:       envOr(envLLMBaseURL, ""),
		LLMAPIKey:        envOr(envLLMAPIKey, ""),
		LLMModel:         envOr(envLLMModel, ""),
		DashToken:        os.Getenv(envDashToken),
		DatabaseURL:      databaseURL(),
		DBPath:           strings.TrimSpace(os.Getenv(envDBPath)),
	}
	cfg.HasDatabase = strings.TrimSpace(cfg.DatabaseURL) != ""
	if cfg.HasDatabase {
		// DATABASE_URL > FINANCE_AGENT_DB_PATH > files: PostgreSQL is the source
		// of truth, so the SQLite file is not opened and not written.
		cfg.DBPath = ""
	}

	monthsRaw := envOr(envMonths, strconv.Itoa(defaultMonths))
	months, err := strconv.Atoi(monthsRaw)
	if err != nil {
		return Config{}, fmt.Errorf("%s: invalid integer %q: %w", envMonths, monthsRaw, err)
	}
	cfg.Months = months

	if err := cfg.loadCron(); err != nil {
		return Config{}, err
	}

	tzRaw := envOr(envTimezone, defaultTimezone)
	loc, err := time.LoadLocation(tzRaw)
	if err != nil {
		return Config{}, fmt.Errorf("%s: invalid timezone %q: %w", envTimezone, tzRaw, err)
	}
	cfg.Timezone = loc

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// loadCron reads the scheduler settings: an optional positive number of hours
// between ticks and the per-tick fetch cap. An unset FINANCE_AGENT_CRON_HOURS
// leaves the scheduler off.
func (c *Config) loadCron() error {
	if raw := strings.TrimSpace(os.Getenv(envCronHours)); raw != "" {
		hours, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return fmt.Errorf("%s: invalid number of hours %q: %w", envCronHours, raw, err)
		}
		if math.IsNaN(hours) || math.IsInf(hours, 0) || hours < 0 {
			return fmt.Errorf("%s: invalid number of hours %q, want a finite value >= 0", envCronHours, raw)
		}
		c.CronHours = hours
	}

	raw := envOr(envCronMaxResults, strconv.Itoa(defaultCronMaxResults))
	maxResults, err := strconv.Atoi(raw)
	if err != nil || maxResults < 1 {
		return fmt.Errorf("%s: invalid integer %q, want a positive number of messages", envCronMaxResults, raw)
	}
	c.CronMaxResults = maxResults
	return nil
}

// Validate checks the settings every command depends on. LLM settings are
// validated where they are used, not here.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("data dir must not be empty")
	}
	if c.Months < 1 {
		return fmt.Errorf("months lookback must be >= 1, got %d", c.Months)
	}
	if math.IsNaN(c.CronHours) || math.IsInf(c.CronHours, 0) || c.CronHours < 0 {
		return fmt.Errorf("cron hours must be a finite value >= 0, got %v", c.CronHours)
	}
	return nil
}

// databaseURL returns the configured PostgreSQL connection string, preferring
// the finance-agent specific variable over the generic DATABASE_URL. A blank
// value falls through to the next variable, so an empty override never disables
// the database of the hosting platform.
func databaseURL() string {
	if raw := strings.TrimSpace(os.Getenv(envDatabaseURL)); raw != "" {
		return raw
	}
	return strings.TrimSpace(os.Getenv(envDatabaseURLLegacy))
}

// envOr returns the environment value for key, or def when it is unset or empty.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
