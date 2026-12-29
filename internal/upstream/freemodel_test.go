package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
)

// Real catalogue shapes captured 2026-12-01. The distinction that matters:
// a null pricing object is NOT a free model, while an explicit 0/0 is.
//
// particle/particle-1 is the only zero-priced model; the cyber models report
// pricing:null and were wrongly classified as free until Pricing became a
// pointer.
const catalogSnippet = `[
  {"id":"particle/particle-1","name":"Particle-1","provider":"particle","auth":"capy",
   "pricing":{"input":0,"output":0,"cacheRead":0},"ads":null,"unavailable":null},
  {"id":"openai/gpt-6-cyber","name":"GPT-6 Cyber","provider":"openai","auth":"capy",
   "pricing":null,"ads":null,"unavailable":null},
  {"id":"openai/gpt-5.6-cyber","name":"GPT-5.6 Cyber","provider":"openai","auth":"capy",
   "pricing":null,"ads":null,"unavailable":null},
  {"id":"anthropic/claude-opus-5-5","name":"Claude Opus 5.5","provider":"anthropic","auth":"capy",
   "pricing":{"input":5,"output":25,"cacheRead":0.5},"ads":null,"unavailable":null}
]`

func decodeCatalog(t *testing.T) []Model {
	t.Helper()
	var out []Model
	if err := json.Unmarshal([]byte(catalogSnippet), &out); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	return out
}

func TestNullPricingIsNotFree(t *testing.T) {
	for _, m := range decodeCatalog(t) {
		switch m.ID {
		case "openai/gpt-6-cyber", "openai/gpt-5.6-cyber":
			if m.IsFree() {
				t.Fatalf("%s has pricing:null and must not be treated as free", m.ID)
			}
			if m.Pricing != nil {
				t.Fatalf("%s pricing should decode to nil", m.ID)
			}
		}
	}
}

func TestZeroPricingIsFree(t *testing.T) {
	for _, m := range decodeCatalog(t) {
		if m.ID == "particle/particle-1" && !m.IsFree() {
			t.Fatal("particle/particle-1 has pricing 0/0 and must be free")
		}
	}
}

func TestPaidModelIsNotFree(t *testing.T) {
	for _, m := range decodeCatalog(t) {
		if m.ID == "anthropic/claude-opus-5-5" && m.IsFree() {
			t.Fatal("a model priced 5/25 must not be free")
		}
	}
}

func TestFreeModelUnion(t *testing.T) {
	// Reproduce ListFreeModels's merge logic over the two sources without HTTP.
	var got []string
	seen := map[string]bool{}
	for _, m := range decodeCatalog(t) {
		if m.IsFree() && !seen[m.ID] {
			seen[m.ID] = true
			got = append(got, m.ID)
		}
	}
	// routing source
	for _, id := range []string{
		"deepseek/deepseek-v4.1-flash-ads",
		"zai/glm-5.3-flash-ads",
	} {
		if !seen[id] {
			seen[id] = true
			got = append(got, id)
		}
	}
	want := map[string]bool{
		"particle/particle-1":              true,
		"deepseek/deepseek-v4.1-flash-ads": true,
		"zai/glm-5.3-flash-ads":            true,
	}
	if len(got) != len(want) {
		t.Fatalf("free set = %v (len %d), want %d entries", got, len(got), len(want))
	}
	for _, id := range got {
		if !want[id] {
			t.Fatalf("unexpected free model %q in %v", id, got)
		}
	}
}

func TestListRoutingAdsFiltersUnticked(t *testing.T) {
	const routingResp = `{
		"credentials": [
			{
				"provider": "capy",
				"ticks": [
					{
						"lab": "deepseek",
						"models": [
							{"entryId": "deepseek/deepseek-v4.1-flash-ads", "name": "DeepSeek V4.1 Flash", "ticked": true},
							{"entryId": "deepseek/deepseek-disabled-ads", "name": "DeepSeek Disabled", "ticked": false},
							{"entryId": "deepseek/deepseek-v4.1", "name": "DeepSeek V4.1 Paid", "ticked": true}
						]
					},
					{
						"lab": "zai",
						"models": [
							{"entryId": "zai/glm-5.3-flash-ads", "name": "GLM 5.3 Flash", "ticked": true},
							{"entryId": "zai/glm-unticked-ads", "name": "GLM Unticked", "ticked": false}
						]
					}
				]
			}
		]
	}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/orgs/org_1/models/routing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(routingResp))
	}))
	defer srv.Close()

	cfg := config.Defaults()
	cfg.API.Base = srv.URL
	cfg.API.Prefix = "/app"
	c := NewClient(cfg)

	got, err := c.listRoutingAds(context.Background(), "test-jwt", "org_1")
	if err != nil {
		t.Fatalf("listRoutingAds error: %v", err)
	}

	want := map[string]string{
		"deepseek/deepseek-v4.1-flash-ads": "deepseek",
		"zai/glm-5.3-flash-ads":            "zai",
	}
	if len(got) != len(want) {
		t.Fatalf("listRoutingAds = %+v (len %d), want %d ticked -ads entries", got, len(got), len(want))
	}
	for _, m := range got {
		lab, ok := want[m.ID]
		if !ok {
			t.Fatalf("unexpected model in routing ads: %+v", m)
		}
		if !m.Ads {
			t.Errorf("%s: Ads = false, want true", m.ID)
		}
		if m.Provider != lab {
			t.Errorf("%s: Provider = %q, want %q", m.ID, m.Provider, lab)
		}
	}
}
