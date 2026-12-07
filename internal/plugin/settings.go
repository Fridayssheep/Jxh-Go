package plugin

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zjutjh/jxh-go/internal/management/auth"
)

var (
	ErrForbidden    = errors.New("plugin operation forbidden")
	ErrInvalidInput = errors.New("invalid plugin input")
	ErrNotFound     = errors.New("plugin not found")
	ErrGroupMissing = errors.New("plugin group not found")
	ErrConflict     = errors.New("plugin settings revision conflict")
	ErrInvalidData  = errors.New("invalid plugin settings data")
)

type SettingsStore interface {
	LoadAllPluginSettings(ctx context.Context) ([]Setting, error)
	ListPluginSettings(ctx context.Context, pluginID string) ([]Setting, error)
	ListGroupPluginSettings(ctx context.Context, groupID int64) ([]Setting, error)
	UpdatePluginSetting(ctx context.Context, mutation UpdateSettingMutation) (Setting, error)
}

type GroupInfo struct {
	ID      string
	Name    string
	BotRole string
}

type GroupListQuery struct {
	Query  string
	Cursor string
	Limit  int
}

type GroupPageInfo struct {
	Items      []GroupInfo
	NextCursor string
	HasMore    bool
}

type GroupStore interface {
	ListPluginGroups(ctx context.Context, query GroupListQuery) (GroupPageInfo, error)
	GetPluginGroup(ctx context.Context, id string) (GroupInfo, bool, error)
}

type UpdateSettingMutation struct {
	Context          auth.Principal
	Request          auth.MutationContext
	OccurredAt       time.Time
	PluginID         string
	GroupID          *int64
	Enabled          bool
	ExpectedRevision uint64
}

type settingsSnapshot struct {
	ready  bool
	global map[string]bool
	groups map[string]map[int64]bool
}

type SettingsRuntime struct {
	state atomic.Pointer[settingsSnapshot]
}

func NewSettingsRuntime() *SettingsRuntime {
	runtime := &SettingsRuntime{}
	runtime.state.Store(&settingsSnapshot{global: map[string]bool{}, groups: map[string]map[int64]bool{}})
	return runtime
}

func (r *SettingsRuntime) Replace(settings []Setting) {
	next := &settingsSnapshot{ready: true, global: map[string]bool{}, groups: map[string]map[int64]bool{}}
	for _, setting := range settings {
		if setting.ScopeType == ScopeGlobal {
			next.global[setting.PluginID] = setting.Enabled
			continue
		}
		if setting.GroupID == nil {
			continue
		}
		groupsForPlugin := next.groups[setting.PluginID]
		if groupsForPlugin == nil {
			groupsForPlugin = map[int64]bool{}
			next.groups[setting.PluginID] = groupsForPlugin
		}
		groupsForPlugin[*setting.GroupID] = setting.Enabled
	}
	r.state.Store(next)
}

func (r *SettingsRuntime) Enabled(pluginID string, groupID int64, fallback bool) bool {
	state := r.state.Load()
	if state == nil || !state.ready {
		// Fail closed until the first successful database load. Otherwise a
		// transient startup failure would silently enable default_enabled plugins.
		return false
	}
	if groupsForPlugin, ok := state.groups[pluginID]; ok {
		if enabled, exists := groupsForPlugin[groupID]; exists {
			return enabled
		}
	}
	if enabled, ok := state.global[pluginID]; ok {
		return enabled
	}
	return fallback
}

type Options struct {
	Catalog *Catalog
	Store   SettingsStore
	Groups  GroupStore
	Status  *StatusRegistry
	Now     func() time.Time
}

type Service struct {
	catalog *Catalog
	store   SettingsStore
	groups  GroupStore
	status  *StatusRegistry
	now     func() time.Time
	runtime *SettingsRuntime
	mutex   sync.Mutex
}

func NewService(options Options) (*Service, error) {
	if options.Catalog == nil || options.Store == nil || options.Groups == nil || options.Now == nil {
		return nil, ErrInvalidInput
	}
	if options.Status == nil {
		options.Status = NewStatusRegistry()
	}
	return &Service{
		catalog: options.Catalog, store: options.Store, groups: options.Groups, status: options.Status, now: options.Now,
		runtime: NewSettingsRuntime(),
	}, nil
}

func (s *Service) Status(pluginID string) RuntimeStatus {
	if s == nil || s.status == nil {
		return RuntimeStatus{Status: StatusUnknown}
	}
	return s.status.Snapshot(pluginID, s.now())
}

func (s *Service) StatusRegistry() *StatusRegistry {
	if s == nil {
		return nil
	}
	return s.status
}

func (s *Service) Runtime() *SettingsRuntime {
	if s == nil {
		return nil
	}
	return s.runtime
}

func (s *Service) Catalog() *Catalog {
	if s == nil {
		return nil
	}
	return s.catalog
}

func (s *Service) Reload(ctx context.Context) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.reloadLocked(ctx)
}

func (s *Service) reloadLocked(ctx context.Context) error {
	settings, err := s.store.LoadAllPluginSettings(ctx)
	if err != nil {
		return fmt.Errorf("load plugin settings: %w", err)
	}
	s.runtime.Replace(settings)
	return nil
}

// Run periodically refreshes the in-memory enablement cache so a failed reload
// after a successful database write cannot leave the gateway stale forever.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reloadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := s.Reload(reloadCtx); err != nil && ctx.Err() == nil {
				log.Printf("reload plugin settings failed: %v", err)
			}
			cancel()
		}
	}
}

func (s *Service) Enabled(pluginID string, groupID int64) bool {
	manifest, ok := s.catalog.Get(pluginID)
	if !ok {
		return false
	}
	return s.runtime.Enabled(pluginID, groupID, manifest.DefaultEnabled)
}

func (s *Service) EnabledGroups(pluginID string) ([]int64, error) {
	manifest, ok := s.catalog.Get(pluginID)
	if !ok {
		return nil, ErrNotFound
	}
	out := make([]int64, 0)
	cursor := ""
	for {
		page, err := s.groups.ListPluginGroups(context.Background(), GroupListQuery{Cursor: cursor, Limit: 500})
		if err != nil {
			return nil, fmt.Errorf("list plugin groups: %w", err)
		}
		for _, group := range page.Items {
			groupID, err := strconv.ParseInt(group.ID, 10, 64)
			if err != nil || groupID <= 0 {
				continue
			}
			if s.runtime.Enabled(pluginID, groupID, manifest.DefaultEnabled) {
				out = append(out, groupID)
			}
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (s *Service) countEnabledGroups(ctx context.Context, manifest Manifest) (int, error) {
	count := 0
	cursor := ""
	for {
		page, err := s.groups.ListPluginGroups(ctx, GroupListQuery{Cursor: cursor, Limit: 500})
		if err != nil {
			return 0, fmt.Errorf("list groups for plugins: %w", err)
		}
		for _, group := range page.Items {
			groupID, parseErr := strconv.ParseInt(group.ID, 10, 64)
			if parseErr != nil {
				continue
			}
			if s.runtime.Enabled(manifest.ID, groupID, manifest.DefaultEnabled) {
				count++
			}
		}
		if !page.HasMore {
			return count, nil
		}
		cursor = page.NextCursor
	}
}

type PluginView struct {
	Manifest          Manifest
	Global            Setting
	HasGlobal         bool
	EnabledGroupCount int
}

func (s *Service) List(ctx context.Context, principal auth.Principal) ([]PluginView, []Invalid, error) {
	if !principal.Has(auth.PermissionSettingsRead) {
		return nil, nil, ErrForbidden
	}
	manifests, invalid := s.catalog.All()
	settings, err := s.store.LoadAllPluginSettings(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load plugin settings: %w", err)
	}
	global := make(map[string]Setting, len(settings))
	for _, setting := range settings {
		if setting.ScopeType == ScopeGlobal {
			global[setting.PluginID] = setting
		}
	}
	views := make([]PluginView, 0, len(manifests))
	for _, manifest := range manifests {
		setting, ok := global[manifest.ID]
		count, countErr := s.countEnabledGroups(ctx, manifest)
		if countErr != nil {
			return nil, nil, countErr
		}
		views = append(views, PluginView{Manifest: manifest, Global: setting, HasGlobal: ok, EnabledGroupCount: count})
	}
	return views, invalid, nil
}

func (s *Service) Get(ctx context.Context, principal auth.Principal, pluginID string) (PluginView, error) {
	if !principal.Has(auth.PermissionSettingsRead) {
		return PluginView{}, ErrForbidden
	}
	manifest, ok := s.catalog.Get(pluginID)
	if !ok {
		return PluginView{}, ErrNotFound
	}
	settings, err := s.store.ListPluginSettings(ctx, pluginID)
	if err != nil {
		return PluginView{}, fmt.Errorf("load plugin settings: %w", err)
	}
	view := PluginView{Manifest: manifest}
	for _, setting := range settings {
		if setting.ScopeType == ScopeGlobal {
			view.Global = setting
			view.HasGlobal = true
		}
	}
	count, err := s.countEnabledGroups(ctx, manifest)
	if err != nil {
		return PluginView{}, err
	}
	view.EnabledGroupCount = count
	return view, nil
}

type GroupState struct {
	Group   GroupInfo
	Enabled bool
	Source  string
	Setting *Setting
}

type GroupQuery struct {
	Query   string
	Enabled *bool
	Source  string
	Cursor  string
	Limit   int
}

type GroupPage struct {
	Items      []GroupState
	NextCursor string
	HasMore    bool
}

func (s *Service) ListGroups(ctx context.Context, principal auth.Principal, pluginID string, query GroupQuery) (GroupPage, error) {
	if !principal.Has(auth.PermissionSettingsRead) {
		return GroupPage{}, ErrForbidden
	}
	manifest, ok := s.catalog.Get(pluginID)
	if !ok {
		return GroupPage{}, ErrNotFound
	}
	settings, err := s.store.ListPluginSettings(ctx, pluginID)
	if err != nil {
		return GroupPage{}, fmt.Errorf("load plugin settings: %w", err)
	}
	global, groupSettings := splitPluginSettings(settings)
	limit := query.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	cursor := query.Cursor
	result := GroupPage{Items: make([]GroupState, 0, limit)}
	for {
		chunk, err := s.groups.ListPluginGroups(ctx, GroupListQuery{
			Query: strings.TrimSpace(query.Query), Cursor: cursor, Limit: 200,
		})
		if err != nil {
			return GroupPage{}, fmt.Errorf("list groups: %w", err)
		}
		for _, group := range chunk.Items {
			if query.Cursor != "" && group.ID <= query.Cursor {
				continue
			}
			groupID, parseErr := strconv.ParseInt(group.ID, 10, 64)
			if parseErr != nil {
				continue
			}
			state := resolveGroupState(manifest, group, groupID, global, groupSettings)
			if query.Enabled != nil && state.Enabled != *query.Enabled {
				continue
			}
			if query.Source != "" && state.Source != query.Source {
				continue
			}
			result.Items = append(result.Items, state)
			if len(result.Items) > limit {
				break
			}
		}
		if len(result.Items) > limit {
			result.Items = result.Items[:limit]
			result.HasMore = true
			result.NextCursor = result.Items[len(result.Items)-1].Group.ID
			break
		}
		if !chunk.HasMore {
			break
		}
		cursor = chunk.NextCursor
	}
	if result.HasMore && result.NextCursor == "" {
		result.NextCursor = result.Items[len(result.Items)-1].Group.ID
	}
	return result, nil
}

func (s *Service) GetGroupPlugin(ctx context.Context, principal auth.Principal, pluginID, groupID string) (GroupPluginState, error) {
	if !principal.Has(auth.PermissionSettingsRead) {
		return GroupPluginState{}, ErrForbidden
	}
	manifest, ok := s.catalog.Get(pluginID)
	if !ok {
		return GroupPluginState{}, ErrNotFound
	}
	group, found, err := s.groups.GetPluginGroup(ctx, groupID)
	if err != nil {
		return GroupPluginState{}, fmt.Errorf("get group: %w", err)
	}
	if !found {
		return GroupPluginState{}, ErrGroupMissing
	}
	groupIDValue, err := strconv.ParseInt(group.ID, 10, 64)
	if err != nil || groupIDValue <= 0 {
		return GroupPluginState{}, ErrInvalidInput
	}
	settings, err := s.store.ListPluginSettings(ctx, pluginID)
	if err != nil {
		return GroupPluginState{}, fmt.Errorf("load plugin settings: %w", err)
	}
	global, groupSettings := splitPluginSettings(settings)
	state := resolveGroupState(manifest, group, groupIDValue, global, groupSettings)
	return GroupPluginState{
		Group: group, Plugin: manifest, Enabled: state.Enabled, Source: state.Source, Setting: state.Setting,
	}, nil
}

func (s *Service) ListGroupPlugins(ctx context.Context, principal auth.Principal, groupID string) ([]GroupPluginState, error) {
	if !principal.Has(auth.PermissionSettingsRead) {
		return nil, ErrForbidden
	}
	group, found, err := s.groups.GetPluginGroup(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("get group: %w", err)
	}
	if !found {
		return nil, ErrGroupMissing
	}
	groupIDValue, err := strconv.ParseInt(group.ID, 10, 64)
	if err != nil || groupIDValue <= 0 {
		return nil, ErrInvalidInput
	}
	manifests, _ := s.catalog.All()
	globalSettings, err := s.store.LoadAllPluginSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load plugin settings: %w", err)
	}
	global, groupSettings := splitPluginSettings(globalSettings)
	items := make([]GroupPluginState, 0, len(manifests))
	for _, manifest := range manifests {
		state := resolveGroupState(manifest, group, groupIDValue, global, groupSettings)
		items = append(items, GroupPluginState{
			Group: group, Plugin: manifest, Enabled: state.Enabled, Source: state.Source, Setting: state.Setting,
		})
	}
	return items, nil
}

type GroupPluginState struct {
	Group   GroupInfo
	Plugin  Manifest
	Enabled bool
	Source  string
	Setting *Setting
}

func (s *Service) SetGlobal(ctx context.Context, principal auth.Principal, pluginID string, revision uint64, enabled bool, request auth.MutationContext) (Setting, error) {
	if !principal.Has(auth.PermissionSettingsWrite) {
		return Setting{}, ErrForbidden
	}
	if _, ok := s.catalog.Get(pluginID); !ok {
		return Setting{}, ErrNotFound
	}
	return s.update(ctx, principal, pluginID, nil, revision, enabled, request)
}

func (s *Service) SetGroup(ctx context.Context, principal auth.Principal, pluginID, groupID string, revision uint64, enabled bool, request auth.MutationContext) (Setting, error) {
	if !principal.Has(auth.PermissionSettingsWrite) {
		return Setting{}, ErrForbidden
	}
	if _, ok := s.catalog.Get(pluginID); !ok {
		return Setting{}, ErrNotFound
	}
	groupIDValue, err := strconv.ParseInt(groupID, 10, 64)
	if err != nil || groupIDValue <= 0 {
		return Setting{}, ErrInvalidInput
	}
	return s.update(ctx, principal, pluginID, &groupIDValue, revision, enabled, request)
}

func (s *Service) update(ctx context.Context, principal auth.Principal, pluginID string, groupID *int64, revision uint64, enabled bool, request auth.MutationContext) (Setting, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	setting, err := s.store.UpdatePluginSetting(ctx, UpdateSettingMutation{
		Context: principal, Request: request, OccurredAt: s.now(), PluginID: pluginID,
		GroupID: groupID, Enabled: enabled, ExpectedRevision: revision,
	})
	if err != nil {
		return Setting{}, fmt.Errorf("update plugin setting: %w", err)
	}
	reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := s.reloadLocked(reloadCtx); err != nil {
		log.Printf("reload plugin settings after update failed: %v", err)
	}
	cancel()
	return setting, nil
}

func splitPluginSettings(settings []Setting) (map[string]Setting, map[string]map[int64]Setting) {
	global := make(map[string]Setting)
	groupSettings := make(map[string]map[int64]Setting)
	for _, setting := range settings {
		if setting.ScopeType == ScopeGlobal {
			global[setting.PluginID] = setting
			continue
		}
		if setting.GroupID == nil {
			continue
		}
		groupsForPlugin := groupSettings[setting.PluginID]
		if groupsForPlugin == nil {
			groupsForPlugin = map[int64]Setting{}
			groupSettings[setting.PluginID] = groupsForPlugin
		}
		groupsForPlugin[*setting.GroupID] = setting
	}
	return global, groupSettings
}

func resolveGroupState(manifest Manifest, group GroupInfo, groupID int64, global map[string]Setting, groupSettings map[string]map[int64]Setting) GroupState {
	state := GroupState{Group: group, Enabled: manifest.DefaultEnabled, Source: "default"}
	if setting, ok := global[manifest.ID]; ok {
		state.Enabled = setting.Enabled
		state.Source = ScopeGlobal
		state.Setting = &setting
	}
	if groupsForPlugin, ok := groupSettings[manifest.ID]; ok {
		if setting, exists := groupsForPlugin[groupID]; exists {
			state.Enabled = setting.Enabled
			state.Source = ScopeGroup
			state.Setting = &setting
		}
	}
	return state
}
