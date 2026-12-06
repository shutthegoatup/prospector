package crm

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// ClaimFor is how long a claim on a company lasts after the last thing its holder did there.
const ClaimFor = 15 * time.Minute

// ClaimCompany gives holder the company for an offering, or renews their claim on it.
// Someone else's live claim stands unless takeOver, and is handed back with taken false.
func (s *CRMStore) ClaimCompany(ctx context.Context, org, company, offering int64, holder, actor string, takeOver bool, now time.Time) (claim store.OutreachClaim, taken bool, err error) {
	stands := "outreach_claims.expires_at <= @now or outreach_claims.holder = excluded.holder"
	if takeOver {
		stands = "true"
	}
	// Lapsed claims go as new ones come, so no one's name is kept past its use.
	if err := s.InOrg(ctx, org).Where("expires_at <= ?", now).Delete(&store.OutreachClaim{}).Error; err != nil {
		return claim, false, err
	}
	args := map[string]any{"org": org, "company": company, "offering": offering, "holder": holder, "actor": actor, "now": now, "until": now.Add(ClaimFor)}
	// The claim that stood may go before it is read back; then asking again takes it.
	for range 3 {
		claim = store.OutreachClaim{}
		res := s.DB.WithContext(ctx).Raw(`insert into outreach_claims (org_id, company_id, offering_id, holder, actor, claimed_at, expires_at)
			select @org, @company, @offering, @holder, @actor, @now, @until
			where exists (select 1 from companies where id = @company and org_id = @org)
			on conflict (org_id, company_id, offering_id) do update set holder = excluded.holder, actor = excluded.actor, expires_at = excluded.expires_at,
				claimed_at = case when outreach_claims.holder = excluded.holder and outreach_claims.expires_at > @now then outreach_claims.claimed_at else excluded.claimed_at end
			where `+stands+`
			returning *`, args).Scan(&claim)
		if res.Error != nil || res.RowsAffected == 1 {
			return claim, res.Error == nil, res.Error
		}
		err = s.InOrg(ctx, org).Where("company_id = ? and offering_id = ? and expires_at > ?", company, offering, now).First(&claim).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return claim, false, err
		}
		var n int64
		if err := s.InOrg(ctx, org).Model(&store.Company{}).Where("id = ?", company).Count(&n).Error; err != nil || n == 0 {
			return claim, false, store.Missing(err, "no company %d in this organisation", company)
		}
	}
	return claim, false, store.Conflict{Text: say.New("that company changed hands as you asked: try again")}
}

// LetGoOfClaim ends one of holder's own claims.
func (s *CRMStore) LetGoOfClaim(ctx context.Context, org, id int64, holder string) error {
	res := s.InOrg(ctx, org).Where("id = ? and holder = ?", id, holder).Delete(&store.OutreachClaim{})
	if res.Error == nil && res.RowsAffected == 0 {
		return store.NoSuch("no claim %d of yours", id)
	}
	return res.Error
}

// ClaimDone ends holder's claim on a company for an offering, if they have one: they
// marked what they did there, so it's free for the next person.
func (s *CRMStore) ClaimDone(ctx context.Context, org, company, offering int64, holder string) error {
	return s.InOrg(ctx, org).Where("company_id = ? and offering_id = ? and holder = ?", company, offering, holder).Delete(&store.OutreachClaim{}).Error
}

// LiveClaims are the organisation's claims that haven't lapsed.
func (s *CRMStore) LiveClaims(ctx context.Context, org int64, now time.Time) ([]store.OutreachClaim, error) {
	var out []store.OutreachClaim
	return out, s.InOrg(ctx, org).Where("expires_at > ?", now).Order("id").Find(&out).Error
}
