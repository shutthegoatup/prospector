package crm

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tz"
)

func (s *CRMStore) ContactByID(ctx context.Context, org, id int64) (*store.Contact, error) {
	var c store.Contact
	if err := s.InOrg(ctx, org).First(&c, id).Error; err != nil {
		return nil, store.Missing(err, "no contact %d in this organisation", id)
	}
	return &c, nil
}

// Due returns one outreach step's queue for an organisation.
// People on the never-contact list are left out here rather than marked, so the list
// and the queue can't drift apart: listing someone hides them, unlisting brings them back.
func (s *CRMStore) Due(ctx context.Context, org int64, step string, now time.Time, set store.OrgSettings) ([]store.Contact, error) {
	set = set.WithDefaults()
	var rows []store.Contact
	q := s.InOrg(ctx, org).Model(&store.Contact{}).Where(companyNotRejected)
	switch step {
	case "linkedin":
		q = q.Where(openContacts + " and linkedin_added is null and note is not null and note <> ''").Order("fit nulls first, file")
	case "accepted":
		q = q.Where(openContacts + " and accepted is not null and email_sent is null").Order("accepted")
	case "call":
		q = q.Where(openContacts + " and phone is not null and phone != '' and called is null").
			Order("linkedin_added is null, linkedin_added nulls first, fit nulls first")
	case "email":
		cutoff := now.AddDate(0, 0, -set.EmailAfterDays).Format(time.DateOnly)
		q = q.Where(openContacts+" and email_sent is null and accepted is null and linkedin_added <= ?", cutoff).Order("linkedin_added")
	case "followup":
		cutoff := now.AddDate(0, 0, -set.FollowupAfterDays).Format(time.DateOnly)
		q = q.Where(openContacts+" and followup_sent is null and email_sent <= ?", cutoff).Order("email_sent")
	default:
		return nil, say.Errorf("unknown step %q", step)
	}
	if err := q.Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	if strings.TrimSpace(set.NeverContact) == "" {
		return rows, nil
	}
	due := rows[:0]
	for _, c := range rows {
		if set.Listed(store.Deref(c.Email), store.Deref(c.Linkedin)) == nil {
			due = append(due, c)
		}
	}
	return due, nil
}

func (s *CRMStore) Mark(ctx context.Context, org, id int64, step, date, actor string) error {
	return s.MarkAs(ctx, org, id, step, date, store.Actor{Name: actor}, "", "")
}

// AlreadyMarked refuses a mark made from a Today card that someone had already marked.
type AlreadyMarked struct{ *say.Text }

// CardMarks are the marks each Today card offers. Any of them settles the card, so a
// second person's mark from the same card is refused, whichever button they pressed.
var CardMarks = map[string][]string{
	"call":     {"call", "replied", "declined"},
	"linkedin": {"linkedin", "hold"},
	"accepted": {"email", "replied"},
	"email":    {"email", "replied", "accepted"},
	"followup": {"followup", "replied"},
}

// MarkAs records a step for someone. Marked from a Today card (fromCard, its step), it
// is refused once anyone has marked that card, so two people working the same list
// can't both act on one person.
func (s *CRMStore) MarkAs(ctx context.Context, org, id int64, step, date string, who store.Actor, note string, fromCard string) error {
	column, ok := Marks[step]
	if !ok {
		return say.Errorf("unknown step %q", step)
	}
	settled, ok := CardMarks[fromCard]
	if fromCard != "" && (!ok || !slices.Contains(settled, step)) {
		return say.Errorf("a %s card doesn't mark %s", fromCard, step)
	}
	if err := MarkDate(date, time.Now()); err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var c store.Contact
		if err := tx.Where("org_id = ? and id = ?", org, id).First(&c).Error; err != nil {
			return store.Missing(err, "no contact %d", id)
		}
		if err := c.CanMark(); err != nil {
			return err
		}
		updates := map[string]any{column: date}
		if step == "replied" && c.Stage == "" {
			updates["stage"] = store.Stages[0].Key
		}
		q := tx.Model(&c)
		for _, m := range settled {
			// In the update itself, so of two marks at once the second finds it taken.
			q = q.Where(Marks[m] + " is null")
		}
		res := q.Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return alreadyMarked(tx, org, id, settled)
		}
		value := date
		if note != "" {
			value += " · " + note
		}
		return s.LogAs(tx, org, id, c.CompanyID, who, store.Marked.Of(step), &value)
	})
}

func alreadyMarked(tx *gorm.DB, org, id int64, steps []string) error {
	actions := make([]string, len(steps))
	for i, st := range steps {
		actions[i] = store.Marked.Of(st).String()
	}
	var last store.Event
	if err := tx.Where("org_id = ? and contact_id = ? and action in ?", org, id, actions).Order("at desc, id desc").First(&last).Error; err != nil {
		return AlreadyMarked{say.New("someone has already marked this")}
	}
	return AlreadyMarked{say.Errorf("%s has already marked this", store.AgentName(last.User))}
}

func (s *CRMStore) Update(ctx context.Context, org, id int64, field, value, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if of, ok := strings.CutPrefix(field, "deal_"); ok {
			return s.Sales.SetDeal(tx, org, id, of, value, actor)
		}
		return s.SetContactField(tx, org, id, field, value, actor)
	})
}

// ChangeContactFields makes several changes to a person, or none: one that is refused
// takes back those before it.
func (s *CRMStore) ChangeContactFields(ctx context.Context, org, id int64, changes []store.Change, actor string) error {
	return s.Apply(ctx, changes, func(tx *gorm.DB, ch store.Change) error {
		return s.SetContactField(tx, org, id, ch.Field, ch.Value, actor)
	})
}

func (s *CRMStore) SetContactField(tx *gorm.DB, org, id int64, field, value, actor string) error {
	if !Editable[field] {
		return say.Errorf("%q can't be edited", field)
	}
	value = strings.TrimSpace(value)
	var v any = store.NonEmpty(value)
	if stringFields[field] {
		v = value
	}
	var c store.Contact
	if err := tx.Where("org_id = ? and id = ?", org, id).First(&c).Error; err != nil {
		return store.Missing(err, "no contact %d", id)
	}
	if field == "stage" {
		if err := c.CanEnterStage(value); err != nil {
			return err
		}
	}
	if field == "next_date" && value != "" {
		if _, err := store.ParseDay(value); err != nil {
			return err
		}
	}
	if field == "email" || field == "linkedin" {
		var o store.Org
		if err := tx.First(&o, org).Error; err != nil {
			return err
		}
		email, link := value, ""
		if field == "linkedin" {
			email, link = "", value
		}
		if err := s.Allowed(&o, email, link); err != nil {
			return err
		}
		if err := ErasedIn(tx, org, "", "", email, link); err != nil {
			return err
		}
	}
	if err := tx.Model(&c).Update(field, v).Error; err != nil {
		return err
	}
	if field == "phone" {
		if err := tx.Model(&c).Update("tz", tz.Guess(value, store.Deref(c.Maker))).Error; err != nil {
			return err
		}
	}
	var logged *string
	if loggedValue[field] {
		logged = store.NonEmpty(value)
	}
	return s.Log(tx, org, id, c.CompanyID, actor, store.SetField.Of(field), logged)
}

// Find matches the CLI's name argument against person, maker or first name.
func (s *CRMStore) Find(ctx context.Context, org int64, name string) ([]store.Contact, error) {
	var rows []store.Contact
	like := "%" + strings.ToLower(name) + "%"
	err := s.InOrg(ctx, org).Where("lower(person) like ? or lower(maker) like ? or first = ?", like, like, name).Find(&rows).Error
	return rows, err
}

func (s *CRMStore) FindOne(ctx context.Context, org int64, name string) (*store.Contact, error) {
	rows, err := s.Find(ctx, org, name)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		var who []string
		for _, r := range rows {
			who = append(who, store.Deref(r.First)+" @ "+store.Deref(r.Maker))
		}
		return nil, say.Errorf("%d matches for %q: %s", len(rows), name, strings.Join(who, "; "))
	}
	return &rows[0], nil
}
