// Command finance-agent collects Yape/Plin and bank notification emails from
// Gmail, classifies them with an OpenAI-compatible model and writes a report.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/joho/godotenv"

	"finance-agent/internal/agent"
	"finance-agent/internal/boot"
	"finance-agent/internal/config"
	"finance-agent/internal/db"
	"finance-agent/internal/filters"
	"finance-agent/internal/formats"
	"finance-agent/internal/gmail"
	"finance-agent/internal/llm"
	"finance-agent/internal/scheduler"
	"finance-agent/internal/store"
	"finance-agent/internal/web"
)

const usageText = `finance-agent - Gmail expense tracker (Yape/Plin/bank mail -> LLM report)

Usage:
  finance-agent <command> [flags]

Commands:
  auth     authorize Gmail via OAuth2 and save the token
  fetch    fetch recent banking/expense emails into the local store
           (-max-results N caps how many new messages are fetched, 0 = no limit)
           Senders matched by exclude_senders in ./filters.json are not saved.
           Resumable and paced: messages already stored are skipped, requests
           are spaced out, and Gmail rate limits trigger an automatic backoff
           and retry instead of losing the partial run.
  senders  list the stored senders with message counts and the filter decision
           (excluded/included/heuristic/no), to choose the entries of the
           optional ./filters.json
  analyze  extract the stored banking/expense emails and save
           data/transactions.csv (or the transactions table when a database is
           configured)
           (-limit N caps how many financial emails are analyzed, 0 = all)
           Tries ./formats.json first: an email a registry entry reads becomes a
           transaction with no model call, and only the unmatched emails go to
           the OpenAI-compatible LLM. Applies ./filters.json: exclude_senders
           never reach the LLM, include_senders always do, everything else
           uses the keyword heuristic. my_identifiers and the registry's
           own_account_markers flag internal transfers, and a duplicate
           (same amount+currency+counterparty inside the dedup window) is
           marked duplicate_of. Both stay out of the net totals.
  report   write the ordered Markdown report from the configured source of truth
  export   write the transactions of the configured database as CSV (manual dump)
           (-out writes it to a file instead of stdout)
  serve    serve the local HTML view of the classified transactions, the Android
           notification webhook POST /v1/notifications and the event stream
           GET /events on the same port
           With FINANCE_AGENT_DATABASE_URL, DATABASE_URL or FINANCE_AGENT_DB_PATH set,
           the page and the webhook read and write that database instead of the local
           files. DATABASE_URL wins over FINANCE_AGENT_DB_PATH; without either one the
           local files are used.
           (-addr sets the listen address, default $FINANCE_AGENT_WEB_ADDR or :8080)
           The webhook is disabled (503) unless $FINANCE_AGENT_INGEST_TOKEN is set.
           GET /connect offers the Gmail consent flow from the dashboard and
           GET /connect/callback stores the token at $FINANCE_AGENT_GMAIL_TOKEN,
           so a deployed instance connects without a terminal. Google only
           redirects to a registered URI, so add the redirect URI the page
           shows (<scheme>://<host>/connect/callback) to the OAuth client in
           the Google Cloud Console first.
           With $FINANCE_AGENT_CRON_HOURS > 0 it also runs the Gmail scheduler:
           every N hours one tick fetches new emails, analyzes them and saves
           the transactions to the database (or transactions.csv in file mode),
           then tells the open page to reload.
           The scheduler is off by default; without Gmail credentials on the
           data volume it logs a warning and skips the tick.

Environment:
  FINANCE_AGENT_DATA_DIR           data dir for the local JSON store (default ./data)
  FINANCE_AGENT_GMAIL_CREDENTIALS  OAuth2 client credentials file (default ./credentials.json);
                                   Google desktop JSON or flat {client_id,client_secret,refresh_token} JSON (skips browser login)
  FINANCE_AGENT_GMAIL_CREDENTIALS_B64  base64 JSON credentials materialized at the
                                   FINANCE_AGENT_GMAIL_CREDENTIALS path on first run if missing
  FINANCE_AGENT_GMAIL_TOKEN        cached OAuth2 token file (default ./token.json)
  FINANCE_AGENT_MONTHS             lookback window in months (default 2)
  FINANCE_AGENT_LLM_BASE_URL       OpenAI-compatible API root, e.g. https://host/v1 (required by analyze)
  FINANCE_AGENT_LLM_API_KEY        bearer token for the LLM API
  FINANCE_AGENT_LLM_MODEL          model name for chat completions
  FINANCE_AGENT_DEDUP_WINDOW_MINUTES  duplicate window for analyze in minutes
                                   (default 10); same amount+currency+counterparty
                                   inside it is flagged duplicate_of
  FINANCE_AGENT_WEB_ADDR           listen address for serve (default :8080)
  FINANCE_AGENT_INGEST_TOKEN       bearer token of the notification webhook
                                   (unset = webhook disabled with 503)
  FINANCE_AGENT_CRON_HOURS         hours between scheduler ticks of serve, fractions
                                   allowed (0 or unset = scheduler off; 6 = 4x a day)
  FINANCE_AGENT_CRON_MAX_RESULTS   new messages one scheduler tick fetches (default 200)
  FINANCE_AGENT_DATABASE_URL       PostgreSQL connection string. DATABASE_URL is the
                                   fallback when it is unset. Set either one to make
                                   PostgreSQL the source of truth: messages and
                                   transactions live in the embedded-migration tables and
                                   transactions.csv is no longer written. Unset falls back
                                   to FINANCE_AGENT_DB_PATH or the legacy files. On the
                                   first boot of an empty database the existing
                                   data/transactions.csv is imported once.
  FINANCE_AGENT_DB_PATH            SQLite database file on the persistent volume, e.g.
                                   /data/mantaraya.db. Set it to make SQLite the source
                                   of truth of the dashboard, the webhook and the
                                   scheduler, which keeps that data across a redeploy;
                                   the parent directory is created and transactions.csv
                                   is not written. Unset is the default (legacy files).
                                   DATABASE_URL wins when both are set.
  .env in the current directory is loaded if present; exported env vars win.

Run "finance-agent <command> -h" for command flags.
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "finance-agent: %v\n", err)
		os.Exit(1)
	}
}

// run dispatches a subcommand. It is the single entry point used by main and
// by tests.
func run(args []string, stdout, stderr io.Writer) error {
	if err := loadDotEnv(); err != nil {
		return err
	}

	// Materialize optional boot files before any command reads its config.
	if err := boot.Materialize(); err != nil {
		return fmt.Errorf("boot: %w", err)
	}

	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return errors.New("no command given")
	}

	cmd := args[0]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return nil
	case "auth", "fetch", "analyze", "report", "serve", "senders", "export":
		return runCommand(cmd, args[1:], stdout, stderr)
	}

	fmt.Fprint(stderr, usageText)
	return fmt.Errorf("unknown command %q", cmd)
}

// dotEnvFile is the environment file read from the current working directory.
const dotEnvFile = ".env"

// loadDotEnv loads .env from the current working directory before any command
// reads its configuration. Exported variables win over the file values and a
// missing file is not an error, so running without a .env stays silent.
func loadDotEnv() error {
	if _, err := os.Stat(dotEnvFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("load %s: %w", dotEnvFile, err)
	}
	if err := godotenv.Load(dotEnvFile); err != nil {
		return fmt.Errorf("load %s: %w", dotEnvFile, err)
	}
	return nil
}

func runCommand(name string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: finance-agent %s [flags]\n", name)
		fs.PrintDefaults()
	}
	var maxResults int64
	var limit int
	var addr string
	var out string
	if name == "fetch" {
		fs.Int64Var(&maxResults, "max-results", 0, "maximum number of new messages to fetch, 0 = no limit")
	}
	if name == "analyze" {
		fs.IntVar(&limit, "limit", 0, "maximum number of financial emails to analyze, 0 = all")
	}
	if name == "serve" {
		fs.StringVar(&addr, "addr", defaultWebAddr(), "address to listen on for the web view")
	}
	if name == "export" {
		fs.StringVar(&out, "out", "", "file to write the CSV to (default stdout)")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s: unexpected argument %q", name, fs.Arg(0))
	}

	// Fail fast on bad environment settings before the command runs.
	cfg, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	// The configured database replaces the JSON+CSV files as the source of
	// truth. A database that cannot be opened or migrated only warns: the
	// command keeps running on the files instead of failing.
	dbStore := openDatabase(cfg, stdout, stderr)
	if dbStore != nil {
		defer dbStore.Close()
		importLegacyCSV(dbStore, cfg.DataDir, stdout, stderr)
	}

	switch name {
	case "auth":
		return runAuth(cfg, stdout)
	case "fetch":
		return runFetch(cfg, dbStore, maxResults, stdout, stderr)
	case "analyze":
		return runAnalyze(cfg, dbStore, limit, stdout)
	case "senders":
		return runSenders(cfg, dbStore, stdout)
	case "report":
		return runReport(cfg, dbStore, stdout)
	case "export":
		return runExport(dbStore, out, stdout)
	case "serve":
		return runServe(cfg, dbStore, addr, stdout, stderr)
	}

	return fmt.Errorf("%s: not implemented yet", name)
}

// openDatabase opens and migrates the configured store: PostgreSQL when a
// database URL is set, the SQLite file of FINANCE_AGENT_DB_PATH otherwise. A
// failure is reported as a warning and returns nil, so the command continues on
// the JSON+CSV file store and a database outage never keeps the agent from
// starting.
func openDatabase(cfg config.Config, stdout, stderr io.Writer) *db.Store {
	switch {
	case cfg.HasDatabase:
		return openStore(db.DialectPostgres, cfg.DatabaseURL, stderr)
	case cfg.DBPath != "":
		// The file lives on the persistent volume, whose directory may not exist
		// yet on a first boot.
		dir := filepath.Dir(filepath.Clean(cfg.DBPath))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fmt.Fprintf(stderr, "WARN db: create %s: %v; continuing in file mode\n", dir, err)
			return nil
		}
		sqliteStore := openStore(db.DialectSQLite, cfg.DBPath, stderr)
		if sqliteStore != nil {
			fmt.Fprintf(stdout, "sqlite persistence at %s\n", cfg.DBPath)
		}
		return sqliteStore
	}
	return nil
}

// openStore opens and migrates one database and wraps it in a Store. A failure
// warns and returns nil, so the caller keeps the file mode.
func openStore(dialect, target string, stderr io.Writer) *db.Store {
	sqlDB, err := db.Open(target, dialect)
	if err != nil {
		fmt.Fprintf(stderr, "WARN db: %v; continuing in file mode\n", err)
		return nil
	}
	if err := db.Migrate(context.Background(), sqlDB, dialect); err != nil {
		fmt.Fprintf(stderr, "WARN db: %v; continuing in file mode\n", err)
		sqlDB.Close()
		return nil
	}
	return db.NewStore(sqlDB, dialect)
}

// importLegacyCSV imports data/transactions.csv into the database the first
// time it boots empty: after that the database is the source of truth and the
// CSV is only an export. A failing import warns and leaves the command on the
// database as configured.
func importLegacyCSV(st *db.Store, dataDir string, stdout, stderr io.Writer) {
	ctx := context.Background()
	if st.HasAnyTransaction(ctx) {
		return
	}
	path := filepath.Join(dataDir, "transactions.csv")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return
	} else if err != nil {
		fmt.Fprintf(stderr, "WARN db: import %s: %v\n", path, err)
		return
	}
	imported, err := db.ImportCSV(ctx, st, path)
	if err != nil {
		fmt.Fprintf(stderr, "WARN db: %v\n", err)
		return
	}
	if imported > 0 {
		fmt.Fprintf(stdout, "imported %d transactions from %s\n", imported, path)
	}
}

// knownMessageIDs returns the IDs the fetch already has, so a repeated or
// interrupted fetch only asks Gmail for the missing messages.
func knownMessageIDs(ctx context.Context, st *db.Store, dataDir string) (map[string]bool, error) {
	if st == nil {
		return store.New(dataDir).IDs()
	}
	messages, err := st.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(messages))
	for _, msg := range messages {
		ids[msg.ID] = true
	}
	return ids, nil
}

// saveMessages merges incoming into the configured store: the database upserts
// every message by ID, the file store keeps its read-modify-write merge.
func saveMessages(ctx context.Context, st *db.Store, dataDir string, incoming []store.Message) error {
	if st == nil {
		return store.New(dataDir).MergeMessages(incoming)
	}
	for _, msg := range incoming {
		if err := st.UpsertMessage(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}

// loadMessages returns the messages to analyze: the database rows of the
// lookback window when a database is configured, the JSON store only otherwise.
// An empty database is an empty result: falling back to the file would resurrect
// the messages.json the file mode left behind and analyze them again.
func loadMessages(ctx context.Context, st *db.Store, dataDir string, since time.Time) ([]store.Message, error) {
	if st != nil {
		return st.ListMessages(ctx, since, 0)
	}
	return store.New(dataDir).LoadMessages()
}

// runAuth runs the OAuth2 consent flow and stores the token for later commands.
func runAuth(cfg config.Config, stdout io.Writer) error {
	if err := gmail.Login(context.Background(), cfg.GmailCredentials, cfg.GmailToken); err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	fmt.Fprintln(stdout, "authenticated ok")
	return nil
}

// gmailService builds the Gmail service used by fetch. Tests replace it with a
// service backed by a fake server.
var gmailService = gmail.Client

// fetchSleep performs the fetch pacing and rate-limit backoff waits. Tests
// replace it, so they do not wait for the real intervals.
var fetchSleep = time.Sleep

// runFetch fetches the messages of the configured lookback window that the
// store does not have yet and merges them into it, so a repeated or interrupted
// fetch only asks Gmail for the missing messages.
func runFetch(cfg config.Config, dbStore *db.Store, maxResults int64, stdout, stderr io.Writer) error {
	ctx := context.Background()
	flt, err := filters.Load(filters.DefaultPath)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}
	svc, err := gmailService(ctx, cfg.GmailCredentials, cfg.GmailToken)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	known, err := knownMessageIDs(ctx, dbStore, cfg.DataDir)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	var stats gmail.FetchStats
	since := time.Now().AddDate(0, -cfg.Months, 0)
	messages, err := gmail.FetchWithOptions(ctx, svc, since, gmail.FetchOptions{
		MaxResults: int(maxResults),
		KnownIDs:   known,
		Sleep:      fetchSleep,
		Stats:      &stats,
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(stderr, "fetch: %s\n", fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	// Filter at merge time: Fetch keeps its pagination and quota behaviour and
	// the excluded messages simply never enter the store.
	kept := make([]store.Message, 0, len(messages))
	filtered := 0
	for _, msg := range messages {
		if filters.Decision(flt, msg.From) == filters.DecisionExclude {
			filtered++
			continue
		}
		kept = append(kept, msg)
	}
	if err := saveMessages(ctx, dbStore, cfg.DataDir, kept); err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	fmt.Fprintf(stdout, "fetched %d new messages (%d skipped, %d errors",
		len(kept), stats.Skipped, stats.Errors)
	if filtered > 0 {
		fmt.Fprintf(stdout, ", %d skipped by filters", filtered)
	}
	fmt.Fprintln(stdout, ")")
	return nil
}

// runAnalyze filters the stored messages down to the financial ones, asks the
// LLM to classify each of them and saves the transactions as CSV.
func runAnalyze(cfg config.Config, dbStore *db.Store, limit int, stdout io.Writer) error {
	if strings.TrimSpace(cfg.LLMBaseURL) == "" {
		return errors.New("analyze: FINANCE_AGENT_LLM_BASE_URL is required (OpenAI-compatible API root, e.g. https://host/v1)")
	}
	if strings.TrimSpace(cfg.LLMModel) == "" {
		return errors.New("analyze: FINANCE_AGENT_LLM_MODEL is required (chat model name, e.g. gpt-4o-mini)")
	}
	client, err := llm.New(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel)
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}

	ctx := context.Background()
	messages, err := loadMessages(ctx, dbStore, cfg.DataDir, time.Now().AddDate(0, -cfg.Months, 0))
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}

	flt, err := filters.Load(filters.DefaultPath)
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}

	registry, err := formats.Load(formats.DefaultPath)
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}

	window, err := dedupWindow()
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}

	financial := make([]store.Message, 0, len(messages))
	filtered := 0
	for _, msg := range messages {
		keep, reason := agent.IsFinancialWithFilters(msg, flt)
		if keep {
			financial = append(financial, msg)
			continue
		}
		if reason == "excluded" {
			filtered++
		}
	}
	if limit > 0 && len(financial) > limit {
		financial = financial[:limit]
	}

	txs, stats, err := agent.Analyze(ctx, client, financial, registry)
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}
	agent.MarkInternalTransfers(txs, financial, flt.MyIdentifiers, registry.OwnAccountMarkers)
	agent.FlagDuplicates(txs, window)

	// With a database configured the transactions are the source of truth and
	// transactions.csv is not written: it becomes an export path only.
	target := "the database"
	if dbStore != nil {
		if err := dbStore.UpsertTransactions(ctx, txs); err != nil {
			return fmt.Errorf("analyze: %w", err)
		}
	} else {
		path := filepath.Join(cfg.DataDir, "transactions.csv")
		if err := saveTransactions(path, txs); err != nil {
			return fmt.Errorf("analyze: %w", err)
		}
		target = path
	}
	printSummary(stdout, len(messages), len(financial), filtered, txs, target, stats.LLMFailures)
	return nil
}

// envDedupWindowMinutes overrides how far apart two identical movements can be
// and still count as duplicates.
const envDedupWindowMinutes = "FINANCE_AGENT_DEDUP_WINDOW_MINUTES"

// dedupWindow reads the duplicate-detection window from the environment.
func dedupWindow() (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(envDedupWindowMinutes))
	if raw == "" {
		return agent.DefaultDedupWindow, nil
	}
	minutes, err := strconv.Atoi(raw)
	if err != nil || minutes <= 0 {
		return 0, fmt.Errorf("%s: invalid window %q, want a positive number of minutes", envDedupWindowMinutes, raw)
	}
	return time.Duration(minutes) * time.Minute, nil
}

// runSenders lists the stored senders with their message count and the filter
// decision, so the user can choose the substrings of filters.json. The messages
// come from the database when one is configured and from the JSON store only in
// file mode.
func runSenders(cfg config.Config, dbStore *db.Store, stdout io.Writer) error {
	if dbStore == nil {
		messagesPath := filepath.Join(cfg.DataDir, "messages.json")
		if _, err := os.Stat(messagesPath); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("senders: no messages in %s: run \"finance-agent fetch\" first", messagesPath)
		} else if err != nil {
			return fmt.Errorf("senders: %w", err)
		}
	}

	flt, err := filters.Load(filters.DefaultPath)
	if err != nil {
		return fmt.Errorf("senders: %w", err)
	}

	var messages []store.Message
	if dbStore != nil {
		messages, err = dbStore.ListMessages(context.Background(), time.Time{}, 0)
		if err != nil {
			return fmt.Errorf("senders: %w", err)
		}
		if len(messages) == 0 {
			return errors.New("senders: no messages in the database: run \"finance-agent fetch\" first")
		}
	} else if messages, err = store.New(cfg.DataDir).LoadMessages(); err != nil {
		return fmt.Errorf("senders: %w", err)
	}

	printSenders(stdout, aggregateSenders(messages, flt))
	return nil
}

// senderStat is one aggregated sender of the senders command.
type senderStat struct {
	address  string
	count    int
	decision string
}

// senderDecisionRank orders the filter outcomes so an aggregated sender keeps
// the strongest one: only one excluded message makes the sender excluded.
var senderDecisionRank = map[string]int{
	"no": 0, "heuristic": 1, "included": 2, "excluded": 3,
}

// aggregateSenders groups messages by the address part of their From header.
func aggregateSenders(messages []store.Message, flt filters.Filters) []senderStat {
	byAddress := make(map[string]*senderStat, len(messages))
	for _, msg := range messages {
		address := senderAddress(msg.From)
		stat, ok := byAddress[address]
		if !ok {
			stat = &senderStat{address: address}
			byAddress[address] = stat
		}
		stat.count++
		_, reason := agent.IsFinancialWithFilters(msg, flt)
		if senderDecisionRank[reason] > senderDecisionRank[stat.decision] {
			stat.decision = reason
		}
	}

	stats := make([]senderStat, 0, len(byAddress))
	for _, stat := range byAddress {
		stats = append(stats, *stat)
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].count != stats[j].count {
			return stats[i].count > stats[j].count
		}
		return stats[i].address < stats[j].address
	})
	return stats
}

// senderAddress extracts the address part of a From header and lower-cases it.
func senderAddress(from string) string {
	from = strings.TrimSpace(from)
	if start := strings.LastIndex(from, "<"); start >= 0 {
		if end := strings.Index(from[start:], ">"); end > 0 {
			from = strings.TrimSpace(from[start+1 : start+end])
		}
	}
	return strings.ToLower(from)
}

// printSenders writes the senders table with the filters.json hint.
func printSenders(w io.Writer, stats []senderStat) {
	fmt.Fprintln(w, "Stored senders - edit filters.json with substrings of the senders you want to include or exclude:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "COUNT\tDECISION\tSENDER")
	for _, stat := range stats {
		fmt.Fprintf(tw, "%d\t%s\t%s\n", stat.count, stat.decision, stat.address)
	}
	tw.Flush()
}

// runReport reads the classified transactions, prints the Markdown report to
// stdout and replaces data/report.md with the same content.
func runReport(cfg config.Config, dbStore *db.Store, stdout io.Writer) error {
	txs, err := loadReportTransactions(cfg, dbStore)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}

	var buf bytes.Buffer
	if err := agent.RenderMarkdown(txs, &buf); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(cfg.DataDir, "report.md"), buf.Bytes()); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if _, err := stdout.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	return nil
}

// loadReportTransactions returns the rows of the configured source of truth: the
// table with a database, the CSV only without one. A database that cannot be read
// reports its error, so a stale transactions.csv never stands in for it.
func loadReportTransactions(cfg config.Config, dbStore *db.Store) ([]agent.Transaction, error) {
	if dbStore != nil {
		return dbStore.ListTransactions(context.Background(), db.Filter{})
	}

	path := filepath.Join(cfg.DataDir, "transactions.csv")
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no transactions data in %s: run \"finance-agent analyze\" first", path)
		}
		return nil, err
	}
	defer f.Close()
	return agent.ReadCSV(f)
}

// envWebAddr overrides the default listen address of the serve command.
const envWebAddr = "FINANCE_AGENT_WEB_ADDR"

// defaultWebAddr is the address serve listens on when -addr is not passed.
func defaultWebAddr() string {
	if addr := os.Getenv(envWebAddr); addr != "" {
		return addr
	}
	return ":8080"
}

// runExport writes the transactions of the configured database as CSV: the manual
// dump of the source of truth, which nothing reads back.
func runExport(dbStore *db.Store, out string, stdout io.Writer) error {
	if dbStore == nil {
		return errors.New("export: no database configured (set FINANCE_AGENT_DATABASE_URL or FINANCE_AGENT_DB_PATH)")
	}
	txs, err := dbStore.ListTransactions(context.Background(), db.Filter{})
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}

	var buf bytes.Buffer
	if err := agent.WriteCSV(&buf, txs); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if out == "" {
		if _, err := stdout.Write(buf.Bytes()); err != nil {
			return fmt.Errorf("export: %w", err)
		}
		return nil
	}
	if err := writeFileAtomic(out, buf.Bytes()); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	fmt.Fprintf(stdout, "wrote %d transactions to %s\n", len(txs), out)
	return nil
}

// runServe serves the HTML view of the classified transactions, the Android
// notification webhook and the event stream until the server stops or the port
// cannot be bound. When the scheduler is enabled it also starts the periodic
// Gmail fetch+analyze loop in the background.
func runServe(cfg config.Config, dbStore *db.Store, addr string, stdout, stderr io.Writer) error {
	if cfg.CronHours > 0 {
		window, err := dedupWindow()
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		startScheduler(cfg, dbStore, window, stdout, stderr)
	}

	fmt.Fprintf(stdout, "serving http://localhost%s (Ctrl-C to stop)\n", addr)
	if err := serveServer(addr, serveHandlerWithDB(cfg, dbStore)).ListenAndServe(); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// serveServer builds the HTTP server of serve. ReadTimeout is deliberately left
// unset: the page holds the GET /events stream open to receive its refresh, and
// a read deadline would cut it, so only the header read is bounded.
func serveServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// startScheduler launches the Gmail scheduler of serve. Errors inside a tick are
// logged by the scheduler and never stop the server.
func startScheduler(cfg config.Config, dbStore *db.Store, window time.Duration, stdout, stderr io.Writer) {
	interval := time.Duration(cfg.CronHours * float64(time.Hour))
	deps := scheduler.Deps{
		DataDir:          cfg.DataDir,
		GmailCredentials: cfg.GmailCredentials,
		GmailToken:       cfg.GmailToken,
		Months:           cfg.Months,
		Interval:         interval,
		MaxResults:       cfg.CronMaxResults,
		DedupWindow:      window,
		DB:               dbStore,
		// The clock carries the display location; its instant is unchanged, so
		// the fetch window (after:<unix seconds>) stays the same.
		Now:        func() time.Time { return time.Now().In(cfg.Timezone) },
		LLMBaseURL: cfg.LLMBaseURL,
		LLMAPIKey:  cfg.LLMAPIKey,
		LLMModel:   cfg.LLMModel,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stdout, "scheduler: "+format+"\n", args...)
		},
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(stderr, "WARN scheduler: "+format+"\n", args...)
		},
		OnVersion: web.SetVersion,
	}

	fmt.Fprintf(stdout, "scheduler: fetching Gmail every %s (%d max results per tick)\n",
		interval, cfg.CronMaxResults)
	go func() {
		if err := scheduler.Run(context.Background(), deps); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(stderr, "WARN scheduler stopped: %v\n", err)
		}
	}()
}

// serveHandler builds the single-process, single-port server of serve: the web
// view, the notification webhook and the Gmail connect routes share the data
// dir, so an ingested notification is picked up by the next analyze run and a
// token stored by the connect flow is picked up by the next scheduler tick.
func serveHandler(cfg config.Config) http.Handler {
	return serveHandlerWithDB(cfg, nil)
}

// serveHandlerWithDB builds the same single-port server with the database as
// source of truth: the page lists the transactions table and the webhook
// upserts the incoming notification there, while the connect routes and the
// event stream stay unchanged.
func serveHandlerWithDB(cfg config.Config, dbStore *db.Store) http.Handler {
	pageDeps := web.Deps{DataDir: cfg.DataDir, DashToken: cfg.DashToken, TZ: cfg.Timezone}
	ingestDeps := web.IngestDeps{
		DataDir: cfg.DataDir,
		Token:   os.Getenv(web.IngestEnvToken),
	}
	if dbStore != nil {
		pageDeps.Transactions = func(ctx context.Context) ([]agent.Transaction, error) {
			return dbStore.ListTransactions(ctx, db.Filter{})
		}
		ingestDeps.Messages = dbStore
	}
	return web.NewMux(
		web.Handler(pageDeps),
		web.IngestHandler(ingestDeps),
		web.ConnectHandler(web.ConnectDeps{
			CredentialsPath: cfg.GmailCredentials,
			TokenPath:       cfg.GmailToken,
			Token:           os.Getenv(web.IngestEnvToken),
		}),
		cfg.DashToken,
	)
}

// writeFileAtomic replaces path with data using a temporary file in the same
// directory, so readers never observe a partially written report.
func writeFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".report-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	committed = true
	return nil
}

// saveTransactions writes the CSV under the data dir, creating it if needed.
func saveTransactions(path string, txs []agent.Transaction) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data dir %s: %w", dir, err)
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %s: %w", path, closeErr)
		}
	}()
	if err := agent.WriteCSV(f, txs); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// printSummary reports the analyzed counts and the income/expense totals. Rows
// of direction none are counted separately because they are not money
// movements, and the line only appears when there is at least one. The internal
// transfers and duplicates are counted too; the report keeps them out of the
// net totals.
func printSummary(w io.Writer, total, analyzed, filtered int, txs []agent.Transaction, path string, llmFailures int) {
	var incomeCount, expenseCount, unknownCount, notTransactionCount int
	var internalCount, duplicateCount int
	var incomeSum, expenseSum int64
	for _, tx := range txs {
		if tx.InternalTransfer {
			internalCount++
		}
		if tx.DuplicateOf != "" {
			duplicateCount++
		}
		switch tx.Direction {
		case agent.DirectionIncome:
			incomeCount++
			incomeSum += tx.AmountCents
		case agent.DirectionExpense:
			expenseCount++
			expenseSum += tx.AmountCents
		case agent.DirectionNone:
			notTransactionCount++
		default:
			unknownCount++
		}
	}

	if filtered > 0 {
		fmt.Fprintf(w, "analyzed %d of %d emails (%d skipped by filters)\n", analyzed, total, filtered)
	} else {
		fmt.Fprintf(w, "analyzed %d of %d emails\n", analyzed, total)
	}
	fmt.Fprintf(w, "income: %d transactions, sum %d cents\n", incomeCount, incomeSum)
	fmt.Fprintf(w, "expense: %d transactions, sum %d cents\n", expenseCount, expenseSum)
	fmt.Fprintf(w, "unknown: %d transactions\n", unknownCount)
	if notTransactionCount > 0 {
		fmt.Fprintf(w, "not transactions: %d emails\n", notTransactionCount)
	}
	fmt.Fprintf(w, "internal transfers: %d transactions\n", internalCount)
	fmt.Fprintf(w, "duplicates: %d transactions\n", duplicateCount)
	if llmFailures > 0 {
		// A failed call leaves its message without a transaction, so the count
		// is the only place it shows up: a model outage would otherwise look
		// like a quiet batch.
		fmt.Fprintf(w, "LLM failures: %d messages\n", llmFailures)
	}
	fmt.Fprintf(w, "saved %d transactions to %s\n", len(txs), path)
}
