package fcm

import (
	"encoding/json"

	"github.com/Rombond/push-relay/internal/push"
)

// Enriched alert: data-only, so the app's FirebaseMessagingService always runs, fetches the details from its own
// server and builds the notification. title and body are the fallback text, channel and tag what the system would
// have used. A separate type keeps the alert message in fcm.go byte for byte unchanged.
type enrichBody struct {
	Message enrichMessage `json:"message"`
}

type enrichMessage struct {
	Token   string            `json:"token"`
	Data    map[string]string `json:"data"`
	Android enrichAndroid     `json:"android"`
}

type enrichAndroid struct {
	Priority    string `json:"priority"`
	CollapseKey string `json:"collapse_key,omitempty"`
	TTL         string `json:"ttl"`
}

func buildEnrich(m push.Message) []byte {
	a := buildAndroid(m)
	d := data(m)
	d["title"], d["body"] = m.Title, m.Body
	d["channel"], d["tag"] = a.Notification.ChannelID, a.Notification.Tag
	if m.Image != "" {
		d["image"] = m.Image
	}
	body, _ := json.Marshal(enrichBody{Message: enrichMessage{Token: m.Token, Data: d,
		Android: enrichAndroid{Priority: a.Priority, CollapseKey: a.CollapseKey, TTL: a.TTL}}})
	return body
}
