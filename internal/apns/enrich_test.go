package apns

import (
	"testing"

	"github.com/Rombond/push-relay/internal/push"
)

// Enrich only adds mutable-content: same text, no image.
func TestEnrichAddsMutableContentOnly(t *testing.T) {
	m := push.Message{Token: "abcd", Title: "Disponible", Body: "Prête.", Event: "request.available", ID: "42",
		Category: "requests", Server: "tipsarr.example.org", Enrich: true}
	const want = `{"aps":{"alert":{"title":"Disponible","body":"Prête."},"sound":"default","thread-id":"42","mutable-content":1},"event":"request.available","id":"42","server":"tipsarr.example.org"}`
	if got := string(buildPayload(m)); got != want {
		t.Fatalf("payload:\n got %s\nwant %s", got, want)
	}
	m.Enrich = false
	const plain = `{"aps":{"alert":{"title":"Disponible","body":"Prête."},"sound":"default","thread-id":"42"},"event":"request.available","id":"42","server":"tipsarr.example.org"}`
	if got := string(buildPayload(m)); got != plain {
		t.Fatalf("without enrich:\n got %s\nwant %s", got, plain)
	}
}
