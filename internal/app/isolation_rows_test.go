package app

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// TestRunsAndMailsStayInTheirOrganisation tries, as another organisation, the methods
// that change a run, a mail or a domain only in a state the fuzzing in
// TestNoMethodReachesIntoAnotherOrganisation can't guess: a run held by a named server,
// a mail still queued. Each is given the first organisation's own ids and values, so
// all that keeps it out is the organisation. The same call as the first then reaches,
// so the first try proved something. Every call starts from the same rows.
func TestRunsAndMailsStayInTheirOrganisation(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	first, second := mustOrg(t, s, "alpha"), mustOrg(t, s, "beta")
	now := time.Now()

	task := must(s.CreateTask(t.Context(), first.ID, "Find them", "a brief", "Owner One"))
	var request store.TaskRequest
	if err := s.DB.Where("task_id = ?", task.ID).First(&request).Error; err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{OrgID: first.ID, Name: "scout"}
	if err := s.DB.Create(&agent).Error; err != nil {
		t.Fatal(err)
	}
	run := must(s.AddRun(t.Context(), first.ID, store.AgentRun{TaskID: task.ID, AgentID: agent.ID, Status: store.RunWorking, Owner: "server-a", StartedAt: now}))
	_, key, err := s.CreateKey(t.Context(), first.ID, "scout's key", []string{"read"}, "Owner One")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeKey(t.Context(), first.ID, key.ID, "Owner One"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&request).Update("done_at", now).Error; err != nil {
		t.Fatal(err)
	}
	claim := store.RequestClaim{RequestID: request.ID, OrgID: first.ID, TaskID: task.ID, Holder: fmt.Sprintf("key:%d", key.ID), Actor: "scout", ClaimedAt: now.UnixMilli()}
	domain := must(s.AddSSODomain(t.Context(), first.ID, "alpha.example", "Owner One"))
	campaign := store.Campaign{OrgID: first.ID, Name: "Spring", Status: marketing.CampaignSending}
	if err := s.DB.Create(&campaign).Error; err != nil {
		t.Fatal(err)
	}
	// A campaign of its own, so FinishIfDone still finds the first with nothing on its way.
	cut := store.Campaign{OrgID: first.ID, Name: "Summer", Status: marketing.CampaignSending}
	if err := s.DB.Create(&cut).Error; err != nil {
		t.Fatal(err)
	}
	cutOff := store.CampaignRecipient{OrgID: first.ID, CampaignID: cut.ID, Address: "cal@alpha.example", Status: marketing.MailSending}
	queued := store.CampaignRecipient{OrgID: first.ID, CampaignID: campaign.ID, Address: "ann@alpha.example", Status: marketing.MailQueued}
	sent := store.CampaignRecipient{OrgID: first.ID, CampaignID: campaign.ID, Address: "bob@alpha.example", Status: marketing.MailSent, SentAt: &now}
	note := store.TaskNote{OrgID: first.ID, TaskID: task.ID, CompanyID: 7, Actor: "scout", Kind: "skipped", Text: "not for us"}
	delivery := store.WebhookDelivery{OrgID: first.ID, EndpointID: 1, EventID: 1, Type: "contact.added", MessageID: "msg_alpha", Status: store.DeliveryPending,
		NextAt: now, RetryUntil: now.Add(time.Hour), CreatedAt: now}
	mail := store.AgreementMail{OrgID: first.ID, AgreementID: 1, RecipientID: 1, Kind: store.MailVoided, Status: store.MailQueued, NextAt: now}
	for _, row := range []any{&claim, &queued, &sent, &cutOff, &note, &delivery, &mail} {
		if err := s.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ann := person(t, s, first, "Ann Alpha", "Alpha Works", "ann@alpha.example", false)
	company := store.Company{ID: *ann.CompanyID}
	if err := s.DB.Model(&company).Update("stage", prospecting.CompanyReview).Error; err != nil {
		t.Fatal(err)
	}
	enquiry := store.Enquiry{OrgID: first.ID, Name: "Ann Alpha", Email: "ann@alpha.example", CompanyID: ann.CompanyID, ContactID: &ann.ID}
	if err := s.DB.Create(&enquiry).Error; err != nil {
		t.Fatal(err)
	}
	reply := store.EnquiryMessage{OrgID: first.ID, EnquiryID: enquiry.ID, Ours: true, Text: "Thanks", By: "Owner One", CreatedAt: now}
	plan := store.Onboarding{OrgID: first.ID, CompanyID: company.ID, Name: "Setup"}
	subscription := store.Subscription{OrgID: first.ID, CompanyID: company.ID, Name: "Licence", Start: "2020-01-01"}
	for _, row := range []any{&reply, &plan, &subscription} {
		if err := s.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	step := store.OnboardingStep{OrgID: first.ID, OnboardingID: plan.ID, Seq: 1, Name: "Send files", Who: store.StepTheirs}
	grant := store.CustomerGrant{OrgID: first.ID, OnboardingID: plan.ID, ContactID: ann.ID}
	for _, row := range []any{&step, &grant} {
		if err := s.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	link := store.RandomToken(16)
	if err := s.DB.Create(&store.CustomerLink{OrgID: first.ID, GrantID: grant.ID, TokenHash: store.HashToken(link), ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	customer := &onboarding.CustomerAccess{Grant: grant, Org: *first, Onboarding: plan, Contact: *ann}
	outreach := store.OutreachClaim{OrgID: first.ID, CompanyID: company.ID, Holder: "user:1", Actor: "Owner One", ClaimedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := s.DB.Create(&outreach).Error; err != nil {
		t.Fatal(err)
	}

	// An agreement out for signature to Ann and a member, and one they have both signed,
	// waiting to be sealed.
	signer := must(s.CreateUser(t.Context(), "owen@alpha.example", "Owen Owner", "correct horse battery"))
	if err := s.AddMember(t.Context(), first.ID, signer.ID, "owner", "Owen Owner", "Owner One"); err != nil {
		t.Fatal(err)
	}
	sendOne := func(name string) (*store.Agreement, map[int64]int64) {
		t.Helper()
		a := must(s.AddAgreement(t.Context(), first.ID, company.ID, name, "Owner One"))
		must(s.PutAgreementFile(t.Context(), first.ID, a.ID, "terms.pdf", samplePDF, "Owner One"))
		must(s.ChangeAgreement(t.Context(), first.ID, a.ID, nil, new(false), "Owner One"))
		them := must(s.AddRecipient(t.Context(), first, a.ID, signing.RecipientSigner, &ann.ID, nil, "Owner One"))
		us := must(s.AddRecipient(t.Context(), first, a.ID, signing.RecipientSigner, nil, &signer.ID, "Owner One"))
		must(s.PutAgreementFields(t.Context(), first.ID, a.ID, []store.AgreementField{
			{RecipientID: them.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.1, W: 0.3, H: 0.05},
			{RecipientID: us.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.3, W: 0.3, H: 0.05},
		}))
		return must(s.SendAgreement(t.Context(), first, a.ID, signing.SendIn{}, signer, "Owner One")), map[int64]int64{ann.ID: them.ID, signer.ID: us.ID}
	}
	out, outTo := sendOne("Pilot terms")
	signed, _ := sendOne("Licence terms")
	must(s.MemberSign(t.Context(), first, signed.ID, signer, signing.SignIn{Typed: "Owen Owner", Consent: true}, signing.Who{}))
	var annSigning store.AgreementRecipient
	if err := s.DB.Where("agreement_id = ? and contact_id = ?", signed.ID, ann.ID).First(&annSigning).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&annSigning).Updates(map[string]any{"status": store.SignerSigned, "typed_name": "Ann Alpha", "signed_via": "typed name · email code"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&store.Agreement{}).Where("id = ?", signed.ID).Update("status", store.AgreementSealing).Error; err != nil {
		t.Fatal(err)
	}
	signed = must(s.Agreement(t.Context(), first.ID, signed.ID))
	sealedCopy := must(s.SealDocument(t.Context(), first, samplePDF, nil, signing.Certificate{Org: first.Name, Agreement: signed.Name}))

	answer := func(v any, err error) any {
		if err != nil {
			return nil
		}
		return v
	}
	// changes marks a call whose answer says nothing: what shows is what it changed.
	const changes = "changes"
	tries := []struct {
		name    string
		nothing any
		call    func(s *Store, org int64) any
	}{
		{"TaskOpen", false, func(s *Store, org int64) any { return s.TaskOpen(t.Context(), org, task.ID) == nil }},
		{"RunsOn", int64(0), func(s *Store, org int64) any { return answer(s.RunsOn(t.Context(), org, task.ID, agent.ID)) }},
		{"AgentRunsGoing", 0, func(s *Store, org int64) any { return len(must(s.AgentRunsGoing(t.Context(), org, agent.ID))) }},
		{"KeyRevoked", false, func(s *Store, org int64) any { return answer(s.KeyRevoked(t.Context(), org, key.ID)) }},
		{"RequestDone", false, func(s *Store, org int64) any { return answer(s.RequestDone(t.Context(), org, request.ID)) }},
		{"SSODomain", false, func(s *Store, org int64) any { return answer(s.SSODomain(t.Context(), org, domain.Domain)) != nil }},
		{"MailSentSince", int64(0), func(s *Store, org int64) any { return answer(s.MailSentSince(t.Context(), org, now.Add(-time.Hour))) }},
		{"NextQueued", false, func(s *Store, org int64) any {
			r, err := s.NextQueued(t.Context(), org, campaign.ID)
			return err == nil && r != nil
		}},
		{"CampaignFailed", nil, func(s *Store, org int64) any { return answer(s.CampaignFailed(t.Context(), org, campaign.ID)) }},
		{"AskRunStop", nil, func(s *Store, org int64) any { return answer(s.AskRunStop(t.Context(), org, run.ID)) }},
		{"HoldsRun", false, func(s *Store, org int64) any { return answer(s.HoldsRun(t.Context(), org, run.ID, run.Owner)) }},
		{"HoldRun", false, func(s *Store, org int64) any { return answer(s.HoldRun(t.Context(), org, *run, store.RunWaiting, nil)) }},
		{"TakeRun", false, func(s *Store, org int64) any {
			took, err := s.TakeRun(t.Context(), org, run.ID, run.Owner)
			return err == nil && took != nil
		}},
		{"EndStoppedRun", changes, func(s *Store, org int64) any { return s.EndStoppedRun(t.Context(), org, run.ID, now) }},
		{"EndQueuedStoppedRun", changes, func(s *Store, org int64) any { return s.EndQueuedStoppedRun(t.Context(), org, run.ID, now) }},
		{"EndRun", changes, func(s *Store, org int64) any { return s.EndRun(t.Context(), org, *run, agents.RunFailed, "ended", now) }},
		{"AbandonRun", changes, func(s *Store, org int64) any { return s.AbandonRun(t.Context(), org, run.ID, now) }},
		{"DropKeyClaims", changes, func(s *Store, org int64) any { return s.DropKeyClaims(t.Context(), org, task.ID, key.ID) }},
		{"VerifySSODomain", changes, func(s *Store, org int64) any { return s.VerifySSODomain(t.Context(), org, domain.ID, now, "Owner One") }},
		{"RemoveSSODomain", changes, func(s *Store, org int64) any { return s.RemoveSSODomain(t.Context(), org, domain.Domain, "Owner One") }},
		{"CompanyNotes", int64(0), func(s *Store, org int64) any {
			_, total, err := s.CompanyNotes(t.Context(), org, note.CompanyID, 0, 10)
			return answer(total, err)
		}},
		{"AgentNameTaken", false, func(s *Store, org int64) any { return answer(s.AgentNameTaken(t.Context(), org, agent.Name, 0)) }},
		{"StartDelivery", false, func(s *Store, org int64) any {
			due, _, err := s.StartDelivery(t.Context(), org, delivery.ID, time.Now())
			return err == nil && due != nil
		}},
		{"StartAgreementMail", false, func(s *Store, org int64) any {
			m, _, err := s.StartAgreementMail(t.Context(), org, mail.ID, time.Now())
			return err == nil && m != nil
		}},
		{"DropAgreementMail", changes, func(s *Store, org int64) any { return s.DropAgreementMail(t.Context(), org, mail.ID) }},
		{"DropDelivery", changes, func(s *Store, org int64) any { return s.DropDelivery(t.Context(), org, delivery.ID) }},
		{"SkipMail", changes, func(s *Store, org int64) any { return s.SkipMail(t.Context(), org, queued.ID, "skipped") }},
		{"ClaimMail", false, func(s *Store, org int64) any { return answer(s.ClaimMail(t.Context(), org, queued.ID, queued.Address)) }},
		{"SettleMail", changes, func(s *Store, org int64) any {
			return s.SettleMail(t.Context(), org, cutOff.ID, marketing.MailUnknown, "unknown")
		}},
		{"CampaignWent", changes, func(s *Store, org int64) any { return s.CampaignWent(t.Context(), org, campaign.ID) }},
		{"GiveUpCutOffMail", changes, func(s *Store, org int64) any { return s.GiveUpCutOffMail(t.Context(), org, cut.ID) }},
		{"PauseCampaign", changes, func(s *Store, org int64) any { return s.PauseCampaign(t.Context(), org, campaign.ID, "paused") }},
		{"PauseFaultedCampaign", changes, func(s *Store, org int64) any { return s.PauseFaultedCampaign(t.Context(), org, campaign.ID, "faulted") }},
		{"FinishIfDone", changes, func(s *Store, org int64) any { return s.FinishIfDone(t.Context(), org, campaign.ID) }},
		{"AgentNamed", false, func(s *Store, org int64) any { return answer(s.AgentNamed(t.Context(), org, agent.Name)) != nil }},
		{"AgentKey", changes, func(s *Store, org int64) any {
			return answer(s.AgentKey(t.Context(), org, &store.Agent{ID: agent.ID, OrgID: first.ID, Name: agent.Name}))
		}},
		{"SaveAgentRow", changes, func(s *Store, org int64) any {
			return s.SaveAgentRow(t.Context(), org, &store.Agent{ID: agent.ID, OrgID: first.ID, Name: "renamed"})
		}},
		{"OnTask", false, func(s *Store, org int64) any {
			_, err := s.OnTask(t.Context(), org, store.Actor{Name: "scout"}, task.ID)
			return err == nil
		}},
		{"TaskBriefsFor", 0, func(s *Store, org int64) any {
			briefs, _, err := s.TaskBriefsFor(t.Context(), org, store.Actor{}, false, nil, paging.Page{})
			return len(must(briefs, err))
		}},
		{"ResearchList", 0, func(s *Store, org int64) any {
			rows, _, _, err := s.ResearchList(t.Context(), org, 0, first.Settings, "review", 0, paging.Page{})
			return len(must(rows, err))
		}},
		{"HistoryCount", 0, func(s *Store, org int64) any { return answer(s.HistoryCount(t.Context(), org, company.ID)) }},
		{"CustomerCompanies", 0, func(s *Store, org int64) any { return len(must(s.CustomerCompanies(t.Context(), org))) }},
		{"AroundEnquiries", 0, func(s *Store, org int64) any {
			around := must(s.AroundEnquiries(t.Context(), org, []store.Enquiry{enquiry}))
			return len(around.Companies) + len(around.Threads)
		}},
		{"StartReply", changes, func(s *Store, org int64) any {
			_, _, err := s.StartReply(t.Context(), &store.Org{ID: org, Name: "x"}, enquiry.ID, "Another word", "Owner One")
			return err
		}},
		{"SettleReply", changes, func(s *Store, org int64) any { return s.SettleReply(t.Context(), org, &reply, true, "Owner One") }},
		{"MailFailed", changes, func(s *Store, org int64) any {
			return s.MailFailed(t.Context(), org, sent.Address, marketing.SuppressBounced, "gone")
		}},
		{"CustomerSteps", 0, func(s *Store, org int64) any { return len(must(s.CustomerSteps(t.Context(), org, customer))) }},
		{"CustomerSetStep", changes, func(s *Store, org int64) any { return s.CustomerSetStep(t.Context(), org, customer, step.ID, true) }},
		{"RedeemCustomerLink", changes, func(s *Store, org int64) any { return answer(s.RedeemCustomerLink(t.Context(), org, customer, link)) }},
		{"LiveClaims", 0, func(s *Store, org int64) any { return len(must(s.LiveClaims(t.Context(), org, now))) }},
		{"ClaimCompany", false, func(s *Store, org int64) any {
			_, taken, err := s.ClaimCompany(t.Context(), org, company.ID, 0, "user:2", "Owner Two", true, now)
			return err == nil && taken
		}},
		{"LetGoOfClaim", changes, func(s *Store, org int64) any { return s.LetGoOfClaim(t.Context(), org, outreach.ID, outreach.Holder) }},
		{"ClaimDone", changes, func(s *Store, org int64) any { return s.ClaimDone(t.Context(), org, company.ID, 0, outreach.Holder) }},
		{"ResendLink", changes, func(s *Store, org int64) any {
			return s.ResendLink(t.Context(), org, out.ID, outTo[ann.ID], "Owner One")
		}},
		{"VoidAgreement", changes, func(s *Store, org int64) any {
			return answer(s.VoidAgreement(t.Context(), org, out.ID, "", "Owner One"))
		}},
		{"MemberSign", changes, func(s *Store, org int64) any {
			return answer(s.MemberSign(t.Context(), &store.Org{ID: org}, out.ID, signer, signing.SignIn{Typed: "Owen Owner", Consent: true}, signing.Who{}))
		}},
		{"MemberDecline", changes, func(s *Store, org int64) any {
			return answer(s.MemberDecline(t.Context(), &store.Org{ID: org}, out.ID, signer, "", signing.Who{}))
		}},
		{"MailProblems", 0, func(s *Store, org int64) any { return len(must(s.MailProblems(t.Context(), org, out.ID))) }},
		{"SealSigned", changes, func(s *Store, org int64) any {
			o := *first
			o.ID = org
			return s.SealSigned(t.Context(), &o, *signed)
		}},
		{"KeepSealed", changes, func(s *Store, org int64) any {
			return s.KeepSealed(t.Context(), &store.Org{ID: org}, *signed, sealedCopy)
		}},
		{"SealedDocument", 0, func(s *Store, org int64) any {
			_, data, _ := s.SealedDocument(t.Context(), org, signed.ID)
			return len(data)
		}},
	}
	ready := map[string]func(s *Store) error{
		// Only a campaign with nothing left to send can be finished.
		"FinishIfDone": func(s *Store) error { return s.SkipMail(t.Context(), first.ID, queued.ID, "skipped") },
		// A link can go again only a while after the last.
		"ResendLink": func(s *Store) error {
			return s.DB.Model(&store.AgreementMail{}).Where("agreement_id = ?", out.ID).Update("created_at", now.Add(-time.Hour)).Error
		},
		// The first organisation's mail to Ann failed once, so there is a problem to tell.
		"MailProblems": func(s *Store) error {
			return s.DB.Model(&store.AgreementMail{}).Where("agreement_id = ?", out.ID).Updates(map[string]any{"tries": 1, "error": "refused"}).Error
		},
		// Only a run a person asked to stop is ended as stopped.
		"EndStoppedRun": func(s *Store) error {
			_, err := s.AskRunStop(t.Context(), first.ID, run.ID)
			return err
		},
		// Only a run stopped before any attempt took it is ended here.
		"EndQueuedStoppedRun": func(s *Store) error {
			if _, err := s.AskRunStop(t.Context(), first.ID, run.ID); err != nil {
				return err
			}
			return s.DB.Model(&store.AgentRun{}).Where("id = ?", run.ID).Update("owner", "").Error
		},
		// Only a sealed agreement has a sealed copy to download.
		"SealedDocument": func(s *Store) error { return s.KeepSealed(t.Context(), first, *signed, sealedCopy) },
	}
	try := func(name string, call func(s *Store, org int64) any, org int64) (got any, changed bool) {
		on := s.through(s.DB.Begin())
		defer on.DB.Rollback()
		if ready[name] != nil {
			if err := ready[name](on); err != nil {
				t.Fatal(err)
			}
		}
		before := holdings(t, on, first.ID)
		got = call(on, org)
		return got, !reflect.DeepEqual(holdings(t, on, first.ID), before)
	}
	for _, c := range tries {
		got, changed := try(c.name, c.call, second.ID)
		if changed {
			t.Errorf("%s, called as another organisation, changed the first one's rows", c.name)
		}
		if c.nothing != changes && !reflect.DeepEqual(got, c.nothing) {
			t.Errorf("%s, called as another organisation, answered %v", c.name, got)
		}
		got, changed = try(c.name, c.call, first.ID)
		if c.nothing == changes && !changed || c.nothing != changes && reflect.DeepEqual(got, c.nothing) {
			t.Errorf("%s, called as the first organisation, didn't reach its rows either, so the call as another proved nothing", c.name)
		}
	}
}
