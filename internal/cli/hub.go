package cli

// Node-side hub verbs (ADR 0002 decision 2): `join` enrolls this node in the
// enterprise and `fleet` reads the single pane back. Both are thin wrappers over
// internal/hub — enrollment logic lives there, not here.
//
// Credential discipline: the shared enrollment secret is read from the
// environment variable NAMED in the config and is never persisted, printed, or
// passed on a command line; the per-node token minted at enrollment is written
// only to the 0600 credential file and never echoed.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/hub"
)

// hubTimeout bounds a single hub call from the CLI.
const hubTimeout = 20 * time.Second

func hubClient() *http.Client { return &http.Client{Timeout: hubTimeout} }

// joinHub enrolls this node with a hub, persisting the hub URL and the minted
// per-node token. Failure persists nothing and returns the reason.
func (a *App) joinHub(ctx context.Context, args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("join", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the enrollment result as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return fmt.Errorf("usage: agentic-nexus join [hub-url] [--node NAME] [--secret-env VAR]")
	}
	hubURL := strings.TrimSpace(cfg.Hub.URL)
	if len(positional) == 1 {
		hubURL = strings.TrimSpace(positional[0])
	}
	if hubURL == "" {
		return fmt.Errorf("no hub url: pass one (`agentic-nexus join https://nexus.corp`) or set hub.url in %s", ConfigFileName)
	}

	node := cfg.NodeName()
	tokenPath := cfg.HubTokenPath()
	secretEnv := strings.TrimSpace(cfg.Hub.SecretEnv)
	if secretEnv == "" {
		secretEnv = Defaults().Hub.SecretEnv
	}
	// Only the NAME is configured; the value is read here, at the point of use.
	secret := os.Getenv(secretEnv)
	if secret == "" && !hasNodeToken(tokenPath, hubURL, node) {
		return fmt.Errorf("no enrollment credential: environment variable %s is unset and %s holds no token for node %q at %s "+
			"(config names the variable — the secret value never goes in a file or on a command line)",
			secretEnv, tokenPath, node, hubURL)
	}

	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	// The roster is exactly what discovery found: enrollment is replace-set, so
	// a removed folder disappears from the fleet on the next join.
	agents := make([]hub.Agent, 0, len(p.registry.Agents()))
	for _, e := range p.registry.Agents() {
		agents = append(agents, hub.Agent{Name: e.Name, Kind: hub.KindNode})
	}
	if len(agents) == 0 {
		a.logf("no agents discovered in %s: joining with an empty roster", cfg.AgentsRoot())
	}

	nc, err := hub.Join(ctx, hub.JoinRequest{
		HubURL:     hubURL,
		Node:       node,
		Secret:     secret,
		Agents:     agents,
		ConfigPath: tokenPath,
		HTTP:       hubClient(),
	})
	if err != nil {
		if errors.Is(err, hub.ErrHubUnavailable) {
			return fmt.Errorf("cannot reach hub %s: %w (nothing was persisted)", hubURL, err)
		}
		return fmt.Errorf("enrollment rejected by %s: %w (nothing was persisted)", hubURL, err)
	}

	names := make([]string, 0, len(agents))
	for _, ag := range agents {
		names = append(names, ag.Name)
	}
	if asJSON {
		// The token itself is never in the output — only the fact that it landed.
		return writeJSONTo(a.Stdout, map[string]any{
			"hub_url":      nc.HubURL,
			"node":         nc.Node,
			"tenant":       nc.Tenant,
			"agents":       names,
			"token_file":   tokenPath,
			"token_stored": nc.Token != "",
		})
	}
	fmt.Fprintf(a.Stdout, "joined %s as node %q", nc.HubURL, nc.Node)
	if nc.Tenant != "" {
		fmt.Fprintf(a.Stdout, " (tenant %s)", nc.Tenant)
	}
	fmt.Fprintln(a.Stdout)
	fmt.Fprintf(a.Stdout, "  agents enrolled: %d", len(names))
	if len(names) > 0 {
		fmt.Fprintf(a.Stdout, " (%s)", strings.Join(names, ", "))
	}
	fmt.Fprintln(a.Stdout)
	fmt.Fprintf(a.Stdout, "  node token stored in %s (mode 0600, never printed)\n", tokenPath)
	fmt.Fprintln(a.Stdout, "\nnext: agentic-nexus fleet   (leave the hub by deleting that file and the hub: config)")
	return nil
}

// hasNodeToken reports whether a usable per-node token is already stored for
// this hub and node — the case where re-joining needs no enrollment secret.
func hasNodeToken(path, hubURL, node string) bool {
	nc, err := hub.LoadConfig(path)
	if err != nil {
		return false
	}
	return nc.Token != "" && nc.Node == node &&
		strings.TrimRight(nc.HubURL, "/") == strings.TrimRight(hubURL, "/")
}

// fleetCmd lists the fleet from the configured hub, using the per-node token
// persisted by join. An unreachable hub is an error, never an empty listing.
func (a *App) fleetCmd(ctx context.Context, args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("fleet", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the fleet as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return fmt.Errorf("usage: agentic-nexus fleet [node] [--json]")
	}

	tokenPath := cfg.HubTokenPath()
	nc, err := hub.LoadConfig(tokenPath)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("this node has not joined a hub: run `agentic-nexus join <hub-url>` first (no credential at %s)", tokenPath)
	case err != nil:
		return fmt.Errorf("read %s: %w", tokenPath, err)
	case nc.Token == "" || nc.HubURL == "":
		return fmt.Errorf("%s holds no usable hub credential: re-run `agentic-nexus join <hub-url>`", tokenPath)
	}

	// Precedence still applies: an explicitly configured hub URL wins, but say so
	// when it disagrees with the hub this node actually enrolled with.
	target := nc.HubURL
	if cfgURL := strings.TrimRight(strings.TrimSpace(cfg.Hub.URL), "/"); cfgURL != "" && cfgURL != strings.TrimRight(nc.HubURL, "/") {
		a.logf("using configured hub %s (this node joined %s — the stored token may not be valid there)", cfgURL, nc.HubURL)
		target = cfgURL
	}

	if len(positional) == 1 {
		var fn hub.FleetNode
		if err := hubGet(ctx, target, nc.Token, "/fleet/nodes/"+positional[0], &fn); err != nil {
			if errors.Is(err, errHubNotFound) {
				return fmt.Errorf("hub %s has no node %q for this tenant", target, positional[0])
			}
			return err
		}
		if asJSON {
			return writeJSONTo(a.Stdout, fn)
		}
		fmt.Fprintf(a.Stdout, "fleet at %s (as node %q", target, nc.Node)
		if nc.Tenant != "" {
			fmt.Fprintf(a.Stdout, ", tenant %s", nc.Tenant)
		}
		fmt.Fprintln(a.Stdout, ")")
		a.printFleetNode(fn)
		return nil
	}

	var out hub.FleetResponse
	if err := hubGet(ctx, target, nc.Token, "/fleet", &out); err != nil {
		return err
	}
	if asJSON {
		return writeJSONTo(a.Stdout, out)
	}
	fmt.Fprintf(a.Stdout, "fleet at %s (as node %q", target, nc.Node)
	if nc.Tenant != "" {
		fmt.Fprintf(a.Stdout, ", tenant %s", nc.Tenant)
	}
	fmt.Fprintf(a.Stdout, ") — generated %s, liveness window %ds\n", out.GeneratedAt, out.LivenessWindowS)
	if len(out.Nodes) == 0 {
		// Distinguishable by construction: this line is only ever reached after a
		// successful read, and an unreachable hub returns an error above.
		fmt.Fprintln(a.Stdout, "no nodes enrolled (the hub answered; the fleet is empty)")
		return nil
	}
	for _, fn := range out.Nodes {
		a.printFleetNode(fn)
	}
	return nil
}

// maxPrintedRuns caps the per-node run history in the human listing.
const maxPrintedRuns = 5

func (a *App) printFleetNode(fn hub.FleetNode) {
	state := "STALE"
	if fn.Live {
		state = "live"
	}
	fmt.Fprintf(a.Stdout, "\nnode %s  %s  (last seen %s)\n", fn.Name, state, fn.LastSeen)
	if len(fn.Agents) == 0 {
		fmt.Fprintln(a.Stdout, "  agents (0): none")
	} else {
		parts := make([]string, 0, len(fn.Agents))
		for _, ag := range fn.Agents {
			parts = append(parts, fmt.Sprintf("%s [%s]", ag.Name, ag.Kind))
		}
		fmt.Fprintf(a.Stdout, "  agents (%d): %s\n", len(parts), strings.Join(parts, ", "))
	}
	if len(fn.RecentRuns) == 0 {
		fmt.Fprintln(a.Stdout, "  recent runs (0): none reported")
		return
	}
	fmt.Fprintf(a.Stdout, "  recent runs (%d):\n", len(fn.RecentRuns))
	for i, r := range fn.RecentRuns {
		if i == maxPrintedRuns {
			fmt.Fprintf(a.Stdout, "    ... %d more\n", len(fn.RecentRuns)-maxPrintedRuns)
			break
		}
		what := r.Agent
		if r.Workflow != "" {
			what = r.Workflow + " (" + r.Agent + ")"
		}
		fmt.Fprintf(a.Stdout, "    %-10s %-24s started %s\n", r.Status, what, r.Started)
	}
}

// errHubNotFound marks a 404 from the hub — an absent or cross-tenant node.
var errHubNotFound = errors.New("hub: not found")

// hubGet reads a hub endpoint with the per-node token. Every error names the hub
// and the endpoint but NEVER the credential, and an unreachable hub is always an
// error — the caller must not be able to mistake it for an empty answer.
func hubGet(ctx context.Context, base, token, path string, out any) error {
	url := strings.TrimRight(base, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hubClient().Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach hub %s: %v", base, redactURLErr(err, token))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("hub %s: %s: unexpected response: %w", base, path, err)
		}
		return nil
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("hub %s rejected this node's credential (status %d): re-run `agentic-nexus join %s`",
			base, resp.StatusCode, base)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s: %s: %s", errHubNotFound, base, path, hubMessage(raw))
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("cannot reach hub %s: it answered %d (%s)", base, resp.StatusCode, hubMessage(raw))
	default:
		return fmt.Errorf("hub %s: %s: status %d: %s", base, path, resp.StatusCode, hubMessage(raw))
	}
}

// redactURLErr keeps a credential out of transport error text; the token is not
// part of the URL today, but an error string is exactly the wrong place to find
// out otherwise.
func redactURLErr(err error, token string) string {
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	return msg
}

func hubMessage(raw []byte) string {
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err == nil && body.Error != "" {
		return body.Error
	}
	return strings.TrimSpace(string(raw))
}

func writeJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
