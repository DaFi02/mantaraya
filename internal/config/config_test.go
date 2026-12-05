package config

import (
	"strings"
	"testing"
)

// envKeys lists every environment variable LoadConfig reads, so each test
// starts from a known state regardless of the developer's shell.
var envKeys = []string{
	"FINANCE_AGENT_DATA_DIR",
	"FINANCE_AGENT_GMAIL_CREDENTIALS",
	"FINANCE_AGENT_GMAIL_TOKEN",
	"FINANCE_AGENT_MONTHS",
	"FINANCE_AGENT_LLM_BASE_URL",
	"FINANCE_AGENT_LLM_API_KEY",
	"FINANCE_AGENT_LLM_MODEL",
	"FINANCE_AGENT_CRON_HOURS",
	"FINANCE_AGENT_CRON_MAX_RESULTS",
	"FINANCE_AGENT_DASH_TOKEN",
	"FINANCE_AGENT_DATABASE_URL",
	"FINANCE_AGENT_DB_PATH",
	"FINANCE_AGENT_TZ",
	"DATABASE_URL",
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range envKeys {
		t.Setenv(key, "")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}

	if cfg.DataDir != "./data" {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, "./data")
	}
	if cfg.GmailCredentials != "./credentials.json" {
		t.Errorf("GmailCredentials = %q, want %q", cfg.GmailCredentials, "./credentials.json")
	}
	if cfg.GmailToken != "./token.json" {
		t.Errorf("GmailToken = %q, want %q", cfg.GmailToken, "./token.json")
	}
	if cfg.Months != 2 {
		t.Errorf("Months = %d, want 2", cfg.Months)
	}
	if cfg.LLMBaseURL != "" || cfg.LLMAPIKey != "" || cfg.LLMModel != "" {
		t.Errorf("LLM fields = (%q, %q, %q), want all empty", cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel)
	}
	if cfg.CronHours != 0 {
		t.Errorf("CronHours = %v, want 0 (scheduler off by default)", cfg.CronHours)
	}
	if cfg.CronMaxResults != 200 {
		t.Errorf("CronMaxResults = %d, want 200", cfg.CronMaxResults)
	}
	if cfg.DatabaseURL != "" || cfg.HasDatabase {
		t.Errorf("database settings = (%q, %v), want empty and disabled", cfg.DatabaseURL, cfg.HasDatabase)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want nil", err)
	}
}

// TestLoadConfigDatabaseURL covers the database selection: the
// finance-agent variable wins over the generic DATABASE_URL of a hosting
// platform, either one enables the database mode, and an unset pair keeps the
// file mode.
func TestLoadConfigDatabaseURL(t *testing.T) {
	clearEnv(t)

	t.Setenv("DATABASE_URL", "postgres://fallback.example/agent?sslmode=disable")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if !cfg.HasDatabase || cfg.DatabaseURL != "postgres://fallback.example/agent?sslmode=disable" {
		t.Fatalf("database settings = (%q, %v), want the DATABASE_URL fallback enabled",
			cfg.DatabaseURL, cfg.HasDatabase)
	}

	t.Setenv("FINANCE_AGENT_DATABASE_URL", "postgres://preferred.example/agent?sslmode=disable")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if !cfg.HasDatabase || cfg.DatabaseURL != "postgres://preferred.example/agent?sslmode=disable" {
		t.Fatalf("database settings = (%q, %v), want FINANCE_AGENT_DATABASE_URL to win",
			cfg.DatabaseURL, cfg.HasDatabase)
	}

	t.Setenv("FINANCE_AGENT_DATABASE_URL", "   ")
	t.Setenv("DATABASE_URL", "")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.HasDatabase || cfg.DatabaseURL != "" {
		t.Fatalf("database settings = (%q, %v), want the file mode when both variables are empty",
			cfg.DatabaseURL, cfg.HasDatabase)
	}
}

// TestLoadConfigDBPath covers the third source of truth and the single
// precedence rule: DATABASE_URL wins over FINANCE_AGENT_DB_PATH, which wins
// over the files.
func TestLoadConfigDBPath(t *testing.T) {
	clearEnv(t)

	// Neither variable set: the file mode stays the default.
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.DBPath != "" {
		t.Fatalf("DBPath = %q, want empty while %s is unset", cfg.DBPath, "FINANCE_AGENT_DB_PATH")
	}

	// DB_PATH alone selects the SQLite file.
	t.Setenv("FINANCE_AGENT_DB_PATH", "/data/mantaraya.db")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.DBPath != "/data/mantaraya.db" || cfg.HasDatabase {
		t.Fatalf("sqlite settings = (%q, database %v), want the sqlite path and no PostgreSQL",
			cfg.DBPath, cfg.HasDatabase)
	}

	// DATABASE_URL wins: the sqlite path is ignored, so a deployment that sets
	// both never keeps writing to a file next to its PostgreSQL.
	t.Setenv("DATABASE_URL", "postgres://fallback.example/agent?sslmode=disable")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if !cfg.HasDatabase || cfg.DBPath != "" {
		t.Fatalf("settings = (database %v, sqlite %q), want DATABASE_URL to win and disable sqlite",
			cfg.HasDatabase, cfg.DBPath)
	}

	// The finance-agent specific URL wins over the generic one, either way with
	// sqlite disabled.
	t.Setenv("FINANCE_AGENT_DATABASE_URL", "postgres://preferred.example/agent?sslmode=disable")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.DatabaseURL != "postgres://preferred.example/agent?sslmode=disable" || cfg.DBPath != "" {
		t.Fatalf("settings = (%q, sqlite %q), want the preferred PostgreSQL URL and no sqlite path",
			cfg.DatabaseURL, cfg.DBPath)
	}
}

func TestLoadConfigFromEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("FINANCE_AGENT_DATA_DIR", "/tmp/finance-data")
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS", "/tmp/creds.json")
	t.Setenv("FINANCE_AGENT_GMAIL_TOKEN", "/tmp/token.json")
	t.Setenv("FINANCE_AGENT_MONTHS", "3")
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", "https://llm.example.test/v1")
	t.Setenv("FINANCE_AGENT_LLM_API_KEY", "secret-key")
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "gpt-4o-mini")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}

	if cfg.DataDir != "/tmp/finance-data" {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, "/tmp/finance-data")
	}
	if cfg.GmailCredentials != "/tmp/creds.json" {
		t.Errorf("GmailCredentials = %q, want %q", cfg.GmailCredentials, "/tmp/creds.json")
	}
	if cfg.GmailToken != "/tmp/token.json" {
		t.Errorf("GmailToken = %q, want %q", cfg.GmailToken, "/tmp/token.json")
	}
	if cfg.Months != 3 {
		t.Errorf("Months = %d, want 3", cfg.Months)
	}
	if cfg.LLMBaseURL != "https://llm.example.test/v1" {
		t.Errorf("LLMBaseURL = %q, want %q", cfg.LLMBaseURL, "https://llm.example.test/v1")
	}
	if cfg.LLMAPIKey != "secret-key" {
		t.Errorf("LLMAPIKey = %q, want %q", cfg.LLMAPIKey, "secret-key")
	}
	if cfg.LLMModel != "gpt-4o-mini" {
		t.Errorf("LLMModel = %q, want %q", cfg.LLMModel, "gpt-4o-mini")
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want nil", err)
	}
}

// TestLoadConfigCron covers the scheduler settings: fractional hours and the
// per-tick fetch cap.
func TestLoadConfigCron(t *testing.T) {
	clearEnv(t)
	t.Setenv("FINANCE_AGENT_CRON_HOURS", "6")
	t.Setenv("FINANCE_AGENT_CRON_MAX_RESULTS", "50")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.CronHours != 6 {
		t.Errorf("CronHours = %v, want 6", cfg.CronHours)
	}
	if cfg.CronMaxResults != 50 {
		t.Errorf("CronMaxResults = %d, want 50", cfg.CronMaxResults)
	}

	t.Run("fractional hours", func(t *testing.T) {
		t.Setenv("FINANCE_AGENT_CRON_HOURS", "0.5")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v, want nil", err)
		}
		if cfg.CronHours != 0.5 {
			t.Errorf("CronHours = %v, want 0.5", cfg.CronHours)
		}
	})
}

// TestLoadConfigInvalidCron covers the rejected scheduler settings: a value
// that is not a finite non-negative number of hours or not a positive cap
// stops the command instead of silently disabling the scheduler.
func TestLoadConfigInvalidCron(t *testing.T) {
	tests := []struct {
		name     string
		envKey   string
		envValue string
	}{
		{name: "hours not a number", envKey: "FINANCE_AGENT_CRON_HOURS", envValue: "often"},
		{name: "hours negative", envKey: "FINANCE_AGENT_CRON_HOURS", envValue: "-1"},
		{name: "hours NaN", envKey: "FINANCE_AGENT_CRON_HOURS", envValue: "NaN"},
		{name: "hours infinite", envKey: "FINANCE_AGENT_CRON_HOURS", envValue: "+Inf"},
		{name: "max results zero", envKey: "FINANCE_AGENT_CRON_MAX_RESULTS", envValue: "0"},
		{name: "max results negative", envKey: "FINANCE_AGENT_CRON_MAX_RESULTS", envValue: "-5"},
		{name: "max results not a number", envKey: "FINANCE_AGENT_CRON_MAX_RESULTS", envValue: "many"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(tt.envKey, tt.envValue)

			if _, err := LoadConfig(); err == nil {
				t.Fatalf("LoadConfig() with %s=%q error = nil, want non-nil", tt.envKey, tt.envValue)
			}
		})
	}
}

func TestLoadConfigInvalidMonths(t *testing.T) {
	for _, raw := range []string{"abc", "", "2.5", "0", "-1"} {
		t.Run(raw, func(t *testing.T) {
			clearEnv(t)
			if raw != "" {
				t.Setenv("FINANCE_AGENT_MONTHS", raw)
			}

			cfg, err := LoadConfig()
			if raw == "" {
				if err != nil {
					t.Fatalf("LoadConfig() with unset months error = %v, want nil (default)", err)
				}
				if cfg.Months != 2 {
					t.Fatalf("Months = %d, want default 2", cfg.Months)
				}
				return
			}
			if err == nil {
				t.Fatalf("LoadConfig() with FINANCE_AGENT_MONTHS=%q error = nil, want non-nil", raw)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name: "valid",
			cfg:  Config{DataDir: "./data", Months: 2},
		},
		{
			name:    "empty data dir",
			cfg:     Config{DataDir: "", Months: 2},
			wantErr: true,
		},
		{
			name:    "blank data dir",
			cfg:     Config{DataDir: "   ", Months: 2},
			wantErr: true,
		},
		{
			name:    "zero months",
			cfg:     Config{DataDir: "./data", Months: 0},
			wantErr: true,
		},
		{
			name:    "negative months",
			cfg:     Config{DataDir: "./data", Months: -1},
			wantErr: true,
		},
		{
			name:    "negative cron hours",
			cfg:     Config{DataDir: "./data", Months: 2, CronHours: -1},
			wantErr: true,
		},
		{
			name: "llm fields are optional for Validate",
			cfg:  Config{DataDir: "./data", Months: 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr && err == nil {
				t.Fatalf("Validate() error = nil, want non-nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
		})
	}
}

// TestLoadConfigDashToken covers the dashboard token: the variable is read as
// is, and an unset one leaves the dashboard unprotected.
func TestLoadConfigDashToken(t *testing.T) {
	clearEnv(t)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.DashToken != "" {
		t.Fatalf("DashToken = %q, want empty while %s is unset", cfg.DashToken, "FINANCE_AGENT_DASH_TOKEN")
	}

	t.Setenv("FINANCE_AGENT_DASH_TOKEN", "s3cret")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v, want nil", err)
	}
	if cfg.DashToken != "s3cret" {
		t.Fatalf("DashToken = %q, want %q", cfg.DashToken, "s3cret")
	}
}

// TestLoadConfigTimezone covers FINANCE_AGENT_TZ: the display location defaults
// to America/Lima, an override selects another zone and an unknown zone is a
// load error that names the variable.
func TestLoadConfigTimezone(t *testing.T) {
	t.Run("default is America/Lima", func(t *testing.T) {
		clearEnv(t)

		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v, want nil", err)
		}
		if cfg.Timezone == nil {
			t.Fatal("Timezone = nil, want America/Lima")
		}
		if got := cfg.Timezone.String(); got != "America/Lima" {
			t.Fatalf("Timezone = %q, want %q", got, "America/Lima")
		}
	})

	t.Run("env override", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FINANCE_AGENT_TZ", "UTC")

		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v, want nil", err)
		}
		if cfg.Timezone == nil {
			t.Fatal("Timezone = nil, want UTC")
		}
		if got := cfg.Timezone.String(); got != "UTC" {
			t.Fatalf("Timezone = %q, want %q", got, "UTC")
		}
	})

	t.Run("invalid zone", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("FINANCE_AGENT_TZ", "Mars/Olympus")

		_, err := LoadConfig()
		if err == nil {
			t.Fatal("LoadConfig() error = nil, want an invalid timezone error")
		}
		if !strings.Contains(err.Error(), "FINANCE_AGENT_TZ") {
			t.Fatalf("LoadConfig() error = %v, want it to name FINANCE_AGENT_TZ", err)
		}
		if !strings.Contains(err.Error(), "Mars/Olympus") {
			t.Fatalf("LoadConfig() error = %v, want it to name the rejected value", err)
		}
	})
}
