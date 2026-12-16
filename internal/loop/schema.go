package loop

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
)

// Structural delivery validation (§2.6): hands validates structure and
// nothing more — a deliberately small JSON-Schema subset (type, required,
// properties, items, enum) checked recursively. Unknown keywords are
// ignored, so a caller's richer schema degrades to its structural bones
// instead of erroring.

// schemaNode is the subset hands reads.
type schemaNode struct {
	Type       string                `json:"type"`
	Enum       []json.RawMessage     `json:"enum"`
	Required   []string              `json:"required"`
	Properties map[string]schemaNode `json:"properties"`
	Items      *schemaNode           `json:"items"`
}

// violationCap bounds the correction message: enough to act on, not a wall.
const violationCap = 10

// validatePayload checks the delivery payload against the schema and
// returns the violations, each a plain clause. An absent or unparseable
// schema validates nothing — the round's shape is then the caller's to
// inspect.
func validatePayload(payload, schema json.RawMessage) []string {
	if len(schema) == 0 {
		return nil
	}
	var sch schemaNode
	if err := json.Unmarshal(schema, &sch); err != nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(payload, &v); err != nil {
		return []string{"payload is not valid JSON"}
	}
	var out []string
	checkNode(&sch, v, "payload", &out)
	if len(out) > violationCap {
		out = append(out[:violationCap], fmt.Sprintf("… and %d more violations", len(out)-violationCap))
	}
	return out
}

// checkNode validates one value against one schema node, appending
// violations.
func checkNode(sch *schemaNode, v any, path string, out *[]string) {
	if sch.Type != "" && !typeMatches(sch.Type, v) {
		*out = append(*out, path+" is not a "+sch.Type)
		return
	}
	if len(sch.Enum) > 0 && !inEnum(sch.Enum, v) {
		*out = append(*out, path+" is not one of the allowed values")
		return
	}
	m, ok := v.(map[string]any)
	if !ok {
		if arr, ok := v.([]any); ok && sch.Items != nil {
			for i, item := range arr {
				checkNode(sch.Items, item, fmt.Sprintf("%s[%d]", path, i), out)
			}
		}
		return
	}
	checkObject(sch, m, path, out)
}

// checkObject applies one object node's required list and property
// schemas, in sorted key order so violations read deterministically.
func checkObject(sch *schemaNode, m map[string]any, path string, out *[]string) {
	for _, req := range sch.Required {
		if _, present := m[req]; !present {
			*out = append(*out, path+"."+req+" is required but missing")
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sub, ok := sch.Properties[k]; ok {
			checkNode(&sub, m[k], path+"."+k, out)
		}
	}
}

// typeMatches decides the JSON-Schema type names against a decoded value.
func typeMatches(typ string, v any) bool {
	switch typ {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && math.Trunc(f) == f
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	}
	return true // unknown type keyword: no opinion (structural only)
}

// inEnum reports whether v equals any listed enum value, compared as
// decoded JSON so representation variants match by value.
func inEnum(entries []json.RawMessage, v any) bool {
	for _, e := range entries {
		var want any
		if err := json.Unmarshal(e, &want); err != nil {
			continue
		}
		if reflect.DeepEqual(want, v) {
			return true
		}
	}
	return false
}
