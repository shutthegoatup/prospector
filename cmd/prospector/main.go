// Command prospector is a self-hosted, account-based prospecting workbench: the web
// app, its REST API and MCP server for agents, and this CLI.
//
//	prospector serve [addr]                  the app (127.0.0.1:8766, or :$PORT when set)
//	prospector user add <email> <name>       password from stdin
//	prospector user password <email>         password from stdin
//	prospector org add <slug> <name> [--owner=<email>]
//	prospector member add <org> <email> [owner|member]
//	prospector key add <org> <name> <scope>…   prints the key once
//	prospector mail test <address>           send a test through SMTP_ADDR
//	prospector sso off <org>                 stop requiring single sign-on, when its provider has broken
//	prospector agent set <org> <name> <endpoint> <model> [<tools-url> [<tool>…]]   key from $PROSPECTOR_AGENT_API_KEY, kind from $PROSPECTOR_AGENT_KIND, SearXNG from $PROSPECTOR_AGENT_SEARCH_URL, $PROSPECTOR_AGENT_THINKING=off|on
//	prospector agent show <org>              each agent's endpoint, model and tools, never its key
//	prospector secret-key [version]          print a new entry for PROSPECTOR_SECRET_KEYS
//	prospector version
//
// Per organisation, chosen with --org=<slug> or $PROSPECTOR_ORG:
//
//	prospector import [--dir=.] [--own-domain=example.com]   load markdown drafts (see README)
//	prospector export <file>                 write the contacts snapshot
//	prospector restore <file>                replace the organisation's contacts with a snapshot
//	prospector import-legacy <file.sqlite>   the same, from a legacy tracker database (read-only)
//	prospector export-org <file>             write everything the organisation holds, without secrets
//	prospector export-person <name> <file>   write everything held on one person, on their request
//	prospector erase <name>                  delete a person for good, on their request
//	prospector mark <name> <step> [date]
//	prospector set <name> <field> <value>
//	prospector list [step]
//
// Against a running server, with an API key holding the import scope in $PROSPECTOR_KEY:
//
//	prospector push https://host/o/<org> [--dir=.] [--own-domain=…]
//	prospector pull https://host/o/<org> <file>
//
// SMTP_ADDR, SMTP_USERNAME, SMTP_PASSWORD and MAIL_FROM name the mail server that
// password resets and invitations leave through; without them there are neither.
//
// DATABASE_URL is the Postgres database, as a postgres:// URL. There is no default.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	_ "time/tzdata"

	"github.com/spf13/cobra"

	"github.com/shutthegoatup/prospector/internal/app"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

// version is set at release time by -ldflags "-X main.version=…".
var version = "dev"

func main() {
	// Only serve traps signals, itself: a command waiting on stdin for a password ends at the first Ctrl-C.
	if err := root().ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "prospector:", err)
		os.Exit(1)
	}
}

func root() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "prospector",
		Short:         "A self-hosted, account-based prospecting workbench",
		Long:          "Prospector serves the web app, its REST API and MCP server for agents, and is their CLI.\nSee the README for details.",
		Version:       version,
		SilenceErrors: true,
		// Usage follows a mistyped flag or argument, which cobra finds before this runs, not a failure.
		PersistentPreRun: func(cmd *cobra.Command, _ []string) { cmd.SilenceUsage = true },
	}
	cmd.AddCommand(
		&cobra.Command{Use: "version", Short: "Print the version", Args: cobra.NoArgs,
			Run: func(*cobra.Command, []string) { fmt.Println(version) }},
		secretKeyCommand(), pushCommand(), pullCommand(),
		serveCommand(), userCommand(), orgCommand(), memberCommand(), keyCommand(), mailCommand(), ssoCommand(), agentCommand(), seatsCommand(),
	)
	for _, onOrg := range []*cobra.Command{importCommand(), exportCommand(), restoreCommand(), importLegacyCommand(),
		exportOrgCommand(), exportPersonCommand(), eraseCommand(), markCommand(), setCommand(), listCommand()} {
		onOrg.Flags().String("org", os.Getenv("PROSPECTOR_ORG"), "the organisation's slug, or $PROSPECTOR_ORG")
		cmd.AddCommand(onOrg)
	}
	return cmd
}

// group is a command that only holds others, such as `user` for `user add`.
func group(use, short string, subs ...*cobra.Command) *cobra.Command {
	// Runnable, so cobra checks its arguments: without RunE a mistyped `user pasword` would print help and succeed.
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return fmt.Errorf("%s needs a subcommand (try %[1]s --help)", cmd.CommandPath())
	}}
	cmd.AddCommand(subs...)
	return cmd
}

// withStore opens the database for a command before it runs.
func withStore(run func(ctx context.Context, s *app.Store, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		dsn := os.Getenv("DATABASE_URL")
		s, err := app.Open(cmd.Context(), dsn)
		if err != nil {
			return fmt.Errorf("open %s: %w", redact(dsn), err)
		}
		s.DNS = net.DefaultResolver
		return run(cmd.Context(), s, args)
	}
}

// withOrg opens the database and finds the organisation --org names.
func withOrg(run func(ctx context.Context, s *app.Store, org *store.Org, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		slug, _ := cmd.Flags().GetString("org")
		if slug == "" {
			return fmt.Errorf("%s needs an organisation: --org=<slug> or PROSPECTOR_ORG", cmd.Name())
		}
		return withStore(func(ctx context.Context, s *app.Store, args []string) error {
			org, err := s.OrgBySlug(ctx, slug)
			if err != nil {
				return fmt.Errorf("no organisation %q: create it with `prospector org add %s <name>`", slug, slug)
			}
			return run(ctx, s, org, args)
		})(cmd, args)
	}
}

func arg(args []string, i int, fallback string) string {
	if len(args) > i {
		return args[i]
	}
	return fallback
}

func remote(ctx context.Context, method, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if key := os.Getenv("PROSPECTOR_KEY"); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(res.Body)
		res.Body.Close()
		said := strings.TrimSpace(string(msg))
		var p request.Problem
		if json.Unmarshal(msg, &p) == nil && p.Detail != "" {
			said = p.Detail
		}
		return nil, fmt.Errorf("%s: %s %s", url, res.Status, said)
	}
	return res, nil
}

func readPassword() string {
	fmt.Fprint(os.Stderr, "password: ")
	pass, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimRight(pass, "\r\n")
}

// redact hides a database URL's password before it is printed.
func redact(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
			return u.String()
		}
	}
	return dsn
}
