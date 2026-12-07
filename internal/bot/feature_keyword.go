package bot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zjutjh/jxh-go/internal/knowledge"
	"github.com/zjutjh/jxh-go/internal/knowledge/triggerstats"
	"github.com/zjutjh/jxh-go/internal/management/settings"
	"github.com/zjutjh/jxh-go/internal/platform/telemetry"
)

type keywordHandler struct {
	knowledge *knowledge.IndexRef
	stats     *triggerstats.Service
	settings  *settings.Runtime
	telemetry TelemetryRecorder
}

func (h *keywordHandler) Handle(ctx context.Context, msg GroupMessage, sender Sender) (bool, error) {
	if h.knowledge == nil || (h.settings != nil && !h.settings.Enabled(msg.GroupID, settings.FeatureKeywordReply)) {
		return false, nil
	}
	return h.handle(ctx, msg.Text, msg.UserID, msg.GroupID, groupKeywordReplyTarget{sender: sender, groupID: msg.GroupID})
}

func (h *keywordHandler) HandlePrivate(ctx context.Context, msg PrivateMessage, sender Sender) (bool, error) {
	if h.knowledge == nil || (h.settings != nil && !h.settings.PrivateKeywordReplyEnabled()) {
		return false, nil
	}
	return h.handle(ctx, msg.Text, msg.UserID, 0, privateKeywordReplyTarget{sender: sender, userID: msg.UserID})
}

func (h *keywordHandler) handle(
	ctx context.Context,
	text string,
	userID int64,
	statisticsGroupID int64,
	target keywordReplyTarget,
) (bool, error) {
	if conflict, ok := h.knowledge.LookupConflict(text); ok {
		startedAt := time.Now()
		err := target.SendText(ctx, formatKnowledgeConflictReply(conflict))
		result := telemetry.ResultParseFailed
		if err != nil {
			result = telemetry.ResultFailed
		}
		h.record(telemetry.Observation{
			Kind: telemetry.EventKeywordReply, GroupID: statisticsGroupID, UserID: userID,
			FeatureKey: string(settings.FeatureKeywordReply), Result: result, Duration: time.Since(startedAt),
		})
		return true, err
	}
	entry, ok := h.knowledge.Lookup(text)
	if !ok {
		return false, nil
	}
	startedAt := time.Now()
	if err := sendKeywordReply(ctx, target, entry.SourceKey, entry.Answer); err != nil {
		h.record(telemetry.Observation{
			Kind: telemetry.EventKeywordReply, GroupID: statisticsGroupID, UserID: userID,
			FeatureKey: string(settings.FeatureKeywordReply), Result: telemetry.ResultFailed,
			Duration: time.Since(startedAt), KnowledgeKey: entry.SourceKey,
		})
		return true, err
	}
	h.record(telemetry.Observation{
		Kind: telemetry.EventKeywordReply, GroupID: statisticsGroupID, UserID: userID,
		FeatureKey: string(settings.FeatureKeywordReply), Result: telemetry.ResultSuccess,
		Duration: time.Since(startedAt), KnowledgeKey: entry.SourceKey,
	})
	if h.stats != nil {
		if err := h.stats.RecordKeywordReply(ctx, entry.SourceKey, statisticsGroupID); err != nil {
			// 统计是附加能力，失败时不能阻断原本的关键词回复。
			log.Printf("record keyword reply trigger failed: %v", err)
		}
	}
	return true, nil
}

func (h *keywordHandler) record(observation telemetry.Observation) {
	if h.telemetry != nil {
		h.telemetry.Record(observation)
	}
}

func formatKnowledgeConflictReply(conflict knowledge.ExactConflict) string {
	var reply strings.Builder
	reply.WriteString("这个词条冲突了呢，小弘不知道要告诉你那一条了啦，请告诉我们的客户学长学姐们解决啦：")
	if key := strings.TrimSpace(conflict.Key); key != "" {
		reply.WriteString("\n触发词条：")
		reply.WriteString(key)
	}
	reply.WriteString("\n冲突词条：")
	for _, entry := range conflict.Entries {
		reply.WriteString("\n")
		if entry.Row > 0 {
			_, _ = fmt.Fprintf(&reply, "第 %d 行：", entry.Row)
		} else {
			reply.WriteString("未知行：")
		}
		keyword := strings.TrimSpace(entry.Keyword)
		if keyword == "" {
			keyword = entry.SourceKey
		}
		reply.WriteString(keyword)
	}
	return reply.String()
}
