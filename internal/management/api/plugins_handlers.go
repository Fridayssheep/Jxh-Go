package adminapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/zjutjh/jxh-go/internal/management/auth"
	"github.com/zjutjh/jxh-go/internal/plugin"
)

type PluginOperations interface {
	List(context.Context, auth.Principal) ([]plugin.PluginView, []plugin.Invalid, error)
	Get(context.Context, auth.Principal, string) (plugin.PluginView, error)
	Status(string) plugin.RuntimeStatus
	ListGroups(context.Context, auth.Principal, string, plugin.GroupQuery) (plugin.GroupPage, error)
	ListGroupPlugins(context.Context, auth.Principal, string) ([]plugin.GroupPluginState, error)
	SetGlobal(context.Context, auth.Principal, string, uint64, bool, auth.MutationContext) (plugin.Setting, error)
	SetGroup(context.Context, auth.Principal, string, string, uint64, bool, auth.MutationContext) (plugin.Setting, error)
	GetGroupPlugin(context.Context, auth.Principal, string, string) (plugin.GroupPluginState, error)
}

type PluginHandlers struct {
	service PluginOperations
}

func NewPluginHandlers(service PluginOperations) (*PluginHandlers, error) {
	if service == nil {
		return nil, fmt.Errorf("plugin service is required")
	}
	return &PluginHandlers{service: service}, nil
}

func (h *PluginHandlers) Register(router *Router) error {
	if router == nil {
		return fmt.Errorf("admin router is required")
	}
	routes := []struct {
		method  string
		pattern string
		options RouteOptions
		handler http.HandlerFunc
	}{
		{http.MethodGet, "/api/admin/v1/plugins", RouteOptions{Permission: auth.PermissionSettingsRead}, h.list},
		{http.MethodGet, "/api/admin/v1/plugins/{plugin_id}", RouteOptions{Permission: auth.PermissionSettingsRead}, h.get},
		{http.MethodGet, "/api/admin/v1/plugins/{plugin_id}/groups", RouteOptions{Permission: auth.PermissionSettingsRead}, h.listGroups},
		{http.MethodGet, "/api/admin/v1/groups/{group_id}/plugins", RouteOptions{Permission: auth.PermissionSettingsRead}, h.listGroupPlugins},
		{http.MethodPatch, "/api/admin/v1/plugins/{plugin_id}/global", mutationRoute(auth.PermissionSettingsWrite), h.updateGlobal},
		{http.MethodPatch, "/api/admin/v1/plugins/{plugin_id}/groups/{group_id}", mutationRoute(auth.PermissionSettingsWrite), h.updateGroup},
	}
	for _, route := range routes {
		if err := router.HandleFunc(route.method, route.pattern, route.options, route.handler); err != nil {
			return err
		}
	}
	return nil
}

type pluginPageDTO struct {
	Key   string          `json:"key"`
	Label string          `json:"label"`
	Icon  string          `json:"icon"`
	Kind  plugin.PageKind `json:"kind"`
	URL   string          `json:"url,omitempty"`
}

type pluginCommandDTO struct {
	Name           string                   `json:"name"`
	Aliases        []string                 `json:"aliases"`
	Description    string                   `json:"description"`
	Permission     plugin.CommandPermission `json:"permission"`
	RequireMention bool                     `json:"require_mention"`
}

type pluginSettingDTO struct {
	Enabled   bool       `json:"enabled"`
	Revision  uint64     `json:"revision"`
	UpdatedAt *time.Time `json:"updated_at"`
	Source    string     `json:"source,omitempty"`
}

type pluginDTO struct {
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	Description       string             `json:"description"`
	ManifestVersion   string             `json:"manifest_version"`
	Icon              string             `json:"icon"`
	Order             int                `json:"order"`
	DefaultEnabled    bool               `json:"default_enabled"`
	Pages             []pluginPageDTO    `json:"pages"`
	Commands          []pluginCommandDTO `json:"commands"`
	Status            plugin.Status      `json:"status"`
	LastSeenAt        *time.Time         `json:"last_seen_at"`
	LastSendAt        *time.Time         `json:"last_send_at"`
	Global            pluginSettingDTO   `json:"global"`
	EnabledGroupCount int                `json:"enabled_group_count"`
}

type pluginListDTO struct {
	Items          []pluginDTO      `json:"items"`
	InvalidPlugins []plugin.Invalid `json:"invalid_plugins"`
}

type pluginGroupDTO struct {
	GroupID  string `json:"group_id"`
	Name     string `json:"name"`
	BotRole  string `json:"bot_role"`
	Enabled  bool   `json:"enabled"`
	Source   string `json:"source"`
	Revision uint64 `json:"revision"`
}

type pluginGroupPageDTO struct {
	Items      []pluginGroupDTO `json:"items"`
	NextCursor *string          `json:"next_cursor"`
	HasMore    bool             `json:"has_more"`
	Global     pluginSettingDTO `json:"global"`
}

type groupPluginDTO struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Version     string        `json:"manifest_version"`
	Icon        string        `json:"icon"`
	Order       int           `json:"order"`
	Status      plugin.Status `json:"status"`
	Enabled     bool          `json:"enabled"`
	Source      string        `json:"source"`
	Revision    uint64        `json:"revision"`
}

type groupPluginListDTO struct {
	Items []groupPluginDTO `json:"items"`
}

type pluginEnabledPatch struct {
	Enabled *bool `json:"enabled"`
}

func (h *PluginHandlers) list(w http.ResponseWriter, r *http.Request) {
	identity, _ := AuthFromContext(r.Context())
	views, invalid, err := h.service.List(r.Context(), principalFromAuth(identity))
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	items := make([]pluginDTO, 0, len(views))
	for _, view := range views {
		items = append(items, h.mapPlugin(view))
	}
	if invalid == nil {
		invalid = []plugin.Invalid{}
	}
	writeJSON(w, http.StatusOK, pluginListDTO{Items: items, InvalidPlugins: invalid})
}

func (h *PluginHandlers) get(w http.ResponseWriter, r *http.Request) {
	pluginID, ok := pathIdentifier(w, r, "plugin_id")
	if !ok {
		return
	}
	identity, _ := AuthFromContext(r.Context())
	view, err := h.service.Get(r.Context(), principalFromAuth(identity), pluginID)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	setRevisionETag(w, view.Global.Revision)
	writeJSON(w, http.StatusOK, h.mapPlugin(view))
}

func (h *PluginHandlers) listGroups(w http.ResponseWriter, r *http.Request) {
	pluginID, ok := pathIdentifier(w, r, "plugin_id")
	if !ok {
		return
	}
	query, err := parsePluginGroupQuery(r.URL.Query())
	if err != nil {
		writeAPIError(w, r, http.StatusBadRequest, CodeBadRequest, "plugin group query is invalid", nil, false)
		return
	}
	identity, _ := AuthFromContext(r.Context())
	page, err := h.service.ListGroups(r.Context(), principalFromAuth(identity), pluginID, query)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	view, err := h.service.Get(r.Context(), principalFromAuth(identity), pluginID)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	items := make([]pluginGroupDTO, 0, len(page.Items))
	for _, item := range page.Items {
		dto := pluginGroupDTO{
			GroupID: item.Group.ID, Name: item.Group.Name, BotRole: item.Group.BotRole,
			Enabled: item.Enabled, Source: item.Source,
		}
		if item.Source == plugin.ScopeGroup && item.Setting != nil {
			dto.Revision = item.Setting.Revision
		}
		items = append(items, dto)
	}
	var nextCursor *string
	if page.NextCursor != "" {
		nextCursor = &page.NextCursor
	}
	writeJSON(w, http.StatusOK, pluginGroupPageDTO{
		Items: items, NextCursor: nextCursor, HasMore: page.HasMore, Global: h.mapSetting(view),
	})
}

func (h *PluginHandlers) listGroupPlugins(w http.ResponseWriter, r *http.Request) {
	groupID, ok := pathIdentifier(w, r, "group_id")
	if !ok {
		return
	}
	identity, _ := AuthFromContext(r.Context())
	items, err := h.service.ListGroupPlugins(r.Context(), principalFromAuth(identity), groupID)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	out := make([]groupPluginDTO, 0, len(items))
	for _, item := range items {
		dto := groupPluginDTO{
			ID: item.Plugin.ID, Name: item.Plugin.Name, Description: item.Plugin.Description,
			Version: item.Plugin.Version, Icon: item.Plugin.Icon, Order: item.Plugin.Order,
			Status: h.service.Status(item.Plugin.ID).Status, Enabled: item.Enabled, Source: item.Source,
		}
		if item.Source == plugin.ScopeGroup && item.Setting != nil {
			dto.Revision = item.Setting.Revision
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, groupPluginListDTO{Items: out})
}

func (h *PluginHandlers) updateGlobal(w http.ResponseWriter, r *http.Request) {
	pluginID, ok := pathIdentifier(w, r, "plugin_id")
	if !ok {
		return
	}
	revision, ok := requiredPluginRevision(w, r)
	if !ok {
		return
	}
	var body pluginEnabledPatch
	if !decodeRequestJSON(w, r, &body) || body.Enabled == nil {
		writeAPIError(w, r, http.StatusBadRequest, CodeBadRequest, "plugin enabled flag is required", nil, false)
		return
	}
	identity, _ := AuthFromContext(r.Context())
	setting, err := h.service.SetGlobal(
		r.Context(), principalFromAuth(identity), pluginID, revision, *body.Enabled, mutationContextFromRequest(r),
	)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	setRevisionETag(w, setting.Revision)
	writeJSON(w, http.StatusOK, pluginSettingDTO{
		Enabled: setting.Enabled, Revision: setting.Revision, UpdatedAt: &setting.UpdatedAt, Source: plugin.ScopeGlobal,
	})
}

func (h *PluginHandlers) updateGroup(w http.ResponseWriter, r *http.Request) {
	pluginID, ok := pathIdentifier(w, r, "plugin_id")
	if !ok {
		return
	}
	groupID, ok := pathIdentifier(w, r, "group_id")
	if !ok {
		return
	}
	revision, ok := requiredPluginRevision(w, r)
	if !ok {
		return
	}
	var body pluginEnabledPatch
	if !decodeRequestJSON(w, r, &body) || body.Enabled == nil {
		writeAPIError(w, r, http.StatusBadRequest, CodeBadRequest, "plugin enabled flag is required", nil, false)
		return
	}
	identity, _ := AuthFromContext(r.Context())
	setting, err := h.service.SetGroup(
		r.Context(), principalFromAuth(identity), pluginID, groupID, revision, *body.Enabled, mutationContextFromRequest(r),
	)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	setRevisionETag(w, setting.Revision)
	identity, _ = AuthFromContext(r.Context())
	state, err := h.service.GetGroupPlugin(r.Context(), principalFromAuth(identity), pluginID, groupID)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	dto := pluginGroupDTO{
		GroupID: groupID, Name: state.Group.Name, BotRole: state.Group.BotRole,
		Enabled: state.Enabled, Source: state.Source,
	}
	if state.Setting != nil {
		dto.Revision = state.Setting.Revision
	}
	writeJSON(w, http.StatusOK, dto)
}

func (h *PluginHandlers) mapPlugin(view plugin.PluginView) pluginDTO {
	status := h.service.Status(view.Manifest.ID)
	pages := make([]pluginPageDTO, 0, len(view.Manifest.Pages))
	for _, page := range view.Manifest.Pages {
		pages = append(pages, pluginPageDTO{Key: page.Key, Label: page.Label, Icon: page.Icon, Kind: page.Kind, URL: page.URL})
	}
	commands := make([]pluginCommandDTO, 0, len(view.Manifest.Commands))
	for _, command := range view.Manifest.Commands {
		aliases := append([]string{}, command.Aliases...)
		commands = append(commands, pluginCommandDTO{
			Name: command.Name, Aliases: aliases, Description: command.Description,
			Permission: command.Permission, RequireMention: command.RequireMention,
		})
	}
	return pluginDTO{
		ID: view.Manifest.ID, Name: view.Manifest.Name, Description: view.Manifest.Description,
		ManifestVersion: view.Manifest.Version, Icon: view.Manifest.Icon, Order: view.Manifest.Order,
		DefaultEnabled: view.Manifest.DefaultEnabled, Pages: pages, Commands: commands,
		Status: status.Status, LastSeenAt: status.LastSeenAt, LastSendAt: status.LastSendAt,
		Global: h.mapSetting(view), EnabledGroupCount: view.EnabledGroupCount,
	}
}

func (h *PluginHandlers) mapSetting(view plugin.PluginView) pluginSettingDTO {
	result := pluginSettingDTO{Enabled: view.Manifest.DefaultEnabled, Source: "default"}
	if view.HasGlobal {
		result.Enabled = view.Global.Enabled
		result.Revision = view.Global.Revision
		result.Source = plugin.ScopeGlobal
		updated := view.Global.UpdatedAt
		result.UpdatedAt = &updated
	}
	return result
}

func (h *PluginHandlers) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, plugin.ErrForbidden):
		writeAPIError(w, r, http.StatusForbidden, CodeForbidden, "plugin operation is forbidden", nil, false)
	case errors.Is(err, plugin.ErrInvalidInput):
		writeAPIError(w, r, http.StatusBadRequest, CodeBadRequest, "plugin input is invalid", nil, false)
	case errors.Is(err, plugin.ErrNotFound), errors.Is(err, plugin.ErrGroupMissing):
		writeAPIError(w, r, http.StatusNotFound, CodeNotFound, "plugin resource does not exist", nil, false)
	case errors.Is(err, plugin.ErrConflict):
		writeAPIError(w, r, http.StatusConflict, "resource_version_conflict", "plugin settings were changed by another operation", nil, false)
	default:
		writeAPIError(w, r, http.StatusInternalServerError, CodeInternal, "internal server error", nil, false)
	}
}

func requiredPluginRevision(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	value, err := ParseIfMatchIncludingZero(r.Header.Get("If-Match"))
	if err != nil {
		writeAPIError(w, r, http.StatusPreconditionRequired, CodePreconditionRequired, "请求必须携带有效的 If-Match", nil, false)
		return 0, false
	}
	return value, true
}

func parsePluginGroupQuery(values url.Values) (plugin.GroupQuery, error) {
	if !validSingleQueryKeys(values, "query", "enabled", "source", "cursor", "limit") {
		return plugin.GroupQuery{}, fmt.Errorf("invalid query keys")
	}
	limit, err := ParseLimit(values.Get("limit"))
	if err != nil {
		return plugin.GroupQuery{}, err
	}
	query := plugin.GroupQuery{Query: values.Get("query"), Cursor: values.Get("cursor"), Limit: limit}
	if value := values.Get("enabled"); value != "" {
		parsed, err := parseStrictBool(value)
		if err != nil {
			return plugin.GroupQuery{}, err
		}
		query.Enabled = &parsed
	}
	switch value := values.Get("source"); value {
	case "", plugin.ScopeGroup, plugin.ScopeGlobal, "default":
		query.Source = value
	default:
		return plugin.GroupQuery{}, fmt.Errorf("invalid source")
	}
	return query, nil
}
