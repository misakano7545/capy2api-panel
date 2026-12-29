package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/upstream"
)

func TestModelAllowedFailClosedOnDiscoveryError(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.AdsOnly = true
	cfg.Models.Allow = nil
	cfg.Models.AllowUnknown = false

	s := New(cfg, nil, nil, nil)
	s.models.setFree("u1", nil, errors.New("upstream 503"))

	if allowed, _ := s.modelAllowed(context.Background(), "anthropic/claude-opus-5-5"); allowed {
		t.Fatal("expected paid model to be denied when free-model discovery fails")
	}
	if allowed, _ := s.modelAllowed(context.Background(), "deepseek/deepseek-v4.1-flash-ads"); allowed {
		t.Fatal("expected unverified model to be denied when free-model discovery fails with empty cache")
	}
}

func TestModelAllowedFailClosedOnEmptyFreeList(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.AdsOnly = true
	cfg.Models.Allow = nil
	cfg.Models.AllowUnknown = false

	s := New(cfg, nil, nil, nil)

	// Freshly initialized empty cache (no discovery results yet).
	if allowed, _ := s.modelAllowed(context.Background(), "anthropic/claude-opus-5-5"); allowed {
		t.Fatal("expected model to be denied when free-model cache is empty")
	}

	// Discovery succeeded but returned zero free models.
	s.models.setFree("u1", []upstream.FreeModel{}, nil)
	if allowed, _ := s.modelAllowed(context.Background(), "particle/particle-1"); allowed {
		t.Fatal("expected model to be denied when free-model discovery returns an empty list")
	}
}

func TestModelAllowedAllowsDiscoveredFreeModelsOnly(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.AdsOnly = true
	cfg.Models.Allow = nil
	cfg.Models.AllowUnknown = false

	s := New(cfg, nil, nil, nil)
	s.models.setFree("u1", []upstream.FreeModel{
		{ID: "particle/particle-1", Name: "Particle-1"},
		{ID: "deepseek/deepseek-v4.1-flash-ads", Name: "DeepSeek V4.1 Flash", Ads: true},
	}, nil)

	if allowed, _ := s.modelAllowed(context.Background(), "particle/particle-1"); !allowed {
		t.Fatal("expected discovered zero-priced model to be allowed")
	}
	if allowed, _ := s.modelAllowed(context.Background(), "deepseek/deepseek-v4.1-flash-ads"); !allowed {
		t.Fatal("expected discovered -ads model to be allowed")
	}
	if allowed, _ := s.modelAllowed(context.Background(), "anthropic/claude-opus-5-5"); allowed {
		t.Fatal("expected non-free model to be denied under ads_only")
	}
}

func TestModelAllowedExplicitAllowlistPrecedence(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.AdsOnly = true
	cfg.Models.Allow = []string{"anthropic/claude-opus-5-5"}
	cfg.Models.AllowUnknown = false

	s := New(cfg, nil, nil, nil)
	// Even when discovery errored or cache has other free models, models.allow is authoritative.
	s.models.setFree("u1", nil, errors.New("upstream 503"))

	if allowed, _ := s.modelAllowed(context.Background(), "anthropic/claude-opus-5-5"); !allowed {
		t.Fatal("expected explicitly allowlisted model to be allowed despite discovery error")
	}
	if allowed, _ := s.modelAllowed(context.Background(), "particle/particle-1"); allowed {
		t.Fatal("expected model not in models.allow to be denied")
	}
}

func TestFreeModelDiscoveryHTTPStatus(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "test-key"
	cfg.Models.AdsOnly = true
	cfg.Models.Allow = nil
	cfg.Models.AllowUnknown = false
	cfg.Upstream.DefaultModel = "not-verified"
	s := New(cfg, nil, nil, nil)
	mux := http.NewServeMux()
	s.Routes(mux)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer test-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	checkError := func(rec *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		var result struct{ Error struct{ Code string } }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != status || result.Error.Code != code {
			t.Fatalf("status=%d body=%s; want %d %s", rec.Code, rec.Body.String(), status, code)
		}
	}
	const body = `{"model":"other","messages":[{"role":"user","content":"hello"}]}`
	s.models.setFree("test", nil, errors.New("discovery unavailable"))
	list := call("GET", "/v1/models", "")
	checkError(list, 503, "service_unavailable")
	if strings.Contains(list.Body.String(), cfg.Upstream.DefaultModel) {
		t.Fatal("failed discovery advertised the default model")
	}
	checkError(call("POST", "/v1/chat/completions", body), 503, "service_unavailable")
	s.models.setFree("test", []upstream.FreeModel{}, nil)
	checkError(call("POST", "/v1/chat/completions", body), 403, "model_not_allowed")
}
