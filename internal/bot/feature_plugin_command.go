package bot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zjutjh/jxh-go/internal/bot/commands"
	"github.com/zjutjh/jxh-go/internal/plugin"
)

func (p *Pipeline) handlePluginCommand(ctx context.Context, msg GroupMessage) (bool, error) {
	if p.pluginRuntime == nil {
		return false, nil
	}
	sender := p.currentSender()
	if sender == nil {
		return false, nil
	}
	text := strings.ReplaceAll(strings.TrimSpace(msg.Text), "　", " ")
	if text == "" {
		return false, nil
	}
	token := strings.Fields(text)[0]
	manifest, command, ok := p.pluginRuntime.Command(token)
	if !ok {
		return false, nil
	}
	if !p.pluginRuntime.Enabled(manifest.ID, msg.GroupID) {
		return true, sender.SendGroupText(ctx, msg.GroupID, disabledFeatureReply)
	}
	if command.RequireMention && !mentionsSelf(msg) {
		return false, nil
	}
	actorRole, authorized, err := p.pluginCommandActor(ctx, sender, msg, command.Permission)
	if err != nil {
		return true, err
	}
	if !authorized {
		return true, sender.SendGroupText(ctx, msg.GroupID, "~你好像没有权限执行该项操作耶~")
	}
	event := plugin.MessageEvent{
		EventID: fmt.Sprintf("qqmsg:%d:%d", msg.GroupID, msg.MessageID), Type: "group_message",
		OccurredAt: time.Now(), GroupID: msg.GroupID, UserID: msg.UserID, MessageID: msg.MessageID,
		Text: msg.Text, AtUsers: append([]int64(nil), msg.AtUsers...), ActorRole: actorRole,
		Command: command.Name, Args: strings.TrimSpace(strings.TrimPrefix(text, token)),
	}
	if msg.Reply != (ReplyRef{}) {
		event.Reply = &plugin.ReplyRef{ID: msg.Reply.ID, Seq: msg.Reply.Seq}
	}
	result, err := p.pluginRuntime.DispatchCommand(ctx, manifest.ID, token, event)
	if err != nil {
		log.Printf("plugin command failed plugin=%s command=%s group=%d: %v", manifest.ID, command.Name, msg.GroupID, err)
		return true, sender.SendGroupText(ctx, msg.GroupID, "插件暂不可用，请稍后再试")
	}
	if !result.Handled {
		return false, nil
	}
	if strings.TrimSpace(result.Reply) == "" {
		return true, nil
	}
	return true, sender.SendGroupText(ctx, msg.GroupID, result.Reply)
}

func (p *Pipeline) pluginCommandActor(ctx context.Context, sender Sender, msg GroupMessage, permission plugin.CommandPermission) (string, bool, error) {
	switch permission {
	case plugin.PermissionGroupAdmin:
		role, err := sender.GetGroupMemberRole(ctx, msg.GroupID, msg.UserID)
		if err != nil {
			log.Printf("query plugin command actor role failed: group=%d user=%d", msg.GroupID, msg.UserID)
			return "", false, sender.SendGroupText(ctx, msg.GroupID, "暂时无法确认群身份，请稍后重试")
		}
		normalized, ok := commands.NormalizeGroupRole(role)
		if !ok {
			log.Printf("query plugin command actor role returned invalid role: group=%d user=%d", msg.GroupID, msg.UserID)
			return "", false, sender.SendGroupText(ctx, msg.GroupID, "暂时无法确认群身份，请稍后重试")
		}
		return string(normalized), commands.IsNativeGroupAdmin(normalized), nil
	case plugin.PermissionMaintainer:
		if p.maintenanceAllowlist == nil {
			return "maintainer", false, nil
		}
		allowed, err := p.maintenanceAllowlist.Contains(ctx, msg.GroupID, msg.UserID)
		if err != nil {
			log.Printf("query plugin command maintenance allowlist failed: group=%d user=%d", msg.GroupID, msg.UserID)
			return "", false, err
		}
		return "maintainer", allowed, nil
	default:
		return "member", true, nil
	}
}
