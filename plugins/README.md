# Jxh-Go 外部插件

外部插件是独立进程/容器，通过 bot 的插件网关发消息。插件不需要重新编译 bot，也不需要修改 `bot.Pipeline`。

## 目录与发现

bot 启动时和运行期间会扫描 `plugins.dir`（默认 `./plugins`）下的子目录。每个子目录必须有一个 `plugin.yaml`：

```yaml
id: codex-reset
name: Codex 重置提醒
description: 额度重置时提醒
version: 0.1.0
icon: bell
order: 50
default_enabled: false
pages:
  - key: overview
    label: 概览
    icon: layout-dashboard
    kind: overview
commands:
  - name: /codex
    description: 查询状态
    permission: everyone
    url: http://codex-reset:9000/command
```

支持页面 kind：

- `overview`：状态、命令、启用群数；
- `groups`：群启用开关矩阵；
- `commands`：命令列表；
- `link`：在新标签页打开插件自己的页面。

manifest 校验失败不会阻止 bot 启动；管理端 `/plugins` 的 `invalid_plugins` 会列出失败目录和原因。

## 网关

Gateway 默认监听 `0.0.0.0:8091`，只应暴露在容器内部网络，不要发布到宿主机。

```http
POST /v1/messages
Authorization: Bearer <JXH_PLUGIN_TOKEN_CODEX_RESET>
X-Plugin-ID: codex-reset

{"group_id": 123456, "text": "..."}
```

```http
GET /v1/groups
Authorization: Bearer <...>
X-Plugin-ID: codex-reset
```

```http
POST /v1/heartbeat
Authorization: Bearer <...>
X-Plugin-ID: codex-reset
```

- 只允许纯文本，最多 5000 字符；
- 只有该群启用了插件才允许发送，否则 403；
- 每插件有基础限速和并发上限；
- 每 15 秒心跳一次，45 秒无心跳显示离线。

## 命令回调

命令由核心先校验群级开关和权限，再 POST 到 manifest 的 `commands[].url`：

```json
{"handled": true, "reply": {"text": "..."}}
```

- 超时 1.5 秒（可由 `timeout_ms` 调整）；
- 超时、离线或错误会向群发送“插件暂不可用”；
- 插件未在群启用时核心直接返回“该功能当前已关闭”；
- 命令回复只能发回原群。

## 观察事件

`events.observe: [group_message]` 时，核心异步 POST 到 `events.observe_url`。观察回调只读，v1 不允许用它回复消息。

## 命令优先级

插件命令在核心命令之后、自定义命令之前执行。插件在某个群未启用时不会再拦截该命令，后面的自定义命令或关键词可以继续处理。自定义命令创建/改名时会拒绝与当前插件命令重名；启动时发现的历史冲突会被跳过并记录日志。

## 安全边界

- 不直连 NapCat。
- 不处理 QQ 管理动作（禁言、公告、审批）。
- 每个插件使用独立 token：`JXH_PLUGIN_TOKEN_<ID>`（ID 中的 `-` 换成 `_`）。
- 网关根据 token 确定插件身份；`X-Plugin-ID` 只做一致性校验。回调插件时也会带该插件的 token。
- 旧的共享 `JXH_PLUGIN_GATEWAY_TOKEN` 仍兼容，但已弃用。
- 不把 token 写进日志或 manifest。
- 插件容器和 bot 放在同一个内部网络；token 泄露时只轮换对应插件变量并重启 bot 与该插件。

## 排障

| 现象 | 检查 |
| --- | --- |
| 侧边栏没有插件 | `plugin.yaml` 是否在 `plugins/<id>/`，ID 是否等于目录名，管理 API 的 `invalid_plugins` |
| 发送 401 | token 是否一致 |
| 发送 403 | 该群是否在管理端启用了插件 |
| 发送 404 | plugin ID 是否存在于 manifest |
| 命令无回复 | 插件 `/command` 是否可达、是否在 1.5 秒内返回 |
| 状态离线 | 插件是否每 15 秒调用 `/v1/heartbeat` |
