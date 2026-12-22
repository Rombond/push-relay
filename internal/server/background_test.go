package server

import (
	"strings"
	"testing"
)

func background() map[string]any {
	return map[string]any{"platform": "ios", "token": iosTok, "event": "request.approved", "id": "42", "background": true}
}

func TestBackgroundOffByDefault(t *testing.T) {
	e := setup(t, defaults)
	resp, out := e.post(t, "/v1/push", e.key, background())
	if resp.StatusCode != 403 || out["error"] != "background pushes are off for this app" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	if len(e.ios.got) != 0 {
		t.Fatal("sent")
	}
}

func TestBackgroundSendsNoText(t *testing.T) {
	e := setup(t, defaults)
	e.s.Apps["tipsarr"].Background = true
	resp, out := e.post(t, "/v1/push", e.key, background())
	if resp.StatusCode != 200 || out["status"] != "sent" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	m := e.ios.got[0]
	if !m.Background || m.Title != "" || m.Body != "" || m.Event != "request.approved" || m.ID != "42" {
		t.Fatalf("%+v", m)
	}
	if got := httptestRecorder(t, e); !strings.Contains(got, `push_relay_background_total{app="tipsarr"} 1`) {
		t.Fatalf("metrics:\n%s", got)
	}
}

func TestBackgroundRefusesTextAndPresentation(t *testing.T) {
	e := setup(t, defaults)
	e.s.Apps["tipsarr"].FreeText = true // even an app that allows free text
	e.s.Apps["tipsarr"].Background = true
	for _, field := range []string{"title", "body", "level", "sound", "thread", "collapse", "image"} {
		r := background()
		r[field] = "passive"
		resp, out := e.post(t, "/v1/push", e.key, r)
		if resp.StatusCode != 400 || out["error"] != "background messages carry no text or presentation fields" {
			t.Fatalf("%s: %d %v", field, resp.StatusCode, out)
		}
	}
	r := background()
	r["ttl"] = 60
	if resp, _ := e.post(t, "/v1/push", e.key, r); resp.StatusCode != 400 {
		t.Fatalf("ttl: %d", resp.StatusCode)
	}
	if len(e.ios.got) != 0 {
		t.Fatal("sent")
	}
}

func TestBackgroundNeedsAKnownEvent(t *testing.T) {
	e := setup(t, defaults)
	e.s.Apps["tipsarr"].Background = true
	r := background()
	r["event"] = "no.such.event"
	if resp, out := e.post(t, "/v1/push", e.key, r); resp.StatusCode != 400 || out["error"] != "unknown event" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
}

func TestBackgroundIsNotLive(t *testing.T) {
	e := setup(t, defaults)
	e.s.Apps["tipsarr"].Background = true
	r := background()
	r["event"] = "live"
	r["live"] = map[string]any{"stage": "downloading", "percent": 10}
	if resp, out := e.post(t, "/v1/push", e.key, r); resp.StatusCode != 400 || out["error"] != "a message is either live or background" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
}

func TestBackgroundCountsAgainstTheDailyQuota(t *testing.T) {
	lim := defaults
	lim.DailyQuota = 1
	e := setup(t, lim)
	e.s.Apps["tipsarr"].Background = true
	if resp, _ := e.post(t, "/v1/push", e.key, background()); resp.StatusCode != 200 {
		t.Fatalf("first %d", resp.StatusCode)
	}
	if resp, out := e.post(t, "/v1/push", e.key, background()); resp.StatusCode != 429 || out["status"] != "quota_exceeded" {
		t.Fatalf("second %d %v", resp.StatusCode, out)
	}
}
