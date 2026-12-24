package raccoon

import (
	"encoding/json"
	"testing"
)

func TestParseCatalogCategoriesShape(t *testing.T) {
	raw := json.RawMessage(`{
		"code": 0,
		"data": {
			"categories": [
				{
					"type": "image",
					"models": [{"name": "sn-ignored-image", "description": "Ignored"}]
				},
				{
					"type": "chat",
					"models": [
						{
							"name": "sn-deepseek-v4-1-flash-1214",
							"description": "DeepSeek-V4.1-Flash-1214",
							"visible": true,
							"billing_effective_multiplier": 0.25,
							"billing_multiplier": 0.25,
							"params": {"context_window": 1000000, "max_tokens": 65536}
						},
						{
							"name": "sn-hidden-internal",
							"description": "Hidden",
							"visible": false
						}
					]
				}
			]
		}
	}`)

	got := parseCatalog(raw)
	if len(got) != 1 {
		t.Fatalf("expected 1 visible chat model, got %d: %+v", len(got), got)
	}
	if got[0].ID != "sn-deepseek-v4-1-flash-1214" {
		t.Fatalf("unexpected id: %q", got[0].ID)
	}
	if got[0].Name != "DeepSeek-V4.1-Flash-1214 · x0.25" {
		t.Fatalf("unexpected display name: %q", got[0].Name)
	}
	if got[0].ContextWindow != 1000000 || got[0].MaxTokens != 65536 {
		t.Fatalf("unexpected limits: ctx=%d max=%d", got[0].ContextWindow, got[0].MaxTokens)
	}
}
