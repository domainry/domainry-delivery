package database

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Both revisions pass all six procurement checks. A build tag isolates the
// compiler failure to the second build of the already installed revision.
func exerciseDeploymentRepair(t *testing.T, dir, base string, f deliveryFixture, submit func(string, string, string, bool), original, repair string) {
	t.Helper()
	run := f.run
	confirm := func(rev string) {
		t.Helper()
		f.dispatch("ready-"+rev, domain.Actor{ID: "acceptance-runtime", Kind: domain.ActorSystem}, "acceptance.environment.ready", map[string]any{
			"git_revision": rev, "environment_ref": "acceptance://" + run.ID + "/" + rev, "runtime_url": base,
		})
		f.dispatch("confirm-"+rev, domain.Actor{ID: "m-business", Kind: domain.ActorHuman}, "acceptance.confirm", map[string]any{
			"git_revision": rev, "note": "Synthetic decision from the isolated test business account",
		})
		f.approveProcurement(rev)
	}
	build := func(project, tags string, wantFailure bool) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-tags="+tags, "-o", filepath.Join(t.TempDir(), "runtime"), "./cmd/runtime")
		cmd.Dir, cmd.Env = filepath.Join(dir, project, "backend"), planeProjectEnv()
		output, err := cmd.CombinedOutput()
		if (err != nil) != wantFailure || wantFailure && !strings.Contains(string(output), "undefined: missingDeploymentInput") {
			t.Fatalf("unexpected deployment build for %s: %v %s", project, err, output)
		}
	}
	confirm(original)
	build("baseline", "", false)
	f.installProcurement(original)
	build("baseline", "domainry_deploy_fixture", true)
	f.failProcurementBuild()
	f.implement(repair)
	collectSelectedProject(t, dir, base, run.TenantID, run.ID, "repair", "product")
	submit("repair", repair, "qa_recorded", true)
	saved := run.Revision
	submit("repair", repair, "qa_recorded", true)
	review := run.AcceptanceReview
	if saved != run.Revision || len(run.QualityRuns) != 12 || run.Stage != deliveryrun.StageAcceptance ||
		review == nil || review.Status != deliveryrun.AcceptanceReviewOpen || review.CandidateGitRevision != repair ||
		review.AcceptedBy != "" || review.EnvironmentRef != "" || len(review.Bugs) != 0 {
		t.Fatal("deployment repair reused the original approval or changed QA history")
	}
	verifyPlaneRelease(t, dir, base, *run, repair, "qa_recorded", false)
	confirm(repair)
	build("product", "domainry_deploy_fixture", false)
	f.installProcurement(repair)
	if run.Stage != deliveryrun.StageLive || len(run.Releases) != 2 || run.Releases[1].ProductRevision != run.Releases[0].ProductRevision+1 {
		t.Fatal("expected exactly one new installed version")
	}
	raw, err := utcjson.Marshal([]deliveryrun.Projection{deliveryrun.ProjectionFor(*run)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test-accepted.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	verifyPlaneRelease(t, dir, base, *run, repair, "qa_recorded", true)
	t.Log("local build passed, tagged build failed as expected, repaired tagged build passed, new business decision required")
}
