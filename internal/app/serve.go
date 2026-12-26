package app

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

// Serve runs the server at addr over s, set up as the environment getenv reads says,
// until it is asked to stop.
func Serve(ctx context.Context, s *Store, addr string, getenv func(string) string) error {
	if err := webBuilt(assetFS); err != nil {
		return err
	}
	base, err := publicURL(getenv("PROSPECTOR_URL"))
	if err != nil {
		return err
	}
	social, err := identity.SocialFromEnv(getenv)
	if err != nil {
		return err
	}
	contact, err := securityContactFrom(getenv("PROSPECTOR_SECURITY_CONTACT"))
	if err != nil {
		return err
	}
	via, err := mailer.FromEnv(getenv)
	if err != nil {
		return err
	}
	// Only the server uses the keys, so a mistyped one doesn't stop the other
	// commands: `sso off` and `user password` are how a locked-out host is put right.
	if s.Keyring, err = ParseKeys(getenv("PROSPECTOR_SECRET_KEYS")); err != nil {
		return err
	}
	s.ResealAtStart(ctx)
	// Not a reason to stay down: the page is served without its form meanwhile.
	if err := s.EnsureFrontOrg(ctx, base); err != nil {
		fmt.Fprintf(os.Stderr, "the front page has no contact form: %v\n", err)
	} else if why := s.FrontFormOff(ctx, base); why != "" {
		fmt.Fprintf(os.Stderr, "the front page has no contact form: %s\n", why)
	}
	if getenv("PROSPECTOR_FRONT_ORG") != "" {
		fmt.Fprintf(os.Stderr, "PROSPECTOR_FRONT_ORG is no longer read: the front page's form sends to the %q organisation\n", identity.FrontOrgSlug)
	}
	charging, err := seats.ConfigFrom(getenv)
	if err != nil {
		return err
	}
	operators, err := ParseOperators(getenv("PROSPECTOR_OPERATORS"))
	if err != nil {
		return err
	}
	if charging != nil && secureAddress(base) == nil {
		return errors.New("charging for seats needs PROSPECTOR_URL, at https, for Stripe to send owners back to")
	}
	return serve(ctx, New(s, Config{RateLimit: true, Base: base, FrontOrg: identity.FrontOrgSlug, SecurityContact: contact, Social: social, Mail: via, Tracer: tracing.Provider(), Jobs: s.jobs,
		Seats: charging, Operators: operators}), addr)
}

// Runner is what runs agents and saves their settings.
func (a *App) Runner() *agents.Runner { return a.runs }
