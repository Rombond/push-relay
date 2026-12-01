// Package server is the relay's HTTP API: POST /v1/push, POST /v1/register, POST /v1/push/batch, POST /v1/media, GET /m/{id}, GET /healthz.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/time/rate"

	"github.com/Rombond/push-relay/internal/config"
	"github.com/Rombond/push-relay/internal/limit"
	"github.com/Rombond/push-relay/internal/media"
	"github.com/Rombond/push-relay/internal/push"
	"github.com/Rombond/push-relay/internal/store"
	"github.com/Rombond/push-relay/internal/templates"
)

const (
	maxSingleBody = 8 << 10
	maxBatchBody  = 256 << 10
	maxBatchItems = 100
)

var (
	serverRe   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	idRe       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	iosTokenRe = regexp.MustCompile(`^[0-9a-fA-F]{64,512}$`) // Live Activity tokens are longer than device tokens
	androidRe  = regexp.MustCompile(`^[A-Za-z0-9:_-]{20,1000}$`)
	groupRe    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`) // thread and collapse
)

const (
	maxTTL      = 28 * 24 * 3600 // Apple keeps a push about 30 days at most
	maxImageURL = 512
)

// App is one registered application: its texts and one sender per platform ("ios", "android").
type App struct {
	Templates *templates.Set
	FreeText  bool // the request may carry its own title and body, and level/sound/thread/collapse/ttl
	Senders   map[string]push.Sender
	// ImageDomains: hosts an `image` URL may use ("cdn.example.org" or "*.example.org"). Media: may upload images.
	ImageDomains []string
	Media        bool
	// OpenRegistration: any server may get a public key with POST /v1/register.
	OpenRegistration bool
}

type Server struct {
	Store *store.Store
	Apps  map[string]*App
	Log   *slog.Logger
	Now   func() time.Time
	Quota int
	// LiveQuota: live updates per manual key per UTC day, 0 = unlimited (limits.live_daily_quota).
	LiveQuota int
	Media     *media.Store // nil = POST /v1/media and GET /m/ off
	keyLim    *limit.Limiter
	tokLim    *limit.Limiter
	met       *Metrics
	reg       config.Registration
	regLim    *limit.Limiter
	regMu     sync.Mutex
	// pending holds a place in the daily quota for each push that passed the check and is not recorded yet,
	// so parallel requests of one key cannot all pass before any of them is counted.
	pendMu  sync.Mutex
	pending map[string]int
}

func New(st *store.Store, apps map[string]*App, lim config.Limits, log *slog.Logger) *Server {
	perMin := lim.TokenPerMinute
	s := &Server{
		Store:     st,
		Apps:      apps,
		Log:       log,
		Now:       time.Now,
		Quota:     lim.DailyQuota,
		LiveQuota: lim.LiveDailyQuota,
		keyLim:    limit.New(rate.Limit(lim.KeyRate), lim.KeyBurst),
		tokLim:    limit.New(rate.Limit(float64(perMin)/60), max(3, perMin/2)),
		met:       newMetrics(),
		pending:   map[string]int{},
	}
	s.SetRegistration(config.Registration{NewKeysPerHour: 50, PerIPPerMinute: 30, DailyQuota: 200, LiveDailyQuota: 2000})
	s.met.Keys = st.CountKeys
	return s
}

func (s *Server) Metrics() *Metrics { return s.met }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/push", s.handlePush)
	mux.HandleFunc("POST /v1/push/batch", s.handleBatch)
	mux.HandleFunc("POST /v1/register", s.handleRegister)
	if s.Media != nil {
		mux.HandleFunc("POST /v1/media", s.handleMedia)
		mux.HandleFunc("GET /m/{id}", s.Media.Serve)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return mux
}

// Request is the fixed message shape. Unknown fields are rejected.
type Request struct {
	App      string `json:"app"`
	Platform string `json:"platform"`
	Token    string `json:"token"`
	Sandbox  bool   `json:"sandbox"`
	Event    string `json:"event"`
	ID       string `json:"id"`
	Lang     string `json:"lang"`
	Server   string `json:"server"` // optional: host (and port) of the Tipsarr server
	Title    string `json:"title"`  // optional, only for apps with free_text: replaces the template title
	Body     string `json:"body"`   // optional, only for apps with free_text: replaces the template body
	// v0.3.0, all optional; absent = the v0.2.0 payload. free_text apps only, except image (allow-list).
	Level    string `json:"level"`    // passive, active, time-sensitive
	Sound    string `json:"sound"`    // default, none
	Thread   string `json:"thread"`   // groups notifications (default: one group per id)
	Collapse string `json:"collapse"` // replaces the previous push with the same value
	TTL      *int   `json:"ttl"`      // seconds kept for an offline device (default 24 h), 0 = now or never
	Image    string `json:"image"`    // https URL on an allowed domain, or from POST /v1/media
	// v1.1.0: a live update (Live Activity / data-only) instead of an alert. Needs event "live".
	Live *LiveRequest `json:"live"`
}

// LiveRequest is the state of a followed request. Enum and numbers only: no text ever reaches the phone.
type LiveRequest struct {
	Stage        string `json:"stage"`
	Percent      int    `json:"percent"`
	ETASeconds   int    `json:"etaSeconds"`
	Timestamp    int64  `json:"timestamp"` // unix seconds, 0 = the relay's now
	End          bool   `json:"end"`
	DismissAfter int    `json:"dismissAfter"` // seconds, only with end
	Priority     string `json:"priority"`     // high (stage change) or low (progress, default)
}

var liveStages = map[string]bool{"requested": true, "approved": true, "searching": true, "downloading": true,
	"available": true, "declined": true, "failed": true}

const (
	maxLiveETA     = 30 * 24 * 3600
	maxLiveDismiss = 4 * 3600
	liveClockSkew  = 24 * 3600
)

// validateLive checks a live request. Presentation and text fields must be empty: a live message carries
// no text, so public keys may send it too.
func (s *Server) validateLive(req *Request) *httpError {
	if req.Event != "live" {
		return &httpError{http.StatusBadRequest, "live messages need event live"}
	}
	if req.Title != "" || req.Body != "" || req.Level != "" || req.Sound != "" || req.Thread != "" ||
		req.Collapse != "" || req.TTL != nil || req.Image != "" {
		return &httpError{http.StatusBadRequest, "live messages carry no text or presentation fields"}
	}
	l := req.Live
	if !liveStages[l.Stage] {
		return &httpError{http.StatusBadRequest, "invalid live stage"}
	}
	if l.Percent < 0 || l.Percent > 100 {
		return &httpError{http.StatusBadRequest, "percent must be 0 to 100"}
	}
	if l.ETASeconds < 0 || l.ETASeconds > maxLiveETA {
		return &httpError{http.StatusBadRequest, "etaSeconds must be 0 to 2592000"}
	}
	if l.Timestamp != 0 {
		if d := l.Timestamp - s.Now().Unix(); d > liveClockSkew || d < -liveClockSkew {
			return &httpError{http.StatusBadRequest, "timestamp too far from now"}
		}
	}
	if l.DismissAfter < 0 || l.DismissAfter > maxLiveDismiss {
		return &httpError{http.StatusBadRequest, "dismissAfter must be 0 to 14400"}
	}
	switch l.Priority {
	case "", "low", "high":
	default:
		return &httpError{http.StatusBadRequest, "priority must be high or low"}
	}
	return nil
}

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, max int64, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return &httpError{http.StatusRequestEntityTooLarge, "body too large"}
		}
		return &httpError{http.StatusBadRequest, "invalid JSON body"}
	}
	if _, err := dec.Token(); err != io.EOF {
		return &httpError{http.StatusBadRequest, "invalid JSON body"}
	}
	return nil
}

// authenticate checks the bearer key and the per-key rate limit.
func (s *Server) authenticate(r *http.Request) (store.Key, *httpError, time.Duration) {
	h := r.Header.Get("Authorization")
	raw, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || raw == "" {
		return store.Key{}, &httpError{http.StatusUnauthorized, "unauthorized"}, 0
	}
	key, err := s.Store.Lookup(raw)
	if errors.Is(err, store.ErrNotFound) {
		return store.Key{}, &httpError{http.StatusUnauthorized, "unauthorized"}, 0
	}
	if err != nil {
		s.Log.Error("key lookup", "err", err)
		return store.Key{}, &httpError{http.StatusInternalServerError, "internal error"}, 0
	}
	if ok, wait := s.keyLim.Allow(strconv.FormatInt(key.ID, 10)); !ok {
		return store.Key{}, &httpError{http.StatusTooManyRequests, "rate limit"}, wait
	}
	if err := s.Store.Touch(key, s.Now()); err != nil {
		s.Log.Error("touch key", "err", err)
	}
	return key, nil, 0
}

func retrySeconds(d time.Duration) int { return max(1, int((d+time.Second-1)/time.Second)) }

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	key, herr, wait := s.authenticate(r)
	if herr != nil {
		if herr.status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.Itoa(retrySeconds(wait)))
		}
		writeErr(w, herr.status, herr.msg)
		return
	}
	var req Request
	if err := decode(w, r, maxSingleBody, &req); err != nil {
		var he *httpError
		errors.As(err, &he)
		writeErr(w, he.status, he.msg)
		return
	}
	res, verr := s.process(r.Context(), key, req)
	if verr != nil {
		writeErr(w, verr.status, verr.msg)
		return
	}
	switch res.Status {
	case push.RateLimited, push.QuotaExceeded:
		w.Header().Set("Retry-After", strconv.Itoa(res.RetryAfter))
		writeJSON(w, http.StatusTooManyRequests, res)
	case push.Failed:
		writeJSON(w, http.StatusBadGateway, res)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	key, herr, wait := s.authenticate(r)
	if herr != nil {
		if herr.status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.Itoa(retrySeconds(wait)))
		}
		writeErr(w, herr.status, herr.msg)
		return
	}
	var body struct {
		Items []Request `json:"items"`
	}
	if err := decode(w, r, maxBatchBody, &body); err != nil {
		var he *httpError
		errors.As(err, &he)
		writeErr(w, he.status, he.msg)
		return
	}
	if len(body.Items) == 0 || len(body.Items) > maxBatchItems {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("items must hold 1 to %d entries", maxBatchItems))
		return
	}
	out := make([]push.Result, len(body.Items))
	for i, it := range body.Items {
		res, verr := s.process(r.Context(), key, it)
		if verr != nil {
			res = push.Result{Status: push.Failed, Error: verr.msg}
		}
		out[i] = res
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func tokenHash(platform, token string) string {
	h := sha256.Sum256([]byte(platform + ":" + token))
	return hex.EncodeToString(h[:])
}

func (s *Server) validate(key store.Key, req *Request) (*App, *httpError) {
	if req.App == "" {
		req.App = key.App
	}
	if req.App != key.App {
		return nil, &httpError{http.StatusForbidden, "key is not valid for this app"}
	}
	app := s.Apps[req.App]
	if app == nil {
		return nil, &httpError{http.StatusBadRequest, "unknown app"}
	}
	switch req.Platform {
	case "ios":
		if !iosTokenRe.MatchString(req.Token) {
			return nil, &httpError{http.StatusBadRequest, "invalid token"}
		}
	case "android":
		if !androidRe.MatchString(req.Token) {
			return nil, &httpError{http.StatusBadRequest, "invalid token"}
		}
	default:
		return nil, &httpError{http.StatusBadRequest, "platform must be ios or android"}
	}
	if app.Senders[req.Platform] == nil {
		return nil, &httpError{http.StatusBadRequest, "platform not configured for this app"}
	}
	if !idRe.MatchString(req.ID) {
		return nil, &httpError{http.StatusBadRequest, "invalid id"}
	}
	if req.Server != "" && !serverRe.MatchString(req.Server) {
		return nil, &httpError{http.StatusBadRequest, "invalid server"}
	}
	if req.Live != nil {
		if herr := s.validateLive(req); herr != nil {
			return nil, herr
		}
		return app, nil
	}
	if herr := s.validatePresentation(app, req, freeText(app, key)); herr != nil {
		return nil, herr
	}
	return app, nil
}

// freeText: public keys (open registration) always get the templates, whatever the app allows.
func freeText(app *App, key store.Key) bool { return app.FreeText && !key.Public }

// validatePresentation checks the v0.3.0 fields. They are free_text only: like the text, they decide what a lock
// screen shows and how loud, so a stolen key of a template-only app cannot use them.
func (s *Server) validatePresentation(app *App, req *Request, free bool) *httpError {
	if (req.Level != "" || req.Sound != "" || req.Thread != "" || req.Collapse != "" || req.TTL != nil) && !free {
		return &httpError{http.StatusBadRequest, "level, sound, thread, collapse and ttl need free_text for this app"}
	}
	switch req.Level {
	case "", "passive", "active", "time-sensitive":
	default:
		return &httpError{http.StatusBadRequest, "level must be passive, active or time-sensitive"}
	}
	switch req.Sound {
	case "", "default", "none":
	default:
		return &httpError{http.StatusBadRequest, "sound must be default or none"}
	}
	if req.Thread != "" && !groupRe.MatchString(req.Thread) {
		return &httpError{http.StatusBadRequest, "invalid thread"}
	}
	if req.Collapse != "" && !groupRe.MatchString(req.Collapse) {
		return &httpError{http.StatusBadRequest, "invalid collapse"}
	}
	if req.TTL != nil && (*req.TTL < 0 || *req.TTL > maxTTL) {
		return &httpError{http.StatusBadRequest, "ttl must be 0 to 2419200 seconds"}
	}
	if req.Image != "" && !s.imageAllowed(app, req.Image) {
		return &httpError{http.StatusBadRequest, "image must be an https URL on a domain allowed for this app"}
	}
	return nil
}

func (s *Server) imageAllowed(app *App, raw string) bool {
	if len(raw) > maxImageURL {
		return false
	}
	if app.Media && s.Media != nil && strings.HasPrefix(raw, s.Media.Prefix()) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, d := range app.ImageDomains {
		d = strings.ToLower(d)
		if host == d || (strings.HasPrefix(d, "*.") && strings.HasSuffix(host, d[1:])) {
			return true
		}
	}
	return false
}

// handleMedia stores one private image (raw JPEG or PNG body) and answers {"url","expiresAt"}.
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	key, herr, wait := s.authenticate(r)
	if herr != nil {
		if herr.status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.Itoa(retrySeconds(wait)))
		}
		writeErr(w, herr.status, herr.msg)
		return
	}
	if app := s.Apps[key.App]; app == nil || !app.Media {
		writeErr(w, http.StatusForbidden, "media uploads are off for this app")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.Media.MaxBytes)))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "image too large")
		return
	}
	u, exp, err := s.Media.Put(data)
	switch {
	case errors.Is(err, media.ErrType):
		writeErr(w, http.StatusUnsupportedMediaType, err.Error())
		return
	case errors.Is(err, media.ErrFull):
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.Log.Info("media", "key", key.ID, "app", key.App, "bytes", len(data))
	writeJSON(w, http.StatusOK, map[string]any{"url": u, "expiresAt": exp.UTC().Format(time.RFC3339)})
}

// hold is a place in a daily quota for a push that passed the check and is not recorded yet (see reserve).
type hold struct {
	s    *Server
	slot string // "" = no quota applies
}

// reserve checks a daily quota and holds one place for a push that is about to be sent. A single relay process
// owns the database, so a lock in memory is enough.
func (s *Server) reserve(slot string, q int, used func() (int, error)) (hold, bool, error) {
	s.pendMu.Lock()
	defer s.pendMu.Unlock()
	n, err := used()
	if err != nil {
		return hold{}, false, err
	}
	if n+s.pending[slot] >= q {
		return hold{}, false, nil
	}
	s.pending[slot]++
	return hold{s: s, slot: slot}, true, nil
}

// record stores the usage of the push and gives its place back in one step under the lock, so a concurrent check
// never sees the push both in the database and as held. While another process holds the SQLite write lock (a
// `relay keys` command), the write waits up to the busy timeout and quota checks of all keys wait with it.
func (h *hold) record(save func() error) error {
	if h.slot == "" {
		return save()
	}
	h.s.pendMu.Lock()
	defer h.s.pendMu.Unlock()
	err := save()
	h.s.dropLocked(h.slot)
	h.slot = ""
	return err
}

// release gives the place back without a record: the push was not sent (a limit refused it, or a panic).
func (h *hold) release() {
	if h.slot == "" {
		return
	}
	h.s.pendMu.Lock()
	defer h.s.pendMu.Unlock()
	h.s.dropLocked(h.slot)
	h.slot = ""
}

func (s *Server) dropLocked(slot string) {
	if s.pending[slot]--; s.pending[slot] <= 0 {
		delete(s.pending, slot)
	}
}

// process validates one request, applies the limits, delivers it and records the outcome.
// A non-nil *httpError means the request itself is wrong (nothing was sent).
func (s *Server) process(ctx context.Context, key store.Key, req Request) (push.Result, *httpError) {
	app, herr := s.validate(key, &req)
	if herr != nil {
		return push.Result{}, herr
	}
	if req.Live != nil {
		return s.processLive(ctx, key, app, req)
	}
	text, category, ok := app.Templates.Lookup(req.Event, req.Lang)
	if !ok {
		return push.Result{}, &httpError{http.StatusBadRequest, "unknown event"}
	}
	title, body := text.Title, text.Body
	if freeText(app, key) {
		// Never logged below: only who sent it and which device it went to.
		if t := cleanText(req.Title, maxTitleRunes); t != "" {
			title = t
		}
		if b := cleanText(req.Body, maxBodyRunes); b != "" {
			body = b
		}
	}
	th := tokenHash(req.Platform, req.Token)
	log := s.Log.With("key", key.ID, "app", req.App, "platform", req.Platform, "event", req.Event, "device", th[:8])

	now := s.Now()
	var held hold
	defer held.release() // no-op once recorded
	if q := s.quotaFor(key); q > 0 {
		slot := "alert:" + strconv.FormatInt(key.ID, 10) + ":" + now.UTC().Format(time.DateOnly) // the quota is per UTC day
		h, ok, err := s.reserve(slot, q, func() (int, error) { return s.Store.Today(key.ID, now) })
		if err != nil {
			log.Error("quota", "err", err)
			return push.Result{}, &httpError{http.StatusInternalServerError, "internal error"}
		}
		if ok {
			held = h
		} else {
			u := now.UTC()
			next := time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
			res := push.Result{Status: push.QuotaExceeded, RetryAfter: retrySeconds(next.Sub(now)), Error: "daily quota reached"}
			s.met.count(req.App, req.Platform, res.Status)
			s.met.inc("push_relay_quota_refusals_total", "app", req.App)
			return res, nil
		}
	}
	if ok, wait := s.tokLim.Allow(th); !ok {
		res := push.Result{Status: push.RateLimited, RetryAfter: retrySeconds(wait)}
		s.met.count(req.App, req.Platform, res.Status)
		return res, nil
	}

	res := app.Senders[req.Platform].Send(ctx, push.Message{
		Token: req.Token, Sandbox: req.Sandbox,
		Title: title, Body: body,
		Event: req.Event, ID: req.ID, Category: category, Server: req.Server,
		Level: req.Level, Silent: req.Sound == "none", Thread: req.Thread, Collapse: req.Collapse, TTL: req.TTL, Image: req.Image,
	})
	// A device that went away is a normal outcome, not a failure of the relay.
	if err := held.record(func() error { return s.Store.Record(key.ID, now, res.Status != push.Failed) }); err != nil {
		log.Error("record usage", "err", err)
	}
	s.met.count(req.App, req.Platform, res.Status)
	log.Info("push", "status", res.Status, "error", res.Error)
	return res, nil
}

const (
	maxTitleRunes = 100
	maxBodyRunes  = 300
)

// cleanText drops control characters and cuts the text to max runes.
func cleanText(s string, max int) string {
	out := make([]rune, 0, len(s))
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) {
			continue
		}
		out = append(out, r)
		if len(out) == max {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// processLive sends a validated live update. It has its own daily quota, apart from alerts.
func (s *Server) processLive(ctx context.Context, key store.Key, app *App, req Request) (push.Result, *httpError) {
	th := tokenHash(req.Platform, req.Token)
	log := s.Log.With("key", key.ID, "app", req.App, "platform", req.Platform, "event", req.Event, "device", th[:8])
	now := s.Now()
	var held hold
	defer held.release() // no-op once recorded
	if q := s.liveQuotaFor(key); q > 0 {
		slot := "live:" + strconv.FormatInt(key.ID, 10) + ":" + now.UTC().Format(time.DateOnly)
		h, ok, err := s.reserve(slot, q, func() (int, error) { return s.Store.LiveToday(key.ID, now) })
		if err != nil {
			log.Error("live quota", "err", err)
			return push.Result{}, &httpError{http.StatusInternalServerError, "internal error"}
		}
		if ok {
			held = h
		} else {
			u := now.UTC()
			next := time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
			res := push.Result{Status: push.QuotaExceeded, RetryAfter: retrySeconds(next.Sub(now)), Error: "daily live quota reached"}
			s.met.count(req.App, req.Platform, res.Status)
			s.met.inc("push_relay_quota_refusals_total", "app", req.App)
			return res, nil
		}
	}
	if ok, wait := s.tokLim.Allow(th); !ok {
		res := push.Result{Status: push.RateLimited, RetryAfter: retrySeconds(wait)}
		s.met.count(req.App, req.Platform, res.Status)
		return res, nil
	}
	l := req.Live
	ts := l.Timestamp
	if ts == 0 {
		ts = now.Unix()
	}
	res := app.Senders[req.Platform].Send(ctx, push.Message{
		Token: req.Token, Sandbox: req.Sandbox, Event: req.Event, ID: req.ID, Server: req.Server,
		Live: &push.Live{Stage: l.Stage, Percent: l.Percent, ETASeconds: l.ETASeconds, Timestamp: ts,
			End: l.End, DismissAfter: l.DismissAfter, High: l.Priority == "high"},
	})
	if err := held.record(func() error { return s.Store.RecordLive(key.ID, now, res.Status != push.Failed) }); err != nil {
		log.Error("record live usage", "err", err)
	}
	s.met.count(req.App, req.Platform, res.Status)
	s.met.inc("push_relay_live_total", "app", req.App)
	log.Info("live", "status", res.Status, "error", res.Error)
	return res, nil
}
