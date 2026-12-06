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

	"github.com/shutthegoatup/prospector/internal/app"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

// version is set at release time by -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "prospector:", err)
		os.Exit(1)
	}
}

func defaultDSN() string { return os.Getenv("DATABASE_URL") }

func arg(args []string, i int, fallback string) string {
	if len(args) > i {
		return args[i]
	}
	return fallback
}

// flags takes --name=value options out of args.
func flags(args []string) (map[string]string, []string) {
	opts := map[string]string{"org": os.Getenv("PROSPECTOR_ORG"), "dir": "."}
	var rest []string
	for _, a := range args {
		if name, value, ok := strings.Cut(strings.TrimPrefix(a, "--"), "="); ok && strings.HasPrefix(a, "--") {
			opts[name] = value
		} else {
			rest = append(rest, a)
		}
	}
	return opts, rest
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

// The commands, by what each needs: nothing, the store, or one organisation in it.
type (
	plainCommand func(ctx context.Context, opts map[string]string, rest []string) error
	storeCommand func(ctx context.Context, s *app.Store, opts map[string]string, rest []string) error
	orgCommand   func(ctx context.Context, s *app.Store, org *store.Org, opts map[string]string, rest []string) error
)

var plainCommands = map[string]plainCommand{
	"version": func(context.Context, map[string]string, []string) error { fmt.Println(version); return nil },
	"help":    help, "-h": help, "--help": help,
	"push":       push,
	"pull":       pull,
	"secret-key": secretKey,
}

var storeCommands = map[string]storeCommand{
	"serve": serveCommand,
	"sso": func(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
		return ssoCommand(ctx, s, rest)
	},
	"agent": func(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
		return agentCommand(ctx, s, rest)
	},
	"mail":   mailCommand,
	"user":   userCommand,
	"org":    orgAdd,
	"member": memberAdd,
	"key":    keyAdd,
}

var orgCommands = map[string]orgCommand{
	"import":        importRepo,
	"export":        exportSnapshot,
	"restore":       restoreSnapshot,
	"import-legacy": importLegacy,
	"export-org":    exportOrg,
	"export-person": exportPerson,
	"erase":         erasePerson,
	"mark":          markPerson,
	"set":           setField,
	"list":          listDue,
}

func run(ctx context.Context, args []string) error {
	opts, args := flags(args)
	cmd := arg(args, 0, "help")
	rest := args[min(1, len(args)):]
	if f, ok := plainCommands[cmd]; ok {
		return f(ctx, opts, rest)
	}
	inStore, onOrg := storeCommands[cmd], orgCommands[cmd]
	if inStore == nil && onOrg == nil {
		return fmt.Errorf("unknown command %q (try prospector help)", cmd)
	}
	dsn := defaultDSN()
	s, err := app.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open %s: %w", redact(dsn), err)
	}
	s.DNS = net.DefaultResolver
	if inStore != nil {
		return inStore(ctx, s, opts, rest)
	}
	if opts["org"] == "" {
		return fmt.Errorf("%s needs an organisation: --org=<slug> or PROSPECTOR_ORG", cmd)
	}
	org, err := s.OrgBySlug(ctx, opts["org"])
	if err != nil {
		return fmt.Errorf("no organisation %q: create it with `prospector org add %s <name>`", opts["org"], opts["org"])
	}
	return onOrg(ctx, s, org, opts, rest)
}

func help(context.Context, map[string]string, []string) error {
	fmt.Println("usage: prospector serve | user | org | member | key | sso | secret-key | import | export | restore | import-legacy | mark | set | list | push | pull | version\nSee the README for details.")
	return nil
}
