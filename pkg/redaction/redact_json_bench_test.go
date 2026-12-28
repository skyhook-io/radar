package redaction

import (
	"encoding/json"
	"fmt"
	"testing"
)

func BenchmarkRedactJSON(b *testing.B) {
	items := make([]any, 2000)
	for i := range items {
		items[i] = map[string]any{"kind": "Pod", "name": fmt.Sprintf("cart-7f9c8d6b5-%05d", i), "namespace": "shop", "image": "registry.example.com/shop/cart:v1.24.3",
			"labels": map[string]any{"app": "cart", "pod-template-hash": "7f9c8d6b5"}, "restarts": i % 7, "message": "Back-off restarting failed container"}
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		RedactJSON(raw)
	}
}
