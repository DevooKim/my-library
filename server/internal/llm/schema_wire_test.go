package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
)

// The OpenAI SDK encodes json.Number as a string, which the API refuses
// ("'40' is not of type 'integer'"). The schema sent must use plain numbers.
func TestSchemaWireNumbers(t *testing.T) {
	s := MustSchema("wire", `{"type":"object","properties":{"a":{"type":"string","minLength":1,"maxLength":40},"n":{"type":"integer","minimum":0,"maximum":10}},"required":["a","n"],"additionalProperties":false}`)
	params := openai.ChatCompletionNewParams{
		Model:    "m",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("x")},
		ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONSchema: &openai.ResponseFormatJSONSchemaParam{
			JSONSchema: openai.ResponseFormatJSONSchemaJSONSchemaParam{Name: s.Name(), Strict: openai.Bool(true), Schema: s.JSON()},
		}},
	}
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"maxLength":40`, `"minLength":1`, `"maximum":10`, `"minimum":0`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("request lacks %s: %s", want, b)
		}
	}
}
