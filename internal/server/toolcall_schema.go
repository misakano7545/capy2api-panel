package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// validateToolArgsSchema validates parsed tool-call arguments against a tool's
// declared JSON Schema parameters. Empty, null, invalid, or unresolvable
// schemas pass through so tools without a usable schema are not blocked.
func validateToolArgsSchema(schemaRaw json.RawMessage, argsRaw json.RawMessage) error {
	trimmed := bytes.TrimSpace(schemaRaw)
	if len(trimmed) == 0 || string(trimmed) == "null" || trimmed[0] != '{' {
		return nil
	}
	var rawObj map[string]any
	if err := json.Unmarshal(trimmed, &rawObj); err != nil || len(rawObj) == 0 {
		return nil
	}

	argsTrimmed := bytes.TrimSpace(argsRaw)
	if !json.Valid(argsTrimmed) {
		return errors.New("arguments are not valid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(argsTrimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return errors.New("arguments are not valid JSON")
	}

	data := trimmed
	if normalizeOpenAPINullable(rawObj) {
		if encoded, err := json.Marshal(rawObj); err == nil {
			data = encoded
		}
	}

	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil
	}
	return resolved.Validate(val)
}

// normalizeOpenAPINullable translates OpenAPI 3.0 "nullable": true into
// standard JSON Schema type/enum/anyOf nullability in place.
func normalizeOpenAPINullable(node map[string]any) bool {
	changed := false

	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		if sub, ok := node[key].(map[string]any); ok {
			for _, v := range sub {
				if m, ok := v.(map[string]any); ok && normalizeOpenAPINullable(m) {
					changed = true
				}
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "contains", "propertyNames", "not", "if", "then", "else", "unevaluatedItems", "unevaluatedProperties"} {
		if m, ok := node[key].(map[string]any); ok && normalizeOpenAPINullable(m) {
			changed = true
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if arr, ok := node[key].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok && normalizeOpenAPINullable(m) {
					changed = true
				}
			}
		}
	}

	if nullable, ok := node["nullable"].(bool); ok {
		delete(node, "nullable")
		changed = true
		if nullable {
			hasType := false
			if t, ok := node["type"].(string); ok && t != "" {
				hasType = true
				if t != "null" {
					node["type"] = []any{t, "null"}
				}
			} else if ts, ok := node["type"].([]any); ok && len(ts) > 0 {
				hasType = true
				if !slices.Contains(ts, any("null")) {
					node["type"] = append(ts, "null")
				}
			}
			if vals, ok := node["enum"].([]any); ok && !slices.Contains(vals, nil) {
				node["enum"] = append(vals, nil)
			}
			// Schemas using $ref, allOf, anyOf, oneOf, or const without a type
			// field need an explicit anyOf branch to allow null in JSON Schema.
			_, hasRef := node["$ref"]
			_, hasAllOf := node["allOf"]
			_, hasAnyOf := node["anyOf"]
			_, hasOneOf := node["oneOf"]
			_, hasConst := node["const"]
			if !hasType && (hasRef || hasAllOf || hasAnyOf || hasOneOf || hasConst) {
				inner := make(map[string]any, len(node))
				for k, v := range node {
					inner[k] = v
					delete(node, k)
				}
				node["anyOf"] = []any{inner, map[string]any{"type": "null"}}
			}
		}
	}
	return changed
}
