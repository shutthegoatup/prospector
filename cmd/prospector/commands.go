package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/app"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/slicesx"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

// repoFlags adds where the markdown drafts are, for import and push.
func repoFlags(cmd *cobra.Command) (dir, ownDomain *string) {
	return cmd.Flags().String("dir", ".", "the checkout of the markdown drafts"),
		cmd.Flags().String("own-domain", "", "your own domain, whose addresses aren't prospects")
}

func pushCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "push https://host/o/<org>", Args: cobra.ExactArgs(1),
		Short: "Send the markdown drafts to a running server, with an import key in $PROSPECTOR_KEY"}
	dir, ownDomain := repoFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		p, err := privacy.ReadRepo(*dir, *ownDomain)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(p)
		res, err := remote(cmd.Context(), "POST", strings.TrimRight(args[0], "/")+"/api/v1/import", bytes.NewReader(b))
		if err != nil {
			return err
		}
		defer res.Body.Close()
		_, err = io.Copy(os.Stdout, res.Body)
		return err
	}
	return cmd
}

func pullCommand() *cobra.Command {
	return &cobra.Command{Use: "pull https://host/o/<org> <file>", Args: cobra.ExactArgs(2),
		Short: "Write a running server's contacts snapshot, with an import key in $PROSPECTOR_KEY",
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := remote(cmd.Context(), "GET", strings.TrimRight(args[0], "/")+"/api/v1/snapshot", nil)
			if err != nil {
				return err
			}
			defer res.Body.Close()
			text, err := io.ReadAll(res.Body)
			if err != nil {
				return err
			}
			return os.WriteFile(args[1], text, 0o600)
		}}
}

// secretKeyCommand prints an entry of PROSPECTOR_SECRET_KEYS, version and all.
func secretKeyCommand() *cobra.Command {
	return &cobra.Command{Use: "secret-key [version]", Args: cobra.MaximumNArgs(1),
		Short: "Print a new entry for PROSPECTOR_SECRET_KEYS",
		RunE: func(_ *cobra.Command, args []string) error {
			version := arg(args, 0, "1")
			if v, err := strconv.Atoi(version); err != nil || v < 0 || strconv.Itoa(v) != version {
				return fmt.Errorf("the version is a whole number one more than the key it replaces, not %q", version)
			}
			fmt.Println(version + ":" + app.NewSecretKey())
			return nil
		}}
}

func serveCommand() *cobra.Command {
	return &cobra.Command{Use: "serve [addr]", Args: cobra.MaximumNArgs(1),
		Short: "Serve the app, on 127.0.0.1:8766, or :$PORT when it is set", RunE: withStore(serve)}
}

func serve(ctx context.Context, s *app.Store, args []string) error {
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
	return app.Serve(ctx, s, arg(args, 0, addr), os.Getenv)
}

func mailCommand() *cobra.Command {
	return group("mail", "Check the mail server", &cobra.Command{Use: "test <address>", Args: cobra.ExactArgs(1),
		Short: "Send a test through SMTP_ADDR",
		RunE: func(cmd *cobra.Command, args []string) error {
			via, err := mailer.FromEnv(os.Getenv)
			if err != nil {
				return err
			}
			if via == nil {
				return fmt.Errorf("set SMTP_ADDR and MAIL_FROM first")
			}
			err = mailer.Send(cmd.Context(), *via, mailer.Message{To: args[0], Subject: "Prospector can send mail",
				Body: "This is the test from `prospector mail test`.\n\nIt was sent through " + via.Host + " as " + via.From + ".\n"})
			if err != nil {
				return err
			}
			fmt.Println("sent to", args[0], "through", via.Host)
			return nil
		}})
}

func userCommand() *cobra.Command {
	return group("user", "Add the people who sign in, and set their passwords",
		&cobra.Command{Use: "add <email> <name>", Args: cobra.MinimumNArgs(2), Short: "Add a user, with their password from stdin",
			RunE: withStore(func(ctx context.Context, s *app.Store, args []string) error {
				u, err := s.CreateUser(ctx, args[0], strings.Join(args[1:], " "), readPassword())
				if err != nil {
					return err
				}
				fmt.Println("added", u.Email)
				return nil
			})},
		&cobra.Command{Use: "password <email>", Args: cobra.ExactArgs(1), Short: "Set a user's password from stdin, signing them out everywhere",
			RunE: withStore(func(ctx context.Context, s *app.Store, args []string) error {
				return s.SetPassword(ctx, args[0], readPassword())
			})})
}

func orgCommand() *cobra.Command {
	add := &cobra.Command{Use: "add <slug> <name>", Args: cobra.MinimumNArgs(2), Short: "Add an organisation"}
	owner := add.Flags().String("owner", "", "the email of the user who owns it")
	add.RunE = withStore(func(ctx context.Context, s *app.Store, args []string) error {
		return orgAdd(ctx, s, args[0], strings.Join(args[1:], " "), *owner)
	})
	return group("org", "Add organisations", add)
}

func orgAdd(ctx context.Context, s *app.Store, slug, name, owner string) error {
	if owner == "" {
		o, err := s.CreateOrg(ctx, slug, name)
		if err != nil {
			return err
		}
		fmt.Println("added /o/" + o.Slug)
		fmt.Fprintf(os.Stderr, "nobody can open it yet: prospector member add %s <email> owner\n", o.Slug)
		return nil
	}
	u, err := s.UserByEmail(ctx, owner)
	if err != nil {
		return fmt.Errorf("no user %q", owner)
	}
	o, err := s.CreateOrgWithOwner(ctx, slug, name, u)
	if err != nil {
		return err
	}
	fmt.Printf("added /o/%s, owned by %s\n", o.Slug, u.Email)
	return nil
}

func memberCommand() *cobra.Command {
	return group("member", "Add members to organisations",
		&cobra.Command{Use: "add <org> <email> [owner|member]", Args: cobra.RangeArgs(2, 3),
			Short: "Add a user to an organisation, as an owner unless it says member",
			RunE: withStore(func(ctx context.Context, s *app.Store, args []string) error {
				o, err := s.OrgBySlug(ctx, args[0])
				if err != nil {
					return fmt.Errorf("no organisation %q", args[0])
				}
				u, err := s.UserByEmail(ctx, args[1])
				if err != nil {
					return fmt.Errorf("no user %q", args[1])
				}
				// Held to the free seats as the server holds its owners.
				charging, err := seats.ConfigFrom(os.Getenv)
				if err != nil {
					return err
				}
				s.Charged = charging != nil
				return s.AddMember(ctx, o.ID, u.ID, arg(args, 2, "owner"), u.Name, "cli")
			})})
}

func keyCommand() *cobra.Command {
	return group("key", "Add API keys",
		&cobra.Command{Use: "add <org> <name> <scope>…", Args: cobra.MinimumNArgs(3),
			Short: "Add an API key to an organisation, printing it once", RunE: withStore(keyAdd)})
}

func keyAdd(ctx context.Context, s *app.Store, args []string) error {
	// So a key made here is stored the way the server stores one.
	var err error
	if s.Keyring, err = app.ParseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	o, err := s.OrgBySlug(ctx, args[0])
	if err != nil {
		return fmt.Errorf("no organisation %q", args[0])
	}
	secret, _, err := s.CreateKey(ctx, o.ID, args[1], args[2:], "cli")
	if err != nil {
		return err
	}
	fmt.Println(secret)
	return nil
}

func importCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "import", Args: cobra.NoArgs, Short: "Load the markdown drafts (see the README)"}
	dir, ownDomain := repoFlags(cmd)
	cmd.RunE = withOrg(func(ctx context.Context, s *app.Store, org *store.Org, _ []string) error {
		p, err := privacy.ReadRepo(*dir, *ownDomain)
		if err != nil {
			return err
		}
		total, err := s.Import(ctx, org.ID, p, "cli")
		if err != nil {
			return err
		}
		fmt.Printf("%d contacts in %s\n", total, org.Slug)
		return nil
	})
	return cmd
}

func exportCommand() *cobra.Command {
	return &cobra.Command{Use: "export <file>", Args: cobra.ExactArgs(1), Short: "Write the contacts snapshot",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			text, err := s.SnapshotText(ctx, org.ID)
			if err != nil {
				return err
			}
			if err := os.WriteFile(args[0], []byte(text), 0o600); err != nil {
				return err
			}
			fmt.Println("wrote", args[0])
			return nil
		})}
}

func restoreCommand() *cobra.Command {
	return &cobra.Command{Use: "restore <file>", Args: cobra.ExactArgs(1), Short: "Replace the organisation's contacts with a snapshot",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			text, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			n, err := s.Restore(ctx, org.ID, string(text))
			if err != nil {
				return err
			}
			fmt.Printf("restored %d contacts into %s from %s\n", n, org.Slug, args[0])
			return nil
		})}
}

func importLegacyCommand() *cobra.Command {
	return &cobra.Command{Use: "import-legacy <file.sqlite>", Args: cobra.ExactArgs(1),
		Short: "Replace the organisation's contacts with a legacy tracker database's, read-only",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			n, err := s.ImportLegacy(ctx, org.ID, args[0])
			if err != nil {
				return err
			}
			fmt.Printf("copied %d contacts from %s into %s\n", n, args[0], org.Slug)
			return nil
		})}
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

func exportOrgCommand() *cobra.Command {
	return &cobra.Command{Use: "export-org <file>", Args: cobra.ExactArgs(1), Short: "Write everything the organisation holds, without secrets",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			out, err := s.ExportOrg(ctx, org.ID, "cli")
			if err != nil {
				return err
			}
			return writeJSONFile(args[0], out)
		})}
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

func exportPersonCommand() *cobra.Command {
	return &cobra.Command{Use: "export-person <name> <file>", Args: cobra.ExactArgs(2), Short: "Write everything held on one person, on their request",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			c, err := wholeName(ctx, s, org.ID, args[0], "export-person")
			if err != nil {
				return err
			}
			out, err := s.ExportPerson(ctx, org.ID, c.ID, "cli")
			if err != nil {
				return err
			}
			return writeJSONFile(args[1], out)
		})}
}

func eraseCommand() *cobra.Command {
	return &cobra.Command{Use: "erase <name>", Args: cobra.ExactArgs(1), Short: "Delete a person for good, on their request",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			c, err := wholeName(ctx, s, org.ID, args[0], "erase")
			if err != nil {
				return err
			}
			if err := s.ErasePerson(ctx, org.ID, c.ID, "cli"); err != nil {
				return err
			}
			fmt.Printf("erased %s @ %s; take them out of your lead files too\n", store.Deref(c.Person), store.Deref(c.Maker))
			return nil
		})}
}

func markCommand() *cobra.Command {
	return &cobra.Command{Use: "mark <name> <step> [date]", Args: cobra.RangeArgs(2, 3), Short: "Mark a step done for a person, today unless a date is given",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			c, err := s.FindOne(ctx, org.ID, args[0])
			if err != nil {
				return err
			}
			date := arg(args, 2, store.Today())
			if err := s.Mark(ctx, org.ID, c.ID, args[1], date, "cli"); err != nil {
				return err
			}
			fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), crm.Marks[args[1]], date)
			return nil
		})}
}

func setCommand() *cobra.Command {
	return &cobra.Command{Use: "set <name> <field> <value>", Args: cobra.ExactArgs(3), Short: "Set one of a person's fields",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			c, err := s.FindOne(ctx, org.ID, args[0])
			if err != nil {
				return err
			}
			if err := s.Update(ctx, org.ID, c.ID, args[1], args[2], "cli"); err != nil {
				return err
			}
			fmt.Printf("%s @ %s: %s = %s\n", store.Deref(c.First), store.Deref(c.Maker), args[1], args[2])
			return nil
		})}
}

func listCommand() *cobra.Command {
	return &cobra.Command{Use: "list [step]", Args: cobra.MaximumNArgs(1), Short: "List who is due a step, the LinkedIn one unless another is named",
		RunE: withOrg(func(ctx context.Context, s *app.Store, org *store.Org, args []string) error {
			rows, err := s.Due(ctx, org.ID, arg(args, 0, "linkedin"), time.Now(), org.Settings)
			if err != nil {
				return err
			}
			for _, r := range rows {
				maker := []rune(store.Deref(r.Maker))
				fmt.Printf("%-6s %-28s %-12s %-10s %s\n", store.Deref(r.Fit), string(maker[:min(28, len(maker))]),
					store.Deref(r.First), store.Deref(r.LinkedinAdded), store.Deref(r.Email))
			}
			return nil
		})}
}

// agentCommand sets up an organisation's agents from the shell. A key comes from the
// environment, so it never sits in shell history or a process listing.
func agentCommand() *cobra.Command {
	return group("agent", "Set up an organisation's agents",
		&cobra.Command{Use: "set <org> <name> <endpoint> <model> [<tools-url> [<tool>…]]", Args: cobra.MinimumNArgs(4),
			Short: "Add an agent, or change the one with that name",
			Long: "Add an agent, or change the one with that name. Its key comes from $PROSPECTOR_AGENT_API_KEY, its kind from\n" +
				"$PROSPECTOR_AGENT_KIND, SearXNG from $PROSPECTOR_AGENT_SEARCH_URL, and $PROSPECTOR_AGENT_THINKING is off or on.",
			RunE: withStore(agentSet)},
		&cobra.Command{Use: "show <org>", Args: cobra.ExactArgs(1), Short: "Print each agent's endpoint, model and tools, never its key",
			RunE: withStore(func(ctx context.Context, s *app.Store, args []string) error { return agentShow(ctx, s, args[0]) })})
}

func agentSet(ctx context.Context, s *app.Store, args []string) error {
	o, err := s.OrgBySlug(ctx, args[0])
	if err != nil {
		return say.Errorf("no organisation %q", args[0])
	}
	if s.Keyring, err = app.ParseKeys(os.Getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	in := agents.AgentSettingsIn{Name: args[1], Kind: os.Getenv("PROSPECTOR_AGENT_KIND"), BaseURL: args[2], Model: args[3],
		APIKey: os.Getenv("PROSPECTOR_AGENT_API_KEY"), Tools: []string{}}
	if len(args) > 4 {
		in.ToolsURL, in.Tools = args[4], args[5:]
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
	return agentShow(ctx, s, o.Slug)
}

func agentShow(ctx context.Context, s *app.Store, slug string) error {
	o, err := s.OrgBySlug(ctx, slug)
	if err != nil {
		return say.Errorf("no organisation %q", slug)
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
func ssoCommand() *cobra.Command {
	return group("sso", "Single sign-on",
		&cobra.Command{Use: "off <org>", Args: cobra.ExactArgs(1), Short: "Stop requiring single sign-on, when its provider has broken",
			RunE: withStore(ssoOff)})
}

func ssoOff(ctx context.Context, s *app.Store, args []string) error {
	o, err := s.OrgBySlug(ctx, args[0])
	if err != nil {
		return say.Errorf("no organisation %q", args[0])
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

func seatsCommand() *cobra.Command {
	waive := &cobra.Command{Use: "waive <org> <until YYYY-MM-DD> <reason>…", Args: cobra.MinimumNArgs(3),
		Short: "Keep an organisation clear of its terms for paying until a day, as while a renewal is agreed"}
	lifts := waive.Flags().String("lifts", "all", "what the waiver lifts: all, or some of writes, entitlement, change and billing, such as entitlement,billing to lift only the lock")
	by := waive.Flags().String("by", "cli", "who granted it")
	waive.RunE = withStore(func(ctx context.Context, s *app.Store, args []string) error {
		o, err := s.OrgBySlug(ctx, args[0])
		if err != nil {
			return fmt.Errorf("no organisation %q", args[0])
		}
		until, err := time.ParseInLocation(time.DateOnly, args[1], time.Local)
		if err != nil {
			return fmt.Errorf("until should be a day such as 2027-02-01, not %q", args[1])
		}
		blocks := seats.Locked
		if *lifts != "all" {
			blocks = slicesx.Map(strings.Split(*lifts, ","), func(name string) mayi.Block { return mayi.Block(name) })
		}
		if slices.ContainsFunc(blocks, func(b mayi.Block) bool { return !slices.Contains(seats.Locked, b) }) {
			return fmt.Errorf("--lifts is all, or some of writes, entitlement, change and billing, not %q", *lifts)
		}
		w, err := s.WaiveSeatTerms(ctx, o.ID, blocks, until, *by, strings.Join(args[2:], " "))
		if err == nil {
			fmt.Println("waiver", w.ID, "lifts", *lifts, "until", args[1])
		}
		return err
	})
	return group("seats", "An organisation's terms for paying for its seats",
		&cobra.Command{Use: "terms <org> <days to read-only> <days to locked> | terms <org> default", Args: cobra.RangeArgs(2, 3),
			Short: "Set how long past an unpaid invoice an organisation can only be read, and can't be opened (0 is never)",
			RunE:  withStore(seatTerms)},
		waive,
		&cobra.Command{Use: "unwaive <org> <waiver>", Args: cobra.ExactArgs(2), Short: "End a waiver before its day",
			RunE: withStore(func(ctx context.Context, s *app.Store, args []string) error {
				o, err := s.OrgBySlug(ctx, args[0])
				if err != nil {
					return fmt.Errorf("no organisation %q", args[0])
				}
				id, err := strconv.ParseInt(args[1], 10, 64)
				if err != nil {
					return fmt.Errorf("%q isn't a waiver's number", args[1])
				}
				return s.EndSeatWaiver(ctx, o.ID, id, "cli")
			})},
		&cobra.Command{Use: "paid <org> <invoice> <reference>…", Args: cobra.MinimumNArgs(3),
			Short: "Record an invoice as paid outside Stripe, by cash, cheque or transfer, and tell Stripe",
			RunE:  withStore(seatsPaid)},
	)
}

func seatTerms(ctx context.Context, s *app.Store, args []string) error {
	o, err := s.OrgBySlug(ctx, args[0])
	if err != nil {
		return fmt.Errorf("no organisation %q", args[0])
	}
	if len(args) == 2 {
		if args[1] != "default" {
			return fmt.Errorf("give the days to read-only and to locked, or default")
		}
		return s.SetSeatTerms(ctx, o.ID, nil, nil, "cli")
	}
	var days [2]int
	for i, a := range args[1:] {
		if days[i], err = strconv.Atoi(a); err != nil {
			return fmt.Errorf("%q isn't a number of days", a)
		}
	}
	return s.SetSeatTerms(ctx, o.ID, &days[0], &days[1], "cli")
}

func seatsPaid(ctx context.Context, s *app.Store, args []string) error {
	o, err := s.OrgBySlug(ctx, args[0])
	if err != nil {
		return fmt.Errorf("no organisation %q", args[0])
	}
	charging, err := seats.ConfigFrom(os.Getenv)
	if err != nil {
		return err
	}
	if charging == nil {
		return fmt.Errorf("recording a payment needs the STRIPE_ variables the server charges with")
	}
	s.Charged = true
	b := seats.New(*charging, &s.SeatStore, "")
	return b.PaidOutOfBand(ctx, o.ID, args[1], strings.Join(args[2:], " "), "cli")
}
