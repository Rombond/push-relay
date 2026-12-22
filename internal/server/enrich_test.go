package server

import (
	"testing"

	"github.com/Rombond/push-relay/internal/config"
)

// A public key may ask for enrich, and still only the template text leaves the relay.
func TestEnrichWithAPublicKeyKeepsTheTemplateText(t *testing.T) {
	e := regEnv(t, config.Registration{NewKeysPerHour: 50, DailyQuota: 200}) // the app allows free text
	_, out := e.post(t, "/v1/register", "", regBody(inst1))
	key := out["key"].(string)
	r := good()
	r["enrich"] = true
	r["title"], r["body"] = "Spam", "Spam"
	if resp, out := e.post(t, "/v1/push", key, r); resp.StatusCode != 200 || out["status"] != "sent" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	m := e.ios.got[0]
	if !m.Enrich || m.Title != "Demande approuvée" || m.Body != "Votre demande a été approuvée." || m.Image != "" {
		t.Fatalf("%+v", m)
	}
	// the presentation fields stay refused
	r["level"] = "time-sensitive"
	if resp, _ := e.post(t, "/v1/push", key, r); resp.StatusCode != 400 {
		t.Fatalf("level with a public key: %d", resp.StatusCode)
	}
}

func TestEnrichIsPerMessage(t *testing.T) {
	e := setup(t, defaults)
	rich, off := good(), good()
	rich["enrich"], off["enrich"] = true, false
	rich["platform"], rich["token"] = "android", andTok
	resp, _ := e.post(t, "/v1/push/batch", e.key, map[string]any{"items": []any{rich, good(), off}})
	if resp.StatusCode != 200 || len(e.andr.got) != 1 || len(e.ios.got) != 2 {
		t.Fatalf("%d android %d ios %d", resp.StatusCode, len(e.andr.got), len(e.ios.got))
	}
	if !e.andr.got[0].Enrich || e.ios.got[0].Enrich || e.ios.got[1].Enrich {
		t.Fatalf("android %+v ios %+v", e.andr.got, e.ios.got)
	}
}

func TestEnrichIsNotLive(t *testing.T) {
	e := setup(t, defaults)
	r := liveItem()
	r["enrich"] = true
	if resp, out := e.post(t, "/v1/push", e.key, r); resp.StatusCode != 400 || out["error"] != "enrich is for alerts, not live messages" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	if len(e.ios.got) != 0 {
		t.Fatal("sent")
	}
}
