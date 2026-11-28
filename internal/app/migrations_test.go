package app

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/shutthegoatup/prospector/internal/store"
)

// Built by the server itself at start-up, best-effort, or by hand in a migration: not
// something the models' tags can describe, such as an index on part of a table.
var outsideTheModels = map[string]bool{
	"idx_companies_org_name_folded": true, "idx_companies_search": true, "idx_contacts_person_search": true,
	"idx_contacts_search": true, "idx_agent_runs_one_going": true, "idx_events_agents": true,
	"goose_db_version": true, "goose_db_version_pkey": true,
}

// emptyStore is a database with nothing in it at all, not even the schema.
func emptyStore(t *testing.T) *Store {
	t.Helper()
	return storeOn(t, testDB.Bare(t))
}

// tablesOf is every column and index, one line each, for comparing two databases.
func tablesOf(t *testing.T, s *Store) map[string]bool {
	t.Helper()
	var lines []string
	if err := s.DB.Raw(`select 'column ' || table_name || '.' || column_name || ' ' || data_type || ' null=' || is_nullable || ' default=' || coalesce(column_default, '')
		from information_schema.columns where table_schema = current_schema()
		union all select 'index ' || indexname || ' ' || indexdef from pg_indexes where schemaname = current_schema()`).Scan(&lines).Error; err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, l := range lines {
		name := strings.Fields(l)[1]
		if outsideTheModels[name] || strings.HasPrefix(name, "goose_db_version.") {
			continue
		}
		out[l] = true
	}
	return out
}

// TestTheMigrationsBuildWhatTheModelsSay keeps the models and the migrations in step: a
// field added to a model with no migration adding its column, or the other way round,
// fails here. Its column and index are named in the failure, ready to write one.
func TestTheMigrationsBuildWhatTheModelsSay(t *testing.T) {
	t.Parallel()
	migrated := tempStore(t)
	described := emptyStore(t)
	if err := described.DB.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	have, want := tablesOf(t, migrated), tablesOf(t, described)
	for l := range want {
		if !have[l] {
			t.Errorf("the models have it but no migration makes it: %s", l)
		}
	}
	for l := range have {
		if !want[l] {
			t.Errorf("a migration makes it but no model has it: %s", l)
		}
	}
	// The release before goose ran AutoMigrate at start-up, so going back to it must still start.
	if err := migrated.DB.AutoMigrate(models...); err != nil {
		t.Fatalf("the release before goose wouldn't start on a migrated database: %v", err)
	}
}

// TestADatabaseFromBeforeGooseIsOnlyRecorded: AutoMigrate made production's tables, so
// the baseline finds them there and changes nothing, rows included.
func TestADatabaseFromBeforeGooseIsOnlyRecorded(t *testing.T) {
	t.Parallel()
	s := emptyStore(t)
	if err := s.DB.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	before := tablesOf(t, s)
	o := mustOrg(t, s, "alpha")
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	// The baseline is recorded as run; the migrations after it run as on any database.
	var baselines int64
	if err := s.DB.Raw("select count(*) from goose_db_version where version_id = 1").Scan(&baselines).Error; err != nil || baselines != 1 {
		t.Fatalf("the baseline recorded %d times: %v", baselines, err)
	}
	if got := must(s.OrgBySlug("alpha")); got.ID != o.ID {
		t.Fatalf("the organisation was lost: %+v", got)
	}
	after := tablesOf(t, s)
	for l := range before {
		if !after[l] {
			t.Errorf("the baseline changed what was there: %s", l)
		}
	}
}

// TestWhatEarlierMovesLeftBehindIsDropped: production still had the table and columns
// #58 and #82 moved out of, which AutoMigrate never dropped.
func TestWhatEarlierMovesLeftBehindIsDropped(t *testing.T) {
	t.Parallel()
	s := emptyStore(t)
	if err := s.DB.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"create table agent_configs (org_id integer primary key, base_url text not null default '')",
		"alter table companies add column configurator_url text, add column platform text, add column built_by text",
	} {
		if err := s.DB.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	o := mustOrg(t, s, "alpha")
	c := store.Company{OrgID: o.ID, Name: "Larkmoor"}
	if err := s.DB.Create(&c).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	have := tablesOf(t, s)
	for l := range have {
		if strings.Contains(l, "agent_configs.") || strings.Contains(l, "companies.configurator_url ") ||
			strings.Contains(l, "companies.platform ") || strings.Contains(l, "companies.built_by ") {
			t.Errorf("still there: %s", l)
		}
	}
	var name string
	if err := s.DB.Raw("select name from companies where id = ?", c.ID).Scan(&name).Error; err != nil || name != "Larkmoor" {
		t.Fatalf("the company was lost: %q %v", name, err)
	}
}

// TestGoingBackAReleaseStillStarts: a release that knows fewer migrations than the
// database has run, as after a deploy is rolled back, starts on it.
func TestGoingBackAReleaseStillStarts(t *testing.T) {
	t.Parallel()
	s := emptyStore(t)
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	later := fstest.MapFS{"99999_later.sql": {Data: []byte("-- +goose Up\ncreate table later_thing (id bigint primary key);\n")}}
	if err := s.migrateWith(later, "."); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatalf("an earlier release refused a database a later one migrated: %v", err)
	}
	var versions []int64
	if err := s.DB.Raw("select version_id from goose_db_version where version_id > 0 order by version_id").Scan(&versions).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(versions, 99999) {
		t.Fatalf("versions recorded: %v", versions)
	}
}

// TestAnEndpointsSecretsAreCarriedIntoItsKeySet: its secret, and the one it replaced
// while that still signs, become its keys; one that has stopped signing doesn't.
func TestAnEndpointsSecretsAreCarriedIntoItsKeySet(t *testing.T) {
	t.Parallel()
	s := emptyStore(t)
	if err := s.DB.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	o := mustOrg(t, s, "alpha")
	soon, gone := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	// As the release before the key set wrote them: the model no longer does.
	for _, e := range []struct {
		url, secret, previous string
		until                 time.Time
	}{{"https://a.example/", "sealed-a", "sealed-was-a", soon}, {"https://b.example/", "sealed-b", "sealed-was-b", gone}} {
		if err := s.DB.Exec(`insert into webhook_endpoints (org_id, key_id, url, secret, previous_secret, previous_until, created_at) values (?, 1, ?, ?, ?, ?, now())`,
			o.ID, e.url, e.secret, e.previous, e.until).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	var secrets []string
	s.DB.Model(&store.EndpointKey{}).Where("org_id = ?", o.ID).Order("secret").Pluck("secret", &secrets)
	if strings.Join(secrets, " ") != "sealed-a sealed-b sealed-was-a" {
		t.Fatalf("carried: %v", secrets)
	}
}
