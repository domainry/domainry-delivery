package database

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

// The Runtime observations and Delivery decisions are from this test.
// Deployment metadata, operator choices and Git iteration inputs are
// fixtures. Deck iteration measurements come from the two QA executions.
// No infrastructure is deployed and no release is authorized.
func verifyPlaneRelease(t *testing.T, dir, base string, run deliveryrun.DeliveryRun, revision, receiptStatus string, ready bool) {
	t.Helper()
	root := os.Getenv("DOMAINRY_TEST_PLANE_ROOT")
	if root == "" {
		t.Fatal("expected Plane repository for the release check")
	}
	evidence := filepath.Join(planeQAWorkspace(t, dir, receiptStatus, revision), "evidence.json")
	private := t.TempDir()
	write := func(name string, data map[string]any) string {
		t.Helper()
		content, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(private, name)
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	deck := strings.HasPrefix(revision, "workspace-")
	metadata := map[string]any{
		"schema": "domainry-deployment-verification-v1", "code_revision": revision, "database_mode": "sqlite",
		"source_archive_checked": true, "image_contract_checked": true, "health_checks": []string{"live", "ready"},
		"browser_runtime_test": "passed", "restart_verified": true, "initial_credential_sha256": strings.Repeat("a", 64),
	}
	if deck {
		archive := filepath.Join(private, "source.tar.gz")
		cmd := exec.CommandContext(t.Context(), os.Getenv("DOMAINRY_DECK_QA_MANIFEST"),
			"--deployment-source", filepath.Join(dir, "product"), revision, run.Product.ID, archive)
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != revision {
			t.Fatalf("archive the accepted Deck candidate: %v %s", err, out)
		}
		data, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(data)
		// A second exporter must reproduce the same archive before Plane
		// builds the reviewed project. Share only the digest with that job.
		if err := os.WriteFile(filepath.Join(dir, "deployment.sha256"), []byte(hex.EncodeToString(hash[:])), 0600); err != nil {
			t.Fatal(err)
		}
		metadata["deck_source"] = map[string]string{
			"product_id": run.Product.ID, "archive_sha256": hex.EncodeToString(hash[:]),
			"model_content_hash": archivedModelHash(t, archive),
		}
	}
	deployment := write("deployment.json", metadata)
	output := filepath.Join(private, "release.json")
	args := []string{"scripts/release/verify_delivery_evidence.sh",
		"--delivery-url", base, "--delivery-runtime-id", "qa-test", "--delivery-tenant", run.TenantID, "--delivery-run-ids", run.ID,
		"--deployment-evidence", deployment, "--business-evidence", evidence,
		"--contract", filepath.Join(dir, "contract.json"), "--code-revision", revision, "--out", output}
	baseline := verifiedGitRevision
	var capture, changeID string
	if deck {
		args = append(args, "--repository-root", filepath.Join(dir, "product"))
		journeys := []string{"T2", "T6"}
		if len(run.Releases) > 0 && run.Releases[0].Status == deliveryrun.ReleaseFailed {
			attempts := run.Releases[0].DeploymentAttempts
			capture, changeID = "repair", attempts[len(attempts)-1].ID
			journeys = []string{"T1", "T2", "T6"}
		} else if receiptStatus == "pending_retest" {
			capture, changeID = "repair", run.AcceptanceReview.Bugs[0].ID
		} else if deckQABaseline("observations") != "" {
			capture, changeID = "observations", run.QualityRuns[0].ID
		}
		if capture != "" {
			// Use only the worker's measured SQLite transition. The local
			// disposable fixture has no external credentials or rollback.
			pin, err := os.ReadFile(filepath.Join(dir, capture+".sha256"))
			if err != nil {
				t.Fatal(err)
			}
			decision := write("decision.json", map[string]any{
				"change_id": changeID, "impacted_journeys": journeys,
				"rollback":    map[string]string{"status": "not_required"},
				"credentials": map[string]any{"status": "ready", "required": []string{}, "missing": []string{}},
			})
			// The pre-confirmation check has its own disposable output.
			change := filepath.Join(private, "iteration.json")
			if ready {
				change = filepath.Join(dir, "test-iteration.json")
			}
			assemble := exec.CommandContext(t.Context(), "go", "run", "-mod=readonly", "./scripts/release/iteration_evidence", "from-qa",
				"-checks", filepath.Join(filepath.Dir(evidence), "iteration-checks.json"), "-decision", decision,
				"-capture-sha256", string(pin), "-code-revision", revision, "-out", change)
			assemble.Dir = root
			assemble.Env = append(assemble.Environ(), "GOWORK=off")
			if log, err := assemble.CombinedOutput(); err != nil {
				t.Fatalf("assemble measured iteration: %v %s", err, log)
			}
			args = append(args, "--deck-baseline-root", filepath.Join(dir, "baseline"), "--iteration-evidence", change)
		}
	} else if ready {
		change := write("iteration.json", map[string]any{
			"schema": "domainry-delivery-iteration-evidence-v1", "status": "evidence_verified",
			"change_id": "test-approval-fix", "project_id": run.Product.ID, "impacted_journeys": []string{"T2", "T6"},
			"source_revision": baseline, "target_revision": revision,
			"delivery":  map[string]any{"tenant_id": run.TenantID, "run_id": run.ID, "feature_id": run.Feature.ID, "feature_revision": run.Feature.Source.FeatureRevision},
			"preflight": map[string]any{"status": "passed", "checks": []string{"configuration"}},
			"execution": map[string]any{"status": "passed", "run_id": "test-execution", "attempt_count": 2},
			"restart":   map[string]any{"verified": true, "data_reconciled": true, "database_mode": "sqlite"},
			"data_verification": map[string]any{"status": "passed", "checks": []string{"purchases", "permissions"},
				"historical_journeys_preserved": true, "data_loss_count": 0, "permission_violation_count": 0},
			"rollback":    map[string]string{"status": "prepared", "plan_reference": "test-only"},
			"credentials": map[string]any{"status": "ready", "required": []string{}, "missing": []string{}},
		})
		args = append(args, "--iteration-evidence", change)
	}
	cmd := exec.CommandContext(t.Context(), "bash", args...)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "DOMAINRY_DELIVERY_REVIEW_TOKEN=test-only-reader", "TMPDIR="+private, "GOWORK=off")
	log, err := cmd.CombinedOutput()
	if strings.Contains(string(log), "test-only-reader") {
		t.Fatal("release command disclosed the credential")
	}
	if !ready {
		if _, stat := os.Stat(output); err == nil || !os.IsNotExist(stat) || !strings.Contains(string(log), "has not reached release") {
			t.Fatalf("unconfirmed run was not blocked by the business gate: %v %s", err, log)
		}
		return
	}
	if err != nil {
		t.Fatalf("current Delivery release: %v %s", err, log)
	}
	var result struct {
		ChangeID  string `json:"iteration_change_id"`
		Project   string `json:"iteration_project_id"`
		Execution string `json:"iteration_execution_id"`
		Restart   struct {
			Capture string `json:"target_capture_sha256"`
		} `json:"procurement_restart"`
		Attempts []struct {
			Delivery struct {
				Run      string `json:"run_id"`
				Revision uint64 `json:"run_revision"`
				Via      string `json:"via"`
			} `json:"delivery"`
		} `json:"acceptance_attempt_history"`
	}
	body, err := os.ReadFile(output)
	wantAttempts := 13
	if deck {
		wantAttempts = 12 // two six-case rounds, with the business retest recorded separately
		if receiptStatus == "qa_recorded" && capture != "repair" {
			wantAttempts = 7 // one QA failure followed by six repaired checks
		}
	}
	if err != nil || json.Unmarshal(body, &result) != nil || len(result.Attempts) != wantAttempts || result.Project != run.Product.ID || strings.Contains(string(body), "test-only-reader") {
		t.Fatal("unbound or unsafe release evidence")
	}
	if deck {
		pin, err := os.ReadFile(filepath.Join(dir, capture+".sha256"))
		if err != nil || result.ChangeID != changeID || result.Execution != "qa-"+string(pin) || result.Restart.Capture != string(pin) {
			t.Fatal("release did not bind the measured restart to the repaired candidate")
		}
		if err := os.WriteFile(filepath.Join(dir, "test-release.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		t.Log("T6 release matched the measured SQLite handoff from the pre-repair QA binary to the repaired QA binary")
	}
	for _, a := range result.Attempts {
		if a.Delivery.Run != run.ID || a.Delivery.Revision != run.Revision || a.Delivery.Via != "sdk" {
			t.Fatal("release used a different Delivery snapshot")
		}
	}
	// Exercise the standalone human review export against this same live
	// snapshot. The Plane test compares it with the persisted projection.
	sheet := exec.CommandContext(t.Context(), filepath.Join(dir, "business-acceptance"),
		"-delivery-url", base, "-delivery-runtime-id", "qa-test", "-delivery-tenant", run.TenantID,
		"-delivery-run-ids", run.ID, "-contract", filepath.Join(dir, "contract.json"),
		"-evidence", evidence, "-code-revision", revision, "-accepted-review", "-test-accounts", "-out", filepath.Join(dir, "online", "report.json"))
	sheet.Env = append(sheet.Environ(), "DOMAINRY_DELIVERY_REVIEW_TOKEN=test-only-reader")
	if text, err := sheet.CombinedOutput(); err != nil || strings.Contains(string(text), "test-only-reader") {
		t.Fatal("could not produce a private review sheet using read-only access")
	}
	t.Log("Plane read the current confirmed DeliveryRun through the read-only SDK and bound both journeys to this project")
}

// Run the archived backend's model check in isolation. The deployment
// fixture does not have an image, and must not copy this value from the run.
func archivedModelHash(t *testing.T, archive string) string {
	t.Helper()
	dir := t.TempDir()
	extract := exec.CommandContext(t.Context(), "tar", "-xzf", archive, "-C", dir)
	extract.Env = planeProjectEnv()
	if err := extract.Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", "-mod=readonly", "-ldflags=-s", "./cmd/runtime", "check", "--model-only")
	cmd.Dir, cmd.Env = filepath.Join(dir, "backend"), planeProjectEnv()
	raw, err := cmd.Output()
	var checked struct{ State, ModelContentHash string }
	if err != nil || json.Unmarshal(raw, &checked) != nil || checked.State != "valid" || len(checked.ModelContentHash) != 64 {
		t.Fatalf("check archived Deck model: %v", err)
	}
	return checked.ModelContentHash
}

func planeQAWorkspace(t *testing.T, dir, expected, revision string) string {
	t.Helper()
	receipts, err := filepath.Glob(filepath.Join(dir, "output", "*", "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range receipts {
		var result struct {
			Code   string          `json:"code_revision"`
			Status string          `json:"status"`
			Retest json.RawMessage `json:"retest"`
		}
		body, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(body, &result) != nil {
			t.Fatal("invalid QA receipt")
		}
		if result.Code == revision && result.Status == expected && result.Retest == nil {
			return filepath.Dir(path)
		}
	}
	t.Fatalf("missing QA workspace for %s at %s", expected, revision)
	return ""
}
