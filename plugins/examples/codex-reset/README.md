# Codex 重置提醒示例插件

这是一个**外部插件**示例：它自己轮询状态、维护状态文件，并通过 bot 的插件网关发消息。它不连接 NapCat，也不修改 `bot.Pipeline`。

## 目录

```text
plugins/examples/codex-reset/
  plugin.yaml   # 插件 manifest，bot 会自动发现
  main.py       # 插件进程
```

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `JXH_GATEWAY_URL` | bot 插件网关地址，例如 `http://bot:8091` |
| `JXH_PLUGIN_TOKEN` | 该插件自己的 token，对应 bot 的 `JXH_PLUGIN_TOKEN_CODEX_RESET` |
| `JXH_PLUGIN_ID` | 默认 `codex-reset`，必须和 manifest 的 `id` 一致 |
| `JXH_STATE_FILE` | 状态文件路径，建议挂载到持久卷，例如 `/state/state.json` |
| `JXH_CODEX_STATUS_URL` | 可选，返回 `{"reset_at":"..."}` 的状态接口 |
| `JXH_RESET_TIMES` | 没有状态接口时使用的每日重置时间，例如 `10:00,18:00` |
| `JXH_RESET_MESSAGE` | 群提醒文案 |
| `JXH_TIMEZONE` | 计算每日重置时间的时区，默认 `Asia/Shanghai` |

## compose 示例

```yaml
services:
  codex-reset:
    image: python:3.12-alpine
    command: python /app/main.py
    volumes:
      - ./plugins/examples/codex-reset:/app:ro
      - ./data/codex-reset:/state
    environment:
      JXH_GATEWAY_URL: http://bot:8091
      JXH_PLUGIN_TOKEN: ${JXH_PLUGIN_TOKEN_CODEX_RESET}
      JXH_RESET_TIMES: "10:00,18:00"
    depends_on:
      - bot
    restart: unless-stopped
```

启动后：

1. bot 自动发现 `plugins/examples/codex-reset/plugin.yaml`，不需要重启；
2. 管理端侧边栏出现「Codex 重置提醒」；
3. 在「群启用」里为需要的群打开开关；
4. 插件只向已启用的群发送消息，网关会拒绝未启用的群。

## 边界

- 插件只负责“外部触发 + 主动发消息”。
- 如果要响应群消息，使用 manifest 的 `commands`，由核心路由。
- 不要直连 NapCat OneBot WebSocket。
