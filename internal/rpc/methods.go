package rpc

import (
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"

	"github.com/altnovatrail/api/internal/authz"
)

// rule is what the checks ask of a method before its handler runs.
type rule struct {
	// open is a method that goes with no token: an open view of a package, and
	// the legal texts.
	open bool
	// noAccount is the one method a UID with no account may call: it makes the
	// account.
	noAccount bool
	// right is the right on the request's profile, checked before anything is
	// read by its ID; empty, the method acts on the token's account.
	right authz.Right
	// byAction is a method whose request names whose action it is: the learner's
	// takes right, can_learn, and an adult's can_view, and an action of neither
	// is malformed.
	byAction bool
	// letterByAction is the report of a problem: beside the portrait's letter
	// its right goes by the action, as byAction's; beside an attempt it is
	// right, and the action is not read.
	letterByAction bool
	// fresh is an irreversible action, which waits for a fresh sign-in.
	fresh bool
	// dropsDangling is the deletion of a profile: a tuple whose profile is gone —
	// a deletion before it that left the tuple — is deleted by its repeat, which
	// is told "no profile" all the same.
	dropsDangling bool
	// whileDeactivated is what of the method goes on an account, or a child's
	// profile, the owner deactivated: by default nothing, and the checks refuse
	// it "deactivated".
	whileDeactivated openness
}

// openness is what of a method goes while an account or a profile is
// deactivated.
type openness int

const (
	// shut: refused "deactivated" on a deactivated account and on a deactivated
	// profile the request names.
	shut openness = iota
	// goes: it goes on both, and keeps its other refusals.
	goes
	// goesOnProfile: it goes on a deactivated profile and is refused on a
	// deactivated account, which is returned first — the return of a child's
	// profile and a repeat of its deactivation.
	goesOnProfile
)

// deactivated is the rule, with what of it goes while deactivated.
func (r rule) deactivated(o openness) rule {
	r.whileDeactivated = o
	return r
}

var (
	openView  = rule{open: true}
	ofAccount = rule{}
	toLearn   = rule{right: authz.CanLearn}
	toManage  = rule{right: authz.CanManage}
	toView    = rule{right: authz.CanView}
	asActed   = rule{right: authz.CanLearn, byAction: true}
	reported  = rule{right: authz.CanLearn, letterByAction: true}
	freshly   = rule{fresh: true}
	makeAnew  = rule{noAccount: true}
	deleting  = rule{right: authz.CanManage, fresh: true, dropsDangling: true}
)

// methods is every method of the contract that api holds, and its rule. A
// method the server registers and this table lacks is served by no one: the
// checks answer it unimplemented, before anything is read, as they do the
// methods of noLongerHeld; a test holds the table to the server's methods. A
// method with a rule on a server built without its service's handler, as a
// test builds one, answers unimplemented once its checks let it through.
//
// Thirteen methods take one of two rights, by who asks: the export of a profile,
// the storage of works and the listing, reading and erasing of a stored work
// are the learner's can_learn or the adult's can_manage, and the skill map, the
// cognitive map, its history, the indicators, the portrait's letter, read and
// written, the preview of the goal and the share of the quota the learner's
// can_learn or the adult's can_view. The cognitive map, its history, the
// indicators, the letter and the preview of the goal are asActed: the checks
// take the right by the action the request names, so a viewer who holds
// can_view alone gets through; the report of a problem with the letter goes so
// too, and its report on an attempt takes can_learn. For the others the table
// checks can_learn, which the owner holds in the first slice with every other
// right, and the handler the right its request names.
var methods = map[string]rule{
	apiv1connect.AccountServiceGetAccountProcedure:          ofAccount.deactivated(goes),
	apiv1connect.AccountServiceCreateAccountProcedure:       makeAnew,
	apiv1connect.AccountServiceAcceptTextsProcedure:         ofAccount,
	apiv1connect.AccountServiceSetPinProcedure:              ofAccount,
	apiv1connect.AccountServiceVerifyPinProcedure:           ofAccount,
	apiv1connect.AccountServiceChangePinProcedure:           ofAccount,
	apiv1connect.AccountServiceResetPinProcedure:            freshly,
	apiv1connect.AccountServiceCreateOwnerProfileProcedure:  ofAccount,
	apiv1connect.AccountServiceRequestChildConsentProcedure: ofAccount,
	apiv1connect.AccountServiceCreateChildProfileProcedure:  ofAccount,
	apiv1connect.AccountServiceUpdateProfileProcedure:       toManage,
	apiv1connect.AccountServiceSetVoicingProcedure:          toLearn,
	apiv1connect.AccountServiceSetHintModeProcedure:         toLearn,
	apiv1connect.AccountServiceDeleteProfileProcedure:       deleting.deactivated(goes),
	apiv1connect.AccountServiceDeleteAccountProcedure:       freshly.deactivated(goes),
	apiv1connect.AccountServiceExportProfileProcedure:       toLearn.deactivated(goes),
	apiv1connect.AccountServiceExportAccountProcedure:       ofAccount.deactivated(goes),
	apiv1connect.AccountServiceCheckOwnKeyProcedure:         toManage,
	apiv1connect.AccountServiceListOwnKeyProvidersProcedure: toManage,
	apiv1connect.AccountServiceSendConsentFormProcedure:     ofAccount,
	apiv1connect.AccountServiceCancelChildConsentProcedure:  ofAccount.deactivated(goes),
	apiv1connect.AccountServiceRenewChildConsentProcedure:   toManage.deactivated(goesOnProfile),
	apiv1connect.AccountServiceGiveOwnConsentProcedure:      toLearn,
	apiv1connect.AccountServiceWithdrawOwnConsentProcedure:  toLearn.deactivated(goes),
	apiv1connect.AccountServiceRestateAgeProcedure:          toManage,
	apiv1connect.AccountServiceSetWorkStorageProcedure:      toLearn.deactivated(goes),
	apiv1connect.AccountServiceGetQuotaProcedure:            toLearn,
	apiv1connect.AccountServiceSetGoalProcedure:             toManage,
	apiv1connect.AccountServiceDeactivateAccountProcedure:   freshly.deactivated(goes),
	apiv1connect.AccountServiceReactivateAccountProcedure:   freshly.deactivated(goes),
	apiv1connect.AccountServiceDeactivateProfileProcedure:   toManage.deactivated(goesOnProfile),
	apiv1connect.AccountServiceReactivateProfileProcedure:   toManage.deactivated(goesOnProfile),

	apiv1connect.AttemptServiceSubmitWorkProcedure:            toLearn,
	apiv1connect.AttemptServiceGetCheckProgressProcedure:      toLearn,
	apiv1connect.AttemptServiceGetRungWordsProcedure:          toLearn,
	apiv1connect.AttemptServiceRaiseRungProcedure:             toLearn,
	apiv1connect.AttemptServiceGetCorrectAnswerWordsProcedure: toLearn,
	apiv1connect.AttemptServiceExplainDifferentlyProcedure:    toLearn,
	apiv1connect.AttemptServiceGetHintProcedure:               toLearn,
	apiv1connect.AttemptServiceGetOpeningWordsProcedure:       toLearn,
	apiv1connect.AttemptServiceAskTutorProcedure:              toLearn,
	apiv1connect.AttemptServiceAskGrownUpProcedure:            toManage,
	apiv1connect.AttemptServiceReadStatementProcedure:         toLearn,
	apiv1connect.AttemptServiceReportProblemProcedure:         reported,

	apiv1connect.LearningServiceChooseNextProcedure:     toLearn,
	apiv1connect.LearningServiceBeginAttemptProcedure:   toLearn,
	apiv1connect.LearningServiceGetOpenAttemptProcedure: toLearn,
	apiv1connect.LearningServiceOpenLessonProcedure:     toLearn,
	apiv1connect.LearningServiceGetLessonRunProcedure:   toLearn,
	apiv1connect.LearningServiceCompleteLessonProcedure: toLearn,
	apiv1connect.LearningServiceListLessonsProcedure:    toLearn,
	apiv1connect.LearningServicePreviewGoalProcedure:    asActed,

	apiv1connect.ModuleServiceListCatalogProcedure:          toLearn,
	apiv1connect.ModuleServiceConnectModuleProcedure:        toLearn,
	apiv1connect.ModuleServiceDisconnectModuleProcedure:     toLearn,
	apiv1connect.ModuleServiceListConnectedModulesProcedure: toLearn,
	apiv1connect.ModuleServiceSetTaskSkillProcedure:         toLearn,
	apiv1connect.ModuleServiceListCoursesProcedure:          toLearn,

	apiv1connect.PackageServiceGetManifestProcedure:      openView,
	apiv1connect.PackageServiceGetSkillGraphProcedure:    openView,
	apiv1connect.PackageServiceGetTechniquesProcedure:    openView,
	apiv1connect.PackageServiceGetClassesProcedure:       openView,
	apiv1connect.PackageServiceGetMemoProcedure:          openView,
	apiv1connect.PackageServiceGetExamplesProcedure:      openView,
	apiv1connect.PackageServiceGetSkillExamplesProcedure: openView,
	apiv1connect.PackageServiceCheckPackagesProcedure:    ofAccount,

	apiv1connect.ProgressServiceGetSkillMapProcedure:         toLearn,
	apiv1connect.ProgressServiceGetProgressProcedure:         toView,
	apiv1connect.ProgressServiceSetModuleLevelProcedure:      toManage,
	apiv1connect.ProgressServiceGetCognitiveMapProcedure:     asActed,
	apiv1connect.ProgressServiceGetAbilityProfileProcedure:   asActed,
	apiv1connect.ProgressServiceGetMapHistoryProcedure:       asActed,
	apiv1connect.ProgressServiceGetIndicatorsProcedure:       asActed,
	apiv1connect.ProgressServiceGetPortraitLetterProcedure:   asActed,
	apiv1connect.ProgressServiceWritePortraitLetterProcedure: asActed,

	apiv1connect.LegalServiceGetLegalTextsProcedure: openView,

	// The stored works.
	apiv1connect.WorkServicePutWorkProcedure:    toLearn,
	apiv1connect.WorkServiceListWorksProcedure:  toLearn.deactivated(goes),
	apiv1connect.WorkServiceGetWorkProcedure:    toLearn.deactivated(goes),
	apiv1connect.WorkServiceDeleteWorkProcedure: toLearn.deactivated(goes),

	// A task from paper.
	apiv1connect.PaperServiceFindTasksProcedure:          toLearn,
	apiv1connect.PaperServiceBeginPaperAttemptsProcedure: toLearn,
	apiv1connect.DebugServiceGetDebugProcedure:           ofAccount,
	apiv1connect.DebugServiceSetDebugModelsProcedure:     ofAccount,
	apiv1connect.DebugServiceTakeDebugCallsProcedure:     ofAccount,
}

// noLongerHeld is the methods of the contract that no screen asks any more and
// api no longer holds: the server registers them, as it registers the whole
// contract, and the checks answer them unimplemented, as a method the table
// lacks.
var noLongerHeld = []string{
	apiv1connect.AttemptServiceBeginStepProcedure,
	apiv1connect.AttemptServiceShowSolutionProcedure,
	apiv1connect.AttemptServiceSubmitEssayProcedure,
	apiv1connect.AttemptServiceDoneProcedure,
	apiv1connect.PackageServiceGetSolvingStepsProcedure,
}
