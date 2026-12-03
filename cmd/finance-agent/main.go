// Command finance-agent collects Yape/Plin and bank notification emails from
// Gmail, classifies them with an OpenAI-compatible model and writes a report.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"finance-agent/internal/config"
)

const usageText = `finance-agent - Gmail expense tracker (Yape/Plin/bank mail -> LLM report)

Usage:
  finance-agent <command> [flags]

Commands:
  auth     authorize Gmail via OAuth2 and save the token
  fetch    fetch recent banking/expense emails into the local store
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
		return runCommand(cmd, args[1:], stderr)
	}

	fmt.Fprint(stderr, usageText)
	return fmt.Errorf("unknown command %q", cmd)
}

func runCommand(name string, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: finance-agent %s [flags]\n", name)
		fs.PrintDefaults()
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
	if _, err := config.LoadConfig(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	return fmt.Errorf("%s: not implemented yet", name)
}
