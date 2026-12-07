package plugin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPluginMessageBytes = 24 * 1024
	maxPluginTextRunes    = 5000
)

type Sender interface {
	SendGroupText(ctx context.Context, groupID int64, text string) error
}

type GatewayOptions struct {
	Addr          string
	Token         string
	Tokens        map[string]string
	MaxConcurrent int
	Timeout       time.Duration
	Catalog       *Catalog
	Settings      *Service
	Status        *StatusRegistry
	Sender        Sender
	Logger        *log.Logger
}

type Gateway struct {
	addr        string
	legacyToken string
	tokens      map[string]string
	timeout     time.Duration
	catalog     *Catalog
	settings    *Service
	status      *StatusRegistry
	sender      Sender
	logger      *log.Logger
	slots       chan struct{}
	limiter     *rateLimiter
	server      *http.Server
}

func NewGateway(options GatewayOptions) (*Gateway, error) {
	if options.Catalog == nil || options.Settings == nil || options.Sender == nil {
		return nil, fmt.Errorf("plugin gateway dependencies are required")
	}
	if strings.TrimSpace(options.Addr) == "" {
		return nil, fmt.Errorf("plugin gateway address is required")
	}
	if options.MaxConcurrent <= 0 {
		options.MaxConcurrent = 4
	}
	if options.Timeout <= 0 {
		options.Timeout = 10 * time.Second
	}
	if options.Logger == nil {
		options.Logger = log.Default()
	}
	if options.Status == nil {
		options.Status = options.Settings.StatusRegistry()
	}
	legacyToken := strings.TrimSpace(options.Token)
	if legacyToken != "" {
		if err := validatePluginToken(legacyToken); err != nil {
			return nil, fmt.Errorf("legacy plugin gateway token: %w", err)
		}
	}
	tokens := make(map[string]string, len(options.Tokens))
	for id, token := range options.Tokens {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		if !pluginIDPattern.MatchString(id) {
			return nil, fmt.Errorf("plugin gateway token has invalid plugin id")
		}
		if err := validatePluginToken(token); err != nil {
			return nil, fmt.Errorf("plugin %s gateway token: %w", id, err)
		}
		tokens[id] = token
	}
	if legacyToken == "" && len(tokens) == 0 {
		return nil, fmt.Errorf("at least one plugin gateway token is required")
	}
	if legacyToken != "" {
		log.Printf("plugin gateway legacy shared token is deprecated; configure per-plugin tokens")
	}
	gateway := &Gateway{
		addr: options.Addr, legacyToken: legacyToken, tokens: tokens, timeout: options.Timeout,
		catalog: options.Catalog, settings: options.Settings, status: options.Status,
		sender: options.Sender, logger: options.Logger,
		slots: make(chan struct{}, options.MaxConcurrent), limiter: newRateLimiter(250 * time.Millisecond),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", gateway.health)
	mux.HandleFunc("/v1/heartbeat", gateway.heartbeat)
	mux.HandleFunc("/v1/groups", gateway.groups)
	mux.HandleFunc("/v1/messages", gateway.messages)
	gateway.server = &http.Server{
		Addr:              options.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return gateway, nil
}

func (g *Gateway) Server() *http.Server {
	return g.server
}

func (g *Gateway) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func (g *Gateway) heartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writePluginError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	pluginID, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	if _, exists := g.catalog.Get(pluginID); !exists {
		writePluginError(w, http.StatusNotFound, "plugin_not_found")
		return
	}
	g.status.Heartbeat(pluginID, time.Now())
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) groups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writePluginError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	pluginID, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	if _, exists := g.catalog.Get(pluginID); !exists {
		writePluginError(w, http.StatusNotFound, "plugin_not_found")
		return
	}
	groups, err := g.settings.EnabledGroups(pluginID)
	if err != nil {
		g.logger.Printf("list plugin enabled groups failed plugin=%s: %v", pluginID, err)
		writePluginError(w, http.StatusInternalServerError, "groups_unavailable")
		return
	}
	if groups == nil {
		groups = []int64{}
	}
	writePluginJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

type pluginMessageRequest struct {
	GroupID int64  `json:"group_id"`
	Text    string `json:"text"`
}

func (g *Gateway) messages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writePluginError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	pluginID, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	if _, exists := g.catalog.Get(pluginID); !exists {
		writePluginError(w, http.StatusNotFound, "plugin_not_found")
		return
	}
	var body pluginMessageRequest
	if err := decodePluginJSON(w, r, &body); err != nil {
		writePluginError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	text := strings.TrimSpace(body.Text)
	if body.GroupID <= 0 || text == "" || len([]rune(text)) > maxPluginTextRunes {
		writePluginError(w, http.StatusBadRequest, "invalid_message")
		return
	}
	if !g.settings.Enabled(pluginID, body.GroupID) {
		g.logger.Printf("plugin send denied plugin=%s group=%d reason=disabled", pluginID, body.GroupID)
		writePluginError(w, http.StatusForbidden, "plugin_disabled_for_group")
		return
	}
	if !g.limiter.Allow(pluginID, time.Now()) {
		writePluginError(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	case <-r.Context().Done():
		writePluginError(w, http.StatusRequestTimeout, "request_canceled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), g.timeout)
	defer cancel()
	if err := g.sender.SendGroupText(ctx, body.GroupID, text); err != nil {
		g.logger.Printf("plugin send failed plugin=%s group=%d length=%d", pluginID, body.GroupID, len([]rune(text)))
		writePluginError(w, http.StatusBadGateway, "send_failed")
		return
	}
	g.status.Sent(pluginID, time.Now())
	g.logger.Printf("plugin send success plugin=%s group=%d length=%d", pluginID, body.GroupID, len([]rune(text)))
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if token == "" {
		writePluginError(w, http.StatusUnauthorized, "unauthorized")
		return "", false
	}
	headerID := strings.TrimSpace(r.Header.Get("X-Plugin-ID"))
	derivedID := ""
	for id, expected := range g.tokens {
		if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1 {
			derivedID = id
			break
		}
	}
	if derivedID == "" && g.legacyToken != "" &&
		subtle.ConstantTimeCompare([]byte(token), []byte(g.legacyToken)) == 1 {
		if !pluginIDPattern.MatchString(headerID) {
			writePluginError(w, http.StatusBadRequest, "invalid_plugin_id")
			return "", false
		}
		return headerID, true
	}
	if derivedID == "" {
		writePluginError(w, http.StatusUnauthorized, "unauthorized")
		return "", false
	}
	if headerID != "" && headerID != derivedID {
		writePluginError(w, http.StatusUnauthorized, "plugin_id_mismatch")
		return "", false
	}
	return derivedID, true
}

func validatePluginToken(token string) error {
	if token == "" {
		return fmt.Errorf("token is required")
	}
	if strings.HasPrefix(strings.ToLower(token), "change-me") {
		return fmt.Errorf("placeholder token is not allowed")
	}
	return nil
}

func decodePluginJSON(w http.ResponseWriter, r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxPluginMessageBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing request data")
	}
	return nil
}

func writePluginJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writePluginError(w http.ResponseWriter, status int, code string) {
	writePluginJSON(w, status, map[string]any{"error": code})
}

type rateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     map[string]time.Time
}

func newRateLimiter(interval time.Duration) *rateLimiter {
	return &rateLimiter{interval: interval, next: map[string]time.Time{}}
}

func (l *rateLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	next, ok := l.next[key]
	if ok && now.Before(next) {
		return false
	}
	l.next[key] = now.Add(l.interval)
	return true
}

var _ = strconv.Itoa
