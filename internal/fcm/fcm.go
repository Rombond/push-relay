// Package fcm sends notifications through Firebase Cloud Messaging (HTTP v1).
package fcm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"golang.org/x/oauth2/google"

	"github.com/Rombond/push-relay/internal/push"
)

const (
	BaseURL = "https://fcm.googleapis.com"
	scope   = "https://www.googleapis.com/auth/firebase.messaging"
)

type Client struct {
	project string
	base    string
	http    *http.Client
}

// New builds a client that fetches and refreshes its own OAuth2 token from a service account file.
func New(ctx context.Context, project string, credentials []byte) (*Client, error) {
	conf, err := google.JWTConfigFromJSON(credentials, scope)
	if err != nil {
		return nil, fmt.Errorf("parse FCM credentials: %w", err)
	}
	return &Client{project: project, base: BaseURL, http: conf.Client(ctx)}, nil
}

// NewWithClient is for tests: any client, any base URL.
func NewWithClient(project, base string, c *http.Client) *Client {
	return &Client{project: project, base: base, http: c}
}

type sendBody struct {
	Message message `json:"message"`
}

type message struct {
	Token        string            `json:"token"`
	Notification notification      `json:"notification"`
	Data         map[string]string `json:"data"`
	Android      android           `json:"android"`
}

// Field order and omitempty keep a v0.2.0 message byte for byte identical (regression_test.go).
type notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Image string `json:"image,omitempty"`
}

type android struct {
	Priority     string       `json:"priority"`
	CollapseKey  string       `json:"collapse_key,omitempty"`
	Notification androidNotif `json:"notification"`
	TTL          string       `json:"ttl"`
}

type androidNotif struct {
	ChannelID            string `json:"channel_id"`
	Tag                  string `json:"tag,omitempty"`
	NotificationPriority string `json:"notification_priority,omitempty"`
}

func data(m push.Message) map[string]string {
	d := map[string]string{"event": m.Event, "id": m.ID}
	if m.Server != "" {
		d["server"] = m.Server
	}
	if m.Thread != "" {
		d["thread"] = m.Thread
	}
	if m.Silent { // Android plays the channel's sound: the app may pick a silent channel from this
		d["sound"] = "none"
	}
	return d
}

func buildAndroid(m push.Message) android {
	a := android{Priority: "high", TTL: "86400s", Notification: androidNotif{ChannelID: m.Category, Tag: m.ID}}
	switch m.Level {
	case "passive":
		a.Priority, a.Notification.NotificationPriority = "normal", "PRIORITY_LOW"
	case "time-sensitive":
		a.Notification.NotificationPriority = "PRIORITY_HIGH"
	}
	if m.Collapse != "" {
		a.CollapseKey, a.Notification.Tag = m.Collapse, m.Collapse // same tag = replaces the shown notification
	}
	if m.TTL != nil {
		a.TTL = strconv.Itoa(*m.TTL) + "s"
	}
	return a
}

// Live update (v1.1.0): data-only, so the app's FirebaseMessagingService always runs and redraws its
// ongoing notification. A separate type keeps the alert message above byte for byte unchanged.
type liveBody struct {
	Message liveMessage `json:"message"`
}

type liveMessage struct {
	Token   string            `json:"token"`
	Data    map[string]string `json:"data"`
	Android liveAndroid       `json:"android"`
}

type liveAndroid struct {
	Priority    string `json:"priority"`
	CollapseKey string `json:"collapse_key"`
	TTL         string `json:"ttl"`
}

func buildLive(m push.Message) []byte {
	l := m.Live
	d := map[string]string{
		"event": m.Event, "id": m.ID, "stage": l.Stage,
		"percent": strconv.Itoa(l.Percent), "etaSeconds": strconv.Itoa(l.ETASeconds),
		"updatedAt": strconv.FormatInt(l.Timestamp, 10), "end": strconv.FormatBool(l.End),
		"dismissAfter": strconv.Itoa(l.DismissAfter),
	}
	if m.Server != "" {
		d["server"] = m.Server
	}
	a := liveAndroid{Priority: "normal", CollapseKey: "live-" + m.ID, TTL: "3600s"}
	if l.High {
		a.Priority = "high"
	}
	if l.End {
		a.TTL = "14400s"
	}
	body, _ := json.Marshal(liveBody{Message: liveMessage{Token: m.Token, Data: d, Android: a}})
	return body
}

// Background: data-only, so the app's FirebaseMessagingService runs and nothing is shown. A separate type keeps
// the alert message above byte for byte unchanged.
type backgroundBody struct {
	Message backgroundMessage `json:"message"`
}

type backgroundMessage struct {
	Token   string            `json:"token"`
	Data    map[string]string `json:"data"`
	Android backgroundAndroid `json:"android"`
}

type backgroundAndroid struct {
	Priority    string `json:"priority"`
	CollapseKey string `json:"collapse_key"`
	TTL         string `json:"ttl"`
}

func buildBackground(m push.Message) []byte {
	d := map[string]string{"event": m.Event, "id": m.ID}
	if m.Server != "" {
		d["server"] = m.Server
	}
	body, _ := json.Marshal(backgroundBody{Message: backgroundMessage{Token: m.Token, Data: d,
		// One collapse key: a device that was offline gets one wake-up, not one per change.
		Android: backgroundAndroid{Priority: "normal", CollapseKey: "background", TTL: "86400s"}}})
	return body
}

func (c *Client) Send(ctx context.Context, m push.Message) push.Result {
	body, _ := json.Marshal(sendBody{Message: message{
		Token:        m.Token,
		Notification: notification{Title: m.Title, Body: m.Body, Image: m.Image},
		Data:         data(m),
		Android:      buildAndroid(m),
	}})
	if m.Enrich {
		body = buildEnrich(m)
	}
	if m.Live != nil {
		body = buildLive(m)
	} else if m.Background {
		body = buildBackground(m)
	}
	url := fmt.Sprintf("%s/v1/projects/%s/messages:send", c.base, c.project)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return push.Result{Status: push.Failed, Error: "build request"}
	}
	req.Header.Set("content-type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return push.Result{Status: push.Failed, Error: "fcm unreachable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return push.Result{Status: push.Sent}
	}
	var fail struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&fail)
	code := fail.Error.Status
	for _, d := range fail.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	switch {
	case resp.StatusCode == http.StatusNotFound, code == "UNREGISTERED",
		code == "INVALID_ARGUMENT", code == "SENDER_ID_MISMATCH":
		return push.Result{Status: push.InvalidToken}
	case resp.StatusCode == http.StatusTooManyRequests, code == "QUOTA_EXCEEDED":
		retry := 60
		if v, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && v > 0 {
			retry = v
		}
		return push.Result{Status: push.RateLimited, RetryAfter: retry}
	}
	msg := code
	if msg == "" {
		msg = "fcm status " + strconv.Itoa(resp.StatusCode)
	}
	return push.Result{Status: push.Failed, Error: msg}
}
