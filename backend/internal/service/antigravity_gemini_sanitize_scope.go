package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// sanitizeAntigravityGeminiTextFields visits only protocol-defined text fields.
func sanitizeAntigravityGeminiTextFields(body []byte, sanitize func(string) string) ([]byte, error) {
	if sanitize == nil {
		return body, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decode Gemini text scope: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode Gemini text scope: multiple JSON values")
		}
		return nil, fmt.Errorf("decode Gemini text scope trailing data: %w", err)
	}
	root, ok := document.(map[string]any)
	if !ok {
		return body, nil
	}
	changed := false
	clean := func(object map[string]any, key string) {
		if text, ok := object[key].(string); ok {
			if replacement := sanitize(text); replacement != text {
				object[key] = replacement
				changed = true
			}
		}
	}
	cleanResponse := func(response map[string]any) {
		for _, key := range []string{"content", "text", "output"} {
			clean(response, key)
		}
		for _, key := range []string{"content", "output"} {
			blocks, _ := response[key].([]any)
			for _, value := range blocks {
				block, _ := value.(map[string]any)
				kind, _ := block["type"].(string)
				switch kind {
				case "text", "input_text", "output_text":
					clean(block, "text")
				}
			}
		}
	}
	cleanParts := func(value any) {
		content, _ := value.(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, value := range parts {
			part, _ := value.(map[string]any)
			// Signed reasoning must be replayed intact; rewriting text can invalidate it.
			if _, signed := part["thoughtSignature"]; signed || part["thought"] == true {
				continue
			}
			clean(part, "text")
			functionResponse, _ := part["functionResponse"].(map[string]any)
			response, _ := functionResponse["response"].(map[string]any)
			cleanResponse(response)
		}
	}
	cleanParts(root["systemInstruction"])
	contents, _ := root["contents"].([]any)
	for _, content := range contents {
		cleanParts(content)
	}

	// Follow schema keywords, never arbitrary objects (including annotation values).
	// An explicit stack avoids recursive traversal even for deeply nested schemas.
	var schemas []map[string]any
	pushSchema := func(value any) {
		if schema, ok := value.(map[string]any); ok {
			schemas = append(schemas, schema)
		}
	}
	tools, _ := root["tools"].([]any)
	for _, value := range tools {
		tool, _ := value.(map[string]any)
		declarations, _ := tool["functionDeclarations"].([]any)
		for _, value := range declarations {
			declaration, _ := value.(map[string]any)
			clean(declaration, "description")
			for _, key := range []string{"parameters", "parametersJsonSchema", "response", "responseJsonSchema"} {
				pushSchema(declaration[key])
			}
		}
	}
	for len(schemas) > 0 {
		schema := schemas[len(schemas)-1]
		schemas = schemas[:len(schemas)-1]
		clean(schema, "description")
		for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies"} {
			children, _ := schema[key].(map[string]any)
			for _, child := range children {
				pushSchema(child)
			}
		}
		for _, key := range []string{"additionalProperties", "unevaluatedProperties", "additionalItems", "unevaluatedItems", "propertyNames", "not", "if", "then", "else", "contains", "contentSchema"} {
			pushSchema(schema[key])
		}
		pushSchema(schema["items"])
		for _, key := range []string{"items", "prefixItems", "allOf", "anyOf", "oneOf"} {
			children, _ := schema[key].([]any)
			for _, child := range children {
				pushSchema(child)
			}
		}
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(document)
}
