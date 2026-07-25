// Package cli is the agentic-nexus command surface: the same binary is the
// server, the client, and the one-shot CI runner (ADR 0001 decisions 8 and 9 —
// dashboard + CLI in every binary, the API is the contract).
//
// Verbs: init | run | workflow | agents | runs | logs | db | join | fleet |
// dev | serve | version.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// App is one CLI invocation. Transport is a test seam for the LLM HTTP client.
type App struct {
	// Dir is the project directory (defaults to the process working dir).
	Dir       string
	Stdout    io.Writer
	Stderr    io.Writer
	Version   string
	Transport http.RoundTripper
	// Ready, when set, is called with the bound address once dev/serve listens.
	// A worker (`--worker`) binds nothing and reports an EMPTY address.
	Ready func(addr string)
	// TickInterval overrides the scheduler cadence (test seam); zero means the
	// package default.
	TickInterval time.Duration
}

const usage = `agentic-nexus — grounded agent platform

Usage:
  agentic-nexus init [dir]              scaffold a project (nexus.yaml + example agent)
  agentic-nexus run <agent> <prompt>    execute one turn; --json for the full record
  agentic-nexus cost [by DIM]           metered spend; DIM = tenant|token|agent|model|node
  agentic-nexus workflow list           list the project's workflows
  agentic-nexus workflow run <name>     run a workflow durably; --json, --resume, --input
  agentic-nexus agents [name]           list the discovered agents, or show one; --json
  agentic-nexus runs [run-id]           list runs, or show one with its scores; --json
  agentic-nexus logs <run-id>           tail a live run's events from the API (SSE)
  agentic-nexus db <migrate|status>     apply / report the database migrations
  agentic-nexus join <hub-url>          enroll this node in an enterprise hub
  agentic-nexus fleet [node]            list the fleet from the joined hub; --json
  agentic-nexus dev                     serve with hot reload, auth optional on loopback
  agentic-nexus serve                   serve for real: reload off, token auth required
  agentic-nexus serve --worker          scheduler + hub reporting only, no port bound
  agentic-nexus version

Common flags:
  --agents DIR   agents root      (NEXUS_AGENTS)
  --db PATH      database path    (NEXUS_DB)
  --host HOST    bind host        (NEXUS_HOST)
  --port N       bind port        (NEXUS_PORT)
  --base-url URL LLM endpoint     (NEXUS_BASE_URL)
  --url URL      platform API base URL for client verbs (NEXUS_API_URL)
  --worker       run the scheduler and hub reporting without serving the API
                                  (NEXUS_WORKER)

Inspection flags:
  agents / runs   --json
  runs            --agent NAME  --status STATUS  --limit N
  logs            --token-env VAR  NAME of the env var holding the API token
                  --last-event-id N  resume the stream after this event id

Verbs that read the API (logs) need an address (--url, else host:port) and a
token: --token-env VAR, else the first tokens: entry in nexus.yaml whose named
variable is set. The token VALUE is never printed, logged, or written anywhere.

Hub flags (join / fleet):
  --hub URL         hub base URL                        (NEXUS_HUB_URL)
  --node NAME       this node's fleet name              (NEXUS_HUB_NODE, default: hostname)
  --secret-env VAR  NAME of the env var holding the
                    shared enrollment secret            (NEXUS_HUB_SECRET_ENV)
  --token-file PATH per-node credential file, mode 0600 (NEXUS_HUB_TOKEN_FILE)

Secrets are referenced by environment-variable NAME only: no secret value is ever
written to nexus.yaml, printed, or passed on a command line.

Config precedence: flags > NEXUS_* env > nexus.yaml > defaults.
`

// Main dispatches args (without the program name) and returns the exit code.
func (a *App) Main(ctx context.Context, args []string) int {
	if a.Stdout == nil {
		a.Stdout = os.Stdout
	}
	if a.Stderr == nil {
		a.Stderr = os.Stderr
	}
	if a.Dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return a.fail(err)
		}
		a.Dir = wd
	}
	if len(args) == 0 {
		fmt.Fprint(a.Stdout, usage)
		return 0
	}

	verb, rest := args[0], args[1:]
	var err error
	switch verb {
	case "version", "--version", "-v":
		fmt.Fprintln(a.Stdout, "agentic-nexus", a.version())
	case "help", "--help", "-h":
		fmt.Fprint(a.Stdout, usage)
	case "init":
		err = a.initProject(rest)
	case "run":
		err = a.runOnce(ctx, rest)
	case "cost":
		err = a.costCmd(ctx, rest)
	case "workflow", "wf":
		err = a.workflowCmd(ctx, rest)
	case "agents":
		err = a.agentsCmd(ctx, rest)
	case "runs":
		err = a.runsCmd(ctx, rest)
	case "logs":
		err = a.logsCmd(ctx, rest)
	case "db":
		err = a.dbCmd(ctx, rest)
	case "join":
		err = a.joinHub(ctx, rest)
	case "fleet":
		err = a.fleetCmd(ctx, rest)
	case "dev":
		err = a.serve(ctx, rest, true)
	case "serve":
		err = a.serve(ctx, rest, false)
	default:
		err = fmt.Errorf("unknown command %q (try `agentic-nexus help`)", verb)
	}
	if err != nil {
		return a.fail(err)
	}
	return 0
}

func (a *App) version() string {
	if a.Version == "" {
		return "0.0.0-dev"
	}
	return a.Version
}

func (a *App) fail(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(a.Stderr, "agentic-nexus:", err)
	return 1
}

// flags builds the shared flag set and returns the parsed overrides.
func (a *App) flags(name string, args []string) (*flag.FlagSet, *Overrides, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	ov := &Overrides{}
	fs.StringVar(&ov.Agents, "agents", "", "agents root directory")
	fs.StringVar(&ov.DB, "db", "", "database path")
	fs.StringVar(&ov.Host, "host", "", "bind host")
	fs.IntVar(&ov.Port, "port", 0, "bind port")
	fs.StringVar(&ov.BaseURL, "base-url", "", "LLM endpoint base URL")
	fs.StringVar(&ov.APIURL, "url", "", "platform API base URL for client verbs")
	fs.BoolVar(&ov.Worker, "worker", false, "run the scheduler and hub reporting with no HTTP listener")
	fs.BoolVar(&ov.HubMode, "hub-mode", false, "serve as the enterprise hub (enrollment, fleet, gateway)")
	fs.BoolVar(&ov.Gateway, "gateway", false, "serve the LLM gateway (server-side provider keys)")
	fs.StringVar(&ov.HubURL, "hub", "", "enterprise hub base URL")
	fs.StringVar(&ov.HubNode, "node", "", "this node's name in the fleet")
	fs.StringVar(&ov.HubSecretEnv, "secret-env", "", "NAME of the env var holding the enrollment secret")
	fs.StringVar(&ov.HubTokenFile, "token-file", "", "path of the per-node credential file")
	return fs, ov, nil
}

// config resolves the effective config after parsing flags, and returns the
// positional arguments.
//
// Flags may appear ANYWHERE, including after positional arguments: `workflow run
// triage --json` has to mean what it obviously means. Go's flag package stops at
// the first non-flag argument, so parsing is repeated over the remainder —
// otherwise a trailing --json is silently ignored, which is exactly the kind of
// quiet wrong behaviour that costs someone an afternoon.
func (a *App) config(name string, args []string, extra func(*flag.FlagSet)) ([]string, Config, error) {
	fs, ov, err := a.flags(name, args)
	if err != nil {
		return nil, Config{}, err
	}
	if extra != nil {
		extra(fs)
	}
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return nil, Config{}, err
	}
	cfg, err := Resolve(a.Dir, *ov)
	if err != nil {
		return nil, Config{}, err
	}
	return positional, cfg, nil
}

// parseInterspersed parses flags that may be separated by positional arguments,
// returning the positionals in order. A literal "--" ends flag parsing, so a
// prompt that starts with a dash can still be passed.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		remaining := fs.Args()
		if len(remaining) == 0 {
			return positional, nil
		}
		positional = append(positional, remaining[0])
		rest = remaining[1:]
	}
}
