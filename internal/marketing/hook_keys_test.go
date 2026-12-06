package marketing_test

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
		_, ok := s.BounceHookOrg(t.Context(), "alpha", secret)
		return ok
	}
	first := must(s.NewBounceHook(t.Context(), o.ID, "Ada Lovelace"))
	second := must(s.NewBounceHook(t.Context(), o.ID, "Ada Lovelace"))
	if !signs(first) || !signs(second) || signs("a guess") {
		t.Fatalf("while they overlap: first %v, second %v", signs(first), signs(second))
	}
	var keys []store.HookKey
	s.DB.Where("org_id = ?", o.ID).Order("id").Find(&keys)
	if len(keys) != 2 || keys[0].ExpiresAt == nil || keys[1].ExpiresAt != nil || keys[0].Kid == keys[1].Kid {
		t.Fatalf("the key set: %+v", keys)
	}
	if d := time.Until(*keys[0].ExpiresAt); d < store.KeyOverlap-time.Minute || d > store.KeyOverlap {
		t.Fatalf("the old one lives on for %v", d)
	}
	s.DB.Model(&keys[0]).Update("expires_at", time.Now().Add(-time.Second))
	if signs(first) || !signs(second) {
		t.Fatalf("once the overlap is over: first %v, second %v", signs(first), signs(second))
	}
	if !s.HasBounceHook(t.Context(), o.ID) {
		t.Fatal("the hook is gone while a secret signs in")
	}
	// Stopping it stops every secret.
	if err := s.DropBounceHook(t.Context(), o.ID, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if signs(second) || s.HasBounceHook(t.Context(), o.ID) {
		t.Fatal("a stopped hook still signs in")
	}
}
