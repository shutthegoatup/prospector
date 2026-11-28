package app

import (
	"testing"

	"github.com/shutthegoatup/prospector/internal/webhooks"
)

// TestEndpointsWorkWithoutTheOldSecretColumns: this release never writes them, so the
// next can drop them and still be rolled back to this one.
func TestEndpointsWorkWithoutTheOldSecretColumns(t *testing.T) {
	t.Parallel()
	s := ownStore(t)
	o := mustOrg(t, s, "alpha")
	if err := s.DB.Exec("alter table webhook_endpoints drop column secret, drop column previous_secret, drop column previous_until").Error; err != nil {
		t.Fatal(err)
	}
	_, key, err := s.CreateKey(o.ID, "crm-sync", []string{"read"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	e, _ := must2(s.AddWebhook(o.ID, key.ID, hookURL, []string{"company.added"}, "Ada Lovelace"))
	must(s.RotateWebhookSecret(o.ID, e.ID, "Ada Lovelace"))
	must(s.ChangeWebhook(o.ID, e.ID, webhooks.WebhookChange{Enabled: new(false)}, "Ada Lovelace"))
	if got := must(s.Webhooks(o.ID)); len(got) != 1 || got[0].DisabledAt == nil {
		t.Fatalf("%+v", got)
	}
}
