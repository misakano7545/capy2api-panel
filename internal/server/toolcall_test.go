package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/config"
)

const weatherToolJSON = `[
  {"type":"function","function":{
    "name":"get_weather",
    "description":"Get weather for a city",
    "parameters":{
      "type":"object",
      "properties":{"city":{"type":"string"},"days":{"type":"integer"},"unit":{"type":"string","enum":["c","f"]}},
      "required":["city"],
      "additionalProperties":false
    }
  }}
]`

func weatherSpecs(t *testing.T) []toolSpec {
	t.Helper()
	specs := parseToolSpecs(json.RawMessage(weatherToolJSON))
	if len(specs) != 1 || specs[0].Name != "get_weather" {
		t.Fatalf("parseToolSpecs = %+v", specs)
	}
	return specs
}

func TestToolCallParsesPreambleAndAlternativeShapes(t *testing.T) {
	specs := weatherSpecs(t)
	cases := []struct {
		name string
		text string
		city string
	}{
		{
			name: "preamble around canonical envelope",
			text: "Here is the tool call:\n```json\n" +
				`{"capy_tool_call":{"name":"get_weather","arguments":{"city":"北京"}}}` + "\n```\nThanks.",
			city: "北京",
		},
		{
			name: "openai-style tool_calls shape",
			text: `{"tool_calls":[{"type":"function","function":{"name":"get_weather","arguments":{"city":"上海"}}}]}`,
			city: "上海",
		},
		{
			name: "openai-style function_call shape",
			text: `{"function_call":{"name":"get_weather","arguments":"{\"city\":\"深圳\"}"}}`,
			city: "深圳",
		},
	}
	for _, c := range cases {
		calls, matched, err := parseToolCalls(c.text, specs)
		if !matched || err != nil {
			t.Errorf("%s: matched=%v err=%v", c.name, matched, err)
			continue
		}
		if len(calls) != 1 || calls[0].Function.Name != "get_weather" {
			t.Errorf("%s: calls = %+v", c.name, calls)
			continue
		}
		var args map[string]string
		_ = json.Unmarshal([]byte(calls[0].Function.Arguments), &args)
		if args["city"] != c.city {
			t.Errorf("%s: args = %s, want city %q", c.name, calls[0].Function.Arguments, c.city)
		}
	}
}

func TestToolCorrectionPromptIncludesSchemaHint(t *testing.T) {
	prompt := toolCorrectionPromptPolicy(weatherSpecs(t), "missing required argument \"city\"", defaultToolPolicy())
	for _, want := range []string{"Parameter schemas:", `"city"`, "missing required argument"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("correction prompt missing %q: %s", want, prompt)
		}
	}
}

func TestToolBridgeDirectiveListsSchema(t *testing.T) {
	dir := toolBridgeDirective(weatherSpecs(t))
	for _, want := range []string{"get_weather", "Get weather for a city", "capy_tool_call", `"city"`, "parameters"} {
		if !strings.Contains(dir, want) {
			t.Errorf("directive missing %q:\n%s", want, dir)
		}
	}
	if strings.Contains(dir, plainTextInstruction) {
		t.Error("bridge directive should replace plainTextInstruction, not nest it")
	}
}

func TestToolCallPrefixState(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"   \n", 0},
		{"你好", 2},
		{`{"city":"北京"}`, 2},
		{"{", 1},
		{`{"capy`, 1},
		{`{"capy_tool_call":`, 1},
		{`{"capy_tool_calls":[`, 1},
		{`{ "capy_tool_call" :`, 1},
		{"```json\n{", 1},
		{"```json\n{\"capy_tool_call\":", 1},
		{"```python\nprint(1)", 2},
		{"```", 1},
	}
	for _, c := range cases {
		if got := toolCallPrefixState(c.in); got != c.want {
			t.Errorf("prefixState(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestToolGateStreamsNormalTextImmediately(t *testing.T) {
	var out strings.Builder
	var calls []openAIToolCall
	g := newToolGate(weatherSpecs(t), func(s string) error { out.WriteString(s); return nil },
		func(c []openAIToolCall) error { calls = append(calls, c...); return nil }, nil)
	if err := g.Write("你好"); err != nil {
		t.Fatal(err)
	}
	if out.String() != "你好" {
		t.Fatalf("normal text was buffered: out=%q pending=%v", out.String(), g.Pending())
	}
	if err := g.Write("世界"); err != nil {
		t.Fatal(err)
	}
	if err := g.Finish(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "你好世界" || len(calls) != 0 {
		t.Fatalf("out=%q calls=%v", out.String(), calls)
	}
}

func TestToolGateBuffersAndEmitsValidToolCall(t *testing.T) {
	var out strings.Builder
	var calls []openAIToolCall
	g := newToolGate(weatherSpecs(t), func(s string) error { out.WriteString(s); return nil },
		func(c []openAIToolCall) error { calls = append(calls, c...); return nil }, nil)
	for _, part := range []string{`{"capy_`, `tool_call":{"name":"get_weather","arguments":{"city":"北`, `京","unit":"c"}}} `} {
		if err := g.Write(part); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Fatalf("tool call leaked to content early: %q", out.String())
		}
	}
	if err := g.Finish(); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || len(calls) != 1 {
		t.Fatalf("out=%q calls=%+v", out.String(), calls)
	}
	c := calls[0]
	if c.Type != "function" || c.Function.Name != "get_weather" ||
		c.Function.Arguments != `{"city":"北京","unit":"c"}` || !strings.HasPrefix(c.ID, "call_") {
		t.Fatalf("unexpected tool call: %+v", c)
	}
}

func TestToolCallValidationErrors(t *testing.T) {
	specs := weatherSpecs(t)
	cases := []struct {
		name string
		text string
		want string
	}{
		{"malformed JSON", `{"capy_tool_call":{"name":"get_weather","arguments":{"city":}}`, "not a valid JSON"},
		{"unknown tool", `{"capy_tool_call":{"name":"nope","arguments":{}}}`, "unknown tool"},
		{"missing required", `{"capy_tool_call":{"name":"get_weather","arguments":{"days":2}}}`, `missing properties: ["city"]`},
		{"wrong type", `{"capy_tool_call":{"name":"get_weather","arguments":{"city":5}}}`, `want "string"`},
		{"non integer", `{"capy_tool_call":{"name":"get_weather","arguments":{"city":"北京","days":1.5}}}`, `want "integer"`},
		{"bad enum", `{"capy_tool_call":{"name":"get_weather","arguments":{"city":"北京","unit":"k"}}}`, `enum:`},
		{"extra property", `{"capy_tool_call":{"name":"get_weather","arguments":{"city":"北京","x":1}}}`, `unexpected additional properties ["x"]`},
		{"args not object", `{"capy_tool_call":{"name":"get_weather","arguments":[1]}}`, "must be a JSON object"},
	}
	for _, c := range cases {
		_, matched, err := parseToolCalls(c.text, specs)
		if !matched || err == nil {
			t.Errorf("%s: matched=%v err=%v, want invalid", c.name, matched, err)
			continue
		}
		if !errors.Is(err, errInvalidToolCall) {
			t.Errorf("%s: err %v should wrap errInvalidToolCall", c.name, err)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %q missing %q", c.name, err.Error(), c.want)
		}
	}
}

func TestToolCallParsesStringArgsAndMultipleCalls(t *testing.T) {
	specs := parseToolSpecs(json.RawMessage(`[
	 {"type":"function","function":{"name":"a","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}},
	 {"type":"function","function":{"name":"b","parameters":{"type":"object"}}}
	]`))
	text := "```json\n" + `{"capy_tool_calls":[{"name":"a","arguments":"{\"q\":\"hi\"}"},{"name":"b","arguments":{}}]}` + "\n```"
	calls, matched, err := parseToolCalls(text, specs)
	if !matched || err != nil {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
	if len(calls) != 2 || calls[0].Function.Arguments != `{"q":"hi"}` || calls[1].Function.Arguments != "{}" {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].ID == calls[1].ID {
		t.Fatal("tool call IDs should be unique")
	}
}

func TestToolGateMalformedMatchedIsNotFlushedAsText(t *testing.T) {
	var out strings.Builder
	g := newToolGate(weatherSpecs(t), func(s string) error { out.WriteString(s); return nil }, func([]openAIToolCall) error { return nil }, nil)
	if err := g.Write(`{"capy_tool_call":`); err != nil {
		t.Fatal(err)
	}
	err := g.Finish()
	if !errors.Is(err, errInvalidToolCall) {
		t.Fatalf("Finish err = %v, want invalid tool call", err)
	}
	if out.Len() != 0 {
		t.Fatalf("malformed tool call leaked as text: %q", out.String())
	}
}

func TestLatestTurnUsesTrailingToolResults(t *testing.T) {
	var assistant chatMessage
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"北京\"}"}}]}`), &assistant); err != nil {
		t.Fatal(err)
	}
	msgs := []chatMessage{
		msg("system", "SYS"),
		msg("user", "what is the weather"),
		assistant,
		{Role: "tool", Content: json.RawMessage(`"晴，25度"`), Name: "get_weather", ToolCallID: "call_1"},
	}
	got := latestTurn(msgs)
	if !strings.Contains(got, "Tool result") || !strings.Contains(got, "晴，25度") || !strings.Contains(got, "get_weather") {
		t.Fatalf("tool result missing from latestTurn: %q", got)
	}
	if strings.Contains(got, "what is the weather") {
		t.Fatalf("latestTurn resent the original user question on a tool-result turn: %q", got)
	}
	if strings.Contains(got, "SYS") || strings.Contains(got, "DIRECTIVE") {
		t.Fatalf("latestTurn resent warm-thread instructions: %q", got)
	}
	full := transcriptFor(msgs, "")
	if !strings.Contains(full, "Assistant called tool get_weather") || !strings.Contains(full, "Tool result (get_weather) [call_1]") {
		t.Fatalf("transcript missed tool history: %q", full)
	}
}

func TestSessionResolutionPrecedence(t *testing.T) {
	s := &Server{cfg: &config.Config{}, sess: newSessionStore(30*time.Minute, 100)}
	s.cfg.Pool.DefaultSession = "agent-main"
	base := []chatMessage{msg("user", "hello")}

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req := &chatRequest{Messages: base, User: "u-1"}
	sel := s.resolveSession(r, req)
	if sel.Selection.Source != "auto" || sel.Selection.BaseKey == "" {
		t.Fatalf("user + auto selection = %+v, want auto with user namespace", sel.Selection)
	}
	r.Header.Set("X-Capy-Session", "hdr-1")
	if got := s.resolveSession(r, req).Selection; got.Source != "header:x-capy-session" || !strings.HasSuffix(got.Key, "sid:header:x-capy-session=hdr-1") {
		t.Fatalf("header selection = %+v", got)
	}
	// Legacy default_session alone must not fold every chat into one jam.
	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if got := s.resolveSession(r2, &chatRequest{Messages: base}).Selection; got.Source != "auto" {
		t.Fatalf("default_session without force took effect: %+v", got)
	}
	s.cfg.Pool.ForceDefaultSession = true
	if got := s.resolveSession(r2, &chatRequest{Messages: base}).Selection; got.Source != "default" || !strings.HasPrefix(got.Key, "k:default|") || !strings.HasSuffix(got.Key, "|sid:default=agent-main") {
		t.Fatalf("forced default selection = %+v", got)
	}
	s.cfg.Pool.ForceDefaultSession = false
	ctx := context.WithValue(r2.Context(), keyCtxKey{}, &keyIdentity{name: "alice"})
	r3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	if got := s.resolveSession(r3, &chatRequest{Messages: base}).Selection; got.Source != "auto" || !strings.HasPrefix(got.BaseKey, "k:alice|") {
		t.Fatalf("scoped auto key = %+v", got)
	}
	// Standard agent body hint wins over auto detection.
	if got := s.resolveSession(r2, &chatRequest{Messages: base, PromptCacheKey: "conv-9"}).Selection; got.Source != "body:prompt_cache_key" || !strings.HasSuffix(got.Key, "=conv-9") {
		t.Fatalf("prompt_cache_key selection = %+v", got)
	}
}

func TestParseToolPolicyAndResolveTools(t *testing.T) {
	yes, no := true, false
	p, err := parseToolPolicy(nil, nil)
	if err != nil || p.Mode != toolChoiceAuto || !p.Parallel {
		t.Fatalf("default policy = %+v err=%v", p, err)
	}
	p, _ = parseToolPolicy(json.RawMessage(`"none"`), nil)
	if p.Mode != toolChoiceNone {
		t.Fatalf("none policy = %+v", p)
	}
	p, _ = parseToolPolicy(json.RawMessage(`"required"`), &no)
	if p.Mode != toolChoiceRequired || p.Parallel {
		t.Fatalf("required policy = %+v", p)
	}
	p, _ = parseToolPolicy(json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`), &yes)
	if p.Mode != toolChoiceNamed || p.Name != "get_weather" || !p.Parallel {
		t.Fatalf("named policy = %+v", p)
	}
	if _, err := parseToolPolicy(json.RawMessage(`"bogus"`), nil); err == nil {
		t.Fatal("unsupported tool_choice should error")
	}

	req := &chatRequest{Tools: json.RawMessage(weatherToolJSON)}
	req.ToolChoice = json.RawMessage(`"none"`)
	if specs, _, err := resolveTools(req); err != nil || len(specs) != 0 {
		t.Fatalf("none resolve = specs:%v err:%v, want disabled", specs, err)
	}
	req.ToolChoice = json.RawMessage(`"required"`)
	if specs, _, err := resolveTools(req); err != nil || len(specs) != 1 {
		t.Fatalf("required resolve = specs:%v err:%v", specs, err)
	}
	req.ToolChoice = json.RawMessage(`{"type":"function","function":{"name":"missing"}}`)
	if _, _, err := resolveTools(req); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("unknown named tool err = %v", err)
	}
	req.Tools = nil
	req.ToolChoice = json.RawMessage(`"required"`)
	if _, _, err := resolveTools(req); err == nil {
		t.Fatal("required without tools should error")
	}
}

func TestToolGateForcedChoiceBuffersPlainText(t *testing.T) {
	var out strings.Builder
	var calls []openAIToolCall
	policy := toolPolicy{Mode: toolChoiceRequired, Parallel: true}
	g := newToolGatePolicy(weatherSpecs(t), policy, func(s string) error { out.WriteString(s); return nil },
		func(c []openAIToolCall) error { calls = append(calls, c...); return nil }, nil)
	if err := g.Write("这是普通回答"); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("forced tool choice leaked normal text early: %q", out.String())
	}
	err := g.Finish()
	if !errors.Is(err, errInvalidToolCall) || !strings.Contains(err.Error(), "tool_choice requires") {
		t.Fatalf("Finish err = %v, want tool_choice violation", err)
	}
	if out.Len() != 0 || len(calls) != 0 {
		t.Fatalf("out=%q calls=%v", out.String(), calls)
	}
}

func TestToolGateParallelDisabledRejectsMultipleCalls(t *testing.T) {
	specs := parseToolSpecs(json.RawMessage(`[
	 {"type":"function","function":{"name":"a","parameters":{"type":"object"}}},
	 {"type":"function","function":{"name":"b","parameters":{"type":"object"}}}
	]`))
	policy := toolPolicy{Mode: toolChoiceAuto, Parallel: false}
	g := newToolGatePolicy(specs, policy, nil, nil, nil)
	if err := g.Write(`{"capy_tool_calls":[{"name":"a","arguments":{}},{"name":"b","arguments":{}}]}`); err != nil {
		t.Fatal(err)
	}
	err := g.Finish()
	if !errors.Is(err, errInvalidToolCall) || !strings.Contains(err.Error(), "parallel") {
		t.Fatalf("Finish err = %v, want parallel-disabled error", err)
	}
}

func TestToolPolicyDirectiveAndCorrection(t *testing.T) {
	specs := weatherSpecs(t)
	dir := toolBridgeDirectivePolicy(specs, toolPolicy{Mode: toolChoiceNamed, Name: "get_weather", Parallel: false})
	for _, want := range []string{"MUST call the tool", "get_weather", "at most one tool"} {
		if !strings.Contains(dir, want) {
			t.Errorf("named directive missing %q:\n%s", want, dir)
		}
	}
	if strings.Contains(dir, "if no tool is needed") {
		t.Error("forced directive must not invite a plain-text answer")
	}
	corr := toolCorrectionPromptPolicy(specs, "bad args", toolPolicy{Mode: toolChoiceRequired, Parallel: true})
	if !strings.Contains(corr, "MUST call a tool") || strings.Contains(corr, "If no tool is actually needed") {
		t.Fatalf("required correction prompt = %q", corr)
	}
}

func TestValidateToolArgsSchema(t *testing.T) {
	t.Run("empty and non-object schemas pass through", func(t *testing.T) {
		for _, schema := range []string{"", "   ", "null", "{}", "[]", `"not-a-schema"`, "{invalid"} {
			if err := validateToolArgsSchema(json.RawMessage(schema), json.RawMessage(`{"anything":123}`)); err != nil {
				t.Errorf("schema %q: unexpected error %v", schema, err)
			}
		}
	})

	t.Run("type checks and union types", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"limit": {"type": "integer"},
				"ratio": {"type": "number"},
				"enabled": {"type": "boolean"},
				"tags": {"type": "array"},
				"note": {"type": ["string", "null"]}
			},
			"required": ["name"]
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"name":"ok","limit":10,"ratio":1.5,"enabled":true,"tags":["a"],"note":null}`)); err != nil {
			t.Fatalf("valid args failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"name":"ok","note":"hi"}`)); err != nil {
			t.Fatalf("valid union string failed: %v", err)
		}
		badCases := []struct {
			name string
			args string
			want string
		}{
			{"missing required", `{"limit":5}`, `missing properties: ["name"]`},
			{"string instead of integer", `{"name":"ok","limit":"10"}`, `/properties/limit`},
			{"float instead of integer", `{"name":"ok","limit":1.5}`, `/properties/limit`},
			{"string instead of boolean", `{"name":"ok","enabled":"true"}`, `/properties/enabled`},
			{"object instead of array", `{"name":"ok","tags":{}}`, `/properties/tags`},
			{"int for nullable string", `{"name":"ok","note":42}`, `/properties/note`},
		}
		for _, tc := range badCases {
			err := validateToolArgsSchema(schema, json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.want)
			}
		}
	})

	t.Run("additionalProperties false and subschema", func(t *testing.T) {
		strict := json.RawMessage(`{
			"type": "object",
			"properties": {"a": {"type": "string"}},
			"additionalProperties": false
		}`)
		if err := validateToolArgsSchema(strict, json.RawMessage(`{"a":"ok"}`)); err != nil {
			t.Fatalf("valid strict args failed: %v", err)
		}
		if err := validateToolArgsSchema(strict, json.RawMessage(`{"a":"ok","extra":1}`)); err == nil || !strings.Contains(err.Error(), "extra") {
			t.Fatalf("expected extra property error, got %v", err)
		}

		sub := json.RawMessage(`{
			"type": "object",
			"properties": {"a": {"type": "string"}},
			"additionalProperties": {"type": "integer"}
		}`)
		if err := validateToolArgsSchema(sub, json.RawMessage(`{"a":"ok","count":3}`)); err != nil {
			t.Fatalf("valid additionalProperties subschema failed: %v", err)
		}
		if err := validateToolArgsSchema(sub, json.RawMessage(`{"a":"ok","count":"bad"}`)); err == nil || !strings.Contains(err.Error(), "integer") {
			t.Fatalf("expected additionalProperties integer type error, got %v", err)
		}
	})

	t.Run("enum and const", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"mode": {"enum": ["fast", "accurate", 2]},
				"version": {"const": 1}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"mode":"fast","version":1}`)); err != nil {
			t.Fatalf("valid enum/const failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"mode":2,"version":1}`)); err != nil {
			t.Fatalf("valid numeric enum failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"mode":"slow"}`)); err == nil || !strings.Contains(err.Error(), "/properties/mode") {
			t.Fatalf("expected mode enum error, got %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"version":2}`)); err == nil || !strings.Contains(err.Error(), "/properties/version") {
			t.Fatalf("expected version const error, got %v", err)
		}
	})

	t.Run("numeric and string and array bounds", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"score": {"type": "number", "minimum": 0, "maximum": 100},
				"temp": {"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 10},
				"code": {"type": "string", "minLength": 2, "maxLength": 4},
				"ids": {"type": "array", "minItems": 1, "maxItems": 2, "items": {"type": "integer", "minimum": 1}}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"score":0,"temp":5,"code":"中文","ids":[1,2]}`)); err != nil {
			t.Fatalf("valid bounds failed: %v", err)
		}
		badCases := []struct {
			name string
			args string
			want string
		}{
			{"below minimum", `{"score":-1}`, "/properties/score"},
			{"above maximum", `{"score":101}`, "/properties/score"},
			{"at exclusiveMinimum", `{"temp":0}`, "/properties/temp"},
			{"at exclusiveMaximum", `{"temp":10}`, "/properties/temp"},
			{"too short string", `{"code":"a"}`, "/properties/code"},
			{"too long string", `{"code":"abcde"}`, "/properties/code"},
			{"too few items", `{"ids":[]}`, "/properties/ids"},
			{"too many items", `{"ids":[1,2,3]}`, "/properties/ids"},
			{"bad item value", `{"ids":[1,0]}`, "/properties/ids/items"},
			{"bad item type", `{"ids":["x"]}`, "/properties/ids/items"},
		}
		for _, tc := range badCases {
			err := validateToolArgsSchema(schema, json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.want)
			}
		}
	})

	t.Run("nested objects and local $ref", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"$defs": {
				"filter": {
					"type": "object",
					"properties": {
						"field": {"type": "string"},
						"child": {"$ref": "#/$defs/filter"}
					},
					"required": ["field"],
					"additionalProperties": false
				}
			},
			"properties": {
				"filters": {"type": "array", "items": {"$ref": "#/$defs/filter"}}
			},
			"required": ["filters"]
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"filters":[{"field":"status","child":{"field":"owner"}}]}`)); err != nil {
			t.Fatalf("valid nested/$ref args failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"filters":[{"field":"status","child":{}}]}`)); err == nil || !strings.Contains(err.Error(), "field") {
			t.Fatalf("expected nested missing required error, got %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"filters":[{"field":"status","bad":1}]}`)); err == nil || !strings.Contains(err.Error(), "bad") {
			t.Fatalf("expected nested additionalProperties error, got %v", err)
		}

		// Draft-07 definitions $ref and self-cycle termination
		draft07 := json.RawMessage(`{
			"type": "object",
			"definitions": {
				"cycle": {"$ref": "#/definitions/cycle"}
			},
			"properties": {
				"loop": {"$ref": "#/definitions/cycle"}
			}
		}`)
		if err := validateToolArgsSchema(draft07, json.RawMessage(`{"loop":"ok"}`)); err == nil {
			t.Fatalf("expected same-instance $ref cycle to fail cleanly, got nil")
		}
	})

	t.Run("anyOf and oneOf", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"target": {
					"anyOf": [
						{"type": "string", "minLength": 1},
						{"type": "integer", "minimum": 1}
					]
				},
				"selector": {
					"oneOf": [
						{"type": "object", "required": ["id"], "properties": {"id": {"type": "integer"}}},
						{"type": "object", "required": ["slug"], "properties": {"slug": {"type": "string"}}}
					]
				}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"target":"abc","selector":{"id":1}}`)); err != nil {
			t.Fatalf("valid anyOf/oneOf failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"target":5,"selector":{"slug":"home"}}`)); err != nil {
			t.Fatalf("valid second branch failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"target":0}`)); err == nil || !strings.Contains(err.Error(), "/properties/target") {
			t.Fatalf("expected target anyOf error, got %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"selector":{}}`)); err == nil || !strings.Contains(err.Error(), "/properties/selector") {
			t.Fatalf("expected selector oneOf zero-match error, got %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"selector":{"id":1,"slug":"both"}}`)); err == nil || !strings.Contains(err.Error(), "oneOf") {
			t.Fatalf("expected selector oneOf multi-match error, got %v", err)
		}
	})

	t.Run("patternProperties with additionalProperties false", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {"id": {"type": "string"}},
			"patternProperties": {"^x-": {"type": "integer"}},
			"additionalProperties": false
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"id":"a","x-count":3}`)); err != nil {
			t.Fatalf("valid patternProperties failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"id":"a","x-count":"bad"}`)); err == nil {
			t.Fatalf("expected patternProperties type mismatch to fail")
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"id":"a","other":1}`)); err == nil {
			t.Fatalf("expected unmatched property to fail additionalProperties:false")
		}
	})

	t.Run("Draft 2020-12 prefixItems with items false", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"pair": {
					"type": "array",
					"prefixItems": [{"type": "string"}, {"type": "integer"}],
					"items": false
				}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"pair":["k",1]}`)); err != nil {
			t.Fatalf("valid prefixItems failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"pair":["k",1,"extra"]}`)); err == nil {
			t.Fatalf("expected extra tuple item to fail items:false")
		}
	})

	t.Run("oneOf with pattern", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"ref": {
					"oneOf": [
						{"type": "string", "pattern": "^[0-9]+$"},
						{"type": "string", "pattern": "^[a-z]+$"}
					]
				}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"ref":"123"}`)); err != nil {
			t.Fatalf("valid numeric pattern failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"ref":"abc"}`)); err != nil {
			t.Fatalf("valid alpha pattern failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"ref":"a1"}`)); err == nil {
			t.Fatalf("expected non-matching pattern to fail oneOf")
		}
	})

	t.Run("large integers beyond 2^53", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"snowflake": {"type": "integer"}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"snowflake":9007199254740993}`)); err != nil {
			t.Fatalf("valid >2^53 integer failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"snowflake":9007199254740993.1}`)); err == nil {
			t.Fatalf("expected >2^53 non-integer to fail")
		}
	})

	t.Run("OpenAPI 3.0 nullable compatibility", func(t *testing.T) {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"note": {"type": "string", "nullable": true},
				"mode": {"type": "string", "enum": ["a", "b"], "nullable": true},
				"nullable": {"type": "boolean"}
			}
		}`)
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"note":null,"mode":null,"nullable":true}`)); err != nil {
			t.Fatalf("valid OpenAPI nullable args failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"note":"ok","mode":"a","nullable":false}`)); err != nil {
			t.Fatalf("valid non-null OpenAPI args failed: %v", err)
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"note":123}`)); err == nil {
			t.Fatalf("expected integer for nullable string to fail")
		}
		if err := validateToolArgsSchema(schema, json.RawMessage(`{"nullable":"yes"}`)); err == nil {
			t.Fatalf("expected string for property literally named nullable to fail boolean check")
		}
	})

	t.Run("parseToolCalls wraps schema errors as errInvalidToolCall", func(t *testing.T) {
		specs := parseToolSpecs(json.RawMessage(`[{
			"type":"function",
			"function":{
				"name":"search",
				"parameters":{
					"type":"object",
					"properties":{"query":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":50}},
					"required":["query"]
				}
			}
		}]`))
		_, matched, err := parseToolCalls(`{"capy_tool_call":{"name":"search","arguments":{"query":"go","limit":100}}}`, specs)
		if !matched || !errors.Is(err, errInvalidToolCall) || !strings.Contains(err.Error(), "/properties/limit") {
			t.Fatalf("matched=%v err=%v, want errInvalidToolCall mentioning /properties/limit", matched, err)
		}
	})
}
