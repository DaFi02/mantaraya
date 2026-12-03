// Command finance-agent collects Yape/Plin and bank notification emails from
// Gmail, classifies them with an OpenAI-compatible model and writes a report.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"finance-agent/internal/config"
	"finance-agent/internal/gmail"
	"finance-agent/internal/store"
)

const usageText = `finance-agent - Gmail expense tracker (Yape/Plin/bank mail -> LLM report)

Usage:
  finance-agent <command> [flags]

Commands:
  auth     authorize Gmail via OAuth2 and save the token
  fetch    fetch recent banking/expense emails into the local store
           (-max-results N caps how many messages are fetched, 0 = no limit)
  analyze  classify stored emails with the OpenAI-compatible LLM
  report   write the Markdown + CSV report from classified transactions

Environment:
  FINANCE_AGENT_DATA_DIR           data dir for the local JSON store (default ./data)
  FINANCE_AGENT_GMAIL_CREDENTIALS  OAuth2 client credentials file (default ./credentials.json)
  FINANCE_AGENT_GMAIL_TOKEN        cached OAuth2 token file (default ./token.json)
  FINANCE_AGENT_MONTHS             lookback window in months (default 2)
  FINANCE_AGENT_LLM_BASE_URL       OpenAI-compatible API root, e.g. https://host/v1 (required by analyze)
  FINANCE_AGENT_LLM_API_KEY        bearer token for the LLM API
  FINANCE_AGENT_LLM_MODEL          model name for chat completions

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
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return errors.New("no command given")
	}

	cmd := args[0]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return nil
	case "auth", "fetch", "analyze", "report":
		return runCommand(cmd, args[1:], stdout, stderr)
	}

	fmt.Fprint(stderr, usageText)
	return fmt.Errorf("unknown command %q", cmd)
}

func runCommand(name string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: finance-agent %s [flags]\n", name)
		fs.PrintDefaults()
	}
	var maxResults int64
	if name == "fetch" {
		fs.Int64Var(&maxResults, "max-results", 0, "maximum number of messages to fetch, 0 = no limit")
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

	switch name {
	case "auth":
		return runAuth(cfg, stdout)
	case "fetch":
		return runFetch(cfg, maxResults, stdout)
	}

	return fmt.Errorf("%s: not implemented yet", name)
}

// runAuth runs the OAuth2 consent flow and stores the token for later commands.
func runAuth(cfg config.Config, stdout io.Writer) error {
	if err := gmail.Login(context.Background(), cfg.GmailCredentials, cfg.GmailToken); err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	fmt.Fprintln(stdout, "authenticated ok")
	return nil
}

// runFetch fetches messages from the configured lookback window and replaces
// the stored ones.
func runFetch(cfg config.Config, maxResults int64, stdout io.Writer) error {
	ctx := context.Background()
	svc, err := gmail.Client(ctx, cfg.GmailCredentials, cfg.GmailToken)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	since := time.Now().AddDate(0, -cfg.Months, 0)
	messages, err := gmail.Fetch(ctx, svc, since, maxResults)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}
	if err := store.New(cfg.DataDir).SaveMessages(messages); err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	fmt.Fprintf(stdout, "fetched %d messages\n", len(messages))
	return nil
}
