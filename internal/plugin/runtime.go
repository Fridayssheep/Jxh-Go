package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	ErrPluginUnavailable = errors.New("plugin unavailable")
	ErrPluginBusy        = errors.New("plugin busy")
)

type ReplyRef struct {
	ID  int64 `json:"id,omitempty"`
	Seq int64 `json:"seq,omitempty"`
}

type MessageEvent struct {
	EventID    string    `json:"event_id"`
	Type       string    `json:"type"`
	OccurredAt time.Time `json:"occurred_at"`
	GroupID    int64     `json:"group_id"`
	UserID     int64     `json:"user_id"`
	MessageID  int64     `json:"message_id,omitempty"`
	Text       string    `json:"text"`
	AtUsers    []int64   `json:"at_users,omitempty"`
	Reply      *ReplyRef `json:"reply,omitempty"`
	BotRole    string    `json:"bot_role,omitempty"`
	ActorRole  string    `json:"actor_role,omitempty"`
	Command    string    `json:"command,omitempty"`
	Args       string    `json:"args,omitempty"`
}

type CommandResult struct {
	Handled bool   `json:"handled"`
	Reply   string `json:"reply,omitempty"`
}

type commandResponse struct {
	Handled bool `json:"handled"`
	Reply   *struct {
		Text string `json:"text"`
	} `json:"reply,omitempty"`
}

type observeTask struct {
	pluginID string
	url      string
	event    MessageEvent
}

type RuntimeOptions struct {
	Catalog        *Catalog
	Settings       *Service
	Status         *StatusRegistry
	CommandTimeout time.Duration
	ObserveQueue   int
	ObserveWorkers int
	Logger         *log.Logger
	HTTPClient     *http.Client
	PluginToken    func(pluginID string) string
}

const (
	defaultCommandGlobalConcurrency = 8
	defaultCommandPluginConcurrency = 2
)

type Runtime struct {
	catalog  *Catalog
	settings *Service
	status   *StatusRegistry
	client   *http.Client
	timeout  time.Duration
	logger   *log.Logger
	observe  chan observeTask
	workers  int

	commandGlobal    chan struct{}
	commandMu        sync.Mutex
	commandPerPlugin map[string]chan struct{}
	pluginToken      func(string) string
}

func NewRuntime(options RuntimeOptions) (*Runtime, error) {
	if options.Catalog == nil || options.Settings == nil {
		return nil, fmt.Errorf("plugin runtime dependencies are required")
	}
	if options.CommandTimeout <= 0 {
		options.CommandTimeout = 1500 * time.Millisecond
	}
	if options.ObserveQueue <= 0 {
		options.ObserveQueue = 64
	}
	if options.ObserveWorkers <= 0 {
		options.ObserveWorkers = 4
	}
	if options.Logger == nil {
		options.Logger = log.Default()
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if options.Status == nil {
		options.Status = options.Settings.StatusRegistry()
	}
	return &Runtime{
		catalog: options.Catalog, settings: options.Settings, status: options.Status,
		client: options.HTTPClient, timeout: options.CommandTimeout, logger: options.Logger,
		observe: make(chan observeTask, options.ObserveQueue), workers: options.ObserveWorkers,
		commandGlobal:    make(chan struct{}, defaultCommandGlobalConcurrency),
		commandPerPlugin: map[string]chan struct{}{},
		pluginToken:      options.PluginToken,
	}, nil
}

func (r *Runtime) Run(ctx context.Context) {
	var wait sync.WaitGroup
	for i := 0; i < r.workers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case task := <-r.observe:
					r.sendObserve(ctx, task)
				}
			}
		}()
	}
	<-ctx.Done()
	wait.Wait()
}

// TryAcquireCommand limits plugin HTTP callbacks so a slow plugin cannot occupy
// every event worker. The caller must ReleaseCommand after the callback returns.
func (r *Runtime) TryAcquireCommand(pluginID string) bool {
	select {
	case r.commandGlobal <- struct{}{}:
	default:
		return false
	}
	r.commandMu.Lock()
	slot := r.commandPerPlugin[pluginID]
	if slot == nil {
		slot = make(chan struct{}, defaultCommandPluginConcurrency)
		r.commandPerPlugin[pluginID] = slot
	}
	r.commandMu.Unlock()
	select {
	case slot <- struct{}{}:
		return true
	default:
		<-r.commandGlobal
		return false
	}
}

func (r *Runtime) ReleaseCommand(pluginID string) {
	r.commandMu.Lock()
	slot := r.commandPerPlugin[pluginID]
	r.commandMu.Unlock()
	if slot != nil {
		select {
		case <-slot:
		default:
		}
	}
	select {
	case <-r.commandGlobal:
	default:
	}
}

func (r *Runtime) Command(name string) (Manifest, Command, bool) {
	if r == nil {
		return Manifest{}, Command{}, false
	}
	return r.catalog.Command(name)
}

func (r *Runtime) Enabled(pluginID string, groupID int64) bool {
	if r == nil {
		return false
	}
	return r.settings.Enabled(pluginID, groupID)
}

func (r *Runtime) DispatchCommand(ctx context.Context, manifestID, commandName string, event MessageEvent) (CommandResult, error) {
	manifest, ok := r.catalog.Get(manifestID)
	if !ok {
		return CommandResult{}, ErrPluginUnavailable
	}
	for _, command := range manifest.Commands {
		if command.Name != commandName && !containsAlias(command.Aliases, commandName) {
			continue
		}
		timeout := time.Duration(command.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = r.timeout
		}
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		body, err := json.Marshal(event)
		if err != nil {
			return CommandResult{}, fmt.Errorf("encode plugin command event: %w", err)
		}
		request, err := http.NewRequestWithContext(callCtx, http.MethodPost, command.URL, bytes.NewReader(body))
		if err != nil {
			return CommandResult{}, fmt.Errorf("create plugin command request: %w", err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Plugin-ID", manifest.ID)
		request.Header.Set("X-Plugin-Command", command.Name)
		if r.pluginToken != nil {
			if token := strings.TrimSpace(r.pluginToken(manifest.ID)); token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
		}
		response, err := r.client.Do(request)
		if err != nil {
			return CommandResult{}, fmt.Errorf("plugin command request: %w", err)
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			return CommandResult{}, fmt.Errorf("plugin command returned status %d", response.StatusCode)
		}
		var parsed commandResponse
		decoder := json.NewDecoder(io.LimitReader(response.Body, 16*1024))
		if err := decoder.Decode(&parsed); err != nil {
			return CommandResult{}, fmt.Errorf("decode plugin command response: %w", err)
		}
		result := CommandResult{Handled: parsed.Handled}
		if parsed.Reply != nil {
			result.Reply = strings.TrimSpace(parsed.Reply.Text)
			if runes := []rune(result.Reply); len(runes) > maxPluginTextRunes {
				result.Reply = string(runes[:maxPluginTextRunes])
			}
		}
		return result, nil
	}
	return CommandResult{}, ErrPluginUnavailable
}

func (r *Runtime) Observe(event MessageEvent) {
	manifests, _ := r.catalog.All()
	for _, manifest := range manifests {
		if !containsString(manifest.Events.Observe, "group_message") || manifest.Events.ObserveURL == "" {
			continue
		}
		if !r.settings.Enabled(manifest.ID, event.GroupID) {
			continue
		}
		select {
		case r.observe <- observeTask{pluginID: manifest.ID, url: manifest.Events.ObserveURL, event: event}:
		default:
			r.logger.Printf("plugin observe queue full plugin=%s group=%d", manifest.ID, event.GroupID)
		}
	}
}

func (r *Runtime) sendObserve(ctx context.Context, task observeTask) {
	body, err := json.Marshal(task.event)
	if err != nil {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(callCtx, http.MethodPost, task.url, bytes.NewReader(body))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Plugin-ID", task.pluginID)
	if r.pluginToken != nil {
		if token := strings.TrimSpace(r.pluginToken(task.pluginID)); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	}
	response, err := r.client.Do(request)
	if err != nil {
		r.logger.Printf("plugin observe failed plugin=%s group=%d", task.pluginID, task.event.GroupID)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		r.logger.Printf("plugin observe returned status plugin=%s group=%d status=%d", task.pluginID, task.event.GroupID, response.StatusCode)
	}
}

func containsAlias(aliases []string, name string) bool {
	for _, alias := range aliases {
		if alias == name {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
