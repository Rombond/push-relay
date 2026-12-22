package fcm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Rombond/push-relay/internal/push"
)

func TestBackgroundIsDataOnly(t *testing.T) {
	var body map[string]map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
	}))
	defer srv.Close()
	c := NewWithClient("proj", srv.URL, srv.Client())
	res := c.Send(context.Background(), push.Message{Token: "tok", Title: "T", Body: "B", Event: "request.created", ID: "7",
		Category: "requests", Server: "tipsarr.example.org", Background: true})
	if res.Status != push.Sent {
		t.Fatalf("%v", res)
	}
	m := body["message"]
	if _, ok := m["notification"]; ok {
		t.Fatalf("background message has a notification: %v", m)
	}
	data := m["data"].(map[string]any)
	and := m["android"].(map[string]any)
	if m["token"] != "tok" || data["event"] != "request.created" || data["id"] != "7" || data["server"] != "tipsarr.example.org" ||
		and["priority"] != "normal" || and["ttl"] != "86400s" || and["collapse_key"] != "background" {
		t.Fatalf("body %v", body)
	}
	if _, ok := and["notification"]; ok {
		t.Fatalf("android block has a notification: %v", and)
	}
}
