package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/app"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

func push(ctx context.Context, opts map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector push https://host/o/<org> [--dir=.] [--own-domain=…]")
	}
	p, err := privacy.ReadRepo(opts["dir"], opts["own-domain"])
	if err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	res, err := remote(ctx, "POST", strings.TrimRight(rest[0], "/")+"/api/v1/import", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, err = io.Copy(os.Stdout, res.Body)
	return err
}

func pull(ctx context.Context, _ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector pull https://host/o/<org> <file>")
	}
	res, err := remote(ctx, "GET", strings.TrimRight(rest[0], "/")+"/api/v1/snapshot", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(rest[1], text, 0o600)
}

// secretKey prints an entry of PROSPECTOR_SECRET_KEYS, version and all.
func secretKey(_ context.Context, _ map[string]string, rest []string) error {
	version := arg(rest, 0, "1")
	if v, err := strconv.Atoi(version); err != nil || v < 0 || strconv.Itoa(v) != version {
		return fmt.Errorf("usage: prospector secret-key [version], a whole number one more than the key it replaces")
	}
	fmt.Println(version + ":" + app.NewSecretKey())
	return nil
}

func serveCommand(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
	addr := "127.0.0.1:8766"
	if port := os.Getenv("PORT"); port != "" {
		addr = ":" + port
	}
	stopTracing, err := tracing.Start(ctx, version)
	if err != nil {
		return fmt.Errorf("tracing, as the OTEL_ variables ask: %w", err)
	}
	// Serve returns once the server has stopped; what traces are still queued go then.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := stopTracing(ctx); err != nil {
			log.Printf("tracing: %v", err)
		}
	}()
	return app.Serve(ctx, s, arg(rest, 0, addr), os.Getenv)
}

func mailCommand(ctx context.Context, _ *app.Store, _ map[string]string, rest []string) error {
	if arg(rest, 0, "") != "test" || len(rest) < 2 {
		return fmt.Errorf("usage: prospector mail test <address>")
	}
	via, err := mailer.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if via == nil {
		return fmt.Errorf("set SMTP_ADDR and MAIL_FROM first")
	}
	err = mailer.Send(ctx, *via, mailer.Message{To: rest[1], Subject: "Prospector can send mail",
		Body: "This is the test from `prospector mail test`.\n\nIt was sent through " + via.Host + " as " + via.From + ".\n"})
	if err != nil {
		return err
	}
	fmt.Println("sent to", rest[1], "through", via.Host)
	return nil
}

func userCommand(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
	switch arg(rest, 0, "") {
	case "add":
		if len(rest) < 3 {
			return fmt.Errorf("usage: prospector user add <email> <name>")
		}
		u, err := s.CreateUser(ctx, rest[1], strings.Join(rest[2:], " "), readPassword())
		if err != nil {
			return err
		}
		fmt.Println("added", u.Email)
		return nil
	case "password":
		if len(rest) < 2 {
			return fmt.Errorf("usage: prospector user password <email>")
		}
		return s.SetPassword(ctx, rest[1], readPassword())
	}
	return fmt.Errorf("usage: prospector user add|password …")
}

func orgAdd(ctx context.Context, s *app.Store, opts map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 3 {
		return fmt.Errorf("usage: prospector org add <slug> <name> [--owner=<email>]")
	}
	name := strings.Join(rest[2:], " ")
	if opts["owner"] == "" {
		o, err := s.CreateOrg(ctx, rest[1], name)
		if err != nil {
			return err
		}
		fmt.Println("added /o/" + o.Slug)
		fmt.Fprintf(os.Stderr, "nobody can open it yet: prospector member add %s <email> owner\n", o.Slug)
		return nil
	}
	u, err := s.UserByEmail(ctx, opts["owner"])
	if err != nil {
		return fmt.Errorf("no user %q", opts["owner"])
	}
	o, err := s.CreateOrgWithOwner(ctx, rest[1], name, u)
	if err != nil {
		return err
	}
	fmt.Printf("added /o/%s, owned by %s\n", o.Slug, u.Email)
	return nil
}

func memberAdd(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 3 {
		return fmt.Errorf("usage: prospector member add <org> <email> [owner|member]")
	}
	o, err := s.OrgBySlug(ctx, rest[1])
	if err != nil {
		return fmt.Errorf("no organisation %q", rest[1])
	}
	u, err := s.UserByEmail(ctx, rest[2])
	if err != nil {
		return fmt.Errorf("no user %q", rest[2])
	}
	return s.AddMember(ctx, o.ID, u.ID, arg(rest, 3, "owner"), u.Name, "cli")
}

func keyAdd(ctx context.Context, s *app.Store, _ map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 4 {
		return fmt.Errorf("usage: prospector key add <org> <name> <scope>…")
	}
	// So a key made here is stored the way the server stores one.
	var err error
	if s.Keyring, err = app.ParseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	o, err := s.OrgBySlug(ctx, rest[1])
	if err != nil {
		return fmt.Errorf("no organisation %q", rest[1])
	}
	secret, _, err := s.CreateKey(ctx, o.ID, rest[2], rest[3:], "cli")
	if err != nil {
		return err
	}
	fmt.Println(secret)
	return nil
}

func importRepo(ctx context.Context, s *app.Store, org *store.Org, opts map[string]string, _ []string) error {
	p, err := privacy.ReadRepo(opts["dir"], opts["own-domain"])
	if err != nil {
		return err
	}
	total, err := s.Import(ctx, org.ID, p, "cli")
	if err != nil {
		return err
	}
	fmt.Printf("%d contacts in %s\n", total, org.Slug)
	return nil
}

func exportSnapshot(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector export <file>")
	}
	text, err := s.SnapshotText(ctx, org.ID)
	if err != nil {
		return err
	}
	if err := os.WriteFile(rest[0], []byte(text), 0o600); err != nil {
		return err
	}
	fmt.Println("wrote", rest[0])
	return nil
}

func restoreSnapshot(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector restore <file>")
	}
	text, err := os.ReadFile(rest[0])
	if err != nil {
		return err
	}
	n, err := s.Restore(ctx, org.ID, string(text))
	if err != nil {
		return err
	}
	fmt.Printf("restored %d contacts into %s from %s\n", n, org.Slug, rest[0])
	return nil
}

func importLegacy(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector import-legacy <file.sqlite>")
	}
	n, err := s.ImportLegacy(ctx, org.ID, rest[0])
	if err != nil {
		return err
	}
	fmt.Printf("copied %d contacts from %s into %s\n", n, rest[0], org.Slug)
	return nil
}

// writeJSONFile writes v to file, indented, readable only by its owner.
func writeJSONFile(file string, v any) error {
	text, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, text, 0o600); err != nil {
		return err
	}
	fmt.Println("wrote", file)
	return nil
}

func exportOrg(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector export-org <file>")
	}
	out, err := s.ExportOrg(ctx, org.ID, "cli")
	if err != nil {
		return err
	}
	return writeJSONFile(rest[0], out)
}

// wholeName is the person named, when name is all of their name: a command that can't be
// taken back doesn't act on whoever a part of one finds first.
func wholeName(ctx context.Context, s *app.Store, org int64, name, cmd string) (*store.Contact, error) {
	c, err := s.FindOne(ctx, org, name)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(name), store.DisplayName(*c)) {
		return nil, fmt.Errorf("%s needs the full name, to be sure it's them: %q", cmd, store.DisplayName(*c))
	}
	return c, nil
}

func exportPerson(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector export-person <name> <file>")
	}
	c, err := wholeName(ctx, s, org.ID, rest[0], "export-person")
	if err != nil {
		return err
	}
	out, err := s.ExportPerson(ctx, org.ID, c.ID, "cli")
	if err != nil {
		return err
	}
	return writeJSONFile(rest[1], out)
}

func erasePerson(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector erase <name>")
	}
	c, err := wholeName(ctx, s, org.ID, rest[0], "erase")
	if err != nil {
		return err
	}
	if err := s.ErasePerson(ctx, org.ID, c.ID, "cli"); err != nil {
		return err
	}
	fmt.Printf("erased %s @ %s; take them out of your lead files too\n", store.Deref(c.Person), store.Deref(c.Maker))
	return nil
}

func markPerson(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector mark <name> <step> [date]")
	}
	c, err := s.FindOne(ctx, org.ID, rest[0])
	if err != nil {
		return err
	}
	date := arg(rest, 2, store.Today())
	if err := s.Mark(ctx, org.ID, c.ID, rest[1], date, "cli"); err != nil {
		return err
	}
	fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), crm.Marks[rest[1]], date)
	return nil
}

func setField(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 3 {
		return fmt.Errorf("usage: prospector set <name> <field> <value>")
	}
	c, err := s.FindOne(ctx, org.ID, rest[0])
	if err != nil {
		return err
	}
	if err := s.Update(ctx, org.ID, c.ID, rest[1], rest[2], "cli"); err != nil {
		return err
	}
	fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), rest[1], rest[2])
	return nil
}

func listDue(ctx context.Context, s *app.Store, org *store.Org, _ map[string]string, rest []string) error {
	rows, err := s.Due(ctx, org.ID, arg(rest, 0, "linkedin"), time.Now(), org.Settings)
	if err != nil {
		return err
	}
	for _, r := range rows {
		maker := []rune(store.Deref(r.Maker))
		fmt.Printf("%-6s %-28s %-12s %-10s %s\n", store.Deref(r.Fit), string(maker[:min(28, len(maker))]),
			store.Deref(r.First), store.Deref(r.LinkedinAdded), store.Deref(r.Email))
	}
	return nil
}

// agentCommand sets up an organisation's agents from the shell. A key comes from the
// environment, so it never sits in shell history or a process listing.
func agentCommand(ctx context.Context, s *app.Store, rest []string) error {
	usage := say.Errorf("usage: prospector agent set <org> <name> <endpoint> <model> [<tools-url> [<tool>…]], or prospector agent show <org>")
	if len(rest) < 2 {
		return usage
	}
	o, err := s.OrgBySlug(ctx, rest[1])
	if err != nil {
		return say.Errorf("no organisation %q", rest[1])
	}
	switch rest[0] {
	case "set":
		if len(rest) < 5 {
			return usage
		}
		if s.Keyring, err = app.ParseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
			return err
		}
		in := agents.AgentSettingsIn{Name: rest[2], Kind: os.Getenv("PROSPECTOR_AGENT_KIND"), BaseURL: rest[3], Model: rest[4],
			APIKey: os.Getenv("PROSPECTOR_AGENT_API_KEY"), Tools: []string{}}
		if len(rest) > 5 {
			in.ToolsURL, in.Tools = rest[5], rest[6:]
		}
		// The name says which: an agent already called that is changed, else one is made.
		if name, err := agents.CleanName(in.Name); err == nil {
			if c, err := s.AgentNamed(ctx, o.ID, name); err == nil {
				in.ID, in.Fallback, in.FallbackMinutes, in.SearchURL, in.ThinkingOff = c.ID, c.FallbackID, c.FallbackMinutes, c.SearchURL, c.ThinkingOff
			}
		}
		if search, ok := os.LookupEnv("PROSPECTOR_AGENT_SEARCH_URL"); ok {
			in.SearchURL = search
		}
		switch thinking, ok := os.LookupEnv("PROSPECTOR_AGENT_THINKING"); {
		case !ok:
		case thinking == "off" || thinking == "on":
			in.ThinkingOff = thinking == "off"
		default:
			return say.Errorf("PROSPECTOR_AGENT_THINKING is off or on, not %q", thinking)
		}
		c, err := app.New(s, app.Config{}).Runner().SaveAgent(ctx, o.ID, in, "cli")
		if err != nil {
			return err
		}
		if c.Problem != "" {
			fmt.Fprintln(os.Stderr, "saved, but", c.Problem)
		}
	case "show":
	default:
		return usage
	}
	agents, err := s.Agents(ctx, o.ID)
	if err != nil {
		return err
	}
	for _, c := range agents {
		fmt.Printf("%s\n  endpoint: %s\n  model: %s\n  key: %v\n  tools: %s\n  models listed: %d\n", c.Name, c.BaseURL, c.Model, c.APIKey != "", c.ToolsURL, len(c.ModelList()))
		for _, t := range c.ToolList() {
			mark := " "
			if c.Allows(t.Name) {
				mark = "✓"
			}
			fmt.Printf("    %s %s\n", mark, t.Name)
		}
	}
	return nil
}

// ssoCommand is the way back in when a required provider has broken and no owner can sign in.
func ssoCommand(ctx context.Context, s *app.Store, rest []string) error {
	if arg(rest, 0, "") != "off" || len(rest) < 2 {
		return say.Errorf("usage: prospector sso off <org>")
	}
	o, err := s.OrgBySlug(ctx, rest[1])
	if err != nil {
		return say.Errorf("no organisation %q", rest[1])
	}
	sso, err := s.SSO(ctx, o.ID)
	if err != nil {
		return err
	}
	if !sso.Required {
		fmt.Fprintln(os.Stderr, o.Slug, "doesn't require single sign-on")
		return nil
	}
	sso.Required = false
	if err := s.SaveSSO(ctx, &sso.SSOConnection, "cli"); err != nil {
		return err
	}
	fmt.Println(o.Slug, "no longer requires single sign-on; passwords work again")
	return nil
}
