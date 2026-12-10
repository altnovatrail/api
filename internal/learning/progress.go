package learning

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

var _ apiv1connect.ProgressServiceHandler = (*ProgressService)(nil)

// progressPage is how many attempts a page of the progress holds.
const progressPage = 50

// ProgressService is what the learner model and the history of a profile show:
// the skill map, the cognitive map and the adult's progress, and the adult's
// correction of a module's level. Each but the cognitive map writes first the
// evidence the profile's closed attempts owe, so that it reads the journal
// whole; the cognitive map reads it in memory and writes nothing.
type ProgressService struct {
	apiv1connect.UnimplementedProgressServiceHandler
	s      *Service
	rights canner
}

// Progress is the ProgressService of s, on db, which asks rights of an adult's
// view of the skill map.
func (s *Service) Progress(db rpc.DB, rights canner) *ProgressService {
	return &ProgressService{s: s.on(db), rights: rights}
}

// GetSkillMap is the state of the skills of a connected module's current
// version, as learner-model reads it at the time of the request, a skill whose
// tasks are all done mastered whatever it reads: by a learning action, whose
// profile's consent is confirmed, or by an adult's view, with the right
// can_view, which the handler checks — the checks before it hold can_learn
// alone. A module not connected is "not found", and one with no current
// version for the learner says so, as one the deployment's list leaves out
// does. Each anchor skill has the modules of the index that teach it, suit the
// learner, are on the list and are not connected.
func (p *ProgressService) GetSkillMap(ctx context.Context, req *v1.GetSkillMapRequest) (*v1.GetSkillMapResponse, error) {
	s := p.s
	profileID := req.GetProfileId()
	switch req.GetAction() {
	case v1.Action_ACTION_LEARNING:
	case v1.Action_ACTION_ADULT:
		caller, _ := rpc.CallerFrom(ctx)
		can, err := p.rights.Can(ctx, caller.AccountID, authz.CanView, profileID)
		switch {
		case err != nil:
			return nil, rpc.Failed(ctx, err)
		case !can:
			return nil, connect.NewError(connect.CodePermissionDenied, "")
		}
	default:
		return nil, rpc.Malformed("action")
	}
	category, err := s.viewer(ctx, req.GetAction(), profileID)
	if err != nil {
		return nil, err
	}
	// The index does not change while serve runs: no need to read it in the transaction.
	teachers := s.set.Teachers(category)
	var answer *v1.GetSkillMapResponse
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		connected, err := store.ConnectedModules(ctx, tx, profileID)
		if err != nil {
			return err
		}
		module := formatv0.ModuleID(req.GetModuleId())
		if !slices.ContainsFunc(connected, func(c store.ConnectedModule) bool { return c.ModuleID == string(module) }) {
			return store.ErrNotFound
		}
		pkg, ok := s.set.OfferedFor(module, category)
		if !ok {
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
		}
		settled, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return err
		}
		read, pass, all, err := s.readModule(ctx, tx, profileID, pkg, category, connected, settled, now)
		if err != nil {
			return err
		}
		answer = skillMap(pkg.View, string(pkg.Digest), read, pass, all, offered(teachers, connected))
		band, set, err := s.levelOf(ctx, tx, profileID, read, string(module))
		if err != nil {
			return err
		}
		answer.LevelBand, answer.LevelSetAt = band.ID, set
		return nil
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// readModule reads the profile's settled state at now for the module of pkg,
// one of connected, in tx: the pool of each of its skills for a learner of
// category, by the module's closed attempts, and those pools taken together,
// and the model with the skills of the module whose tasks are all done
// mastered.
func (s *Service) readModule(ctx context.Context, tx pgx.Tx, profileID string, pkg *modulepackage.Package, category formatv0.AgeCategory,
	connected []store.ConnectedModule, settled model.Settled, now time.Time) (learnermodel.Readout, passing, together, error) {
	module := string(pkg.View.Manifest.ID)
	closed, err := store.ClosedAttempts(ctx, tx, profileID, module)
	if err != nil {
		return learnermodel.Readout{}, nil, together{}, err
	}
	pass, modules := s.pools([]*modulepackage.Package{pkg}, category, firstTriesOf(closed, s.model.Graphs([]string{module})))
	read, err := s.readModel(settled, now, s.engineIDs(connected, category), pass)
	return read, pass, modules[module], err
}

// offered gives, of an anchor skill, the modules of teachers that teach it and
// are not connected, in their order: those the skill map offers beside it.
func offered(teachers map[formatv0.AnchorSkillID][]formatv0.ModuleID, connected []store.ConnectedModule) func(anchor string) []string {
	ids := map[string]bool{}
	for _, c := range connected {
		ids[c.ModuleID] = true
	}
	return func(anchor string) []string {
		var out []string
		for _, id := range teachers[formatv0.AnchorSkillID(anchor)] {
			if !ids[string(id)] {
				out = append(out, string(id))
			}
		}
		return out
	}
}

// skillMap is the map of the module of view, of the package digest: the state
// of each skill of its graph with a verdict, by local ID — with no practice, the
// count of its evidence alone —, with what its pool says of its tasks, by full
// ID in pass, with how many tasks their pools hold together and how many of
// them the learner solved, by all, and of each anchor skill its graph names as
// a prerequisite or a skill it teaches, with the modules offered that teach it.
func skillMap(view formatv0.CanonicalView, digest string, read learnermodel.Readout, pass passing, all together, offers func(anchor string) []string) *v1.GetSkillMapResponse {
	out := &v1.GetSkillMapResponse{PackageDigest: digest, PoolTasks: all.tasks, SolvedTasks: all.solved}
	graph := view.SkillGraph
	if graph == nil {
		return out
	}
	out.Skills = skillStates(view, read, pass)
	anchors := map[string]bool{}
	for _, skill := range graph.Skills {
		for _, a := range skill.Teaches {
			anchors[string(a)] = true
		}
		for _, a := range skill.Prerequisites {
			if model.IsAnchor(a) {
				anchors[a] = true
			}
		}
	}
	for _, a := range read.Anchors {
		if anchors[a.Anchor] {
			out.AnchorSkills = append(out.AnchorSkills, anchorState(a, offers(a.Anchor)))
		}
	}
	return out
}

// skillStates is the state of each skill of the graph of view whose
// assessability is a verdict, by local ID — with no practice, the count of its
// evidence alone —, as read gives it, with what its pool says of its tasks —
// whether they are passed, whether it has none, how many it holds and how many
// the learner solved —, by full ID in pass; a skill with a rubric or without
// assessment has none. It is the step of a module that the skill map and the
// cognitive map share.
func skillStates(view formatv0.CanonicalView, read learnermodel.Readout, pass passing) []*v1.SkillState {
	practised := map[string]learnermodel.SkillReadout{}
	for _, m := range read.Modules {
		if m.Module != string(view.Manifest.ID) {
			continue
		}
		for _, sk := range m.Skills {
			practised[sk.Skill] = sk
		}
	}
	var out []*v1.SkillState
	for _, id := range verdictSkills(view) {
		full := model.SkillID(view.Manifest.ID, id)
		state := skillState(id, practised[full])
		pass.state(full, state)
		out = append(out, state)
	}
	return out
}

// verdictSkills is the local IDs of the skills of the graph of view whose
// assessability is a verdict, in the order of their bytes: of IDs of lowercase
// ASCII, that of their UTF-16 code units.
func verdictSkills(view formatv0.CanonicalView) []string {
	if view.SkillGraph == nil {
		return nil
	}
	var ids []string
	for id, skill := range view.SkillGraph.Skills {
		if skill.Assessability == formatv0.SkillAssessabilityVerdict {
			ids = append(ids, string(id))
		}
	}
	slices.Sort(ids)
	return ids
}

// skillState is the state of the skill id, by what reading gave of it: the
// count of its evidence, and, once practised, its estimate, uncertainty and
// retention, and, once mastered, its band, its cautious probability and its
// review date. A skill mastered by its tasks alone has its band, and neither
// a cautious probability nor a review, due or dated: the model gives it none.
func skillState(id string, r learnermodel.SkillReadout) *v1.SkillState {
	out := &v1.SkillState{Skill: id, EvidenceCount: int32(r.EvidenceCount)}
	if r.EvidenceCount > 0 {
		out.LastPracticedAt = timestamppb.New(time.Unix(r.LastPractice, 0))
		out.Estimate, out.Uncertainty, out.Retention = &r.Estimate, &r.Uncertainty, &r.Retention
	}
	if !r.Mastered {
		return out
	}
	out.MasteryBand = r.MasteryBand.ID
	if byTasksAlone(r) {
		return out
	}
	out.CautiousProbability = &r.CautiousProbability
	if r.Review.Already {
		out.ReviewDue = true
	} else {
		out.ReviewDate = timestamppb.New(time.Unix(r.Review.At, 0))
	}
	return out
}

// The holdings and reasons of an anchor skill, in the contract's words.
var (
	holdings = map[learnermodel.AnchorStatus]v1.AnchorSkillHolding{
		learnermodel.AnchorHas:     v1.AnchorSkillHolding_ANCHOR_SKILL_HOLDING_HELD,
		learnermodel.AnchorHasNot:  v1.AnchorSkillHolding_ANCHOR_SKILL_HOLDING_NOT_HELD,
		learnermodel.AnchorUnknown: v1.AnchorSkillHolding_ANCHOR_SKILL_HOLDING_UNKNOWN,
	}
	anchorReasons = map[learnermodel.AnchorReason]v1.AnchorSkillReason{
		learnermodel.AnchorReasonNotMastered:      v1.AnchorSkillReason_ANCHOR_SKILL_REASON_NOT_MASTERED,
		learnermodel.AnchorReasonNoEvidence:       v1.AnchorSkillReason_ANCHOR_SKILL_REASON_NO_EVIDENCE,
		learnermodel.AnchorReasonNoTeacher:        v1.AnchorSkillReason_ANCHOR_SKILL_REASON_NOBODY_TEACHES,
		learnermodel.AnchorReasonNoVerdictTeacher: v1.AnchorSkillReason_ANCHOR_SKILL_REASON_ONLY_UNASSESSABLE,
	}
)

// anchorState is the state of an anchor skill, as reading gave it, with the
// modules offered that teach it, whatever its holding.
func anchorState(a learnermodel.AnchorReadout, offered []string) *v1.AnchorSkillState {
	out := &v1.AnchorSkillState{AnchorSkill: a.Anchor, Holding: holdings[a.Status], Reason: anchorReasons[a.Reason],
		TeachingModules: offered}
	for _, t := range a.Teachers {
		out.TeachingSkills = append(out.TeachingSkills, t.Skill)
	}
	return out
}

// GetProgress is the progress of a profile, which an adult views with the right
// can_view, which the checks hold: its attempts, newest first, a page at a
// time, and, on the first page, the traps that repeat in its closed attempts
// and the adult's last correction of the level of each module that has one.
// Each attempt has when the engine chose its task, or its run's lesson, and why
// — but one begun again —, and an attempt with a rubric each of its
// submissions, how it ended and, once the attempt is closed, the marks of its
// feedback.
func (p *ProgressService) GetProgress(ctx context.Context, req *v1.GetProgressRequest) (*v1.GetProgressResponse, error) {
	s := p.s
	profileID := req.GetProfileId()
	after, err := cursorOf(req.GetPageToken())
	if err != nil {
		return nil, rpc.Malformed("page_token")
	}
	answer := &v1.GetProgressResponse{}
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		if _, err := s.model.Settle(ctx, tx, profileID, now); err != nil {
			return err
		}
		records, err := store.ProgressPage(ctx, tx, profileID, after, progressPage+1)
		if err != nil {
			return err
		}
		if len(records) > progressPage {
			records = records[:progressPage]
			last := records[len(records)-1]
			answer.NextPageToken = tokenOf(store.Cursor{StartedAt: last.StartedAt, ID: last.ID})
		}
		ids := make([]string, len(records))
		for i, r := range records {
			ids[i] = r.ID
		}
		essays, err := store.EssaySubmissions(ctx, tx, profileID, ids)
		if err != nil {
			return err
		}
		of := map[string][]store.EssaySubmission{}
		for _, e := range essays {
			of[e.AttemptID] = append(of[e.AttemptID], e)
		}
		for _, r := range records {
			record := attemptRecord(r, s.set.Packages[formatv0.Digest(r.PackageDigest)])
			record.EssaySubmissions = essayRecords(of[r.ID], r.CloseReason != nil)
			answer.Attempts = append(answer.Attempts, record)
		}
		if after != nil {
			return nil
		}
		journal, err := store.Journal(ctx, tx, profileID, 0)
		if err != nil {
			return err
		}
		for _, t := range s.model.RepeatingTraps(journal) {
			answer.RepeatingTraps = append(answer.RepeatingTraps, &v1.RepeatingTrap{
				Trap: t.ID, Description: t.Description, TrapAdvice: t.Advice,
				AttemptCount: int32(t.Attempts), LastClosedAt: timestamppb.New(t.LastClosedAt),
			})
		}
		for _, l := range model.LevelsOf(journal) {
			answer.LevelSettings = append(answer.LevelSettings,
				&v1.LevelSetting{ModuleId: l.Module, Band: l.Band, SetAt: timestamppb.New(l.SetAt)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// solvedBy is the close reasons of an attempt solved: those whose progress
// names the skills its task trains.
var solvedBy = map[string]bool{closeCorrect: true, closeShown: true, closeDone: true}

// attemptRecord is the attempt r in the progress, with the titles of pkg, the
// package it went on: of its lesson, and of the skills of its task once it is
// solved. pkg is nil when the image does not hold it, and the titles are empty.
func attemptRecord(r store.Record, pkg *modulepackage.Package) *v1.AttemptRecord {
	out := &v1.AttemptRecord{
		Task: model.TaskID(formatv0.ModuleID(r.ModuleID), formatv0.TaskID(r.TaskID)), ModuleVersion: r.ModuleVersion,
		WrongAnswers: int32(r.WrongAnswers), BegunAt: timestamppb.New(r.StartedAt),
	}
	if r.LessonID != nil {
		out.Lesson = *r.LessonID
		if pkg != nil {
			if lesson, ok := lessonOf(pkg, *r.LessonID); ok {
				out.LessonTitle = string(lesson.Title)
			}
		}
	}
	if r.CloseReason != nil {
		out.CloseReason = closeReasons[*r.CloseReason]
		out.ClosedAt = timestamppb.New(*r.ClosedAt)
		if pkg != nil && solvedBy[*r.CloseReason] {
			if task, ok := pkg.View.Tasks[formatv0.TaskID(r.TaskID)]; ok {
				out.SkillTitles = skillTitles(pkg.View.SkillGraph, task)
			}
		}
	}
	if r.ChosenAt != nil {
		out.ChosenAt, out.ReasonCode = timestamppb.New(*r.ChosenAt), v1.ReasonCode(*r.ReasonCode)
	}
	return out
}

// skillTitles is the titles in graph of the skills the task trains: the primary
// skills of its items, each item's own or else the task's, each once, in the
// order of the items and of their lists — not primarySkills, which sorts them.
func skillTitles(graph *formatv0.SkillGraph, task formatv0.Task) []string {
	if graph == nil {
		return nil
	}
	seen := map[formatv0.SkillID]bool{}
	var out []string
	for _, item := range task.Items {
		primary := task.Skills.Primary
		if item.Skills != nil {
			primary = item.Skills.Primary
		}
		for _, id := range primary {
			skill, ok := graph.Skills[id]
			if !ok || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, string(skill.Title))
		}
	}
	return out
}

// errToken is a page token this service did not give.
var errToken = errors.New("learning: not a page token of the progress")

// tokenOf is the page token of a cursor: opaque to app, which gives it back as
// it got it.
func tokenOf(c store.Cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.StartedAt.UnixMicro(), 10) + "/" + c.ID))
}

// lastMicros is the last microsecond of the year 9999, the last a Timestamp of
// protobuf holds, in which the service gives an attempt's beginning.
var lastMicros = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro() - 1

// cursorOf is the cursor of a page token, nil for the first page. An attempt
// begins by the service's clock, between 1970 and the year 9999: a time out of
// them is no token the service gave, and one before 4713 BC the database would
// not take.
func cursorOf(token string) (*store.Cursor, error) {
	if token == "" {
		return nil, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, errToken
	}
	at, id, ok := strings.Cut(string(data), "/")
	micros, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || micros < 0 || micros > lastMicros || !store.CanonicalID(id) {
		return nil, errToken
	}
	return &store.Cursor{StartedAt: time.UnixMicro(micros).UTC(), ID: id}, nil
}

// essayRecords is the submissions of an essay in the progress, in order: how
// each ended, and beside feedback the mark of each criterion by its number,
// once the attempt is closed — the essay finished, or its rewriting abandoned
// —, since an adult reads the marks then.
func essayRecords(essays []store.EssaySubmission, closed bool) []*v1.EssayRecord {
	var out []*v1.EssayRecord
	for _, e := range essays {
		r := &v1.EssayRecord{SubmittedAt: timestamppb.New(e.SubmittedAt), End: submissionEnds[e.End]}
		if closed {
			for _, m := range e.Marks {
				r.CriterionMarks = append(r.CriterionMarks, criterionMarks[m])
			}
		}
		out = append(out, r)
	}
	return out
}
