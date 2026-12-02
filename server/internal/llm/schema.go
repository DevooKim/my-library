package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"unicode/utf8"
)

// Schema is a JSON Schema in the strict subset that OpenAI structured outputs
// accept. The same schema is sent to the provider (strict: true) and checked
// again on the server, so a provider that ignores response_format cannot slip
// malformed data through.
//
// Supported keywords: type (one name or a list, e.g. ["string","null"]),
// properties, required, additionalProperties (must be false), items, enum,
// minItems, maxItems, minLength, maxLength, minimum, maximum, description,
// title. Every object must list all its properties in required (use a
// ["T","null"] type for optional values). Anything else is refused by
// NewSchema so the server check never silently skips a rule.
type Schema struct {
	name string
	root map[string]any // json.Number values, for the server-side check
	wire map[string]any // float64 values, sent to the provider
}

var schemaName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// NewSchema parses and checks a schema. The root must be an object.
func NewSchema(name string, raw []byte) (Schema, error) {
	if !schemaName.MatchString(name) {
		return Schema{}, fmt.Errorf("schema name %q: use 1-64 letters, digits, _ or -", name)
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return Schema{}, fmt.Errorf("schema %s: %w", name, err)
	}
	if !slices.Equal(types(root), []string{"object"}) {
		return Schema{}, fmt.Errorf("schema %s: root must be type object", name)
	}
	if err := checkNode(root, "$"); err != nil {
		return Schema{}, fmt.Errorf("schema %s: %w", name, err)
	}
	// The provider copy uses plain numbers: the OpenAI SDK encodes json.Number
	// as a JSON string ("maxLength":"60"), which the API rejects.
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Schema{}, fmt.Errorf("schema %s: %w", name, err)
	}
	return Schema{name: name, root: root, wire: wire}, nil
}

// MustSchema is NewSchema for package-level schemas; it panics on a bad schema.
func MustSchema(name string, raw string) Schema {
	s, err := NewSchema(name, []byte(raw))
	if err != nil {
		panic(err)
	}
	return s
}

// Name is the response_format name.
func (s Schema) Name() string { return s.name }

// JSON returns the schema object sent to the provider.
func (s Schema) JSON() map[string]any { return s.wire }

var allowedKeywords = map[string]bool{
	"type": true, "properties": true, "required": true, "additionalProperties": true, "items": true,
	"enum": true, "minItems": true, "maxItems": true, "minLength": true, "maxLength": true,
	"minimum": true, "maximum": true, "description": true, "title": true,
}

var knownTypes = map[string]bool{"object": true, "array": true, "string": true, "integer": true, "number": true, "boolean": true, "null": true}

func types(node map[string]any) []string {
	switch t := node["type"].(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, v := range t {
			s, ok := v.(string)
			if !ok {
				return nil
			}
			out = append(out, s)
		}
		return out
	}
	return nil
}

func checkNode(node map[string]any, path string) error {
	for key := range node {
		if !allowedKeywords[key] {
			return fmt.Errorf("%s: keyword %q is not supported", path, key)
		}
	}
	ts := types(node)
	if len(ts) == 0 {
		return fmt.Errorf("%s: type is required", path)
	}
	for _, t := range ts {
		if !knownTypes[t] {
			return fmt.Errorf("%s: unknown type %q", path, t)
		}
	}
	if slices.Contains(ts, "object") {
		if node["additionalProperties"] != false {
			return fmt.Errorf("%s: objects need additionalProperties: false", path)
		}
		props, ok := node["properties"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: objects need properties", path)
		}
		required, err := stringList(node["required"])
		if err != nil {
			return fmt.Errorf("%s: required: %w", path, err)
		}
		names := make([]string, 0, len(props))
		for name, sub := range props {
			names = append(names, name)
			child, ok := sub.(map[string]any)
			if !ok {
				return fmt.Errorf("%s.%s: must be a schema object", path, name)
			}
			if err := checkNode(child, path+"."+name); err != nil {
				return err
			}
		}
		sort.Strings(names)
		sorted := slices.Clone(required)
		sort.Strings(sorted)
		if !slices.Equal(names, sorted) {
			return fmt.Errorf("%s: required must list every property exactly once", path)
		}
	}
	if slices.Contains(ts, "array") {
		items, ok := node["items"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: arrays need items", path)
		}
		if err := checkNode(items, path+"[]"); err != nil {
			return err
		}
	}
	if e, ok := node["enum"]; ok {
		if list, ok := e.([]any); !ok || len(list) == 0 {
			return fmt.Errorf("%s: enum must be a non-empty list", path)
		}
	}
	for _, key := range []string{"minItems", "maxItems", "minLength", "maxLength", "minimum", "maximum"} {
		if v, ok := node[key]; ok {
			if _, ok := v.(json.Number); !ok {
				return fmt.Errorf("%s: %s must be a number", path, key)
			}
		}
	}
	return nil
}

func stringList(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("must be a list")
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, errors.New("must list strings")
		}
		out = append(out, s)
	}
	return out, nil
}

// Validate checks a JSON document against the schema. Errors name the path
// and the rule, never the value (outputs may hold private text).
func (s Schema) Validate(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return errors.New("not valid JSON")
	}
	if dec.More() {
		return errors.New("trailing data after JSON")
	}
	return validate(s.root, v, "$")
}

func jsonType(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "integer"
		}
		if f, err := x.Float64(); err == nil && f == math.Trunc(f) && !math.IsInf(f, 0) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

func number(node map[string]any, key string) (float64, bool) {
	n, ok := node[key].(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

func validate(node map[string]any, v any, path string) error {
	got := jsonType(v)
	ts := types(node)
	if !slices.Contains(ts, got) && !(got == "integer" && slices.Contains(ts, "number")) {
		return fmt.Errorf("%s: want %v, got %s", path, ts, got)
	}
	if e, ok := node["enum"].([]any); ok {
		match := false
		for _, want := range e {
			if equalJSON(want, v) {
				match = true
				break
			}
		}
		if !match {
			return fmt.Errorf("%s: not one of the allowed values", path)
		}
	}
	switch x := v.(type) {
	case string:
		n := float64(utf8.RuneCountInString(x))
		if min, ok := number(node, "minLength"); ok && n < min {
			return fmt.Errorf("%s: shorter than minLength", path)
		}
		if max, ok := number(node, "maxLength"); ok && n > max {
			return fmt.Errorf("%s: longer than maxLength", path)
		}
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return fmt.Errorf("%s: bad number", path)
		}
		if min, ok := number(node, "minimum"); ok && f < min {
			return fmt.Errorf("%s: below minimum", path)
		}
		if max, ok := number(node, "maximum"); ok && f > max {
			return fmt.Errorf("%s: above maximum", path)
		}
	case []any:
		n := float64(len(x))
		if min, ok := number(node, "minItems"); ok && n < min {
			return fmt.Errorf("%s: fewer than minItems", path)
		}
		if max, ok := number(node, "maxItems"); ok && n > max {
			return fmt.Errorf("%s: more than maxItems", path)
		}
		items, _ := node["items"].(map[string]any)
		for i, item := range x {
			if err := validate(items, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]any:
		props, _ := node["properties"].(map[string]any)
		for key := range x {
			if _, ok := props[key]; !ok {
				return fmt.Errorf("%s: unexpected property", path)
			}
		}
		required, _ := stringList(node["required"])
		for _, key := range required {
			if _, ok := x[key]; !ok {
				return fmt.Errorf("%s.%s: missing", path, key)
			}
		}
		for key, val := range x {
			if err := validate(props[key].(map[string]any), val, path+"."+key); err != nil {
				return err
			}
		}
	}
	return nil
}

func equalJSON(a, b any) bool {
	if an, ok := a.(json.Number); ok {
		bn, ok := b.(json.Number)
		if !ok {
			return false
		}
		af, err1 := an.Float64()
		bf, err2 := bn.Float64()
		return err1 == nil && err2 == nil && af == bf
	}
	switch a.(type) {
	case string, bool, nil:
		return a == b
	}
	return false
}
