// Package config loads the finance-agent settings from the environment.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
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
)

// Defaults used when the matching environment variable is unset or empty.
const (
	defaultDataDir          = "./data"
	defaultGmailCredentials = "./credentials.json"
	defaultGmailToken       = "./token.json"
	defaultMonths           = 2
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
	}

	monthsRaw := envOr(envMonths, strconv.Itoa(defaultMonths))
	months, err := strconv.Atoi(monthsRaw)
	if err != nil {
		return Config{}, fmt.Errorf("%s: invalid integer %q: %w", envMonths, monthsRaw, err)
	}
	cfg.Months = months

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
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
	return nil
}

// envOr returns the environment value for key, or def when it is unset or empty.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
