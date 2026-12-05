# 飞书通知配方

适用于“任务完成后飞书通知我”“失败时发到某个飞书群”。让 Agent 只生成结果，由 `notification.command` 负责发送。已有符合要求的通知命令时优先复用。

1. **确定通知对象。** 按用户意图选择触发状态、收件人和发件身份。私聊用 `--user-id` 和当前飞书应用解析出的 `open_id`，群聊用 `--chat-id` 和确认过的群 ID。本人发消息用 `--as user`，机器人署名用 `--as bot`；只询问无法从现有配置或用户指令确认的信息。按[通知发送验证](event-config.md#通知发送验证)核对身份和权限。
2. **准备后台命令。** 将下方模板保存到服务用户可读的固定路径，例如 `$HOME/.local/share/agent-wake/notifications/feishu.sh`。用实际路径替换 `PATH`、`LARK` 和 `JQ`。优先使用本机已有的 `lark-cli` 和 `jq`；如果 `lark-cli` 依赖 Node，把 Node 所在目录加进脚本的 `PATH`，有 CLI 的绝对路径也不能省略这一步。凭据沿用服务用户可用的飞书配置，不把令牌写入脚本、事件参数或日志。
3. **试发再保存。** 用实际后台环境或同托管方式的隔离实例执行同一脚本和参数，传入独立的测试 JSON，先确认试发收件人、身份和内容已获授权。飞书返回 `message_id` 后才保存配置并用 `event get` 回查。试发不触发正式任务；无法在后台验证时保留草稿。

## 命令模板

以下脚本发送纯文本，只带状态、执行 ID 和摘要。需要转发产物前，先确认哪些内容可以发给该收件人。

```sh
#!/bin/sh
set -eu

export PATH='/absolute/path/to/node-bin:/usr/bin:/bin'
LARK='/absolute/path/to/lark-cli'
JQ='/absolute/path/to/jq'

payload=$(cat)
key=$(printf '%s' "$payload" | "$JQ" -er '.notification_id | strings | select(length > 0 and length <= 50)')
text=$(printf '%s' "$payload" | "$JQ" -er \
  '"agent-wake · \(.status)\n执行：\(.execution_id)\n\(.summary // "")"')
result=$("$LARK" im +messages-send --as "$1" "$2" "$3" \
  --idempotency-key "$key" --text "$text" --format json)
printf '%s\n' "$result" | "$JQ" -er \
  'select(.ok != false) | (.data.message_id // .message_id) | strings | select(length > 0)' ||
  { printf '%s\n' '飞书未返回 message_id' >&2; exit 1; }
```

`notification_id` 在通知重试时保持不变，用作飞书幂等键；飞书的去重窗口为 1 小时。没有返回消息 ID 时脚本以非零退出，由 agent-wake 重试通知。

## 试发与事件配置

在已核对的后台环境中，按以下形式运行命令。替换脚本路径、身份、收件人、状态和摘要；每轮单独试发换一个 `notification_id`，验证同一条通知重试时保留原 ID。

```sh
/bin/sh /absolute/path/to/feishu.sh bot --chat-id oc_xxx <<'JSON'
{"notification_id":"test-feishu-unique-id","event_id":"test-event","execution_id":"test-execution","status":"failed","summary":"agent-wake 飞书通知链路试发","artifacts":[]}
JSON
```

下面是群聊机器人、仅在失败时通知的配置片段。把命令参数替换为试发通过的实际值。私聊改用 `--user-id`，本人发消息把 `bot` 改为 `user`。仅在用户明确限定状态时填 `when`，否则沿用[默认发送时机](event-config.md#通知与跟进)。

```json
{
  "notification": {
    "command": "/bin/sh",
    "args": ["/absolute/path/to/feishu.sh", "bot", "--chat-id", "oc_xxx"],
    "when": ["failed"]
  }
}
```
