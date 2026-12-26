package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// SSOStore is the single sign-on area's queries: an organisation's own identity provider and its domains.
type SSOStore struct {
	*store.Core
	// Seats has someone joining past an organisation's free seats wait for it to pay.
	Seats SeatGate
}

func (s *SSOStore) SSO(ctx context.Context, org int64) (*store.SSO, error) {
	c := &store.SSO{}
	if err := s.DB.WithContext(ctx).Where("org_id = ?", org).Limit(1).Find(&c.SSOConnection).Error; err != nil {
		return nil, err
	}
	c.OrgID = org
	return c, s.InOrg(ctx, org).Order("domain").Find(&c.Domains).Error
}

// SaveSSO keeps the connection; an empty issuer turns the organisation's sign-in off.
func (s *SSOStore) SaveSSO(ctx context.Context, c *store.SSOConnection, actor string) error {
	// Sealed here, whoever is saving, so nothing a key could seal is written in clear.
	if c.ClientSecret != "" && !store.Sealed(c.ClientSecret) && s.Keyring != nil {
		stored, err := s.Keyring.Seal(c.ClientSecret)
		if err != nil {
			return err
		}
		c.ClientSecret = stored
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("org_id = ?", c.OrgID).Delete(&store.SSOConnection{}).Error; err != nil {
			return err
		}
		what := "off"
		if c.Issuer != "" {
			// Select, so that a false isn't left to the column's default.
			if err := tx.Select("*").Create(c).Error; err != nil {
				return err
			}
			what = fmt.Sprintf("%s, required: %t, joining: %t", c.Issuer, c.Required, c.AutoJoin)
		}
		return s.Log(tx, c.OrgID, 0, nil, actor, store.ActSSO, &what)
	})
}

// RequiresSSO is one read, as most organisations require nothing.
func (s *SSOStore) RequiresSSO(ctx context.Context, org int64) (bool, error) {
	var c store.SSOConnection
	err := s.InOrg(ctx, org).Limit(1).Find(&c).Error
	return c.Required, err
}

func (s *SSOStore) AddSSODomain(ctx context.Context, org int64, domain, actor string) (*store.SSODomain, error) {
	var n int64
	if err := s.InOrg(ctx, org).Model(&store.SSODomain{}).Count(&n).Error; err != nil {
		return nil, err
	}
	if n >= maxSSODomains {
		return nil, say.Errorf("an organisation can have %d domains", maxSSODomains)
	}
	d := &store.SSODomain{OrgID: org, Domain: domain, Token: store.RandomToken(20)}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(d).Error; err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActSSOAddDomain, &domain)
	})
	if store.BreaksRule(err) {
		err = store.Conflict{Text: say.Errorf("%s is already listed", domain)}
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

func (s *SSOStore) SSODomain(ctx context.Context, org int64, domain string) (*store.SSODomain, error) {
	var d store.SSODomain
	if err := s.InOrg(ctx, org).Where("domain = ?", domain).First(&d).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, say.New("that domain isn't listed")
	}
	return &d, nil
}

func (s *SSOStore) VerifySSODomain(ctx context.Context, org, id int64, at time.Time, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var d store.SSODomain
		res := tx.Model(&d).Clauses(clause.Returning{}).Where("org_id = ? and id = ?", org, id).Update("verified_at", &at)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		return s.Log(tx, org, 0, nil, actor, store.ActSSOVerify, &d.Domain)
	})
}

func (s *SSOStore) RemoveSSODomain(ctx context.Context, org int64, domain, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("org_id = ? and domain = ?", org, domain).Delete(&store.SSODomain{})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		return s.Log(tx, org, 0, nil, actor, store.ActSSORemove, &domain)
	})
}

// SSOOrgsFor is the organisations whose own sign-in speaks for an email domain.
func (s *SSOStore) SSOOrgsFor(ctx context.Context, domain string) ([]store.Org, error) {
	var out []store.Org
	if domain == "" {
		return nil, nil
	}
	err := s.DB.WithContext(ctx).Table("orgs").Select("orgs.*").
		Joins("join sso_domains on sso_domains.org_id = orgs.id and sso_domains.verified_at is not null").
		Joins("join sso_connections on sso_connections.org_id = orgs.id and sso_connections.issuer <> ''").
		Where("sso_domains.domain = ?", domain).Order("orgs.name").Scan(&out).Error
	return out, err
}

// SocialUser is the account a social sign-in belongs to. It never makes one.
func (s *SSOStore) SocialUser(ctx context.Context, who *Outsider) (*store.User, error) {
	var u *store.User
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		if u, err = resolve(tx, who, who.Email, who.Vouched, nil); err != nil {
			return err
		}
		return Claim(tx, u)
	})
	return u, err
}

// SSOUser is the member an organisation's own sign-in has let in, made a member on
// the way if the organisation lets people join. Nobody becomes an owner like this.
func (s *SSOStore) SSOUser(ctx context.Context, org *store.Org, c *store.SSO, who *Outsider, email string) (*store.User, error) {
	var u *store.User
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		var create func() (*store.User, error)
		if c.AutoJoin {
			create = func() (*store.User, error) {
				name := who.Name
				if name == "" {
					name, _, _ = strings.Cut(email, "@")
				}
				made := &store.User{Email: email, Name: name, PasswordHash: store.UnusableHash()}
				return made, tx.Create(made).Error
			}
		}
		if u, err = resolve(tx, who, email, c.Proves(email), create); err != nil {
			return err
		}
		if !c.Proves(u.Email) {
			return ErrElsewhere
		}
		if err := Claim(tx, u); err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&store.Membership{}).Where("org_id = ? and user_id = ?", org.ID, u.ID).Count(&n).Error; err != nil || n > 0 {
			return err
		}
		if !c.AutoJoin {
			return ErrNotMember
		}
		if err := store.HoldOrg(tx, org.ID); err != nil {
			return err
		}
		if err := admitSeat(s.Seats, tx, org.ID); err != nil {
			return err
		}
		if err := tx.Create(&store.Membership{OrgID: org.ID, UserID: u.ID, Role: "member", CallerName: u.Name}).Error; err != nil {
			return err
		}
		if err := seatsChanged(s.Seats, tx, org.ID); err != nil {
			return err
		}
		return s.Log(tx, org.ID, 0, nil, "sso", store.ActMemberJoin, &u.Email)
	})
	return u, err
}
