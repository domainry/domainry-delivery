package deliveryrun

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	commanddomain "github.com/domainry/domainry-delivery/internal/domain/command"
)

const (
	commandProductRevisionRecord = commanddomain.ProductRevisionRecord
	commandReleaseChecksReplace  = commanddomain.ReleaseChecksReplace
	commandReleaseCheckRecord    = commanddomain.ReleaseCheckRecord
	commandReleasePrepare        = commanddomain.ReleasePrepare
	commandReleaseReissue        = commanddomain.ReleaseReissue
	commandReleaseApprove        = commanddomain.ReleaseApprove
	commandReleaseDeployResult   = commanddomain.ReleaseDeployResult
	commandReleaseReconcile      = commanddomain.ReleaseReconcile
)

var sha256ValuePattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Apply(run *DeliveryRun, command Command, now time.Time) error {
	if runIsLive(run) && command.Type != commandReleaseDeployResult {
		return Invalid("delivery_run_live")
	}
	if err := validateCommandActor(command, CommandTargetDeliveryRun); err != nil {
		return err
	}
	if command.Actor.Kind == ActorHuman {
		if err := authorizeHumanCommand(run, command); err != nil {
			return err
		}
	}
	if handled, err := applyDeliveryUnitCommand(run, command, now); handled {
		if err != nil {
			return err
		}
		ensureAcceptanceReview(run, command.Actor, now)
		run.Stage = DeriveStage(run)
		run.UpdatedAt = now
		return nil
	}

	var err error
	switch command.Type {
	case commandProductRevisionRecord:
		err = recordExecutableRevision(run, command, now)
	case commandQualityRecord:
		err = recordQuality(run, command, now)
	case commandAcceptanceEnvironmentReady:
		err = recordAcceptanceEnvironment(run, command, now)
	case commandAcceptanceBugReport:
		err = reportAcceptanceBug(run, command, now)
	case commandAcceptanceBugTriage:
		err = triageAcceptanceBug(run, command, now)
	case commandAcceptanceBugFixReady:
		err = markAcceptanceBugReady(run, command, now)
	case commandAcceptanceBugResolve:
		err = resolveAcceptanceBug(run, command, now)
	case commandAcceptanceBugReopen:
		err = reopenAcceptanceBug(run, command, now)
	case commandAcceptanceConfirm:
		err = confirmAcceptance(run, command, now)
	case commandReleaseChecksReplace:
		err = replaceReleaseChecks(run, command, now)
	case commandReleaseCheckRecord:
		err = recordReleaseCheck(run, command, now)
	case commandReleasePrepare:
		err = prepareRelease(run, command, now)
	case commandReleaseReissue:
		err = reissueRelease(run, command, now)
	case commandReleaseApprove:
		err = approveRelease(run, command, now)
	case commandReleaseDeployResult:
		err = recordDeployment(run, command, now)
	case commandReleaseReconcile:
		err = reconcileDeployment(run, command, now)
	default:
		err = Invalid("command_unknown")
	}
	if err != nil {
		return err
	}
	ensureAcceptanceReview(run, command.Actor, now)
	run.Stage = DeriveStage(run)
	run.UpdatedAt = now
	return nil
}

func recordExecutableRevision(run *DeliveryRun, command Command, now time.Time) error {
	if !canRecordExecutableRevision(run) {
		return Invalid("product_revision_record_not_allowed")
	}
	var payload struct {
		Content      ProductRevisionContent `json:"content"`
		EvidenceRef  string                 `json:"evidence_ref"`
		CodeRevision string                 `json:"code_revision"`
		ModelSHA256  string                 `json:"model_sha256"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.Content.Story.Title = strings.TrimSpace(payload.Content.Story.Title)
	payload.Content.Story.Summary = strings.TrimSpace(payload.Content.Story.Summary)
	payload.Content.Story.Narrative = strings.TrimSpace(payload.Content.Story.Narrative)
	payload.Content.Definition = normalizeProductDefinition(payload.Content.Definition)
	payload.EvidenceRef = strings.TrimSpace(payload.EvidenceRef)
	payload.CodeRevision = strings.TrimSpace(payload.CodeRevision)
	payload.ModelSHA256 = strings.ToLower(strings.TrimSpace(payload.ModelSHA256))
	verifiedRevision, ready := verifiedJourneyRevision(run)
	if !ready || payload.CodeRevision != verifiedRevision || !evidenceRefsMatchRevision([]string{payload.EvidenceRef}, verifiedRevision) || !sha256ValuePattern.MatchString(payload.ModelSHA256) || !deliveryUnitsMatchModelHash(run, payload.ModelSHA256) {
		return Invalid("product_revision_evidence_invalid")
	}
	if err := validateProductRevisionContent(payload.Content, true); err != nil {
		return err
	}
	baseRevision := run.Feature.BaselineProductRevision
	if baseRevision == 0 || baseRevision != run.Product.ProductRevision || run.Feature.Source.ProductRevision != baseRevision {
		return Invalid("product_revision_baseline_invalid")
	}
	baseRevision = executableRevisionBase(run, payload.CodeRevision)
	requiredTestCaseIDs := requiredQualityCaseIDs(run, payload.CodeRevision)
	// The registration event identifies this build even when a repair restores
	// identical source, model and product version within the same clock tick.
	buildID := appendActivity(run, command.Actor, "product_revision_recorded", fmt.Sprintf("ProductRevision R%d recorded", baseRevision+1), payload.EvidenceRef, now)
	run.ExecutableRevision = &ExecutableProductRevision{
		BuildID:      buildID,
		BaseRevision: baseRevision, TargetRevision: baseRevision + 1,
		Content: clone(payload.Content), EvidenceRef: payload.EvidenceRef,
		CodeRevision: payload.CodeRevision, ModelSHA256: payload.ModelSHA256,
		RequiredTestCaseIDs: requiredTestCaseIDs,
		RecordedBy:          command.Actor.ID, RecordedAt: now,
	}
	return nil
}

func deliveryUnitsMatchModelHash(run *DeliveryRun, modelSHA256 string) bool {
	for _, unit := range run.DeliveryUnits {
		if unit.VerificationEvidence == nil || strings.ToLower(strings.TrimSpace(unit.VerificationEvidence.ModelSHA256)) != modelSHA256 {
			return false
		}
	}
	return len(run.DeliveryUnits) > 0
}

func canRecordExecutableRevision(run *DeliveryRun) bool {
	if activeRelease(run) {
		return false
	}
	revision, ready := verifiedJourneyRevision(run)
	if !ready {
		return false
	}
	if run.ExecutableRevision == nil {
		return true
	}
	if run.ExecutableRevision.BaseRevision != executableRevisionBase(run, revision) {
		return true
	}
	return run.ExecutableRevision.CodeRevision != revision
}

func replaceReleaseChecks(run *DeliveryRun, command Command, now time.Time) error {
	if run.Stage != StageRelease {
		return Invalid("release_checks_stage_invalid")
	}
	if activeRelease(run) {
		return Invalid("release_checks_locked")
	}
	var payload struct {
		EnvironmentRef string `json:"environment_ref"`
		Checks         []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Required bool   `json:"required"`
		} `json:"checks"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.EnvironmentRef = strings.TrimSpace(payload.EnvironmentRef)
	if payload.EnvironmentRef == "" {
		return Invalid("environment_ref_required")
	}
	if len(payload.Checks) == 0 {
		return Invalid("release_checks_empty")
	}
	seen := map[string]bool{}
	checks := make([]ReleaseCheck, 0, len(payload.Checks))
	for _, input := range payload.Checks {
		input.ID = strings.TrimSpace(input.ID)
		input.Title = strings.TrimSpace(input.Title)
		if input.ID == "" || input.Title == "" {
			return Invalid("release_check_incomplete")
		}
		if seen[input.ID] {
			return Invalid("release_check_duplicate")
		}
		seen[input.ID] = true
		checks = append(checks, ReleaseCheck{ID: input.ID, Title: input.Title, EnvironmentRef: payload.EnvironmentRef, Required: input.Required, Status: ReleaseCheckPending, EvidenceRefs: []string{}})
	}
	run.ReleaseChecks = checks
	appendActivity(run, command.Actor, "release_checks_replaced", "Release checks recorded", fmt.Sprintf("%d ReleaseChecks are awaiting execution.", len(checks)), now)
	return nil
}

func recordReleaseCheck(run *DeliveryRun, command Command, now time.Time) error {
	if run.Stage != StageRelease {
		return Invalid("release_checks_stage_invalid")
	}
	if activeRelease(run) {
		return Invalid("release_checks_locked")
	}
	var payload struct {
		CheckID      string             `json:"check_id"`
		Status       ReleaseCheckStatus `json:"status"`
		Note         string             `json:"note"`
		EvidenceRefs []string           `json:"evidence_refs"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	check := findReleaseCheck(run, strings.TrimSpace(payload.CheckID))
	if check == nil {
		return NotFound("ReleaseCheck", payload.CheckID)
	}
	payload.Note = strings.TrimSpace(payload.Note)
	payload.EvidenceRefs = cleanStrings(payload.EvidenceRefs)
	if payload.Status != ReleaseCheckPassed && payload.Status != ReleaseCheckFailed {
		return Invalid("release_check_status_invalid")
	}
	revision, ready := verifiedJourneyRevision(run)
	if payload.Note == "" || !ready || !evidenceRefsMatchRevision(payload.EvidenceRefs, revision) {
		return Invalid("release_check_evidence_missing")
	}
	check.Status, check.Note, check.EvidenceRefs = payload.Status, payload.Note, payload.EvidenceRefs
	check.UpdatedBy, check.UpdatedAt = command.Actor.ID, &now
	appendActivity(run, command.Actor, "release_check_recorded", check.ID+" release check recorded", payload.Note, now)
	return nil
}

func approveRelease(run *DeliveryRun, command Command, now time.Time) error {
	var payload struct {
		ReleaseID string `json:"release_id"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	release, err := run.releaseForCommand(payload.ReleaseID)
	if err != nil {
		return err
	}
	if release.Status != ReleaseDraft {
		return Invalid("release_not_draft")
	}
	if err := ensureReleaseStillValid(run, release); err != nil {
		return err
	}
	release.Status, release.ApprovedBy, release.ApprovedAt = ReleaseApproved, command.Actor.ID, &now
	appendActivity(run, command.Actor, "release_approved", release.ID+" approved", "The release owner confirmed the exact ProductRevision and evidence.", now)
	return nil
}

func DeriveStage(run *DeliveryRun) Stage {
	if release := run.currentRelease(); release != nil && release.Status == ReleaseLive {
		return StageLive
	}
	return deriveStage(run)
}

func runIsLive(run *DeliveryRun) bool {
	return DeriveStage(run) == StageLive
}

func allRequiredReleaseChecksPass(run *DeliveryRun) bool {
	if len(run.ReleaseChecks) == 0 {
		return false
	}
	for _, check := range run.ReleaseChecks {
		if check.Required && check.Status != ReleaseCheckPassed {
			return false
		}
	}
	return true
}

func authorizeHumanCommand(run *DeliveryRun, command Command) error {
	requiredRole := ""
	switch command.Type {
	case commandReleasePrepare:
		requiredRole = RoleProductOwner
	case commandAcceptanceBugReport, commandAcceptanceBugResolve, commandAcceptanceBugReopen, commandAcceptanceConfirm:
		requiredRole = RoleBusinessAcceptor
	case commandReleaseApprove, commandReleaseReconcile:
		requiredRole = RoleReleaseApprover
	default:
		return nil
	}
	for _, member := range run.Members {
		if member.ID == command.Actor.ID && contains(member.Roles, requiredRole) {
			return nil
		}
	}
	return Forbidden("actor_unauthorized")
}

func AgentContextFor(run DeliveryRun) AgentContext {
	projection := ProjectionFor(run)
	// Verification evidence belongs to the read model and is intentionally
	// omitted from the bounded Agent context.
	run.DeliveryUnits = append([]DeliveryUnit(nil), run.DeliveryUnits...)
	for index := range run.DeliveryUnits {
		run.DeliveryUnits[index].VerificationEvidence = nil
	}
	available := make([]AvailableAction, 0)
	commands := make([]string, 0)
	seen := map[string]bool{}
	for _, action := range projection.Workflow.AvailableActions {
		if action.ActorKind != ActorAgent {
			continue
		}
		available = append(available, action)
		if !seen[action.Command] {
			commands = append(commands, action.Command)
			seen[action.Command] = true
		}
	}
	return AgentContext{
		DeliveryRun: run, AllowedAgentCommands: commands, AvailableActions: available,
		HumanOnlyCommands:  commanddomain.KeysFor(commanddomain.TargetDeliveryRun, ActorHuman),
		SystemOnlyCommands: commanddomain.KeysFor(commanddomain.TargetDeliveryRun, ActorSystem),
		SourcePolicy:       "DeliveryUnits preserve the confirmed Feature source, validate backend/model.json through Runtime, record typed Plane guide evidence, and bind ProductRevision, QA, acceptance, release, and deployment to one exact Git revision.",
	}
}

func appendActivity(run *DeliveryRun, actor Actor, kind, title, detail string, now time.Time) string {
	id := newID("event")
	run.Activity = append(run.Activity, ActivityEvent{ID: id, Kind: kind, Title: title, Detail: detail, ActorID: actor.ID, OccurredAt: now})
	return id
}

func validResult(result CheckResult, blocked bool) bool {
	return result == ResultPass || result == ResultFail || (blocked && result == ResultBlocked)
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
