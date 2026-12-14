package config

import (
	"encoding/json"
	"testing"
)

// TestSchemaJSONSerializesZeroMin verifies Min=0 is serialized in JSON for bounded int settings.
func TestSchemaJSONSerializesZeroMin(t *testing.T) {
	raw, err := json.Marshal(Schema())
	if err != nil {
		t.Fatalf("json.Marshal(Schema()): %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	byKey := map[string]map[string]any{}
	for _, it := range items {
		k, _ := it["key"].(string)
		byKey[k] = it
	}
	for _, key := range []string{"web.port", "mount.download_parallel", "mount.upload_parallel", "mount.read_chunk_mb"} {
		it, ok := byKey[key]
		if !ok {
			t.Fatalf("missing schema key %q", key)
		}
		minVal, hasMin := it["min"]
		if !hasMin {
			t.Fatalf("%s missing 'min' key in JSON: %v", key, it)
		}
		if minVal != float64(0) {
			t.Fatalf("%s min = %v, want 0", key, minVal)
		}
	}
	if _, hasMin := byKey["log.level"]["min"]; hasMin {
		t.Fatalf("log.level should not serialize min: %v", byKey["log.level"])
	}
}
