package storage

import (
	"context"
	"time"

	"github.com/zjutjh/jxh-go/internal/automation/scheduler"
	"github.com/zjutjh/jxh-go/internal/bot/commands"
	"github.com/zjutjh/jxh-go/internal/groups/grouprequest"
	"github.com/zjutjh/jxh-go/internal/groups/joinrequests"
	"github.com/zjutjh/jxh-go/internal/knowledge/triggerstats"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Store struct {
	db *gorm.DB
}

func NewStore(db *gorm.DB) *Store {
	return &Store{db: db}
}

func (s *Store) RecordKnowledgeTriggers(ctx context.Context, events []triggerstats.Event) error {
	if len(events) == 0 {
		return nil
	}
	models := make([]KnowledgeTriggerLog, 0, len(events))
	for _, event := range events {
		models = append(models, KnowledgeTriggerLog{
			SourceKey: event.SourceKey, TriggerType: event.TriggerType,
			GroupID: event.GroupID, TriggeredAt: event.TriggeredAt,
		})
	}
	return s.db.WithContext(ctx).CreateInBatches(models, len(models)).Error
}

func (s *Store) ListKnowledgeTriggerSummaries(ctx context.Context, since *time.Time, limit int) ([]triggerstats.Summary, error) {
	query := s.db.WithContext(ctx).
		Table((KnowledgeTriggerLog{}).TableName()).
		Select(`source_key,
SUM(CASE WHEN trigger_type = ? THEN 1 ELSE 0 END) AS keyword_reply_count,
SUM(CASE WHEN trigger_type = ? THEN 1 ELSE 0 END) AS ai_retrieval_count,
COUNT(*) AS total_count,
MAX(triggered_at) AS last_triggered`, triggerstats.TriggerTypeKeywordReply, triggerstats.TriggerTypeAIRetrieval)
	if since != nil {
		query = query.Where("triggered_at >= ?", *since)
	}
	query = query.Group("source_key").Order("total_count DESC").Order("source_key")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var summaries []triggerstats.Summary
	return summaries, query.Scan(&summaries).Error
}

// PurgeOldTriggerLogs deletes trigger log entries older than the given time.
// Returns the number of rows deleted.
func (s *Store) PurgeOldTriggerLogs(ctx context.Context, before time.Time) (int64, error) {
	result := s.db.WithContext(ctx).
		Where("triggered_at < ?", before).
		Delete(&KnowledgeTriggerLog{})
	return result.RowsAffected, result.Error
}

func (s *Store) ListGroupScheduledJobs(ctx context.Context, groupID int64) ([]commands.ScheduledJobView, error) {
	var jobs []ScheduledJob
	if err := s.db.WithContext(ctx).Where("group_id = ? AND enabled = ?", groupID, true).Order("id").Find(&jobs).Error; err != nil {
		return nil, err
	}
	out := make([]commands.ScheduledJobView, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, commands.ScheduledJobView{
			ID:       job.ID,
			Type:     job.Type,
			TimeHHMM: job.TimeHHMM,
			RunDate:  job.RunDate,
			GroupID:  job.GroupID,
			Message:  job.Message,
		})
	}
	return out, nil
}

func (s *Store) AddScheduledJob(ctx context.Context, input commands.ScheduledJobInput) (uint64, error) {
	job := &ScheduledJob{
		Type:     input.Type,
		TimeHHMM: input.TimeHHMM,
		RunDate:  input.RunDate,
		GroupID:  input.GroupID,
		Message:  input.Message,
		Enabled:  true,
	}
	if input.Type == scheduler.JobTypeDaily && scheduler.TimeReached(input.CreatedAt, input.TimeHHMM) {
		createdAt := input.CreatedAt
		job.LastRunAt = &createdAt
	}
	err := s.db.WithContext(ctx).Create(job).Error
	return job.ID, err
}

func (s *Store) RemoveScheduledJob(ctx context.Context, groupID int64, id uint64) (bool, error) {
	result := s.db.WithContext(ctx).Model(&ScheduledJob{}).Where("id = ? AND group_id = ?", id, groupID).Update("enabled", false)
	return result.RowsAffected > 0, result.Error
}

func (s *Store) ListActiveSchedulerJobs(ctx context.Context) ([]scheduler.Job, error) {
	var jobs []ScheduledJob
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Order("id").Find(&jobs).Error; err != nil {
		return nil, err
	}
	out := make([]scheduler.Job, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, scheduler.Job{
			ID:        job.ID,
			Type:      job.Type,
			GroupID:   job.GroupID,
			Message:   job.Message,
			TimeHHMM:  job.TimeHHMM,
			RunDate:   job.RunDate,
			Enabled:   job.Enabled,
			LastRunAt: job.LastRunAt,
		})
	}
	return out, nil
}

func (s *Store) MarkScheduledJobRan(ctx context.Context, id uint64, at time.Time, disable bool) error {
	updates := map[string]any{"last_run_at": at}
	if disable {
		updates["enabled"] = false
	}
	return s.db.WithContext(ctx).Model(&ScheduledJob{}).Where("id = ?", id).Updates(updates).Error
}

func (s *Store) UpsertGroupJoinRequest(ctx context.Context, record grouprequest.Record) error {
	model := groupJoinRequestToModel(record)
	updates := map[string]any{
		"group_id":     model.GroupID,
		"user_id":      model.UserID,
		"sub_type":     model.SubType,
		"comment":      model.Comment,
		"source":       model.Source,
		"raw_json":     model.RawJSON,
		"requested_at": model.RequestedAt,
		"last_seen_at": model.LastSeenAt,
	}
	if record.Source == grouprequest.SourceSystem {
		updates = systemGroupRequestUpdates(record)
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "flag"}},
		DoUpdates: clause.Assignments(updates),
	}).Create(&model).Error
}

func systemGroupRequestUpdates(record grouprequest.Record) map[string]any {
	updates := map[string]any{
		"group_id": record.GroupID,
		"user_id":  record.UserID,
		"sub_type": record.SubType,
		"comment":  record.Comment,
		"status": gorm.Expr(
			"IF(status = ?, status, ?)", grouprequest.StatusProcessed, record.Status,
		),
		"system_raw_json": record.SystemRawJSON,
		"last_seen_at":    record.LastSeenAt,
	}
	if record.Status == grouprequest.StatusProcessed {
		updates["observed_status"] = joinrequests.ObservedChecked
		updates["decision_status"] = gorm.Expr(
			"CASE WHEN decision_status IN (?, ?) THEN ? ELSE decision_status END",
			joinrequests.DecisionPending, joinrequests.DecisionUnknown, joinrequests.DecisionExternalProcessed,
		)
		updates["decision_source"] = gorm.Expr(
			"CASE WHEN decision_status IN (?, ?, ?) THEN ? ELSE decision_source END",
			joinrequests.DecisionPending, joinrequests.DecisionUnknown, joinrequests.DecisionExternalProcessed, joinrequests.SourceExternal,
		)
	}
	if record.StudentID != "" {
		updates["student_id"] = record.StudentID
	}
	if record.StudentName != "" {
		updates["student_name"] = record.StudentName
	}
	if record.Major != "" {
		updates["major"] = record.Major
	}
	if record.ProcessedAt != nil {
		updates["processed_at"] = gorm.Expr("COALESCE(processed_at, ?)", *record.ProcessedAt)
	}
	return updates
}

func (s *Store) ListGroupJoinRequests(ctx context.Context, limit int) ([]grouprequest.Record, error) {
	var models []GroupJoinRequest
	query := s.db.WithContext(ctx).Order("requested_at DESC").Order("id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&models).Error; err != nil {
		return nil, err
	}
	records := make([]grouprequest.Record, 0, len(models))
	for _, model := range models {
		records = append(records, groupJoinRequestFromModel(model))
	}
	return records, nil
}

func (s *Store) ListPendingGroupJoinRequests(ctx context.Context, limit int) ([]grouprequest.Record, error) {
	var models []GroupJoinRequest
	query := s.db.WithContext(ctx).
		Where("ai_parse_status = ? AND sub_type = ?", grouprequest.AIParsePending, joinrequests.SubTypeAdd).
		Order("id")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&models).Error; err != nil {
		return nil, err
	}
	records := make([]grouprequest.Record, 0, len(models))
	for _, model := range models {
		records = append(records, groupJoinRequestFromModel(model))
	}
	return records, nil
}

func (s *Store) CompleteGroupJoinRequestAI(ctx context.Context, id uint64, fields grouprequest.ExtractedFields, at time.Time) error {
	updates := map[string]any{
		"ai_parse_status":      grouprequest.AIParseSucceeded,
		"ai_parsed_at":         at,
		"ai_parse_retry_after": nil,
	}
	if fields.StudentID != "" {
		updates["student_id"] = fields.StudentID
	}
	if fields.StudentName != "" {
		updates["student_name"] = fields.StudentName
	}
	if fields.Major != "" {
		updates["major"] = fields.Major
	}
	return s.db.WithContext(ctx).Model(&GroupJoinRequest{}).
		Where("id = ? AND ai_parse_status = ?", id, grouprequest.AIParsePending).
		Updates(updates).Error
}

func (s *Store) FailGroupJoinRequestAI(ctx context.Context, id uint64, maxAttempts int, at time.Time) error {
	// Only schedule an automatic retry when the group enables it and still has
	// budget left. Otherwise the failed request keeps a due time that nothing
	// will ever consume, which the manager renders as a phantom retry plan.
	// Single-table UPDATE guarantees left-to-right SET evaluation in MySQL. The
	// policy values are read with scalar subqueries instead of a multi-table
	// JOIN, whose SET evaluation order is unspecified.
	return s.db.WithContext(ctx).Exec(
		`UPDATE group_join_requests
SET ai_parse_status = IF(ai_parse_attempts + 1 >= ?, ?, ?),
    ai_parse_retry_after = IF(
        ai_parse_attempts + 1 >= ? AND
        COALESCE((SELECT ai_retry_enabled FROM group_join_policies WHERE group_id = group_join_requests.group_id), FALSE) = TRUE AND
        ai_parse_retries < COALESCE((SELECT ai_retry_max_attempts FROM group_join_policies WHERE group_id = group_join_requests.group_id), 0),
        DATE_ADD(?, INTERVAL LEAST(360, CAST(5 * POW(2, ai_parse_retries) AS UNSIGNED)) MINUTE), NULL),
    ai_parse_attempts = ai_parse_attempts + 1
WHERE id = ? AND ai_parse_status = ?`,
		maxAttempts, grouprequest.AIParseFailed, grouprequest.AIParsePending,
		maxAttempts, at.UTC(), id, grouprequest.AIParsePending,
	).Error
}

func (s *Store) RequeueGroupJoinRequestAIRetries(ctx context.Context, at time.Time, limit int) ([]string, error) {
	var flags []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []GroupJoinRequest
		if err := tx.Table("group_join_requests AS request").
			Select("request.id, request.flag, request.ai_parse_retry_after").
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Joins("JOIN group_join_policies AS policy ON policy.group_id = request.group_id AND policy.ai_retry_enabled = TRUE").
			Where("request.ai_parse_status = ? AND request.ai_parse_retries < policy.ai_retry_max_attempts AND (request.ai_parse_retry_after IS NULL OR request.ai_parse_retry_after <= ?)",
				grouprequest.AIParseFailed, at.UTC()).
			Where("request.status = ? AND request.observed_status = ? AND request.decision_status = ? AND request.sub_type = ?",
				grouprequest.StatusPending, joinrequests.ObservedPending, joinrequests.DecisionPending, joinrequests.SubTypeAdd).
			Order("request.ai_parse_retry_after ASC").Order("request.id ASC").Limit(limit).
			Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			update := tx.Model(&GroupJoinRequest{}).Where("id = ? AND ai_parse_status = ?", row.ID, grouprequest.AIParseFailed)
			if row.AIParseRetryAfter == nil {
				update = update.Where("ai_parse_retry_after IS NULL")
			} else {
				update = update.Where("ai_parse_retry_after = ?", *row.AIParseRetryAfter)
			}
			result := update.Updates(map[string]any{
				"ai_parse_status":      grouprequest.AIParsePending,
				"ai_parse_attempts":    0,
				"ai_parse_retries":     gorm.Expr("ai_parse_retries + 1"),
				"ai_parse_retry_after": nil,
				"ai_error_code":        nil,
			})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				flags = append(flags, row.Flag)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return flags, nil
}

func groupJoinRequestToModel(record grouprequest.Record) GroupJoinRequest {
	observedStatus, decisionStatus, decisionSource := groupJoinRequestManagementDefaults(record)
	return GroupJoinRequest{
		ID:              record.ID,
		Flag:            record.Flag,
		GroupID:         record.GroupID,
		UserID:          record.UserID,
		StudentID:       record.StudentID,
		StudentName:     record.StudentName,
		Major:           record.Major,
		SubType:         record.SubType,
		Comment:         record.Comment,
		Status:          record.Status,
		ObservedStatus:  observedStatus,
		DecisionStatus:  decisionStatus,
		DecisionSource:  decisionSource,
		Source:          record.Source,
		RawJSON:         record.RawJSON,
		SystemRawJSON:   record.SystemRawJSON,
		AIParseStatus:   record.AIParseStatus,
		AIParseAttempts: record.AIParseAttempts,
		AIParseRetries:  record.AIParseRetries,
		RequestedAt:     record.RequestedAt,
		ProcessedAt:     record.ProcessedAt,
		FirstSeenAt:     record.FirstSeenAt,
		LastSeenAt:      record.LastSeenAt,
		AIParsedAt:      record.AIParsedAt,
	}
}

func groupJoinRequestManagementDefaults(record grouprequest.Record) (string, string, *string) {
	if record.Source == grouprequest.SourceSystem && record.Status == grouprequest.StatusProcessed {
		decisionSource := string(joinrequests.SourceExternal)
		return string(joinrequests.ObservedChecked), string(joinrequests.DecisionExternalProcessed), &decisionSource
	}
	return string(joinrequests.ObservedPending), string(joinrequests.DecisionPending), nil
}

func groupJoinRequestFromModel(model GroupJoinRequest) grouprequest.Record {
	return grouprequest.Record{
		ID:              model.ID,
		Flag:            model.Flag,
		GroupID:         model.GroupID,
		UserID:          model.UserID,
		StudentID:       model.StudentID,
		StudentName:     model.StudentName,
		Major:           model.Major,
		SubType:         model.SubType,
		Comment:         model.Comment,
		Status:          model.Status,
		Source:          model.Source,
		RawJSON:         model.RawJSON,
		SystemRawJSON:   model.SystemRawJSON,
		AIParseStatus:   model.AIParseStatus,
		AIParseAttempts: model.AIParseAttempts,
		AIParseRetries:  model.AIParseRetries,
		RequestedAt:     model.RequestedAt,
		ProcessedAt:     model.ProcessedAt,
		FirstSeenAt:     model.FirstSeenAt,
		LastSeenAt:      model.LastSeenAt,
		AIParsedAt:      model.AIParsedAt,
	}
}
