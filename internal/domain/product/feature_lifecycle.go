package product

import (
	"fmt"
	"strings"
	"time"

	commanddomain "github.com/domainry/domainry-delivery/internal/domain/command"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
)

func openFeatureDiscovery(product *Product, command Command, now time.Time) error {
	var payload struct {
		FeatureID string `json:"feature_id"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	if strings.TrimSpace(payload.FeatureID) == "" {
		return Invalid("feature_identity_incomplete")
	}
	// Messages and attachments must be able to address the exact draft ID.
	if !conversation.ValidID(payload.FeatureID) {
		return Invalid("feature_id_invalid")
	}
	if FindFeature(product, payload.FeatureID) != nil {
		return Invalid("feature_id_duplicate")
	}
	code := nextFeatureCode(product)
	product.Features = append(product.Features, Feature{
		ID:     payload.FeatureID,
		Code:   code,
		Status: FeatureDraft,
		Draft: &FeatureDraftState{
			Version:                 1,
			BaselineProductRevision: product.CurrentDefinitionRevision,
			Discovery:               normalizeFeatureDiscovery(FeatureDiscovery{}),
			Specification:           normalizeFeatureSpecification(FeatureSpecification{}),
			Decisions:               []FeatureDecision{},
			Readiness: FeatureReadiness{
				Status:           "discovering",
				BlockingSections: []string{"intent", "scenario", "scope", "authorization", "acceptance"},
				BlockingIssues:   []string{},
			},
			Sources:   []FeatureSource{},
			UpdatedBy: command.Actor.ID,
			UpdatedAt: now,
		},
		Revisions: []FeatureRevision{},
		CreatedAt: now,
		UpdatedAt: now,
	})
	return nil
}

func nextFeatureCode(product *Product) string {
	used := make(map[string]bool, len(product.Features))
	for _, feature := range product.Features {
		used[feature.Code] = true
	}
	for number := 1; ; number++ {
		code := fmt.Sprintf("F-%03d", number)
		if !used[code] {
			return code
		}
	}
}

func replaceFeatureDiscovery(product *Product, command Command, now time.Time) error {
	var payload struct {
		FeatureID               string                 `json:"feature_id"`
		Code                    string                 `json:"code"`
		Title                   string                 `json:"title"`
		Summary                 string                 `json:"summary"`
		Priority                string                 `json:"priority"`
		BaselineProductRevision uint64                 `json:"baseline_product_revision"`
		Discovery               FeatureDiscovery       `json:"discovery"`
		Specification           FeatureSpecification   `json:"specification"`
		SourceCoverage          *FeatureSourceCoverage `json:"source_coverage"`
		Decisions               []FeatureDecision      `json:"decisions"`
		Source                  FeatureSource          `json:"source"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.Code = strings.TrimSpace(payload.Code)
	payload.Title = strings.TrimSpace(payload.Title)
	payload.Summary = strings.TrimSpace(payload.Summary)
	payload.Priority = strings.TrimSpace(payload.Priority)
	payload.Discovery = normalizeFeatureDiscovery(payload.Discovery)
	payload.Specification = normalizeFeatureSpecification(payload.Specification)
	payload.SourceCoverage = normalizeFeatureSourceCoverage(payload.SourceCoverage)
	payload.Decisions = normalizeFeatureDecisions(payload.Decisions)
	payload.Source = normalizeFeatureSource(payload.Source)
	if strings.TrimSpace(payload.FeatureID) == "" || payload.Code == "" {
		return Invalid("feature_identity_incomplete")
	}
	if !conversation.ValidID(payload.FeatureID) {
		return Invalid("feature_id_invalid")
	}
	if payload.BaselineProductRevision == 0 || payload.BaselineProductRevision != product.CurrentDefinitionRevision {
		return Invalid("feature_baseline_stale")
	}
	if err := validateFeatureSource(payload.Source); err != nil {
		return err
	}
	if err := validateFeatureDiscovery(payload.Discovery); err != nil {
		return err
	}
	if err := validateFeatureDecisions(payload.Decisions); err != nil {
		return err
	}
	if err := validateFeatureDiscoveryReferences(payload.Discovery, payload.Decisions); err != nil {
		return err
	}
	if err := validateCurrentFeatureSourceDecisions(payload.Source, payload.Decisions); err != nil {
		return err
	}
	feature := FindFeature(product, payload.FeatureID)
	sourceCoverageRequired := featureSourceRequiresCoverage(payload.Source)
	if feature != nil && feature.Draft != nil {
		for _, source := range feature.Draft.Sources {
			sourceCoverageRequired = sourceCoverageRequired || featureSourceRequiresCoverage(source)
		}
	}
	if sourceCoverageRequired && payload.SourceCoverage == nil {
		return Invalid("feature_source_coverage_required")
	}
	nextQuestion := selectNextFeatureQuestion(payload.Discovery.OpenQuestions)
	readiness, err := assessFeatureReadiness(payload.Title, payload.Summary, payload.Discovery, payload.Specification, payload.SourceCoverage, payload.Decisions, nextQuestion, featureAuthorizationPolicyFor(product, payload.FeatureID))
	if err != nil {
		return err
	}
	sourceReconstructionInProgress := payload.SourceCoverage != nil && payload.SourceCoverage.Status == "incomplete"
	if readiness.Status != "ready" && nextQuestion == "" && !sourceReconstructionInProgress {
		return Invalid("feature_next_question_required")
	}
	sources := []FeatureSource{}
	if feature != nil && feature.Draft != nil {
		sources = clone(feature.Draft.Sources)
	}
	sources = appendFeatureSource(sources, payload.Source)
	sources = reconcileFeatureSourceDecisions(sources, payload.Decisions)
	if err := validateFeatureLineageReferences(payload.Discovery, payload.Specification, payload.SourceCoverage, payload.Decisions, sources); err != nil {
		return err
	}
	if feature == nil {
		for index := range product.Features {
			if product.Features[index].Code == payload.Code {
				return Invalid("feature_code_duplicate")
			}
		}
		product.Features = append(product.Features, Feature{
			ID: payload.FeatureID, Code: payload.Code, Status: FeatureDraft, Revisions: []FeatureRevision{}, CreatedAt: now,
		})
		feature = &product.Features[len(product.Features)-1]
	} else if feature.Status != FeatureDraft {
		return Invalid("feature_locked")
	} else if feature.Code != payload.Code {
		return Invalid("feature_code_immutable")
	}
	draftVersion := uint64(1)
	if feature.Draft != nil {
		draftVersion = feature.Draft.Version + 1
	}
	feature.Draft = &FeatureDraftState{
		Version: draftVersion, Title: payload.Title, Summary: payload.Summary, Priority: payload.Priority,
		BaselineProductRevision: payload.BaselineProductRevision, Discovery: clone(payload.Discovery),
		Specification: clone(payload.Specification), SourceCoverage: clone(payload.SourceCoverage), Decisions: clone(payload.Decisions), Readiness: readiness,
		NextQuestion: nextQuestion, Sources: sources, UpdatedBy: command.Actor.ID, UpdatedAt: now,
	}
	feature.Status = FeatureDraft
	feature.UpdatedAt = now
	return nil
}

func featureSourceRequiresCoverage(source FeatureSource) bool {
	for _, sourceID := range source.SourceIDs {
		if strings.HasPrefix(sourceID, "source://workspace-snapshot/") {
			return true
		}
	}
	return false
}

func deleteFeature(product *Product, command Command) error {
	var payload struct {
		FeatureID string `json:"feature_id"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.FeatureID = strings.TrimSpace(payload.FeatureID)
	if payload.FeatureID == "" {
		return Invalid("feature_identity_incomplete")
	}
	for index := range product.Features {
		feature := &product.Features[index]
		if feature.ID != payload.FeatureID {
			continue
		}
		if feature.Status != FeatureDraft || feature.Draft == nil {
			return Invalid("feature_not_draft")
		}
		product.Features = append(product.Features[:index], product.Features[index+1:]...)
		return nil
	}
	return NotFound("Feature", payload.FeatureID)
}

func featureAuthorizationPolicyFor(product *Product, _ string) featureAuthorizationPolicy {
	knownRoleIDs := map[string]bool{}
	if len(product.Revisions) > 0 {
		for _, role := range product.Revisions[len(product.Revisions)-1].Definition.Access.Roles {
			knownRoleIDs[role.ID] = true
		}
	}
	mode := "feature_delta"
	if len(knownRoleIDs) == 0 {
		mode = "establish_baseline"
	}
	return featureAuthorizationPolicy{Mode: mode, KnownRoleIDs: knownRoleIDs}
}

func confirmFeature(product *Product, command Command, now time.Time) error {
	var payload struct {
		FeatureID    string `json:"feature_id"`
		DraftVersion uint64 `json:"draft_version"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	feature := FindFeature(product, strings.TrimSpace(payload.FeatureID))
	if feature == nil {
		return NotFound("Feature", payload.FeatureID)
	}
	if feature.Status != FeatureDraft || feature.Draft == nil {
		return Invalid("feature_not_draft")
	}
	if payload.DraftVersion == 0 || payload.DraftVersion != feature.Draft.Version {
		return Invalid("feature_draft_stale")
	}
	draft := feature.Draft
	if featureDraftRequiresSourceCoverage(draft) && draft.SourceCoverage == nil {
		return Invalid("feature_source_coverage_required")
	}
	if draft.BaselineProductRevision != product.CurrentDefinitionRevision || draft.BaselineProductRevision != product.CurrentReleaseRevision {
		return Invalid("feature_baseline_stale")
	}
	if draft.Readiness.Status != "ready" || len(draft.Readiness.BlockingSections) > 0 || len(draft.Readiness.BlockingIssues) > 0 {
		return Invalid("feature_specification_incomplete")
	}
	number := feature.CurrentRevision + 1
	feature.Revisions = append(feature.Revisions, FeatureRevision{
		Number: number, Title: draft.Title, Summary: draft.Summary, Priority: draft.Priority,
		BaselineProductRevision: draft.BaselineProductRevision, Discovery: clone(draft.Discovery),
		Specification: clone(draft.Specification), Decisions: clone(draft.Decisions),
		SourceCoverage: clone(draft.SourceCoverage),
		Readiness:      clone(draft.Readiness), Sources: clone(draft.Sources),
		CreatedBy: command.Actor.ID, CreatedAt: now,
	})
	feature.CurrentRevision = number
	feature.ConfirmedRevision = number
	feature.DeliverySequence = nextDeliverySequence(product)
	feature.QueuedAt = &now
	feature.Draft = nil
	feature.Status = FeatureConfirmed
	feature.UpdatedAt = now
	return nil
}

func rebaseFeature(product *Product, command Command, now time.Time) error {
	payload, err := decodeProductFeaturePayload(command)
	if err != nil {
		return err
	}
	feature, revision, err := productFeatureRevision(product, payload)
	if err != nil {
		return err
	}
	if feature.Status != FeatureConfirmed || feature.ConfirmedRevision != payload.FeatureRevision {
		return Invalid("feature_not_confirmed")
	}
	if product.CurrentDefinitionRevision != product.CurrentReleaseRevision {
		return Invalid("product_baseline_unreleased")
	}
	if revision.BaselineProductRevision == product.CurrentDefinitionRevision {
		return Invalid("feature_baseline_current")
	}
	feature.Draft = &FeatureDraftState{
		Version:                 1,
		Title:                   revision.Title,
		Summary:                 revision.Summary,
		Priority:                revision.Priority,
		BaselineProductRevision: product.CurrentDefinitionRevision,
		Discovery:               clone(revision.Discovery),
		Specification:           clone(revision.Specification),
		SourceCoverage:          clone(revision.SourceCoverage),
		Decisions:               clone(revision.Decisions),
		Readiness: FeatureReadiness{
			Status:           "shaping",
			BlockingSections: []string{},
			BlockingIssues:   []string{"product_baseline_changed"},
		},
		Sources:   clone(revision.Sources),
		UpdatedBy: command.Actor.ID,
		UpdatedAt: now,
	}
	feature.Status = FeatureDraft
	feature.ConfirmedRevision = 0
	feature.DeliverySequence = 0
	feature.QueuedAt = nil
	feature.UpdatedAt = now
	return nil
}

type productFeaturePayload struct {
	FeatureID       string `json:"feature_id"`
	FeatureRevision uint64 `json:"feature_revision"`
	DeliveryRunID   string `json:"delivery_run_id,omitempty"`
	ReleaseID       string `json:"release_id,omitempty"`
}

func decodeProductFeaturePayload(command Command) (productFeaturePayload, error) {
	var payload productFeaturePayload
	err := decode(command.Payload, &payload)
	if err != nil {
		return productFeaturePayload{}, err
	}
	return payload, nil
}

func productFeatureRevision(product *Product, payload productFeaturePayload) (*Feature, *FeatureRevision, error) {
	feature := FindFeature(product, strings.TrimSpace(payload.FeatureID))
	if feature == nil {
		return nil, nil, NotFound("Feature", payload.FeatureID)
	}
	if payload.FeatureRevision == 0 || payload.FeatureRevision != feature.CurrentRevision {
		return nil, nil, Invalid("feature_revision_stale")
	}
	if len(feature.Revisions) == 0 || feature.Revisions[len(feature.Revisions)-1].Number != payload.FeatureRevision {
		return nil, nil, Invalid("feature_revision_missing")
	}
	return feature, &feature.Revisions[len(feature.Revisions)-1], nil
}

func ProductProjectionFor(product Product) ProductProjection {
	product = clone(product)
	for index := range product.Features {
		draft := product.Features[index].Draft
		if draft == nil || !featureDraftRequiresSourceCoverage(draft) || draft.SourceCoverage != nil {
			continue
		}
		draft.Readiness.Status = "shaping"
		hasSourceCoverageBlocker := false
		for _, blocker := range draft.Readiness.BlockingSections {
			hasSourceCoverageBlocker = hasSourceCoverageBlocker || blocker == "source_coverage"
		}
		if !hasSourceCoverageBlocker {
			draft.Readiness.BlockingSections = append(draft.Readiness.BlockingSections, "source_coverage")
		}
	}
	actions := make([]AvailableAction, 0)
	add := func(command, targetID string) {
		actions = append(actions, catalogAction(command, targetID))
	}
	if product.Status != ProductArchived {
		add(commandFeatureDiscoveryOpen, "")
		add(commandFeatureDiscoveryReplace, "")
		switch product.Engineering.Status {
		case EngineeringPreparationQueued:
			if len(confirmedFoundationScope(&product)) > 0 {
				add(commandProductEngineeringPrepareStart, product.ID)
			}
		case EngineeringPreparing:
			add(commandProductEngineeringPrepareFinish, product.ID)
		case EngineeringFoundationPending:
			add(commandProductFoundationStart, product.ID)
		case EngineeringFoundationInstalling:
			add(commandProductFoundationFinish, product.ID)
			add(commandProductFoundationFail, product.ID)
		case EngineeringReady:
		}
		nextDelivery := NextFeatureForDelivery(&product)
		for _, feature := range product.Features {
			switch feature.Status {
			case FeatureDraft:
				add(commandFeatureDelete, feature.ID)
				if feature.Draft != nil && feature.Draft.Readiness.Status == "ready" {
					add(commandFeatureConfirm, feature.ID)
				}
			case FeatureConfirmed:
				if product.Engineering.Status == EngineeringReady && nextDelivery != nil && nextDelivery.ID == feature.ID {
					if len(feature.Revisions) == 0 {
						continue
					}
					baseline := feature.Revisions[len(feature.Revisions)-1].BaselineProductRevision
					if baseline == product.CurrentDefinitionRevision && baseline == product.CurrentReleaseRevision {
						add(commandFeatureDelivery, feature.ID)
					} else if product.CurrentDefinitionRevision == product.CurrentReleaseRevision {
						add(commandFeatureRebase, feature.ID)
					}
				}
			case FeatureDelivering:
			case FeatureInstalled:
			}
		}
		add(commandProductDelete, product.ID)
	} else {
		add(commandProductRestore, product.ID)
	}
	return ProductProjection{Product: product, AvailableActions: actions}
}

func featureDraftRequiresSourceCoverage(draft *FeatureDraftState) bool {
	for _, source := range draft.Sources {
		if featureSourceRequiresCoverage(source) {
			return true
		}
	}
	return false
}

func nextDeliverySequence(product *Product) uint64 {
	var highest uint64
	for _, feature := range product.Features {
		if feature.DeliverySequence > highest {
			highest = feature.DeliverySequence
		}
	}
	return highest + 1
}

func NextFeatureForDelivery(product *Product) *Feature {
	for index := range product.Features {
		if product.Features[index].Status == FeatureDelivering {
			return nil
		}
	}
	var next *Feature
	for index := range product.Features {
		feature := &product.Features[index]
		if feature.Status != FeatureConfirmed || feature.DeliverySequence == 0 {
			continue
		}
		if next == nil || feature.DeliverySequence < next.DeliverySequence {
			next = feature
		}
	}
	return next
}

func ProductAgentContextFor(product Product) ProductAgentContext {
	projection := ProductProjectionFor(product)
	actions := make([]AvailableAction, 0)
	commands := make([]string, 0)
	seen := map[string]bool{}
	for _, action := range projection.AvailableActions {
		if action.ActorKind != ActorAgent {
			continue
		}
		actions = append(actions, action)
		if !seen[action.Command] {
			commands = append(commands, action.Command)
			seen[action.Command] = true
		}
	}
	return ProductAgentContext{
		Product: projection.Product, AllowedAgentCommands: commands, AvailableActions: actions,
		HumanOnlyCommands: commanddomain.KeysFor(commanddomain.TargetProduct, ActorHuman), SystemOnlyCommands: commanddomain.KeysFor(commanddomain.TargetProduct, ActorSystem),
		SourcePolicy: "Product engineering initialization is outside the business Feature lifecycle and is never represented as a synthetic requirement. Its frontend phase creates the industry-informed design contract, sign-in presentation, responsive shell, and real build. Its one-time foundation phase installs a signed Go source foundation around the single backend/model.json and verifies the exact Application Delivery, release, package, model, verified source snapshot, local check, and Identity baseline evidence. Plane is not used again after this installation. Feature discovery must distinguish sourced evidence, PM inference, assumptions, conflicts, options, and human decisions. Delivery ranks candidate questions and freezes all contributing Conversation, Run, source, and decision references only when the Product owner confirms the Feature. Product-wide facts belong to ProductDefinition; a Feature records only the business delta. Business implementation belongs to a DeliveryRun owned by RD, QA, and OP.",
	}
}
