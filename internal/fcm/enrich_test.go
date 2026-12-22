package fcm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Rombond/push-relay/internal/push"
)

func TestEnrichIsDataOnlyWithFallbackText(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	c := NewWithClient("proj", srv.URL, srv.Client())
	m := push.Message{Token: "tok", Title: "Disponible", Body: "Prête.", Event: "request.available",
		ID: "42", Category: "requests", Server: "tipsarr.example.org", Enrich: true}
	if res := c.Send(context.Background(), m); res.Status != push.Sent {
		t.Fatalf("%v", res)
	}
	want := `{"message":{"token":"tok","data":{"body":"Prête.","channel":"requests","event":"request.available","id":"42","server":"tipsarr.example.org","tag":"42","title":"Disponible"},"android":{"priority":"high","ttl":"86400s"}}}`
	if string(body) != want {
		t.Fatalf("payload:\n got %s\nwant %s", body, want)
	}

	ttl := 600
	c.Send(context.Background(), push.Message{Token: "tok", Title: "T", Body: "B", Event: "alert.high", ID: "7", Category: "alerts",
		Level: "passive", Silent: true, Thread: "watchdogs", Collapse: "imap", TTL: &ttl, Image: "https://img.example.org/a.png", Enrich: true})
	want = `{"message":{"token":"tok","data":{"body":"B","channel":"alerts","event":"alert.high","id":"7","image":"https://img.example.org/a.png","sound":"none","tag":"imap","thread":"watchdogs","title":"T"},"android":{"priority":"normal","collapse_key":"imap","ttl":"600s"}}}`
	if string(body) != want {
		t.Fatalf("presentation:\n got %s\nwant %s", body, want)
	}
}
