// Package app is Prospector: its server, its CLI and the wiring between the products.
package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/ratelimit"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// version is set at release time by -ldflags "-X github.com/shutthegoatup/prospector/internal/app.version=…".
var version = "dev"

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

func remote(method, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, url, body)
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

// The CLI's commands, by what each needs: nothing, the store, or one organisation in it.
type (
	plainCommand func(opts map[string]string, rest []string) error
	storeCommand func(s *Store, opts map[string]string, rest []string) error
	orgCommand   func(s *Store, org *store.Org, opts map[string]string, rest []string) error
)

var plainCommands = map[string]plainCommand{
	"version": func(map[string]string, []string) error { fmt.Println(version); return nil },
	"help":    help, "-h": help, "--help": help,
	"push":       push,
	"pull":       pull,
	"secret-key": secretKey,
}

var storeCommands = map[string]storeCommand{
	"serve":  serveCommand,
	"sso":    func(s *Store, _ map[string]string, rest []string) error { return ssoCommand(s, rest) },
	"agent":  func(s *Store, _ map[string]string, rest []string) error { return agentCommand(s, rest) },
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

func run(args []string) error {
	opts, args := flags(args)
	cmd := arg(args, 0, "help")
	rest := args[min(1, len(args)):]
	if f, ok := plainCommands[cmd]; ok {
		return f(opts, rest)
	}
	inStore, onOrg := storeCommands[cmd], orgCommands[cmd]
	if inStore == nil && onOrg == nil {
		return fmt.Errorf("unknown command %q (try prospector help)", cmd)
	}
	dsn := defaultDSN()
	s, err := Open(dsn)
	if err != nil {
		return fmt.Errorf("open %s: %w", redact(dsn), err)
	}
	s.DNS = net.DefaultResolver
	if inStore != nil {
		return inStore(s, opts, rest)
	}
	if opts["org"] == "" {
		return fmt.Errorf("%s needs an organisation: --org=<slug> or PROSPECTOR_ORG", cmd)
	}
	org, err := s.OrgBySlug(opts["org"])
	if err != nil {
		return fmt.Errorf("no organisation %q: create it with `prospector org add %s <name>`", opts["org"], opts["org"])
	}
	return onOrg(s, org, opts, rest)
}

func help(map[string]string, []string) error {
	fmt.Println("usage: prospector serve | user | org | member | key | sso | secret-key | import | export | restore | import-legacy | mark | set | list | push | pull | version\nSee the README for details.")
	return nil
}

func push(opts map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector push https://host/o/<org> [--dir=.] [--own-domain=…]")
	}
	p, err := privacy.ReadRepo(opts["dir"], opts["own-domain"])
	if err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	res, err := remote("POST", strings.TrimRight(rest[0], "/")+"/api/v1/import", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, err = io.Copy(os.Stdout, res.Body)
	return err
}

func pull(_ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector pull https://host/o/<org> <file>")
	}
	res, err := remote("GET", strings.TrimRight(rest[0], "/")+"/api/v1/snapshot", nil)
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
func secretKey(_ map[string]string, rest []string) error {
	version := arg(rest, 0, "1")
	if v, err := strconv.Atoi(version); err != nil || v < 0 || strconv.Itoa(v) != version {
		return fmt.Errorf("usage: prospector secret-key [version], a whole number one more than the key it replaces")
	}
	fmt.Println(version + ":" + newSecretKey())
	return nil
}

func serveCommand(s *Store, _ map[string]string, rest []string) error {
	if err := webBuilt(assetFS); err != nil {
		return err
	}
	addr := "127.0.0.1:8766"
	if port := os.Getenv("PORT"); port != "" {
		addr = ":" + port
	}
	base, err := publicURL(os.Getenv("PROSPECTOR_URL"))
	if err != nil {
		return err
	}
	social, err := identity.SocialFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	contact, err := securityContactFrom(os.Getenv("PROSPECTOR_SECURITY_CONTACT"))
	if err != nil {
		return err
	}
	via, err := mailer.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	// Only the server uses the keys, so a mistyped one doesn't stop the other
	// commands: `sso off` and `user password` are how a locked-out host is put right.
	if s.Keyring, err = parseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	s.ResealAtStart()
	// Not a reason to stay down: the page is served without its form meanwhile.
	if err := s.EnsureFrontOrg(base); err != nil {
		fmt.Fprintf(os.Stderr, "the front page has no contact form: %v\n", err)
	} else if why := s.FrontFormOff(base); why != "" {
		fmt.Fprintf(os.Stderr, "the front page has no contact form: %s\n", why)
	}
	if os.Getenv("PROSPECTOR_FRONT_ORG") != "" {
		fmt.Fprintf(os.Stderr, "PROSPECTOR_FRONT_ORG is no longer read: the front page's form sends to the %q organisation\n", identity.FrontOrgSlug)
	}
	return serve(&App{s: s, rates: ratelimit.Guard{On: true}, base: base, frontOrg: identity.FrontOrgSlug, securityContact: contact, social: social, mail: via}, arg(rest, 0, addr))
}

func mailCommand(_ *Store, _ map[string]string, rest []string) error {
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
	err = mailer.Send(context.Background(), *via, mailer.Message{To: rest[1], Subject: "Prospector can send mail",
		Body: "This is the test from `prospector mail test`.\n\nIt was sent through " + via.Host + " as " + via.From + ".\n"})
	if err != nil {
		return err
	}
	fmt.Println("sent to", rest[1], "through", via.Host)
	return nil
}

func userCommand(s *Store, _ map[string]string, rest []string) error {
	switch arg(rest, 0, "") {
	case "add":
		if len(rest) < 3 {
			return fmt.Errorf("usage: prospector user add <email> <name>")
		}
		u, err := s.CreateUser(rest[1], strings.Join(rest[2:], " "), readPassword())
		if err != nil {
			return err
		}
		fmt.Println("added", u.Email)
		return nil
	case "password":
		if len(rest) < 2 {
			return fmt.Errorf("usage: prospector user password <email>")
		}
		return s.SetPassword(rest[1], readPassword())
	}
	return fmt.Errorf("usage: prospector user add|password …")
}

func orgAdd(s *Store, opts map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 3 {
		return fmt.Errorf("usage: prospector org add <slug> <name> [--owner=<email>]")
	}
	name := strings.Join(rest[2:], " ")
	if opts["owner"] == "" {
		o, err := s.CreateOrg(rest[1], name)
		if err != nil {
			return err
		}
		fmt.Println("added /o/" + o.Slug)
		fmt.Fprintf(os.Stderr, "nobody can open it yet: prospector member add %s <email> owner\n", o.Slug)
		return nil
	}
	u, err := s.UserByEmail(opts["owner"])
	if err != nil {
		return fmt.Errorf("no user %q", opts["owner"])
	}
	o, err := s.CreateOrgWithOwner(rest[1], name, u)
	if err != nil {
		return err
	}
	fmt.Printf("added /o/%s, owned by %s\n", o.Slug, u.Email)
	return nil
}

func memberAdd(s *Store, _ map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 3 {
		return fmt.Errorf("usage: prospector member add <org> <email> [owner|member]")
	}
	o, err := s.OrgBySlug(rest[1])
	if err != nil {
		return fmt.Errorf("no organisation %q", rest[1])
	}
	u, err := s.UserByEmail(rest[2])
	if err != nil {
		return fmt.Errorf("no user %q", rest[2])
	}
	return s.AddMember(o.ID, u.ID, arg(rest, 3, "owner"), u.Name, "cli")
}

func keyAdd(s *Store, _ map[string]string, rest []string) error {
	if arg(rest, 0, "") != "add" || len(rest) < 4 {
		return fmt.Errorf("usage: prospector key add <org> <name> <scope>…")
	}
	// So a key made here is stored the way the server stores one.
	var err error
	if s.Keyring, err = parseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	o, err := s.OrgBySlug(rest[1])
	if err != nil {
		return fmt.Errorf("no organisation %q", rest[1])
	}
	secret, _, err := s.CreateKey(o.ID, rest[2], rest[3:], "cli")
	if err != nil {
		return err
	}
	fmt.Println(secret)
	return nil
}

func importRepo(s *Store, org *store.Org, opts map[string]string, _ []string) error {
	p, err := privacy.ReadRepo(opts["dir"], opts["own-domain"])
	if err != nil {
		return err
	}
	total, err := s.Import(org.ID, p, "cli")
	if err != nil {
		return err
	}
	fmt.Printf("%d contacts in %s\n", total, org.Slug)
	return nil
}

func exportSnapshot(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector export <file>")
	}
	text, err := s.SnapshotText(org.ID)
	if err != nil {
		return err
	}
	if err := os.WriteFile(rest[0], []byte(text), 0o600); err != nil {
		return err
	}
	fmt.Println("wrote", rest[0])
	return nil
}

func restoreSnapshot(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector restore <file>")
	}
	text, err := os.ReadFile(rest[0])
	if err != nil {
		return err
	}
	n, err := s.Restore(org.ID, string(text))
	if err != nil {
		return err
	}
	fmt.Printf("restored %d contacts into %s from %s\n", n, org.Slug, rest[0])
	return nil
}

func importLegacy(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector import-legacy <file.sqlite>")
	}
	n, err := s.ImportLegacy(org.ID, rest[0])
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

func exportOrg(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector export-org <file>")
	}
	out, err := s.ExportOrg(org.ID, "cli")
	if err != nil {
		return err
	}
	return writeJSONFile(rest[0], out)
}

// wholeName is the person named, when name is all of their name: a command that can't be
// taken back doesn't act on whoever a part of one finds first.
func wholeName(s *Store, org int64, name, cmd string) (*store.Contact, error) {
	c, err := s.FindOne(org, name)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(name), store.DisplayName(*c)) {
		return nil, fmt.Errorf("%s needs the full name, to be sure it's them: %q", cmd, store.DisplayName(*c))
	}
	return c, nil
}

func exportPerson(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector export-person <name> <file>")
	}
	c, err := wholeName(s, org.ID, rest[0], "export-person")
	if err != nil {
		return err
	}
	out, err := s.ExportPerson(org.ID, c.ID, "cli")
	if err != nil {
		return err
	}
	return writeJSONFile(rest[1], out)
}

func erasePerson(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 1 {
		return fmt.Errorf("usage: prospector erase <name>")
	}
	c, err := wholeName(s, org.ID, rest[0], "erase")
	if err != nil {
		return err
	}
	if err := s.ErasePerson(org.ID, c.ID, "cli"); err != nil {
		return err
	}
	fmt.Printf("erased %s @ %s; take them out of your lead files too\n", store.Deref(c.Person), store.Deref(c.Maker))
	return nil
}

func markPerson(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 2 {
		return fmt.Errorf("usage: prospector mark <name> <step> [date]")
	}
	c, err := s.FindOne(org.ID, rest[0])
	if err != nil {
		return err
	}
	date := arg(rest, 2, store.Today())
	if err := s.Mark(org.ID, c.ID, rest[1], date, "cli"); err != nil {
		return err
	}
	fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), crm.Marks[rest[1]], date)
	return nil
}

func setField(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	if len(rest) < 3 {
		return fmt.Errorf("usage: prospector set <name> <field> <value>")
	}
	c, err := s.FindOne(org.ID, rest[0])
	if err != nil {
		return err
	}
	if err := s.Update(org.ID, c.ID, rest[1], rest[2], "cli"); err != nil {
		return err
	}
	fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), rest[1], rest[2])
	return nil
}

func listDue(s *Store, org *store.Org, _ map[string]string, rest []string) error {
	rows, err := s.Due(org.ID, arg(rest, 0, "linkedin"), time.Now(), org.Settings)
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

// Main runs the command line, exiting non-zero on an error.
func Main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "prospector:", err)
		os.Exit(1)
	}
}

// agentCommand sets up an organisation's agents from the shell. A key comes from the
// environment, so it never sits in shell history or a process listing.
func agentCommand(s *Store, rest []string) error {
	usage := say.Errorf("usage: prospector agent set <org> <name> <endpoint> <model> [<tools-url> [<tool>…]], or prospector agent show <org>")
	if len(rest) < 2 {
		return usage
	}
	o, err := s.OrgBySlug(rest[1])
	if err != nil {
		return say.Errorf("no organisation %q", rest[1])
	}
	switch rest[0] {
	case "set":
		if len(rest) < 5 {
			return usage
		}
		if s.Keyring, err = parseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
			return err
		}
		in := agents.AgentSettingsIn{Name: rest[2], Kind: os.Getenv("PROSPECTOR_AGENT_KIND"), BaseURL: rest[3], Model: rest[4],
			APIKey: os.Getenv("PROSPECTOR_AGENT_API_KEY"), Tools: []string{}}
		if len(rest) > 5 {
			in.ToolsURL, in.Tools = rest[5], rest[6:]
		}
		// The name says which: an agent already called that is changed, else one is made.
		if name, err := agents.CleanName(in.Name); err == nil {
			if c, err := s.AgentNamed(o.ID, name); err == nil {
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
		c, err := (&App{s: s}).runner().SaveAgent(context.Background(), o.ID, in, "cli")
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
	agents, err := s.Agents(o.ID)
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
func ssoCommand(s *Store, rest []string) error {
	if arg(rest, 0, "") != "off" || len(rest) < 2 {
		return say.Errorf("usage: prospector sso off <org>")
	}
	o, err := s.OrgBySlug(rest[1])
	if err != nil {
		return say.Errorf("no organisation %q", rest[1])
	}
	sso, err := s.SSO(o.ID)
	if err != nil {
		return err
	}
	if !sso.Required {
		fmt.Fprintln(os.Stderr, o.Slug, "doesn't require single sign-on")
		return nil
	}
	sso.Required = false
	if err := s.SaveSSO(&sso.SSOConnection, "cli"); err != nil {
		return err
	}
	fmt.Println(o.Slug, "no longer requires single sign-on; passwords work again")
	return nil
}
