package app

import (
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/store"
)

// TestANewHookSecretOverlapsTheOld: a new secret signs in at once, the one it replaces
// for a day more, then only the new one.
func TestANewHookSecretOverlapsTheOld(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	signs := func(secret string) bool {
		t.Helper()
		_, ok := s.BounceHookOrg("alpha", secret)
		return ok
	}
	first := must(s.NewBounceHook(o.ID, "Ada Lovelace"))
	second := must(s.NewBounceHook(o.ID, "Ada Lovelace"))
	if !signs(first) || !signs(second) || signs("a guess") {
		t.Fatalf("while they overlap: first %v, second %v", signs(first), signs(second))
	}
	var keys []store.HookKey
	s.DB.Where("org_id = ?", o.ID).Order("id").Find(&keys)
	if len(keys) != 2 || keys[0].ExpiresAt == nil || keys[1].ExpiresAt != nil || keys[0].Kid == keys[1].Kid {
		t.Fatalf("the key set: %+v", keys)
	}
	if d := time.Until(*keys[0].ExpiresAt); d < store.HookKeyOverlap-time.Minute || d > store.HookKeyOverlap {
		t.Fatalf("the old one lives on for %v", d)
	}
	s.DB.Model(&keys[0]).Update("expires_at", time.Now().Add(-time.Second))
	if signs(first) || !signs(second) {
		t.Fatalf("once the overlap is over: first %v, second %v", signs(first), signs(second))
	}
	if !s.HasBounceHook(o.ID) {
		t.Fatal("the hook is gone while a secret signs in")
	}
	// Stopping it stops every secret.
	if err := s.DropBounceHook(o.ID, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if signs(second) || s.HasBounceHook(o.ID) {
		t.Fatal("a stopped hook still signs in")
	}
}

// TestAHookFromBeforeTheKeySetJoinsIt: a database the release before left has its
// Postmark secret only in bounce_hooks; migrating carries it into the key set, where it
// signs in, and empties the old table and the endpoints' old columns.
func TestAHookFromBeforeTheKeySetJoinsIt(t *testing.T) {
	t.Parallel()
	s := emptyStore(t)
	if err := s.DB.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	o := mustOrg(t, s, "alpha")
	old := store.RandomToken(32)
	if err := s.DB.Create(&store.BounceHook{OrgID: o.ID, SecretHash: store.HashToken(old), CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&store.WebhookEndpoint{OrgID: o.ID, KeyID: 1, URL: "https://a.example/", Secret: "sealed-a", PreviousSecret: "sealed-b", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.BounceHookOrg("alpha", old); !ok || !s.HasBounceHook(o.ID) {
		t.Fatal("a hook from before doesn't sign in")
	}
	var left int64
	s.DB.Model(&store.BounceHook{}).Count(&left)
	var e store.WebhookEndpoint
	s.DB.Where("org_id = ?", o.ID).First(&e)
	if left != 0 || e.Secret != "" || e.PreviousSecret != "" {
		t.Fatalf("left behind: %d bounce_hooks, endpoint %+v", left, e)
	}
	// Its first new secret overlaps it, like any other key.
	fresh := must(s.NewBounceHook(o.ID, "Ada Lovelace"))
	_, oldOK := s.BounceHookOrg("alpha", old)
	_, freshOK := s.BounceHookOrg("alpha", fresh)
	if !oldOK || !freshOK {
		t.Fatalf("after a new secret: old %v, new %v", oldOK, freshOK)
	}
}
