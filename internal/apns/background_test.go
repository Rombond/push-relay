package apns

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/Rombond/push-relay/internal/push"
)

func TestBackgroundPayloadAndHeaders(t *testing.T) {
	key := newKey(t)
	var topic, typ, prio, exp string
	var raw []byte
	srv := fakeAPNs(t, key, func(w http.ResponseWriter, r *http.Request) {
		topic, typ, prio, exp = r.Header.Get("apns-topic"), r.Header.Get("apns-push-type"), r.Header.Get("apns-priority"), r.Header.Get("apns-expiration")
		raw, _ = io.ReadAll(r.Body)
	})
	c := New(Config{BundleID: "com.x.app", TeamID: "TEAM", KeyID: "KID", Key: key, ProdURL: srv.URL, Client: srv.Client()})
	// Title and body are ignored: a background push shows nothing.
	res := c.Send(context.Background(), push.Message{Token: "abcd", Title: "T", Body: "B", Event: "request.created", ID: "42",
		Server: "tipsarr.example.org", Background: true})
	if res.Status != push.Sent {
		t.Fatalf("status %v", res)
	}
	if topic != "com.x.app" || typ != "background" || prio != "5" || exp == "" || exp == "0" {
		t.Fatalf("topic %s type %s priority %s expiration %s", topic, typ, prio, exp)
	}
	const want = `{"aps":{"content-available":1},"event":"request.created","id":"42","server":"tipsarr.example.org"}`
	if string(raw) != want {
		t.Fatalf("payload %s", raw)
	}
	var body map[string]any
	json.Unmarshal(raw, &body)
	if _, ok := body["aps"].(map[string]any)["alert"]; ok {
		t.Fatal("background payload has an alert")
	}
}
