package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

const (
	maxRefDepth = 8
	maxRefBytes = 16 << 10 // what replacing references may add to a tool's schema, on top of its own size
)

// refExpander replaces each $ref in a schema with what it points to, because Gemini doesn't follow them.
// What can't be replaced becomes a schema that allows more. The server still checks the arguments itself.
type refExpander struct {
	root  any
	depth int            // how many references may be inside each other
	left  int            // bytes that references may still add
	sizes map[string]int // of what each reference points to
	found bool           // there was a reference
}

// toolSchema returns a tool's schema without references. It is never null, and always has the type that MCP asks for.
// One without references stays as the server wrote it, with its properties in the same order.
func toolSchema(raw json.RawMessage) object {
	var root any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keeps large numbers exact
	dec.Decode(&root)
	schema := object{}
	sizes := map[string]int{}
	for depth := maxRefDepth; depth >= 0; depth-- {
		e := refExpander{root: root, depth: depth, left: len(raw) + maxRefBytes, sizes: sizes}
		out, _ := e.expand(root, []string{"#"}).(object)
		if !e.found {
			var plain map[string]json.RawMessage
			json.Unmarshal(raw, &plain)
			for key, value := range plain {
				schema[key] = value
			}
			break
		}
		if e.left >= 0 { // else again with less depth, so that every part of the schema loses the same
			if out != nil {
				schema = out
			}
			break
		}
	}
	delete(schema, "$schema") // it costs tokens in every chat, and Gemini does not need it
	schema["type"] = "object" // arguments are always one, and MCP allows no other type or list here
	return schema
}

// expand returns a copy of a schema. open are the references it is inside of.
// It only follows keys that hold schemas, because a property can be named $ref, and a default value can contain one.
func (e *refExpander) expand(schema any, open []string) any {
	from, ok := schema.(object)
	if !ok || e.left < 0 {
		return schema
	}
	out := object{}
	for key, value := range from {
		switch key {
		case "$ref", "$dynamicRef":
			e.found = true
			continue
		case "$defs", "definitions", "discriminator": // the last one is Pydantic's, and names definitions too
			continue
		case "properties", "patternProperties", "dependentSchemas", "dependencies":
			if named, ok := value.(object); ok {
				copied := object{}
				for name, v := range named {
					copied[name] = e.expand(v, open)
				}
				value = copied
			}
		case "items", "prefixItems", "allOf", "anyOf", "oneOf", "additionalProperties", "additionalItems", "unevaluatedProperties",
			"unevaluatedItems", "contains", "propertyNames", "not", "if", "then", "else", "contentSchema":
			if list, ok := value.([]any); ok {
				copied := make([]any, len(list))
				for i, v := range list {
					copied[i] = e.expand(v, open)
				}
				value = copied
			} else {
				value = e.expand(value, open)
			}
		}
		out[key] = value
	}
	ref, ok := from["$ref"].(string)
	if !ok {
		return out
	}
	return mergeSchemas(e.follow(ref, open), out)
}

// follow returns the schema that ref points to, or one that allows more if it can't.
func (e *refExpander) follow(ref string, open []string) object {
	target, ok := findRef(e.root, ref)
	if !ok {
		return object{}
	}
	if allowed, ok := target.(bool); ok {
		if allowed {
			return object{}
		}
		return object{"not": object{}}
	}
	schema, ok := target.(object)
	if !ok {
		return object{}
	}
	if slices.Contains(open, ref) || len(open) > e.depth {
		return onlyType(schema)
	}
	if _, ok := e.sizes[ref]; !ok {
		data, _ := json.Marshal(schema)
		e.sizes[ref] = len(data)
	}
	if e.left -= e.sizes[ref]; e.left < 0 {
		return object{}
	}
	out, _ := e.expand(schema, append(slices.Clone(open), ref)).(object)
	return out
}

// onlyType returns a schema with nothing but the type. This isn't counted as added, so it lets only real types
// through. A long text in their place could be repeated for every reference.
func onlyType(schema object) object {
	kinds, list := schema["type"].([]any)
	if !list {
		kinds = []any{schema["type"]}
	}
	for _, kind := range kinds {
		if !slices.Contains([]any{"string", "number", "integer", "boolean", "object", "array", "null"}, kind) {
			return object{}
		}
	}
	if len(kinds) == 0 || len(kinds) > 7 {
		return object{}
	}
	return object{"type": schema["type"]}
}

// mergeSchemas adds the keys next to a $ref to what it pointed to. Descriptions and default values replace the
// ones there. If both have another rule under the same key, both have to hold.
func mergeSchemas(target, beside object) object {
	for key, value := range beside {
		switch key {
		case "title", "description", "default", "examples", "deprecated", "readOnly", "writeOnly", "$comment":
			continue
		}
		if other, taken := target[key]; taken && !reflect.DeepEqual(other, value) {
			more, _ := beside["allOf"].([]any)
			beside["allOf"] = append([]any{target}, more...)
			return beside
		}
	}
	for key, value := range beside {
		target[key] = value
	}
	return target
}

// findRef finds what a reference such as #/$defs/Name points to in the same schema. It never loads another document.
func findRef(root any, ref string) (any, bool) {
	path, ok := strings.CutPrefix(ref, "#")
	if !ok {
		return nil, false
	}
	if decoded, err := url.PathUnescape(path); err == nil {
		path = decoded
	}
	if path == "" {
		return root, true
	}
	path, ok = strings.CutPrefix(path, "/")
	if !ok {
		return nil, false
	}
	at := root
	for _, part := range strings.Split(path, "/") {
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		switch v := at.(type) {
		case object:
			if at, ok = v[part]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			at = v[i]
		default:
			return nil, false
		}
	}
	return at, true
}
