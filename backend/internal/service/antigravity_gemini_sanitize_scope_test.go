package service

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestSanitizeAntigravityGeminiTextFieldsScope(t *testing.T) {
	input := []byte(`{
  "systemInstruction":{"parts":[{"text":"clean [mark]"}]},
  "contents":[
   {"role":"user","parts":[{"text":"clean [mark]"}]},
   {"role":"model","parts":[{"text":"keep [mark]","thought":true,"thoughtSignature":"keep [mark]"},
    {"text":"keep [mark]","thought":true},{"text":"keep [mark]","thoughtSignature":"keep [mark]"},{"text":"clean [mark]"},
    {"functionCall":{"name":"keep [mark]","id":"keep [mark]","args":{"text":"keep [mark]","description":"keep [mark]","nested":["keep [mark]",9007199254740993]}}}]},
   {"role":"function","parts":[{"text":"clean [mark]"}]},
   {"role":"keep [mark]","parts":[{"text":"clean [mark]","inlineData":{"mimeType":"keep [mark]","data":"keep [mark]"},"fileData":{"fileUri":"keep [mark]"},"uri":"keep [mark]","id":"keep [mark]"}]},
   {"parts":[{"functionResponse":{"name":"keep [mark]","id":"keep [mark]","response":{
    "content":"clean [mark]","text":"clean [mark]","output":"clean [mark]",
    "business":{"text":"keep [mark]","output":"keep [mark]","description":"keep [mark]"},"number":123456789012345678901234567890
   }}}]},
   {"parts":[{"functionResponse":{"response":{
    "content":[{"type":"text","text":"clean [mark]","id":"keep [mark]","nested":{"text":"keep [mark]"}},
     {"type":"input_text","text":"clean [mark]"},{"type":"output_text","text":"clean [mark]"},
     {"type":"image","text":"keep [mark]","uri":"keep [mark]"},{"text":"keep [mark]"},"keep [mark]",null],
    "output":[{"type":"text","text":"clean [mark]"},{"type":"input_text","text":"clean [mark]"},{"type":"output_text","text":"clean [mark]"},{"type":"object","text":"keep [mark]"}],
    "text":{"text":"keep [mark]"},"data":{"content":[{"type":"text","text":"keep [mark]"}]}
   }}}]},
   {"parts":[{"functionResponse":{"response":{"content":{"text":"keep [mark]"},"output":{"text":"keep [mark]"}}}}]}
  ],
  "tools":[{"functionDeclarations":[{"name":"keep [mark]","description":"clean [mark]",
   "parameters":{"type":"object","description":"clean [mark]","properties":{
    "a.b":{"description":"clean [mark]"},"a\\b":{"description":"clean [mark]"},"123":{"description":"clean [mark]"},
    "keep [mark]":{"description":"clean [mark]"}
   },"required":["a.b","a\\b","123","keep [mark]"],"enum":["keep [mark]",{"description":"keep [mark]"}],
    "default":{"description":"keep [mark]","properties":{"x":{"description":"keep [mark]"}}},
    "examples":[{"description":"keep [mark]"}],"const":{"description":"keep [mark]"},
    "title":"keep [mark]","$id":"keep [mark]","$ref":"keep [mark]","x-custom":{"description":"keep [mark]"}},
   "parametersJsonSchema":{"description":"clean [mark]"},"response":{"description":"clean [mark]"},"responseJsonSchema":{"description":"clean [mark]"},
   "unknown":{"description":"keep [mark]"}}]}],
  "unknown":{"text":"keep [mark]","description":"keep [mark]","n":1.234567890123456789e+100,"zero":-0,"flag":true,"nil":null}
 }`)
	want := strings.ReplaceAll(string(input), "clean [mark]", "clean")
	got, err := sanitizeAntigravityGeminiTextFields(input, func(s string) string { return strings.ReplaceAll(s, " [mark]", "") })
	if err != nil {
		t.Fatal(err)
	}
	decode := func(body []byte) any {
		t.Helper()
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(got), decode([]byte(want))) {
		t.Fatalf("unexpected full document:\n%s\nwant:\n%s", got, want)
	}
	if !bytes.Contains(input, []byte("clean [mark]")) {
		t.Fatal("input bytes were modified")
	}
}

func TestSanitizeAntigravityGeminiTextFieldsSchemaKeywords(t *testing.T) {
	for _, root := range []string{"parameters", "parametersJsonSchema", "response", "responseJsonSchema"} {
		for _, keyword := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies", "items", "prefixItems", "allOf", "anyOf", "oneOf", "additionalProperties", "unevaluatedProperties", "additionalItems", "unevaluatedItems", "propertyNames", "not", "if", "then", "else", "contains", "contentSchema", "tupleItems"} {
			t.Run(root+"/"+keyword, func(t *testing.T) {
				leaf := map[string]any{"description": "[mark]", "default": map[string]any{"description": "[mark]"}}
				var child any = leaf
				key := keyword
				switch keyword {
				case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies":
					child = map[string]any{"a.b\\123": leaf}
				case "prefixItems", "allOf", "anyOf", "oneOf", "tupleItems":
					child = []any{true, false, leaf}
					if keyword == "tupleItems" {
						key = "items"
					}
				}
				schema := map[string]any{key: child}
				declaration := map[string]any{root: schema}
				document := map[string]any{"tools": []any{map[string]any{"functionDeclarations": []any{declaration}}}}
				input, err := json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				leaf["description"] = "clean"
				want, err := json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				got, err := sanitizeAntigravityGeminiTextFields(input, func(s string) string { return strings.ReplaceAll(s, "[mark]", "clean") })
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("got %s; want %s", got, want)
				}
			})
		}
	}
}

func TestSanitizeAntigravityGeminiTextFieldsNoChange(t *testing.T) {
	for _, input := range []string{
		" \n { \"contents\": [{\"parts\": [{\"text\": \"unchanged\"}]}], \"n\": 1e+09 } \t",
		`{"systemInstruction":{"parts":[null,42,{"text":false}]},"contents":[null,{"parts":[{"text":{"text":"[mark]"}},{"functionResponse":{"response":"[mark]"}},{"functionResponse":{"response":{"text":[{"type":"text","text":"[mark]"}],"content":[{"type":"text","text":42}]}}}]}],"tools":[null,{"functionDeclarations":[null,{"description":42,"parameters":true,"response":{"description":false,"properties":{"x":false},"dependencies":{"x":["[mark]"]}}}]}]}`,
		`{"systemInstruction":{"parts":"[mark]"},"contents":{},"tools":{"functionDeclarations":[]}}`,
		"null", "[]", "42", `"[mark]"`,
	} {
		t.Run(input, func(t *testing.T) {
			body := []byte(input)
			got, err := sanitizeAntigravityGeminiTextFields(body, func(s string) string { return strings.ReplaceAll(s, "[mark]", "clean") })
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, body) || &got[0] != &body[0] {
				t.Fatalf("unchanged body was reserialized: %s", got)
			}
		})
	}
}

func TestSanitizeAntigravityGeminiTextFieldsNilSanitizer(t *testing.T) {
	body := []byte("not JSON")
	got, err := sanitizeAntigravityGeminiTextFields(body, nil)
	if err != nil || !bytes.Equal(got, body) || &got[0] != &body[0] {
		t.Fatalf("got %q, %v", got, err)
	}
	got, err = sanitizeAntigravityGeminiTextFields(nil, nil)
	if got != nil || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSanitizeAntigravityGeminiTextFieldsInvalidJSON(t *testing.T) {
	for _, input := range []string{"", "{", "{} {}", "{} trailing", `{"contents":[}`, `{"n":01}`} {
		t.Run(input, func(t *testing.T) {
			calls := 0
			got, err := sanitizeAntigravityGeminiTextFields([]byte(input), func(s string) string { calls++; return s })
			if err == nil || got != nil {
				t.Fatalf("expected error, got %s, %v", got, err)
			}
			if calls != 0 {
				t.Fatalf("sanitizer called %d times for invalid JSON", calls)
			}
		})
	}
}

func TestSanitizeAntigravityGeminiTextFieldsDeepSchema(t *testing.T) {
	const depth = 2000
	prefix := `{"tools":[{"functionDeclarations":[{"parameters":`
	suffix := `}]}]}`
	input := prefix + strings.Repeat(`{"items":`, depth) + `{"description":"[mark]"}` + strings.Repeat("}", depth) + suffix
	got, err := sanitizeAntigravityGeminiTextFields([]byte(input), func(s string) string { return strings.ReplaceAll(s, "[mark]", "clean") })
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.ReplaceAll(input, "[mark]", "clean") {
		t.Fatal("deep schema description was not sanitized")
	}
	tooDeep := prefix + strings.Repeat(`{"items":`, 11000) + `{"description":"[mark]"}` + strings.Repeat("}", 11000) + suffix
	if _, err := sanitizeAntigravityGeminiTextFields([]byte(tooDeep), func(s string) string { return s }); err == nil {
		t.Fatal("expected explicit JSON nesting limit error")
	}
}
