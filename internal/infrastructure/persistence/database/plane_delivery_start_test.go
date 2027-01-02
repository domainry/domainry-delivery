package database

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
)

// Lose the first receipt only after the real transaction commits. The
// coordinator can read the resulting run but cannot record QA or acceptance.
type deliveryStartProbe struct {
	mu       sync.Mutex
	requests int
	path     string
	body     []byte
}

func (p *deliveryStartProbe) serve(t *testing.T, tenant string, handler http.Handler, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	coordinator := domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
	ctx := application.WithTrustedPrincipal(r.Context(), tenant, coordinator,
		application.PermissionProductRead, application.PermissionProductWrite, application.PermissionDeliveryRunRead)
	r = r.WithContext(ctx)
	if r.Method == http.MethodGet {
		handler.ServeHTTP(w, r)
		return
	}
	prefix := "/api/v1/tenants/" + tenant + "/products/product-procurement/delivery-runs/"
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, prefix) {
		t.Errorf("unexpected request from the start client")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests++
	if p.requests == 1 {
		p.path, p.body = r.URL.Path, body
		saved := httptest.NewRecorder()
		handler.ServeHTTP(saved, r)
		if saved.Code != http.StatusCreated {
			t.Errorf("delivery was not started before receipt loss: %d %s", saved.Code, saved.Body.String())
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if p.requests != 2 || r.URL.Path != p.path || !bytes.Equal(body, p.body) {
		t.Error("delivery retry changed the run, command, or number of attempts")
		w.WriteHeader(http.StatusConflict)
		return
	}
	handler.ServeHTTP(w, r)
}

func (p *deliveryStartProbe) check(t *testing.T, id string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.requests != 2 || !strings.HasSuffix(p.path, "/"+id) {
		t.Fatalf("expected two identical requests for the persisted delivery, got %d", p.requests)
	}
	t.Log("Deck started the confirmed delivery, recovered its lost receipt with two identical requests and persisted one run")
}
