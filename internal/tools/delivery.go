package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/daedalus-automaton/hands/protocol"
)

// DeliveryName is the delivery tool's default name; a caller renames it via
// the Request's DeliverySpec.
const DeliveryName = "deliver"

// Delivery is the closing tool (§2.3): one call carrying the round's
// structured output, forced by tool_choice at close (§2.5) — the schema,
// not a paragraph, teaches the output shape. It accepts the three argument
// shapes models actually produce and normalizes them to the payload;
// structural validation against the schema is the loop's business (§2.6).
type Delivery struct {
	name      string
	schema    json.RawMessage
	payload   json.RawMessage
	delivered bool
}

func newDelivery(spec protocol.DeliverySpec) *Delivery {
	name := spec.Name
	if name == "" {
		name = DeliveryName
	}
	return &Delivery{name: name, schema: spec.Schema}
}

// Def names the delivery tool and carries its schema — the caller's
// DeliverySpec.Schema verbatim, so the payload's fields sit at the
// top level of the tool arguments.
func (d *Delivery) Def() (string, json.RawMessage) {
	schema := d.schema
	if len(schema) == 0 {
		schema = json.RawMessage(`{"type": "object"}`)
	}
	return d.name, schema
}

func (d *Delivery) Call(ctx context.Context, args json.RawMessage) string {
	payload, err := NormalizeDelivery(args)
	if err != nil {
		return "error: the delivery arguments are not valid JSON (" + err.Error() + ") — send the payload as a JSON object matching the schema"
	}
	d.payload = payload
	d.delivered = true
	return "delivered — " + strconv.Itoa(len(payload)) + " bytes of JSON; the round closes"
}

// Payload returns the delivered payload; ok is false before any delivery.
func (d *Delivery) Payload() (json.RawMessage, bool) {
	return d.payload, d.delivered
}

// NormalizeDelivery accepts the three argument shapes models actually
// produce (§2.3) and returns the payload bytes:
//
//   - the payload object itself — the normal shape, passed through;
//   - JSON-in-string — the arguments are one field whose value is a string
//     holding the JSON payload object, or one bare JSON string holding it;
//   - raw args — any other bare JSON value, passed through.
//
// The delivery tool applies it to the model's arguments, and the loop's
// recovery seat applies it to the seat's — one normalization for every
// producer of delivery arguments. Unwrapping is deliberately narrow: only
// a single-field object (or a bare string) whose value parses as a JSON
// object unwraps, because a payload that legitimately embeds
// JSON-in-a-string field is far rarer than the shape confusion it paper
// over. A wrong guess degrades to a one-round schema correction (§2.6),
// never to silence.
func NormalizeDelivery(args json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil, fmt.Errorf("delivery is empty") // an empty delivery carries nothing
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return nil, err
	}
	switch t := v.(type) {
	case string:
		return unwrapString(t)
	case map[string]any:
		if inner, ok := singleStringObject(t); ok {
			return inner, nil
		}
		return args, nil
	default:
		return args, nil
	}
}

// unwrapString handles bare-string arguments: JSON-in-string unwraps to its
// object; anything else is the payload as a JSON string.
func unwrapString(s string) (json.RawMessage, error) {
	if inner, ok := embeddedJSONObject(s); ok {
		return inner, nil
	}
	return json.Marshal(s)
}

// singleStringObject reports a one-field object whose only value is a
// string holding a JSON object — the wrapped JSON-in-string shape.
func singleStringObject(t map[string]any) (json.RawMessage, bool) {
	if len(t) != 1 {
		return nil, false
	}
	for _, val := range t {
		if s, ok := val.(string); ok {
			return embeddedJSONObject(s)
		}
	}
	return nil, false
}

// embeddedJSONObject reports whether s is a JSON object serialized into a
// string — the JSON-in-string shape — and returns its bytes.
func embeddedJSONObject(s string) (json.RawMessage, bool) {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "{") || !json.Valid([]byte(trimmed)) {
		return nil, false
	}
	return json.RawMessage(trimmed), true
}
