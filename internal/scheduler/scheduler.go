// Package scheduler runs the pull-based Gmail cycle of "finance-agent serve".
//
// Every configured number of hours one tick fetches the notification emails the
// store does not have yet, runs the same deterministic-then-LLM extraction as
// "finance-agent analyze" and rewrites transactions.csv for the web view. The
// scheduler is optional (FINANCE_AGENT_CRON_HOURS unset or 0 leaves it off) and
// never takes the server down: a failing or skipped tick is logged and the next
// one runs on schedule.
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"

	"finance-agent/internal/agent"
	"finance-agent/internal/db"
	"finance-agent/internal/filters"
	"finance-agent/internal/formats"
	"finance-agent/internal/gmail"
	"finance-agent/internal/llm"
	"finance-agent/internal/store"
)

// TransactionsFile is the CSV a tick rewrites inside the data dir, the same file
// the web view reads.
const TransactionsFile = "transactions.csv"

// DefaultMaxResults caps one tick's fetch when Deps.MaxResults is unset, so a
// first tick on a large mailbox stays bounded.
const DefaultMaxResults = 200

// defaultLookbackMonths is the fetch window when Deps.Months is unset.
const defaultLookbackMonths = 2

// ErrBusy is returned by Tick when the previous tick is still running.
var ErrBusy = errors.New("scheduler: a tick is already running")

// Cause codes of a tick that did not save transactions: the stage that stopped
// it, so the log names the reason instead of only the symptom.
const (
	phaseCredentials = "credentials"
	phaseFetch       = "fetch"
	phaseAnalyze     = "analyze"
)

// phaseError attaches the cause code of the stage that failed to the error it
// wraps, so reporting a tick does not have to re-derive the stage.
type phaseError struct {
	phase string
	err   error
}

// Error returns the message of the wrapped error, unchanged.
func (e phaseError) Error() string { return e.err.Error() }

// Unwrap exposes the wrapped error to errors.Is and errors.As.
func (e phaseError) Unwrap() error { return e.err }

// inPhase wraps err with the cause code of the stage that produced it.
func inPhase(phase string, err error) error { return phaseError{phase: phase, err: err} }

// causePhase returns the cause code of err, and "" when the failure did not
// come from a stage this package names.
func causePhase(err error) string {
	var pe phaseError
	if errors.As(err, &pe) {
		return pe.phase
	}
	return ""
}

// Deps are the inputs of the scheduler. The values mirror the settings of the
// serve command; the function fields exist so tests and the serve wiring can
// replace the clock, the pacing and the Gmail service.
type Deps struct {
	// DataDir holds messages.json and transactions.csv.
	DataDir string
	// GmailCredentials is the OAuth2 credentials file read by every tick.
	GmailCredentials string
	// GmailToken is the cached OAuth2 token file. The flat credentials layout
	// carries its refresh token already, so it needs no token file.
	GmailToken string
	// Months is the fetch lookback window in months.
	Months int
	// Interval is the wait between two ticks. 0 or negative keeps Run idle.
	Interval time.Duration
	// MaxResults caps how many new messages one tick fetches.
	MaxResults int
	// Pause is the wait after each message download. 0 uses the gmail default.
	Pause time.Duration
	// DedupWindow is how far apart two identical movements can be and still
	// count as duplicates.
	DedupWindow time.Duration
	// DB is the database store of a database-mode deployment (PostgreSQL or
	// the SQLite file). Nil reads and writes the JSON+CSV files inside DataDir,
	// which keeps the file mode unchanged.
	DB *db.Store
	// FiltersPath is the optional filters.json path, ./filters.json when empty.
	FiltersPath string
	// FormatsPath is the required formats.json path, ./formats.json when empty.
	FormatsPath string
	// LLMBaseURL, LLMAPIKey and LLMModel configure the extraction fallback. A
	// missing base URL or model is not an error: the tick runs with the
	// deterministic formats only and says so.
	LLMBaseURL string
	LLMAPIKey  string
	LLMModel   string
	// Now is the clock of the fetch window. Nil uses time.Now.
	Now func() time.Time
	// Sleep performs the fetch pacing. Nil uses time.Sleep.
	Sleep func(time.Duration)
	// OpenService opens the Gmail service. Nil reads the credentials at
	// GmailCredentials and the token at GmailToken.
	OpenService func(ctx context.Context) (*gmailapi.Service, error)
	// Logf receives one line per finished tick: the outcome of a tick that ran,
	// the cause of a skipped one and the phase of a failed one. Nil drops them.
	Logf func(format string, args ...any)
	// Warnf receives the skip reasons and warnings. Nil writes them to stderr
	// with a WARN prefix.
	Warnf func(format string, args ...any)
	// OnVersion receives the data version after a tick wrote its CSV, so the
	// web view can wake its event stream. Nil drops it.
	OnVersion func(version int64)
}

// Scheduler runs the ticks of one serve process.
type Scheduler struct {
	deps    Deps
	running atomic.Bool
	version atomic.Int64
}

// New returns a Scheduler with the Deps defaults filled in.
func New(deps Deps) *Scheduler {
	if deps.Months <= 0 {
		deps.Months = defaultLookbackMonths
	}
	if deps.MaxResults <= 0 {
		deps.MaxResults = DefaultMaxResults
	}
	if deps.DedupWindow <= 0 {
		deps.DedupWindow = agent.DefaultDedupWindow
	}
	if deps.FiltersPath == "" {
		deps.FiltersPath = filters.DefaultPath
	}
	if deps.FormatsPath == "" {
		deps.FormatsPath = formats.DefaultPath
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Sleep == nil {
		deps.Sleep = time.Sleep
	}
	if deps.OpenService == nil {
		deps.OpenService = func(ctx context.Context) (*gmailapi.Service, error) {
			return gmail.Client(ctx, deps.GmailCredentials, deps.GmailToken)
		}
	}
	if deps.Warnf == nil {
		deps.Warnf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "WARN scheduler: "+format+"\n", args...)
		}
	}
	if deps.Logf == nil {
		deps.Logf = func(string, ...any) {}
	}
	return &Scheduler{deps: deps}
}

// Run ticks every deps.Interval until ctx is done, and returns the context
// error that ended it. A failed tick is logged and never stops the loop.
func Run(ctx context.Context, deps Deps) error {
	return New(deps).Run(ctx)
}

// Run ticks until ctx is done. A non-positive Interval keeps it idle until the
// context ends, so a disabled scheduler costs nothing.
func (s *Scheduler) Run(ctx context.Context) error {
	if s.deps.Interval <= 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	ticker := time.NewTicker(s.deps.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			// Tick reports every finished tick on both channels itself; the loop
			// only keeps the schedule.
			_ = s.Tick(ctx)
		}
	}
}

// Tick runs one fetch+analyze cycle.
//
// It returns ErrBusy without touching anything when a tick is still running, and
// nil when it deliberately skips a tick (unreadable Gmail credentials, a Gmail
// service that cannot be opened): the cause code "credentials" and the reason
// are reported through Deps.Warnf and Deps.Logf. Any other error names the step
// that failed and is reported through both channels too, with the cause code of
// its stage ("fetch", "analyze").
func (s *Scheduler) Tick(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		s.deps.Warnf("tick skipped: a tick is already running")
		return ErrBusy
	}
	defer s.running.Store(false)

	err := s.tick(ctx)
	if err != nil {
		s.reportFailure(err)
	}
	return err
}

// reportFailure announces a failed tick on both channels: the warning keeps the
// stderr contract and the outcome line keeps the tick visible when only one of
// the streams reaches the log. Neither line carries email contents or tokens.
func (s *Scheduler) reportFailure(err error) {
	suffix := ""
	if phase := causePhase(err); phase != "" {
		suffix = " (phase=" + phase + ")"
	}
	s.deps.Warnf("tick failed%s: %v", suffix, err)
	s.deps.Logf("tick: failed%s: %v", suffix, err)
}

// skip reports a tick that cannot run to completion and returns nil, which is
// the deliberate-skip contract of Tick.
func (s *Scheduler) skip(reason string) error {
	s.deps.Warnf("tick skipped (phase=%s): %s", phaseCredentials, reason)
	s.deps.Logf("tick: skipped (phase=%s): %s", phaseCredentials, reason)
	return nil
}

// tick is the body of one cycle.
func (s *Scheduler) tick(ctx context.Context) error {
	deps := s.deps

	flt, err := filters.Load(deps.FiltersPath)
	if err != nil {
		return fmt.Errorf("load filters: %w", err)
	}
	registry, err := formats.Load(deps.FormatsPath)
	if err != nil {
		return fmt.Errorf("load formats: %w", err)
	}

	st := store.New(deps.DataDir)
	known := map[string]bool{}
	if deps.DB != nil {
		existing, err := deps.DB.ListMessages(ctx, time.Time{}, 0)
		if err != nil {
			return fmt.Errorf("read the database messages: %w", err)
		}
		for _, msg := range existing {
			known[msg.ID] = true
		}
	} else {
		known, err = st.IDs()
		if err != nil {
			return fmt.Errorf("read the store: %w", err)
		}
	}

	if reason := credentialsProblem(deps.GmailCredentials, deps.GmailToken); reason != "" {
		return s.skip(reason)
	}
	svc, err := deps.OpenService(ctx)
	if err != nil {
		return s.skip(fmt.Sprintf("open Gmail service: %v", err))
	}

	var stats gmail.FetchStats
	since := deps.Now().AddDate(0, -deps.Months, 0)
	fetched, err := gmail.FetchWithOptions(ctx, svc, since, gmail.FetchOptions{
		MaxResults: deps.MaxResults,
		Pause:      deps.Pause,
		KnownIDs:   known,
		Sleep:      deps.Sleep,
		Stats:      &stats,
		Warnf:      deps.Warnf,
	})
	if err != nil {
		return inPhase(phaseFetch, fmt.Errorf("fetch messages: %w", err))
	}
	if deps.DB != nil {
		for _, msg := range fetched {
			if err := deps.DB.UpsertMessage(ctx, msg); err != nil {
				return fmt.Errorf("store messages in the database: %w", err)
			}
		}
	} else if err := st.MergeMessages(fetched); err != nil {
		return fmt.Errorf("merge messages into the store: %w", err)
	}

	messages, err := loadMessages(ctx, deps.DB, st, since)
	if err != nil {
		return fmt.Errorf("load messages: %w", err)
	}
	financial := make([]store.Message, 0, len(messages))
	for _, msg := range messages {
		if keep, _ := agent.IsFinancialWithFilters(msg, flt); keep {
			financial = append(financial, msg)
		}
	}

	txs, analyzeStats, err := agent.Analyze(ctx, s.chatClient(), financial, registry)
	if err != nil {
		return inPhase(phaseAnalyze, fmt.Errorf("analyze messages: %w", err))
	}
	agent.MarkInternalTransfers(txs, financial, flt.MyIdentifiers, registry.OwnAccountMarkers)
	agent.FlagDuplicates(txs, deps.DedupWindow)

	// With a database configured the transactions table is the source of truth
	// and transactions.csv is not written: it becomes an export path only.
	target := "the database"
	if deps.DB != nil {
		if err := deps.DB.UpsertTransactions(ctx, txs); err != nil {
			return fmt.Errorf("save transactions to the database: %w", err)
		}
	} else {
		path := filepath.Join(deps.DataDir, TransactionsFile)
		if err := writeTransactions(path, txs); err != nil {
			return err
		}
		target = path
	}

	// A failed model call leaves its message transaction-less, so the tick reports
	// it instead of looking like a quiet batch.
	failureNote := ""
	if analyzeStats.LLMFailures > 0 {
		failureNote = fmt.Sprintf(", %d LLM failures", analyzeStats.LLMFailures)
	}
	deps.Logf("saved %d transactions to %s (%d new messages fetched, %d skipped, %d errors%s)",
		len(txs), target, len(fetched), stats.Skipped, stats.Errors, failureNote)
	internal, dups := 0, 0
	for _, tx := range txs {
		if tx.InternalTransfer {
			internal++
		}
		if tx.DuplicateOf != "" {
			dups++
		}
	}
	// The outcome line of every finished tick: one line naming what the fetch,
	// the analysis and the save did, so a tick that fetched nothing or analyzed
	// nothing is visible instead of looking like a quiet batch.
	deps.Logf("tick: fetched %d new (%d skipped mbox, %d errs), analyzed %d, saved %d txs (%d LLM failures), %d internal, %d dups",
		len(fetched), stats.Skipped, stats.Errors, analyzeStats.Total, len(txs), analyzeStats.LLMFailures, internal, dups)
	s.publishVersion()
	return nil
}

// loadMessages returns the messages to analyze: the rows of the database that
// are inside the lookback window when one is configured and non-empty, the JSON
// store otherwise. The fallback covers the disabled database and a first tick
// whose messages were fetched in the file mode.
func loadMessages(ctx context.Context, dbStore *db.Store, st *store.Store, since time.Time) ([]store.Message, error) {
	if dbStore != nil {
		messages, err := dbStore.ListMessages(ctx, since, 0)
		if err != nil {
			return nil, err
		}
		if len(messages) > 0 {
			return messages, nil
		}
	}
	return st.LoadMessages()
}

// publishVersion bumps the data version and hands it to the web view.
func (s *Scheduler) publishVersion() {
	version := s.version.Add(1)
	if s.deps.OnVersion != nil {
		s.deps.OnVersion(version)
	}
}

// chatClient returns the client of the extraction fallback. Without the LLM
// settings the tick still runs: the deterministic formats are extracted as
// usual and the emails only the model could read stay unknown.
func (s *Scheduler) chatClient() agent.ChatClient {
	deps := s.deps
	if strings.TrimSpace(deps.LLMBaseURL) == "" || strings.TrimSpace(deps.LLMModel) == "" {
		deps.Warnf("LLM settings missing (FINANCE_AGENT_LLM_BASE_URL / FINANCE_AGENT_LLM_MODEL): " +
			"running with the deterministic formats only")
		return noLLM{}
	}
	client, err := llm.New(deps.LLMBaseURL, deps.LLMAPIKey, deps.LLMModel)
	if err != nil {
		deps.Warnf("LLM client unavailable (%v): running with the deterministic formats only", err)
		return noLLM{}
	}
	return client
}

// noLLM is the chat client of a deterministic-only tick: it fails every call, so
// agent.Analyze keeps the registry transactions and marks the rest unknown
// instead of aborting the batch.
type noLLM struct{}

// ChatCompletion always fails, which is the agent's documented fallback signal.
func (noLLM) ChatCompletion(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
	return nil, errors.New("scheduler: LLM not configured")
}

// credentialsProblem reports why a tick cannot open Gmail, and "" when the files
// it needs are readable.
//
// A flat pre-authorized credentials file already carries the refresh token, so
// it needs no token file; Google's desktop layout wraps the client in an
// "installed" or "web" object and stores the token separately. Checking the
// files first keeps a missing token from starting the interactive OAuth2 login
// inside the server.
func credentialsProblem(credentialsPath, tokenPath string) string {
	data, err := os.ReadFile(credentialsPath)
	if err != nil {
		return fmt.Sprintf("Gmail credentials not readable: %v", err)
	}
	var probe struct {
		Installed json.RawMessage `json:"installed"`
		Web       json.RawMessage `json:"web"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return fmt.Sprintf("Gmail credentials not valid JSON: %v", err)
	}
	if len(probe.Installed) == 0 && len(probe.Web) == 0 {
		return ""
	}
	if _, err := os.Stat(tokenPath); err != nil {
		return fmt.Sprintf("Gmail token not readable: %v", err)
	}
	return ""
}

// writeTransactions replaces path with the CSV of txs, creating the data dir
// when needed.
func writeTransactions(path string, txs []agent.Transaction) (err error) {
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
