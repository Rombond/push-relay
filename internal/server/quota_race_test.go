package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rombond/push-relay/internal/push"
)

// pushStatus posts one push and returns the status of the answer; unlike post it is safe in other goroutines.
func (e *env) pushStatus(body map[string]any) (string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest("POST", e.srv.URL+"/v1/push", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Status, nil
}

// slowSender holds every push for a while, like a slow upstream, so parallel requests overlap.
type slowSender struct{ sent atomic.Int32 }

func (s *slowSender) Send(context.Context, push.Message) push.Result {
	time.Sleep(50 * time.Millisecond)
	s.sent.Add(1)
	return push.Result{Status: push.Sent}
}

func TestDailyQuotaHoldsUnderParallelRequests(t *testing.T) {
	lim := defaults
	lim.DailyQuota = 3
	lim.LiveDailyQuota = 2
	e := setup(t, lim)
	slow := &slowSender{}
	e.s.Apps["tipsarr"].Senders["ios"] = slow
	fire := func(n int, body func(i int) map[string]any) map[string]int {
		var mu sync.Mutex
		counts := map[string]int{}
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				status, err := e.pushStatus(body(i)) // t.Fatal must not be called from this goroutine
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				counts[status]++
				mu.Unlock()
			}()
		}
		wg.Wait()
		return counts
	}
	got := fire(10, func(i int) map[string]any {
		r := good()
		r["token"] = strings.Repeat(fmt.Sprintf("%02x", i), 32)
		return r
	})
	if got["sent"] != 3 || got["quota_exceeded"] != 7 || slow.sent.Load() != 3 {
		t.Fatalf("alerts %v, sent upstream %d", got, slow.sent.Load())
	}
	got = fire(6, func(i int) map[string]any {
		return map[string]any{"platform": "ios", "token": strings.Repeat(fmt.Sprintf("%02x", 40+i), 32), "event": "live",
			"id": "7", "live": map[string]any{"stage": "downloading", "percent": 10}}
	})
	if got["sent"] != 2 || got["quota_exceeded"] != 4 || slow.sent.Load() != 5 {
		t.Fatalf("live %v, sent upstream %d", got, slow.sent.Load())
	}
	// Nothing stays reserved once the pushes are recorded.
	e.s.pendMu.Lock()
	left := len(e.s.pending)
	e.s.pendMu.Unlock()
	if left != 0 {
		t.Fatalf("pending %v", e.s.pending)
	}
}

// hookHandler runs fn once when the first "push" log line is written: the usage is recorded by then.
type hookHandler struct {
	fn   func()
	done bool
}

func (h *hookHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "push" && !h.done {
		h.done = true
		h.fn()
	}
	return nil
}
func (h *hookHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *hookHandler) WithGroup(string) slog.Handler            { return h }
func (h *hookHandler) Enabled(context.Context, slog.Level) bool { return true }

// A push that is recorded no longer holds a place: a check right after it must count it once, not twice.
func TestDailyQuotaCountsARecordedPushOnce(t *testing.T) {
	lim := defaults
	lim.DailyQuota = 2
	e := setup(t, lim)
	key, err := e.st.Lookup(e.key)
	if err != nil {
		t.Fatal(err)
	}
	var second push.Result
	h := &hookHandler{fn: func() {
		second, _ = e.s.process(context.Background(), key, Request{Platform: "ios", Token: strings.Repeat("11", 32), Event: "request.approved", ID: "2"})
	}}
	e.s.Log = slog.New(h)
	first, _ := e.s.process(context.Background(), key, Request{Platform: "ios", Token: iosTok, Event: "request.approved", ID: "1"})
	if first.Status != push.Sent || second.Status != push.Sent {
		t.Fatalf("quota 2: first %+v, second %+v", first, second)
	}
}

// A push that a device token limit refuses after the quota check gives its place back.
func TestDailyQuotaPlaceGivenBackWhenNotSent(t *testing.T) {
	lim := defaults
	lim.DailyQuota = 5
	lim.TokenPerMinute = 1 // burst 3 per device token
	e := setup(t, lim)
	for range 5 {
		e.post(t, "/v1/push", e.key, good())
	}
	e.s.pendMu.Lock()
	left := len(e.s.pending)
	e.s.pendMu.Unlock()
	if left != 0 || len(e.ios.got) != 3 {
		t.Fatalf("pending %v, sent %d", e.s.pending, len(e.ios.got))
	}
}
