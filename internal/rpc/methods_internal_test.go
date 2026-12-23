package rpc

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/logging"
)

// The table has every method the server registers and no other, but for those
// api no longer holds, which it lacks; and a method
// with a right is one whose request names a profile: a right with no profile to
// check it on would refuse every request, and a profile with no right checked
// would be read before its right.
func TestTheTableIsTheContracts(t *testing.T) {
	t.Parallel()

	server := NewServer(Deps{}, Handlers{})
	var registered []string
	for spec := range server.Specs() {
		registered = append(registered, spec.Procedure)
		r, known := methods[spec.Procedure]
		if slices.Contains(noLongerHeld, spec.Procedure) {
			if known {
				t.Errorf("%s is no longer held, and has a rule", spec.Procedure)
			}
			continue
		}
		if !known {
			t.Errorf("%s has no rule", spec.Procedure)
			continue
		}
		method, ok := spec.Schema.(protoreflect.MethodDescriptor)
		if !ok {
			t.Fatalf("%s has no descriptor", spec.Procedure)
		}
		names := method.Input().Fields().ByName("profile_id") != nil
		if names != (r.right != "") {
			t.Errorf("%s: request names a profile = %v, rule's right = %q", spec.Procedure, names, r.right)
		}
		if r.letterByAction && spec.Procedure != apiv1connect.AttemptServiceReportProblemProcedure {
			t.Errorf("%s goes by the action beside the portrait's letter, which only the report of a problem names", spec.Procedure)
		}
		if (r.byAction || r.letterByAction) && (method.Input().Fields().ByName("action") == nil || r.right != authz.CanLearn) {
			t.Errorf("%s goes by the action, but its request names none or its right is %q", spec.Procedure, r.right)
		}
		if r.open != (spec.IdempotencyLevel == connect.IdempotencyNoSideEffects) {
			t.Errorf("%s: open = %v, but its idempotency is %v", spec.Procedure, r.open, spec.IdempotencyLevel)
		}
	}
	for _, procedure := range noLongerHeld {
		if !slices.Contains(registered, procedure) {
			t.Errorf("%s is no longer held and not on the server", procedure)
		}
	}
	for procedure := range methods {
		if !slices.Contains(registered, procedure) {
			t.Errorf("%s is in the table and not on the server", procedure)
		}
	}
	for procedure, r := range methods {
		if r.noAccount && procedure != "/novatrail.api.v1.AccountService/CreateAccount" {
			t.Errorf("%s goes with no account: only CreateAccount does", procedure)
		}
	}
}

// What a request's line writes — every method, code, cause and class there is —
// passes the log's guard, so that none of them is ever dropped.
func TestEveryValueOfARequestsLineIsLogged(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	log := logging.New(&buf, slog.LevelInfo)
	for procedure := range methods {
		log.Info(logging.EventRequest, logging.FieldMethod, procedure)
	}
	for code := connect.Code(1); code <= connect.CodeUnauthenticated; code++ {
		log.Info(logging.EventRequest, logging.FieldCode, code.String())
	}
	log.Info(logging.EventRequest, logging.FieldCode, "ok")
	for number := range v1.Cause_name {
		log.Info(logging.EventRequest, logging.FieldCause, v1.Cause(number).String())
	}
	for class := authn.Expired; class <= authn.Failed; class++ {
		log.Info(logging.EventRequest, logging.FieldTokenClass, class.String())
	}
	if strings.Contains(buf.String(), "dropped_fields") {
		t.Errorf("the guard dropped a value of a request's line:\n%s", buf.String())
	}
	if len(logging.TokenClasses) != int(authn.Failed) || len(logging.Codes) != int(connect.CodeUnauthenticated)+1 {
		t.Errorf("the log's sets are not authn's classes and Connect's codes: %v, %v", logging.TokenClasses, logging.Codes)
	}
	// And a value that is none of them is dropped: a method's line holds a name
	// of the contract, never what a request put in its path.
	buf.Reset()
	log.Info(logging.EventRequest, logging.FieldMethod, "/novatrail.api.v1.AccountService/uid-123")
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil || line["dropped_fields"] == nil {
		t.Errorf("a method of no contract's shape was logged: %s", buf.String())
	}
}

// The cognitive map, its profile of abilities, its history, the indicators
// and the preview of the goal take their right by the action their request
// names, in the checks: their handlers ask no right.
func TestTheMapAndThePreviewGoByTheAction(t *testing.T) {
	t.Parallel()

	for _, procedure := range []string{apiv1connect.ProgressServiceGetCognitiveMapProcedure, apiv1connect.ProgressServiceGetAbilityProfileProcedure,
		apiv1connect.ProgressServiceGetMapHistoryProcedure, apiv1connect.ProgressServiceGetIndicatorsProcedure, apiv1connect.LearningServicePreviewGoalProcedure} {
		if r := methods[procedure]; !r.byAction {
			t.Errorf("%s's rule = %+v, want the right by the action", procedure, r)
		}
	}
}

// Grown-up mode is an adult's action, which takes can_manage on the profile
// whose attempt it is, as the other actions of an adult do; the learner's
// question takes can_learn.
func TestGrownUpModeTakesTheAdultsRight(t *testing.T) {
	t.Parallel()

	if r := methods[apiv1connect.AttemptServiceAskGrownUpProcedure]; r.right != authz.CanManage || r.fresh {
		t.Errorf("AskGrownUp's rule = %+v, want can_manage with no fresh sign-in", r)
	}
	if r := methods[apiv1connect.AttemptServiceAskTutorProcedure]; r.right != authz.CanLearn {
		t.Errorf("AskTutor's rule = %+v, want can_learn", r)
	}
}

// What goes on a deactivated account or profile is what the contract leaves
// open to it, and no more: the reading of the account, the return and a repeat
// of the deactivation, the export and the works it reads, the deletion, and a
// consent's withdrawal — the storage of works too, whose switching on its
// handler refuses. The deactivation and return of a child's profile, and the
// answer to a parent's consent asked anew, wait for the account's return.
func TestWhatGoesWhileDeactivatedIsWhatTheContractLeavesOpen(t *testing.T) {
	t.Parallel()

	want := map[string]openness{
		apiv1connect.AccountServiceGetAccountProcedure:         goes,
		apiv1connect.AccountServiceDeactivateAccountProcedure:  goes,
		apiv1connect.AccountServiceReactivateAccountProcedure:  goes,
		apiv1connect.AccountServiceExportProfileProcedure:      goes,
		apiv1connect.AccountServiceExportAccountProcedure:      goes,
		apiv1connect.WorkServiceListWorksProcedure:             goes,
		apiv1connect.WorkServiceGetWorkProcedure:               goes,
		apiv1connect.AccountServiceDeleteProfileProcedure:      goes,
		apiv1connect.AccountServiceDeleteAccountProcedure:      goes,
		apiv1connect.AccountServiceWithdrawOwnConsentProcedure: goes,
		apiv1connect.AccountServiceCancelChildConsentProcedure: goes,
		apiv1connect.AccountServiceSetWorkStorageProcedure:     goes,
		apiv1connect.WorkServiceDeleteWorkProcedure:            goes,
		apiv1connect.AccountServiceDeactivateProfileProcedure:  goesOnProfile,
		apiv1connect.AccountServiceReactivateProfileProcedure:  goesOnProfile,
		apiv1connect.AccountServiceRenewChildConsentProcedure:  goesOnProfile,
	}
	for procedure, r := range methods {
		if r.whileDeactivated != want[procedure] {
			t.Errorf("%s goes while deactivated as %d, want %d", procedure, r.whileDeactivated, want[procedure])
		}
	}
	for procedure, o := range want {
		if r := methods[procedure]; o == goesOnProfile && r.right == "" {
			t.Errorf("%s goes on a profile but names none", procedure)
		}
	}
}
