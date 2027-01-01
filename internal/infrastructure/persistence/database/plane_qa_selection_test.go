package database

import (
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The test orchestrator only moves independent job outputs. It cannot make
// a new trusted digest by reading a file back from the capture directory.
func selectPlaneQATarget(t *testing.T, dir, url, tenant, run, label string, eligible bool, selection ...string) string {
	t.Helper()
	dest := filepath.Join(dir, label+".target.json")
	cmd := exec.CommandContext(t.Context(), filepath.Join(dir, "business-acceptance"), "prepare-qa",
		"-delivery-url", url, "-delivery-runtime-id", "qa-test", "-delivery-tenant", tenant,
		"-delivery-run-ids", run, "-contract", filepath.Join(dir, "contract.json"), "-out", dest)
	cmd.Args = append(cmd.Args, selection...)
	cmd.Env = append(cmd.Environ(), "DOMAINRY_DELIVERY_REVIEW_TOKEN=test-only-reader", "DOMAINRY_DELIVERY_QA_TOKEN=")
	out, err := cmd.Output()
	if !eligible {
		if _, statErr := os.Lstat(dest); err == nil || len(out) != 0 || !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal("QA job issued outside initial testing of an integrated candidate")
		}
		return ""
	}
	if failure, ok := err.(*exec.ExitError); ok {
		t.Fatalf("select QA candidate: %s", failure.Stderr)
	}
	pin := strings.TrimSpace(string(out))
	if _, decodeErr := hex.DecodeString(pin); err != nil || decodeErr != nil || len(pin) != 64 {
		t.Fatalf("invalid read-only job output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, label+".target-sha256"), []byte(pin), 0600); err != nil {
		t.Fatal(err)
	}
	return pin
}

// The transport-only fixture has no Runtime database. Both real repair
// flows reopen a baseline captured by this same DeliveryRun.
func deckQABaseline(capture string) string {
	if capture == "repair" {
		return "observations"
	}
	if capture == "observations" && os.Getenv("DOMAINRY_TEST_DECK_QA_REPAIR") == "1" {
		return "fault"
	}
	return ""
}

func collectSelectedProject(t *testing.T, dir, url, tenant, run, label, project string, selection ...string) {
	t.Helper()
	target := selectPlaneQATarget(t, dir, url, tenant, run, label, true, selection...)
	review := label
	if label == "retest" {
		review = "repair"
	}
	source, err := os.ReadFile(filepath.Join(dir, review+".deck-sha256"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(dir, "procurementqa"),
		"-project", filepath.Join(dir, project), "-package", "./internal/composition/procurement",
		"-deck-manifest", filepath.Join(dir, review+".deck.json"), "-deck-sha256", string(source),
		"-target", filepath.Join(dir, label+".target.json"), "-target-sha256", target,
		"-out", filepath.Join(dir, label))
	cmd.Dir = dir
	cmd.Env = planeProjectEnv()
	if baseline := deckQABaseline(label); baseline != "" {
		pin, err := os.ReadFile(filepath.Join(dir, baseline+".sha256"))
		if err != nil {
			t.Fatal(err)
		}
		cmd.Args = append(cmd.Args, "-baseline-project", filepath.Join(dir, "baseline"),
			"-baseline-capture", filepath.Join(dir, baseline), "-baseline-sha256", string(pin))
	}
	out, err := cmd.Output()
	if failure, ok := err.(*exec.ExitError); ok {
		t.Fatalf("isolated project QA: %s", failure.Stderr)
	}
	pin := strings.TrimSpace(string(out))
	if _, decodeErr := hex.DecodeString(pin); err != nil || decodeErr != nil || len(pin) != 64 {
		t.Fatalf("invalid capture job output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, label+".sha256"), []byte(pin), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("selected integrated %s candidate via read-only Delivery HTTP before independent collection", label)
}

func planeProjectEnv() []string {
	env := []string{"GOWORK=off", "GOPROXY=off", "GONOPROXY=none", "GOENV=off"}
	for _, k := range []string{"HOME", "PATH", "GOPATH", "GOCACHE", "GOMODCACHE", "TMPDIR", "GOMAXPROCS", "GOROOT", "LANG"} {
		if value := os.Getenv(k); value != "" {
			env = append(env, k+"="+value)
		}
	}
	return env
}
