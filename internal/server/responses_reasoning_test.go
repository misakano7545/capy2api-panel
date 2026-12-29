package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesNonStreamingReasoningTextAndToolCalls(t *testing.T) {
	out := blockingResult{
		Reasoning: "Let me check the forecast first.",
		Text:      "It is sunny.",
		ToolCalls: []openAIToolCall{{
			ID:   "call_1",
			Type: "function",
			Function: openAIToolFunction{
				Name:      "get_weather",
				Arguments: `{"city":"Tokyo"}`,
			},
		}},
	}
	resp := responsesMessageResponse("m", out)
	output := resp["output"].([]any)
	if len(output) != 3 {
		t.Fatalf("output len=%d want 3: %+v", len(output), output)
	}

	rsItem := output[0].(map[string]any)
	if rsItem["type"] != "reasoning" || rsItem["status"] != "completed" {
		t.Fatalf("reasoning item = %+v", rsItem)
	}
	if id, _ := rsItem["id"].(string); !strings.HasPrefix(id, "rs_") {
		t.Fatalf("reasoning id = %q, want rs_ prefix", id)
	}
	summary := rsItem["summary"].([]map[string]any)
	if len(summary) != 1 || summary[0]["type"] != "summary_text" || summary[0]["text"] != out.Reasoning {
		t.Fatalf("summary = %+v", summary)
	}

	if output[1].(map[string]any)["type"] != "message" {
		t.Fatalf("output[1] = %+v, want message", output[1])
	}
	if output[2].(map[string]any)["type"] != "function_call" {
		t.Fatalf("output[2] = %+v, want function_call", output[2])
	}
}

func TestResponsesNonStreamingEmptyReasoningOmitted(t *testing.T) {
	out := blockingResult{
		Reasoning: "",
		Text:      "Direct answer.",
	}
	resp := responsesMessageResponse("m", out)
	output := resp["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output len=%d want 1: %+v", len(output), output)
	}
	if output[0].(map[string]any)["type"] != "message" {
		t.Fatalf("output[0] = %+v, want message", output[0])
	}
}

func TestResponsesStreamReasoningTextFinish(t *testing.T) {
	rec := httptest.NewRecorder()
	st := newSSEStream(rec)
	st.begin()
	sink := newResponsesSink(st, "m")
	sink.Start("", 123)
	_ = sink.Reasoning("")
	_ = sink.Reasoning("Step 1. ")
	_ = sink.Reasoning("Step 2.")
	_ = sink.Content("Final answer")
	sink.Finish("stop")

	events, payloads := parseSSE(t, rec.Body.String())
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.reasoning_summary_part.added",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done",
		"response.reasoning_summary_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	if len(events) != len(want) {
		t.Fatalf("event count=%d want %d:\n%v", len(events), len(want), events)
	}
	for i := range want {
		if events[i] != want[i] || payloads[i]["type"] != want[i] {
			t.Fatalf("event[%d]=%q payload.type=%v want %q", i, events[i], payloads[i]["type"], want[i])
		}
		if seq, ok := payloads[i]["sequence_number"].(float64); !ok || int(seq) != i {
			t.Fatalf("payload[%d] sequence_number=%v want %d", i, payloads[i]["sequence_number"], i)
		}
	}

	addedItem := payloads[2]["item"].(map[string]any)
	reasonID, _ := addedItem["id"].(string)
	if !strings.HasPrefix(reasonID, "rs_") || addedItem["type"] != "reasoning" || addedItem["status"] != "in_progress" {
		t.Fatalf("added reasoning item = %+v", addedItem)
	}
	if payloads[2]["output_index"].(float64) != 0 {
		t.Fatalf("reasoning output_index = %v, want 0", payloads[2]["output_index"])
	}
	if payloads[3]["item_id"] != reasonID || payloads[3]["summary_index"].(float64) != 0 {
		t.Fatalf("reasoning_summary_part.added = %+v", payloads[3])
	}
	if payloads[4]["delta"] != "Step 1. " || payloads[5]["delta"] != "Step 2." {
		t.Fatalf("deltas = %+v, %+v", payloads[4], payloads[5])
	}
	if payloads[6]["text"] != "Step 1. Step 2." || payloads[6]["item_id"] != reasonID {
		t.Fatalf("reasoning_summary_text.done = %+v", payloads[6])
	}
	partDone := payloads[7]["part"].(map[string]any)
	if partDone["type"] != "summary_text" || partDone["text"] != "Step 1. Step 2." {
		t.Fatalf("reasoning_summary_part.done = %+v", payloads[7])
	}
	if payloads[9]["output_index"].(float64) != 1 {
		t.Fatalf("message output_index = %v, want 1", payloads[9]["output_index"])
	}

	completed := payloads[len(payloads)-1]["response"].(map[string]any)
	output := completed["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("completed output len=%d want 2: %+v", len(output), output)
	}
	rsOut := output[0].(map[string]any)
	if rsOut["id"] != reasonID || rsOut["type"] != "reasoning" || rsOut["status"] != "completed" {
		t.Fatalf("completed reasoning item = %+v", rsOut)
	}
	summary := rsOut["summary"].([]any)
	if len(summary) != 1 || summary[0].(map[string]any)["text"] != "Step 1. Step 2." {
		t.Fatalf("completed reasoning summary = %+v", summary)
	}
	msgOut := output[1].(map[string]any)
	if msgOut["type"] != "message" {
		t.Fatalf("completed output[1] = %+v, want message", msgOut)
	}
}

func TestResponsesStreamReasoningToolCallsFinish(t *testing.T) {
	rec := httptest.NewRecorder()
	st := newSSEStream(rec)
	st.begin()
	sink := newResponsesSink(st, "m")
	sink.Start("", 123)
	_ = sink.Reasoning("Need weather data.")
	_ = sink.ToolCalls([]openAIToolCall{{
		ID:   "call_42",
		Type: "function",
		Function: openAIToolFunction{
			Name:      "get_weather",
			Arguments: `{"city":"Paris"}`,
		},
	}})
	sink.Finish("tool_calls")

	events, payloads := parseSSE(t, rec.Body.String())
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.reasoning_summary_part.added",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done",
		"response.reasoning_summary_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.completed",
	}
	if len(events) != len(want) {
		t.Fatalf("event count=%d want %d:\n%v", len(events), len(want), events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event[%d]=%q want %q", i, events[i], want[i])
		}
	}
	if payloads[8]["output_index"].(float64) != 1 {
		t.Fatalf("function_call output_index = %v, want 1", payloads[8]["output_index"])
	}

	completed := payloads[len(payloads)-1]["response"].(map[string]any)
	output := completed["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("completed output len=%d want 2: %+v", len(output), output)
	}
	if output[0].(map[string]any)["type"] != "reasoning" || output[1].(map[string]any)["type"] != "function_call" {
		t.Fatalf("completed output = %+v", output)
	}
}

func TestResponsesStreamReasoningOnlyAndEmptyReasoning(t *testing.T) {
	t.Run("reasoning_only_closed_on_finish", func(t *testing.T) {
		rec := httptest.NewRecorder()
		st := newSSEStream(rec)
		st.begin()
		sink := newResponsesSink(st, "m")
		sink.Start("", 123)
		_ = sink.Reasoning("Thinking only")
		sink.Finish("stop")

		events, payloads := parseSSE(t, rec.Body.String())
		want := []string{
			"response.created",
			"response.in_progress",
			"response.output_item.added",
			"response.reasoning_summary_part.added",
			"response.reasoning_summary_text.delta",
			"response.reasoning_summary_text.done",
			"response.reasoning_summary_part.done",
			"response.output_item.done",
			"response.completed",
		}
		if len(events) != len(want) {
			t.Fatalf("event count=%d want %d:\n%v", len(events), len(want), events)
		}
		completed := payloads[len(payloads)-1]["response"].(map[string]any)
		output := completed["output"].([]any)
		if len(output) != 1 || output[0].(map[string]any)["type"] != "reasoning" {
			t.Fatalf("completed output = %+v", output)
		}
	})

	t.Run("empty_reasoning_emits_no_reasoning_item", func(t *testing.T) {
		rec := httptest.NewRecorder()
		st := newSSEStream(rec)
		st.begin()
		sink := newResponsesSink(st, "m")
		sink.Start("", 123)
		_ = sink.Reasoning("")
		_ = sink.Content("Hi")
		sink.Finish("stop")

		events, payloads := parseSSE(t, rec.Body.String())
		for _, ev := range events {
			if strings.Contains(ev, "reasoning") {
				t.Fatalf("unexpected reasoning event %q in %v", ev, events)
			}
		}
		completed := payloads[len(payloads)-1]["response"].(map[string]any)
		output := completed["output"].([]any)
		if len(output) != 1 || output[0].(map[string]any)["type"] != "message" {
			t.Fatalf("completed output = %+v", output)
		}
	})
}

func TestResponsesFallbackAndItemIdentity(t *testing.T) {
	call := openAIToolCall{ID: "call_repeat", Function: openAIToolFunction{Name: "tool", Arguments: "{}"}}
	var prev string
	for range 2 {
		resp := responsesMessageResponse("m", blockingResult{Text: "fallback", Reasoning: "fallback", ReasoningFallback: true, ToolCalls: []openAIToolCall{call, call}})
		output := resp["output"].([]any)
		if len(output) != 3 {
			t.Fatalf("fallback duplicated or lost: %+v", output)
		}
		msg := output[0].(map[string]any)
		if msg["type"] != "message" || msg["content"].([]map[string]any)[0]["text"] != "fallback" {
			t.Fatalf("fallback: %+v", msg)
		}
		a, b := output[1].(map[string]any), output[2].(map[string]any)
		if a["id"] == b["id"] || a["id"] == prev || a["call_id"] != call.ID || b["call_id"] != call.ID {
			t.Fatalf("incorrect item/call IDs: %+v", output)
		}
		prev = a["id"].(string)
	}
}

func TestResponsesStreamPreservesIncompleteOutput(t *testing.T) {
	for _, reasoningLast := range []bool{false, true} {
		rec := httptest.NewRecorder()
		st := newSSEStream(rec)
		st.begin()
		sink := newResponsesSink(st, "m")
		sink.Start("", 123)
		var partKey, kind string
		if reasoningLast {
			_ = sink.Content("first")
			_ = sink.Reasoning("partial")
			partKey, kind = "summary", "reasoning"
		} else {
			_ = sink.Reasoning("first")
			_ = sink.Content("partial")
			partKey, kind = "content", "message"
		}
		sink.Error("upstream_error", "interrupted")
		sink.Finish("error")
		events, payloads := parseSSE(t, rec.Body.String())
		if events[len(events)-1] != "response.failed" {
			t.Fatalf("events: %v", events)
		}
		resp := payloads[len(events)-1]["response"].(map[string]any)
		output := resp["output"].([]any)
		if len(output) != 2 {
			t.Fatalf("lost output: %+v", output)
		}
		first, last := output[0].(map[string]any), output[1].(map[string]any)
		if first["status"] != "completed" || last["status"] != "incomplete" || last["type"] != kind || last[partKey].([]any)[0].(map[string]any)["text"] != "partial" {
			t.Fatalf("failed response output: %+v", output)
		}
		var addedIDs []any
		for i, ev := range events {
			if ev == "response.output_item.added" {
				addedIDs = append(addedIDs, payloads[i]["item"].(map[string]any)["id"])
			}
		}
		if len(addedIDs) != 2 || first["id"] != addedIDs[0] || last["id"] != addedIDs[1] || first["id"] == last["id"] {
			t.Fatalf("unstable item IDs: %+v %+v", addedIDs, output)
		}
	}
}
