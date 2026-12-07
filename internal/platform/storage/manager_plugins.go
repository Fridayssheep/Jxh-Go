package storage

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/zjutjh/jxh-go/internal/management/audit"
	"github.com/zjutjh/jxh-go/internal/plugin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Store) LoadAllPluginSettings(ctx context.Context) ([]plugin.Setting, error) {
	var models []PluginSetting
	if err := s.db.WithContext(ctx).Order("plugin_id ASC, scope_type ASC, group_id ASC").Find(&models).Error; err != nil {
		return nil, err
	}
	return pluginSettingsFromModels(models), nil
}

func (s *Store) ListPluginSettings(ctx context.Context, pluginID string) ([]plugin.Setting, error) {
	var models []PluginSetting
	if err := s.db.WithContext(ctx).Where("plugin_id = ?", pluginID).
		Order("scope_type ASC, group_id ASC").Find(&models).Error; err != nil {
		return nil, err
	}
	return pluginSettingsFromModels(models), nil
}

func (s *Store) ListGroupPluginSettings(ctx context.Context, groupID int64) ([]plugin.Setting, error) {
	var models []PluginSetting
	if err := s.db.WithContext(ctx).Where("scope_type = ? AND group_id = ?", plugin.ScopeGroup, groupID).
		Order("plugin_id ASC").Find(&models).Error; err != nil {
		return nil, err
	}
	return pluginSettingsFromModels(models), nil
}

func (s *Store) UpdatePluginSetting(ctx context.Context, mutation plugin.UpdateSettingMutation) (value plugin.Setting, err error) {
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if mutation.GroupID != nil {
			exists, findErr := managerActiveGroupExists(tx, *mutation.GroupID, true)
			if findErr != nil {
				return findErr
			}
			if !exists {
				return plugin.ErrGroupMissing
			}
		}
		var model PluginSetting
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("plugin_id = ? AND scope_type = ?", mutation.PluginID, scopeTypeForGroup(mutation.GroupID))
		if mutation.GroupID == nil {
			query = query.Where("group_id IS NULL")
		} else {
			query = query.Where("group_id = ?", *mutation.GroupID)
		}
		findErr := query.Take(&model).Error
		exists := findErr == nil
		if findErr != nil && !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return findErr
		}
		if exists && model.Revision != mutation.ExpectedRevision {
			return plugin.ErrConflict
		}
		if !exists && mutation.ExpectedRevision != 0 {
			return plugin.ErrConflict
		}
		auditContext, contextErr := managerAuditContextForMutation(tx, mutation.Context, mutation.Request)
		if contextErr != nil {
			return contextErr
		}
		updatedAt := mutation.OccurredAt.UTC()
		nextRevision := mutation.ExpectedRevision + 1
		before := pluginSettingAuditSnapshot(model, exists)
		if exists {
			updates := map[string]any{
				"enabled": mutation.Enabled, "revision": nextRevision,
				"updated_by_type": auditContext.Actor.Type, "updated_by_user_id": auditContext.Actor.UserID,
				"updated_by_qq_user_id":   auditContext.Actor.QQUserID,
				"updated_by_display_name": auditContext.Actor.DisplayName, "updated_by_role": auditContext.Actor.Role,
				"updated_at": updatedAt,
			}
			result := tx.Model(&PluginSetting{}).
				Where("plugin_id = ? AND scope_type = ? AND scope_key = ? AND revision = ?",
					model.PluginID, model.ScopeType, scopeKeyForGroup(model.GroupID), mutation.ExpectedRevision).
				Updates(updates)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return plugin.ErrConflict
			}
			model.Enabled = mutation.Enabled
			model.Revision = nextRevision
			model.UpdatedByType = auditContext.Actor.Type
			model.UpdatedByUserID = auditContext.Actor.UserID
			model.UpdatedByQQUserID = auditContext.Actor.QQUserID
			model.UpdatedByDisplayName = auditContext.Actor.DisplayName
			model.UpdatedByRole = auditContext.Actor.Role
			model.UpdatedAt = updatedAt
		} else {
			model = PluginSetting{
				PluginID: mutation.PluginID, ScopeType: scopeTypeForGroup(mutation.GroupID), GroupID: mutation.GroupID,
				Enabled: mutation.Enabled, SettingsJSON: []byte("{}"), Revision: 1,
				UpdatedByType: auditContext.Actor.Type, UpdatedByUserID: auditContext.Actor.UserID,
				UpdatedByQQUserID: auditContext.Actor.QQUserID, UpdatedByDisplayName: auditContext.Actor.DisplayName,
				UpdatedByRole: auditContext.Actor.Role, CreatedAt: updatedAt, UpdatedAt: updatedAt,
			}
			if createErr := tx.Create(&model).Error; createErr != nil {
				return createErr
			}
		}
		after := map[string]any{
			"plugin_id": mutation.PluginID, "scope_type": scopeTypeForGroup(mutation.GroupID),
			"enabled": mutation.Enabled, "revision": nextRevision,
		}
		if mutation.GroupID != nil {
			after["group_id"] = *mutation.GroupID
		}
		if auditErr := insertManagerAudit(tx, managerAuditEntry{
			Context: auditContext, OccurredAt: updatedAt, ScopeType: "plugin", ScopeID: mutation.PluginID,
			Action: "plugin.settings.update", TargetType: "plugin_settings", TargetID: mutation.PluginID,
			Result: audit.ResultSuccess, Before: before, After: after,
		}); auditErr != nil {
			return auditErr
		}
		value = pluginSettingFromModel(model)
		return nil
	})
	if err != nil {
		return plugin.Setting{}, err
	}
	return value, nil
}

func scopeTypeForGroup(groupID *int64) string {
	if groupID == nil {
		return plugin.ScopeGlobal
	}
	return plugin.ScopeGroup
}

func scopeKeyForGroup(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}

func pluginSettingsFromModels(models []PluginSetting) []plugin.Setting {
	out := make([]plugin.Setting, 0, len(models))
	for _, model := range models {
		out = append(out, pluginSettingFromModel(model))
	}
	return out
}

func pluginSettingFromModel(model PluginSetting) plugin.Setting {
	return plugin.Setting{
		PluginID: model.PluginID, ScopeType: model.ScopeType, GroupID: model.GroupID, Enabled: model.Enabled,
		SettingsJSON: append([]byte(nil), model.SettingsJSON...), Revision: model.Revision, UpdatedAt: model.UpdatedAt,
		UpdatedByType: model.UpdatedByType, UpdatedByUserID: model.UpdatedByUserID, UpdatedByDisplay: model.UpdatedByDisplayName,
	}
}

func pluginSettingAuditSnapshot(model PluginSetting, exists bool) map[string]any {
	if !exists {
		return nil
	}
	snapshot := map[string]any{
		"plugin_id": model.PluginID, "scope_type": model.ScopeType, "enabled": model.Enabled, "revision": model.Revision,
	}
	if model.GroupID != nil {
		snapshot["group_id"] = *model.GroupID
	}
	return snapshot
}

func (s *Store) ListPluginGroups(ctx context.Context, query plugin.GroupListQuery) (plugin.GroupPageInfo, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	dbQuery := s.db.WithContext(ctx).Where("archived_at IS NULL")
	if query.Cursor != "" {
		cursor, err := parseManagerGroupID(query.Cursor)
		if err != nil {
			return plugin.GroupPageInfo{}, plugin.ErrInvalidInput
		}
		dbQuery = dbQuery.Where("group_id > ?", cursor)
	}
	if term := strings.TrimSpace(query.Query); term != "" {
		pattern := "%" + escapeManagerCoreLike(term) + "%"
		dbQuery = dbQuery.Where(`name LIKE ? ESCAPE '\\' OR CAST(group_id AS CHAR) LIKE ? ESCAPE '\\'`, pattern, pattern)
	}
	var models []managerManagedGroup
	if err := dbQuery.Order("group_id ASC").Limit(limit + 1).Find(&models).Error; err != nil {
		return plugin.GroupPageInfo{}, err
	}
	page := plugin.GroupPageInfo{Items: make([]plugin.GroupInfo, 0, limit)}
	if len(models) > limit {
		page.HasMore = true
		models = models[:limit]
		page.NextCursor = strconv.FormatInt(models[len(models)-1].GroupID, 10)
	}
	for _, model := range models {
		page.Items = append(page.Items, plugin.GroupInfo{
			ID: strconv.FormatInt(model.GroupID, 10), Name: model.Name, BotRole: model.BotRole,
		})
	}
	return page, nil
}

func (s *Store) GetPluginGroup(ctx context.Context, id string) (plugin.GroupInfo, bool, error) {
	groupID, err := parseManagerGroupID(id)
	if err != nil {
		return plugin.GroupInfo{}, false, err
	}
	var model managerManagedGroup
	loadErr := s.db.WithContext(ctx).Where("group_id = ? AND archived_at IS NULL", groupID).Take(&model).Error
	if errors.Is(loadErr, gorm.ErrRecordNotFound) {
		return plugin.GroupInfo{}, false, nil
	}
	if loadErr != nil {
		return plugin.GroupInfo{}, false, loadErr
	}
	return plugin.GroupInfo{ID: strconv.FormatInt(model.GroupID, 10), Name: model.Name, BotRole: model.BotRole}, true, nil
}

// ContainsMaintenanceQQ reports whether an enabled admin account has bound the
// given QQ user as a maintenance identity. Group ID is intentionally unused:
// maintenance identities are global.
func (s *Store) ContainsMaintenanceQQ(ctx context.Context, userID int64) (bool, error) {
	var count int64
	err := s.db.WithContext(ctx).Model(&managerAdminUser{}).
		Where("qq_user_id = ? AND enabled = ? AND deleted_at IS NULL", strconv.FormatInt(userID, 10), true).
		Count(&count).Error
	return count > 0, err
}
