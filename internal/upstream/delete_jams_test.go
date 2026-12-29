package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
)

func TestDeleteJamsSuccess(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT string
	var gotBody struct {
		JamIDs []string `json:"jamIds"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"outcomes":[{"jamId":"jam_1","outcome":"deleted"},{"jamId":"jam_2","outcome":"not_found"}]}`)
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.API.Base = srv.URL
	cfg.Upstream.HeaderTimeout = 0
	c := NewClient(cfg)

	outcomes, err := c.DeleteJams(context.Background(), "tok-123", "org_42", []string{"jam_1", "jam_2"})
	if err != nil {
		t.Fatalf("DeleteJams error: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/app/orgs/org_42/jams/delete" {
		t.Fatalf("path = %q, want /app/orgs/org_42/jams/delete", gotPath)
	}
	if gotAuth != "Bearer tok-123" {
		t.Fatalf("Authorization = %q, want Bearer tok-123", gotAuth)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotCT)
	}
	if len(gotBody.JamIDs) != 2 || gotBody.JamIDs[0] != "jam_1" || gotBody.JamIDs[1] != "jam_2" {
		t.Fatalf("jamIds = %v, want [jam_1 jam_2]", gotBody.JamIDs)
	}
	if outcomes["jam_1"] != "deleted" || outcomes["jam_2"] != "not_found" {
		t.Fatalf("outcomes = %v", outcomes)
	}
}

func TestDeleteJamsValidationAndErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/app/orgs/org_err/jams/delete":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"boom"}`)
		case "/app/orgs/org_badjson/jams/delete":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `not-json`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.API.Base = srv.URL
	cfg.Upstream.HeaderTimeout = 0
	c := NewClient(cfg)

	if _, err := c.DeleteJams(context.Background(), "tok", "", []string{"jam_1"}); err == nil {
		t.Fatal("expected error for empty orgID")
	}
	outcomes, err := c.DeleteJams(context.Background(), "tok", "org_1", nil)
	if err != nil || len(outcomes) != 0 {
		t.Fatalf("empty jamIDs: outcomes=%v err=%v", outcomes, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits for validation/empty cases, got %d", hits.Load())
	}

	if _, err := c.DeleteJams(context.Background(), "tok", "org_err", []string{"jam_1"}); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error, got %v", err)
	}
	if _, err := c.DeleteJams(context.Background(), "tok", "org_badjson", []string{"jam_1"}); err == nil {
		t.Fatal("expected parse error for invalid JSON")
	}
}
