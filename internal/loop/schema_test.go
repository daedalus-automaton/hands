package loop

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Delivery validation (§2.6): hands checks structure only — type,
// required, properties, items, enum — recursively, with unknown keywords
// ignored so a richer schema degrades to its bones.

func TestValidatePayloadAcceptsValidStructure(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"required": ["summary"],
		"properties": {
			"summary": {"type": "string"},
			"files_changed": {"type": "array", "items": {"type": "string"}}
		}
	}`)
	payload := json.RawMessage(`{"summary": "done", "files_changed": ["a.go", "b.go"]}`)
	if violations := validatePayload(payload, schema); len(violations) != 0 {
		t.Fatalf("valid payload rejected: %v", violations)
	}
}

func TestValidatePayloadViolations(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"required": ["summary", "notes"],
		"properties": {
			"summary": {"type": "string"},
			"count": {"type": "integer"},
			"ratio": {"type": "number"},
			"done": {"type": "boolean"},
			"mode": {"enum": ["fast", "slow"]}
		}
	}`)
	tests := []struct {
		name    string
		payload string
		want    string
	}{
		{"missing required", `{"notes": "n"}`, "payload.summary is required but missing"},
		{"wrong type", `{"summary": 5, "notes": "n"}`, "payload.summary is not a string"},
		{"non-integer for integer", `{"summary": "s", "notes": "n", "count": 1.5}`, "payload.count is not a integer"},
		{"number accepts integers", `{"summary": "s", "notes": "n", "ratio": 3}`, ""},
		{"wrong enum value", `{"summary": "s", "notes": "n", "mode": "medium"}`, "payload.mode is not one of the allowed values"},
		{"enum matches by value", `{"summary": "s", "notes": "n", "mode": "fast"}`, ""},
		{"not an object at all", `[1, 2]`, "payload is not a object"},
		{"invalid JSON", `{`, "payload is not valid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := validatePayload(json.RawMessage(tt.payload), schema)
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected violations: %v", got)
				}
				return
			}
			found := false
			for _, v := range got {
				if strings.Contains(v, tt.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("violations %v, want one mentioning %q", got, tt.want)
			}
		})
	}
}

// Array items validate recursively, with the index in the clause.
func TestValidatePayloadArrayItems(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"files":{"type":"array","items":{"type":"string"}}}}`)
	got := validatePayload(json.RawMessage(`{"files": ["a.go", 7]}`), schema)
	if len(got) != 1 || !strings.Contains(got[0], "payload.files[1] is not a string") {
		t.Fatalf("violations %v, want the indexed item clause", got)
	}
}

// Boolean and null type names validate; unknown type keywords have no
// opinion (structural only).
func TestValidatePayloadTypeNames(t *testing.T) {
	tests := []struct {
		name    string
		schema  string
		payload string
		want    string
	}{
		{"boolean", `{"type":"boolean"}`, `true`, ""},
		{"boolean refuses string", `{"type":"boolean"}`, `"true"`, "payload is not a boolean"},
		{"null", `{"type":"null"}`, `null`, ""},
		{"null refuses value", `{"type":"null"}`, `0`, "payload is not a null"},
		{"unknown type keyword is lenient", `{"type":"weird"}`, `42`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := validatePayload(json.RawMessage(tt.payload), json.RawMessage(tt.schema))
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected violations: %v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tt.want) {
				t.Fatalf("violations %v, want %q", got, tt.want)
			}
		})
	}
}

// Unknown schema keywords are ignored, not errors (§2.6).
func TestValidatePayloadIgnoresUnknownKeywords(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","minLength":9999,"format":"email","properties":{"summary":{"type":"string","minLength":9999}}}`)
	if got := validatePayload(json.RawMessage(`{"summary": "x"}`), schema); len(got) != 0 {
		t.Fatalf("unknown keywords enforced: %v", got)
	}
}

// An absent or unparseable schema validates nothing — the payload's shape
// is then the caller's to inspect (§2.6).
func TestValidatePayloadWithoutSchema(t *testing.T) {
	if got := validatePayload(json.RawMessage(`anything`), nil); got != nil {
		t.Errorf("empty schema produced %v, want no violations", got)
	}
	if got := validatePayload(json.RawMessage(`anything`), json.RawMessage(`{not json`)); got != nil {
		t.Errorf("unparseable schema produced %v, want no violations", got)
	}
}

// The violation list is capped so a correction message stays readable.
func TestValidatePayloadCapsViolations(t *testing.T) {
	var reqs []string
	for i := 0; i < violationCap+5; i++ {
		reqs = append(reqs, fmt.Sprintf(`"r%d"`, i))
	}
	schema := json.RawMessage(`{"type":"object","required":[` + strings.Join(reqs, ",") + `]}`)
	got := validatePayload(json.RawMessage(`{}`), schema)
	if len(got) != violationCap+1 {
		t.Fatalf("%d violations, want the cap plus one summary clause", len(got))
	}
	last := got[len(got)-1]
	if !strings.Contains(last, fmt.Sprintf("… and %d more violations", 5)) {
		t.Errorf("summary clause %q does not count the overflow", last)
	}
}
