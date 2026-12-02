package meeting

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The release gate sends ChunkProbeBody to the engine: it must be the production wire body, with the production schema
// and system prompt, or the gate proves nothing about the notes run.
// Mutation: ChunkProbeBody, build the request with a stand-in schema (map[string]any{"type":"object"}) -> RED.
func TestChunkProbeBodyIsTheProductionRequest(t *testing.T) {
	raw, err := ChunkProbeBody("m", map[string]any{"reasoning_effort": "none"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model          string `json:"model"`
		MaxTokens      int    `json:"max_tokens"`
		Messages       []struct{ Role, Content string }
		ResponseFormat struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Name   string         `json:"name"`
				Strict bool           `json:"strict"`
				Schema map[string]any `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
		Template map[string]any `json:"chat_template_kwargs"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	wantRaw, _ := json.Marshal(chunkSchema())
	_ = json.Unmarshal(wantRaw, &want)
	if got.Model != "m" || got.MaxTokens != maxAnswer || got.ResponseFormat.Type != jsonSchemaFormat ||
		got.ResponseFormat.JSONSchema.Name != "notes" || !got.ResponseFormat.JSONSchema.Strict {
		t.Fatalf("body = %+v", got)
	}
	if !reflect.DeepEqual(got.ResponseFormat.JSONSchema.Schema, want) {
		t.Fatalf("the probe schema differs from chunkSchema()")
	}
	if len(got.Messages) != 2 || got.Messages[0].Content != chunkSystem(Labels{Me: "Me", Them: "Them"}, "en") {
		t.Fatalf("messages = %+v, want the production system prompt first", got.Messages)
	}
	if got.Template["enable_thinking"] != false {
		t.Fatalf("template args = %v, want enable_thinking false", got.Template)
	}
}
