package app

import (
	"strings"

	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// opsOf are the API's operations by the action each is, for every one that changes
// something and each read that isn't access.Read, which the rest are. A key goes by its
// scopes, not by who of the members may do the action.
//
// Putting an enquiry's sender on the board hands them from support to sales, and starting
// a won customer's onboarding hands them back, so either may. Signing their own place is
// any member's whose place it is, whatever they work in.
var opsOf = map[mayi.Action][]string{
	access.ChangeSupport:   {"ChangeEnquiry", "ReplyToEnquiry", "RecordEnquiryAnswer", "AddSubscription", "ChangeSubscription", "RemoveSubscription", "StartRenewal", "RemoveOnboarding", "ChangeOnboardingStep", "InviteCustomer", "WithdrawCustomerInvite", "AgentAddEnquiry"},
	access.ChangeEither:    {"StartOnboarding", "AgentImport", "ConverseEnquiry", "SignAgreementAsMember", "DeclineAgreementAsMember"},
	access.ChangeSales:     {"StartDeal", "ChangeDeal", "RemoveDeal", "ChangeOwnDeal", "StartRun", "CreateTask", "ChangeTask", "AskTask", "ChangeTaskRequest", "AgentAddCompany", "AgentAddFact", "AgentAddContact", "AgentDraft", "AddPerson", "ChangeContact", "MarkOutcome", "ClaimCompany", "LetGoOfClaim", "PickContact", "ReviewCompany", "AddRole", "JudgeRole", "DecideSuggestion", "AddNote", "FinishRequest", "DeleteNote", "RemoveSuppression", "CreateCampaign", "ChangeCampaign", "RemoveCampaign", "SendCampaign", "ResumeCampaign", "CreateAgreement", "ChangeAgreement", "RemoveAgreement", "PutAgreementDocument", "AddAgreementRecipient", "ChangeAgreementRecipient", "RemoveAgreementRecipient", "PutAgreementFields", "SendAgreement", "VoidAgreement", "ResendAgreementLink", "EnrichContact"},
	access.StopRun:         {"StopRun"},
	access.Suppress:        {"AddSuppression"},
	access.CancelCampaign:  {"CancelCampaign"},
	access.ConfigureAgents: {"CreateAgent", "UpdateAgent", "DeleteAgent", "CreateKey", "ChangeKey", "CreateWebhook", "ChangeWebhook", "DeleteWebhook", "RotateWebhookSecret", "TestWebhook"},
	access.RevokeKey:       {"RevokeKey"},
	access.ReadWebhooks:    {"ListWebhooks", "GetWebhook", "ListWebhookDeliveries"},
	access.DeleteEnquiry:   {"DeleteEnquiry"},
	access.ChangeSettings:  {"ChangeSettings", "SaveEnricher", "DeleteEnricher", "AddOffering", "ChangeOffering", "RemoveOffering"},
	access.PersonRights:    {"ExportPerson", "ErasePerson"},
	access.ChangeMember:    {"AddMember", "ChangeMember"},
	access.RemoveMember:    {"RemoveMember"},
	access.ReadMail:        {"GetMailServer"},
	access.ConfigureMail:   {"SaveMailServer", "TestMailServer", "MakeBounceHook", "DropBounceHook"},
	access.StartSeats:      {"StartSeats"},
	access.PayForSeats:     {"OpenSeatsCard", "OpenSeatsBilling"},
	access.ReadSSO:         {"GetSSO", "ListSSODomains"},
	access.ConfigureSSO:    {"SaveSSO", "AddSSODomain", "RemoveSSODomain", "VerifySSODomain"},
	access.ExportOrg:       {"ExportOrg"},
	access.Read:            {"ChangeMe"},
	access.Enter:           {"GetNav", "GetMe", "GetSeats", "ListMembers", "ChangeMyPassword", "EvaluateAccess"},
}

var opAction = func() map[string]mayi.Action {
	by := map[string]mayi.Action{}
	for a, ops := range opsOf {
		for _, op := range ops {
			by[op] = a
		}
	}
	return by
}()

// actionOf is the action op is.
func actionOf(op string) mayi.Action {
	if a, ok := opAction[op]; ok {
		return a
	}
	return access.Read
}

// roleRefusal is what a member is told who isn't one of those who may.
func roleRefusal(may access.Who) *say.Text {
	switch may {
	case access.Owner:
		return say.New("only an owner of this organisation can change that")
	case access.Sales:
		return say.New("that's sales work, which you don't do here: an owner can add sales to you on the Team list in Settings")
	case access.Support:
		return say.New("that's support work, which you don't do here: an owner can add support to you on the Team list in Settings")
	default:
		return say.New("you read only here: an owner can give you an area on the Team list in Settings")
	}
}

func memberWork(m store.Membership) string {
	if m.Role == "owner" {
		return "owner"
	}
	if m.Areas == "" {
		return "member · reads only"
	}
	return "member · " + strings.ReplaceAll(m.Areas, " ", ", ")
}
