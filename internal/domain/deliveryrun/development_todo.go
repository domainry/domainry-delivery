package deliveryrun

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

var orderedDevelopmentPhases = []DeliveryUnitPhase{
	DeliveryUnitImplementation,
	DeliveryUnitVerification,
}

func newDevelopmentTodos(unitID string) []DevelopmentTodo {
	todos := make([]DevelopmentTodo, 0, len(orderedDevelopmentPhases))
	for index, phase := range orderedDevelopmentPhases {
		status := DevelopmentTodoNotStarted
		if index == 0 {
			status = DevelopmentTodoInProgress
		}
		workItem := DevelopmentPhaseWorkItem{
			ID:       fmt.Sprintf("%s:phase:%s", unitID, phase),
			Phase:    phase,
			Status:   status,
			Evidence: []DevelopmentTodoEvidence{},
		}
		todos = append(todos, DevelopmentTodo{
			ID:             workItem.ID,
			Sequence:       index + 1,
			Category:       "development_phase",
			SourceKind:     "delivery_phase",
			SourceID:       string(phase),
			Title:          string(phase),
			Detail:         string(phase),
			Status:         status,
			PhaseWorkItems: []DevelopmentPhaseWorkItem{workItem},
		})
	}
	return todos
}

func existingSourceVerificationTodos(unitID string) []DevelopmentTodo {
	phases := []DeliveryUnitPhase{DeliveryUnitVerification}
	todos := make([]DevelopmentTodo, 0, len(phases))
	for index, phase := range phases {
		status := DevelopmentTodoNotStarted
		if index == 0 {
			status = DevelopmentTodoInProgress
		}
		workItem := DevelopmentPhaseWorkItem{
			ID: fmt.Sprintf("%s:phase:%s", unitID, phase), Phase: phase,
			Status: status, Evidence: []DevelopmentTodoEvidence{},
		}
		todos = append(todos, DevelopmentTodo{
			ID: workItem.ID, Sequence: index + 1, Category: "source_verification",
			SourceKind: "existing_source_phase", SourceID: string(phase),
			Title: string(phase), Detail: string(phase), Status: status,
			PhaseWorkItems: []DevelopmentPhaseWorkItem{workItem},
		})
	}
	return todos
}

func developmentPhaseOrder(phase DeliveryUnitPhase) int {
	for index, candidate := range orderedDevelopmentPhases {
		if candidate == phase {
			return index
		}
	}
	return len(orderedDevelopmentPhases)
}

func completeDevelopmentPhaseWorkItems(unit *DeliveryUnit, gate DeliveryGateResult) {
	complete := func(workItem *DevelopmentPhaseWorkItem) {
		if workItem.Phase != gate.Phase || workItem.Status == DevelopmentTodoCompleted {
			return
		}
		workItem.Status = DevelopmentTodoCompleted
		workItem.Evidence = append(workItem.Evidence, DevelopmentTodoEvidence{
			Status: gate.Status, GitRevision: gate.GitRevision, Summary: gate.Summary,
			EvidenceRefs: clone(gate.EvidenceRefs), Diagnostics: clone(gate.Diagnostics), BackendGuide: clone(gate.BackendGuide), RecordedBy: gate.RecordedBy, RecordedAt: gate.RecordedAt,
		})
	}
	for index := range unit.DevelopmentRepairItems {
		complete(&unit.DevelopmentRepairItems[index].DevelopmentPhaseWorkItem)
	}
	for todoIndex := range unit.DevelopmentTodos {
		for workItemIndex := range unit.DevelopmentTodos[todoIndex].PhaseWorkItems {
			complete(&unit.DevelopmentTodos[todoIndex].PhaseWorkItems[workItemIndex])
		}
	}
	syncDevelopmentTodoStatuses(unit)
}

type developmentRepairTarget struct {
	Phase      DeliveryUnitPhase
	SourceKind string
	SourceID   string
	Title      string
	Detail     string
}

// Both verification and deployment use the same NUL-separated task identity.
func (d *GateDiagnostic) normalizeRepair() bool {
	d.Code = strings.TrimSpace(d.Code)
	d.Severity = strings.TrimSpace(d.Severity)
	d.Path = strings.TrimSpace(d.Path)
	d.Message = strings.TrimSpace(d.Message)
	d.Owner = strings.TrimSpace(d.Owner)
	d.Category = strings.TrimSpace(d.Category)
	d.Remediation = strings.TrimSpace(d.Remediation)
	return d.Severity == "error" && d.Code != "" && len(d.Code) <= 128 && !strings.ContainsRune(d.Code, 0) &&
		d.Category != "" && len(d.Category) <= 128 && !strings.ContainsRune(d.Category, 0) &&
		d.Path != "" && len(d.Path) <= 1024 && !strings.ContainsRune(d.Path, 0) &&
		d.Owner != "" && len(d.Owner) <= 128 && d.Message != "" && len(d.Message) <= 2000 && len(d.Remediation) <= 2000
}

func (d GateDiagnostic) repairSourceID(failureOwner string) string {
	owner := d.Owner
	if !validDeliveryGapOwner(owner) {
		owner = failureOwner
	}
	key := strings.Join([]string{owner, d.Code, d.Category, d.Path}, "\x00")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

// Group only within this report. A later report replaces the open findings
// while the existing task keeps its ID and previous implementation evidence.
func repairTargetsFromDiagnostics(diagnostics []GateDiagnostic, failureOwner string) []developmentRepairTarget {
	targets := make([]developmentRepairTarget, 0, len(diagnostics))
	groups := make(map[string]*strings.Builder)
	seen := make(map[GateDiagnostic]bool, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if seen[diagnostic] {
			continue
		}
		seen[diagnostic] = true
		id := diagnostic.repairSourceID(failureOwner)
		detail := groups[id]
		if detail == nil {
			detail = new(strings.Builder)
			groups[id] = detail
			fmt.Fprintf(detail, "%s · %s", diagnostic.Code, diagnostic.Path)
			targets = append(targets, developmentRepairTarget{
				Phase: DeliveryUnitImplementation, SourceKind: "verification_gap", SourceID: id,
				Title: "Repair " + diagnostic.Category + " verification gap",
			})
		}
		fmt.Fprintf(detail, "\n\n[%s] %s", diagnostic.Owner, diagnostic.Message)
		if diagnostic.Remediation != "" {
			fmt.Fprintf(detail, "\n%s", diagnostic.Remediation)
		}
	}
	for i := range targets {
		targets[i].Detail = groups[targets[i].SourceID].String()
	}
	return targets
}

func reopenDevelopmentRepairTodos(unit *DeliveryUnit, phase DeliveryUnitPhase, targets []developmentRepairTarget) {
	for _, target := range targets {
		matched := false
		for index := range unit.DevelopmentRepairItems {
			repair := &unit.DevelopmentRepairItems[index]
			if repair.Phase != phase || repair.SourceKind != target.SourceKind || repair.SourceID != target.SourceID {
				continue
			}
			repair.Title = target.Title
			repair.Detail = target.Detail
			repair.Status = DevelopmentTodoNotStarted
			matched = true
			break
		}
		if matched {
			continue
		}
		unit.DevelopmentRepairItems = append(unit.DevelopmentRepairItems, DevelopmentRepairWorkItem{
			DevelopmentPhaseWorkItem: DevelopmentPhaseWorkItem{
				ID:       fmt.Sprintf("%s:repair:%s:%s:%s", unit.ID, phase, target.SourceKind, target.SourceID),
				Phase:    phase,
				Status:   DevelopmentTodoNotStarted,
				Evidence: []DevelopmentTodoEvidence{},
			},
			SourceKind: target.SourceKind,
			SourceID:   target.SourceID,
			Title:      target.Title,
			Detail:     target.Detail,
		})
	}
	syncDevelopmentWorkItemStatuses(unit)
}

func resetUnfinishedDevelopmentPhaseProgress(unit *DeliveryUnit, phases ...DeliveryUnitPhase) {
	reset := make(map[DeliveryUnitPhase]bool, len(phases))
	for _, phase := range phases {
		reset[phase] = true
	}
	for todoIndex := range unit.DevelopmentTodos {
		for workItemIndex := range unit.DevelopmentTodos[todoIndex].PhaseWorkItems {
			workItem := &unit.DevelopmentTodos[todoIndex].PhaseWorkItems[workItemIndex]
			if reset[workItem.Phase] && workItem.Status != DevelopmentTodoCompleted {
				workItem.Status = DevelopmentTodoNotStarted
			}
		}
	}
	syncDevelopmentTodoStatuses(unit)
}

func syncDevelopmentWorkItemStatuses(unit *DeliveryUnit) {
	if unit.Phase == DeliveryUnitComplete {
		for todoIndex := range unit.DevelopmentTodos {
			for workItemIndex := range unit.DevelopmentTodos[todoIndex].PhaseWorkItems {
				unit.DevelopmentTodos[todoIndex].PhaseWorkItems[workItemIndex].Status = DevelopmentTodoCompleted
			}
		}
		syncDevelopmentTodoStatuses(unit)
		return
	}
	for index := range unit.DevelopmentRepairItems {
		if unit.DevelopmentRepairItems[index].Phase != unit.Phase && unit.DevelopmentRepairItems[index].Status == DevelopmentTodoInProgress {
			unit.DevelopmentRepairItems[index].Status = DevelopmentTodoNotStarted
		}
	}
	for todoIndex := range unit.DevelopmentTodos {
		for workItemIndex := range unit.DevelopmentTodos[todoIndex].PhaseWorkItems {
			workItem := &unit.DevelopmentTodos[todoIndex].PhaseWorkItems[workItemIndex]
			if workItem.Phase != unit.Phase && workItem.Status == DevelopmentTodoInProgress {
				workItem.Status = DevelopmentTodoNotStarted
			}
		}
	}
	repairActive := false
	for index := range unit.DevelopmentRepairItems {
		workItem := &unit.DevelopmentRepairItems[index].DevelopmentPhaseWorkItem
		if workItem.Phase != unit.Phase || workItem.Status == DevelopmentTodoCompleted {
			continue
		}
		if !repairActive {
			workItem.Status = DevelopmentTodoInProgress
			repairActive = true
		} else {
			workItem.Status = DevelopmentTodoNotStarted
		}
	}
	for todoIndex := range unit.DevelopmentTodos {
		for workItemIndex := range unit.DevelopmentTodos[todoIndex].PhaseWorkItems {
			workItem := &unit.DevelopmentTodos[todoIndex].PhaseWorkItems[workItemIndex]
			if workItem.Phase == unit.Phase && workItem.Status != DevelopmentTodoCompleted {
				workItem.Status = DevelopmentTodoInProgress
			}
		}
	}
	syncDevelopmentTodoStatuses(unit)
}

func syncDevelopmentTodoStatuses(unit *DeliveryUnit) {
	for todoIndex := range unit.DevelopmentTodos {
		todo := &unit.DevelopmentTodos[todoIndex]
		if len(todo.PhaseWorkItems) == 0 {
			todo.Status = DevelopmentTodoNotStarted
			continue
		}
		completed := 0
		inProgress := false
		for _, workItem := range todo.PhaseWorkItems {
			if workItem.Status == DevelopmentTodoCompleted {
				completed++
			} else if workItem.Status == DevelopmentTodoInProgress {
				inProgress = true
			}
		}
		switch {
		case completed == len(todo.PhaseWorkItems):
			todo.Status = DevelopmentTodoCompleted
		case completed > 0 || inProgress:
			todo.Status = DevelopmentTodoInProgress
		default:
			todo.Status = DevelopmentTodoNotStarted
		}
	}
}
