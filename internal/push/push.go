// Package push holds the types shared by the platform senders and the HTTP server.
package push

import "context"

// Message is what a platform sender delivers. Everything is already validated and localized.
type Message struct {
	Token    string
	Sandbox  bool
	Title    string
	Body     string
	Event    string
	ID       string
	Category string
	Server   string // host of the Tipsarr server the alert is about, so the app opens the right account

	// Enrich: the app completes this alert itself with details from its own server before showing it. Title and Body
	// stay the fallback. APNs: mutable-content; FCM: data-only, so the app always runs.
	Enrich bool

	// Optional presentation (v0.3.0). Zero values keep the v0.2.0 behaviour and payload.
	Level    string // "", "passive", "active", "time-sensitive"
	Silent   bool   // no sound
	Thread   string // groups notifications; "" = one thread per id (v0.2.0)
	Collapse string // a newer push with the same value replaces the older one
	TTL      *int   // seconds Apple/Google keep it for an offline device; nil = 24 h (v0.2.0), 0 = now or never
	Image    string // https URL the app's notification extension downloads (iOS) / shown by Android

	// Live (v1.1.0): a Live Activity (iOS) / data-only (Android) update instead of an alert. No text at all.
	Live *Live

	// Background: a silent push that wakes the app so it can fetch from its own server (APNs push type
	// background, content-available; FCM data-only). No text at all; Title, Body and presentation are unused.
	Background bool
}

// Live is the state of a followed request: an enum and numbers only, never free text.
type Live struct {
	Stage        string
	Percent      int
	ETASeconds   int
	Timestamp    int64 // unix seconds the state was computed
	End          bool
	DismissAfter int  // seconds the ended surface stays, only with End
	High         bool // stage change: delivered now (APNs priority 10, FCM high)
}

type Status string

const (
	Sent         Status = "sent"
	InvalidToken Status = "invalid_token"
	RateLimited  Status = "rate_limited"
	// QuotaExceeded: the key's daily quota is used up, retry after the next UTC midnight (retryAfter).
	QuotaExceeded Status = "quota_exceeded"
	Failed        Status = "error"
)

// Result is the outcome for one message.
type Result struct {
	Status     Status `json:"status"`
	RetryAfter int    `json:"retryAfter,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Sender delivers one message to one platform (APNs or FCM).
type Sender interface {
	Send(ctx context.Context, m Message) Result
}
