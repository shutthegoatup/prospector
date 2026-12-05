package identity

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/store"
)

func TestSSOTokensAreJSONBooleansOrStrings(t *testing.T) {
	t.Parallel()
	var c outsiderClaims
	if err := json.Unmarshal([]byte(`{"email_verified":"true","xms_edov":"1"}`), &c); err != nil || !bool(*c.Verified) || !bool(*c.DomainOwner) {
		t.Fatalf("flags written as strings: %+v %v", c, err)
	}
	if err := json.Unmarshal([]byte(`{"email_verified":"false","xms_edov":false}`), &c); err != nil || bool(*c.Verified) || bool(*c.DomainOwner) {
		t.Fatalf("flags that are off: %+v %v", c, err)
	}
}

func TestSocialProvidersComeFromTheEnvironment(t *testing.T) {
	t.Parallel()
	env := map[string]string{"PROSPECTOR_GOOGLE_CLIENT_ID": "g", "PROSPECTOR_GOOGLE_CLIENT_SECRET": "gs",
		"PROSPECTOR_LINKEDIN_CLIENT_ID": "l", "PROSPECTOR_LINKEDIN_CLIENT_SECRET": "ls"}
	ways, err := SocialFromEnv(func(k string) string { return env[k] })
	if err != nil || len(ways) != 2 || ways[0].Key != "google" || ways[0].Secret != "gs" || ways[1].Key != "linkedin" || !ways[1].Plain {
		t.Fatalf("providers from the environment: %+v %v", ways, err)
	}
	delete(env, "PROSPECTOR_GOOGLE_CLIENT_SECRET")
	if _, err := SocialFromEnv(func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "PROSPECTOR_GOOGLE_CLIENT_SECRET") {
		t.Fatalf("an ID without its secret: %v", err)
	}
}

func TestSignInGuessesDontHoldUpAPasswordChange(t *testing.T) {
	t.Parallel()
	var logins LoginGuard
	for range 40 {
		logins.record("bob@example.com", false)
	}
	if got := logins.wait(changeBucket(&store.User{Email: "bob@example.com"})); got != 0 {
		t.Fatalf("sign-in guesses reached the password-change count: %v", got)
	}
}

func TestLoginGuardForgetsAndCaps(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var logins LoginGuard
	logins.Now = func() time.Time { return now }
	for range 40 {
		logins.record("ada@example.com", false)
	}
	if wait := logins.wait("ada@example.com"); wait != maxLoginWait {
		t.Fatalf("the wait after 40 failures is %v", wait)
	}
	now = now.Add(forgetAfter + time.Second)
	if wait := logins.begin("ada@example.com"); wait != 0 {
		t.Fatalf("old failures still count: %v", wait)
	}
	if logins.record("ada@example.com", false); logins.wait("ada@example.com") != 0 {
		t.Fatal("one failure after a long gap was made to wait")
	}

	// A flood of other emails neither grows the map past its cap nor frees one that is waiting.
	for range freeAttempts {
		logins.record("held@example.com", false)
	}
	for i := range maxTracked + 50 {
		logins.record(strings.Repeat("x", 1<<12)+strconv.Itoa(i), false)
	}
	if len(logins.fails) > maxTracked {
		t.Fatalf("tracking %d emails", len(logins.fails))
	}
	if logins.wait("held@example.com") == 0 {
		t.Fatal("a flood of other emails cleared a wait")
	}
	for key := range logins.fails {
		if len(key) > 64 {
			t.Fatalf("a %d-byte key is held in memory", len(key))
		}
	}
}

func (g *LoginGuard) wait(email string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if f := g.fails[LoginKey(email)]; f != nil {
		return max(0, f.until.Sub(g.clock()))
	}
	return 0
}
