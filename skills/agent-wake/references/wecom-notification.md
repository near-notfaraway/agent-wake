# 企业微信通知配方

适用于「任务完成后企业微信通知我」或「失败时发到某个企业微信群」。通过官方 `wecom-cli`，机器人可给授权人发私聊，也可发到机器人最近有消息往来的企业微信单聊或群聊。扫码用户是授权人，发件方仍是机器人。此发送接口没有飞书 `--as user` 对应的本人发送选项；用户指定本人发送时，说明限制，得到同意后才改为机器人发送。

1. **确认后台身份。** 按企业微信官方 [CLI 前置检查](https://github.com/WecomTeam/wecom-cli/blob/main/skills/wecomcli-shared/SKILL.md)执行 `wecom-cli --version` 和 `wecom-cli auth show --status`。使用 npm 包 `@wecom/cli`；缺少凭据时，以实际服务用户运行 `wecom-cli auth init --noninteractive`，引导用户用企业微信扫码，再复查授权。使用与后台一致的 CLI 配置目录和凭据，勿将令牌或机器人密钥写入脚本或事件配置。
2. **确定收件人。** 按[官方发送说明](https://github.com/WecomTeam/wecom-cli/blob/main/skills/wecomcli-message/SKILL.md)，发给自己时用同一份凭据执行 `wecom-cli identity whoami`，确认授权人就是请求人，用授权人 ID，勿误用机器人 ID。发给其他成员或群时，执行 `wecom-cli message aibot sessions list`，按会话名称和类型确认目标，从当次列表取 ID；同名时先让用户确认。内部 ID 只用于配置和调用。后台每次发送前都重新查列表并匹配同一会话；会话不在列表时，停止此次发送，不改投其他会话。固定群若必须长期收通知，可另选官方[群消息推送 Webhook](https://developer.work.weixin.qq.com/document/path/91770)，经用户确认后单独配置。
3. **准备命令并试发。** 已验证的命令可复用；否则将模板保存到服务用户可读的固定路径，例如 `$HOME/.local/share/agent-wake/notifications/wecom.sh`，替换 CLI、`jq` 和 Node 所在目录的绝对路径。若使用自定义 `WECOM_CLI_CONFIG_DIR`，后台也须用同一目录。在实际服务环境或同托管方式的隔离实例中，用正式脚本、参数、凭据和工作目录发送获准的测试内容，无需触发正式任务。以目标私聊或群实际收到为准；`--dry-run` 或退出码 `0` 不代表送达。通过后再创建、更新或恢复事件，并用 `event get` 回查。更换授权或收件人后重新试发；无法确认送达时保留原配置。

## 命令模板

脚本发送状态、执行 ID 和摘要，不自动上传产物。第一个参数为目标 ID；第二个参数省略时发给授权人，发其他单聊传 `single`，发群传 `group`。

```sh
#!/bin/sh
set -eu

export PATH='/absolute/path/to/node-bin:/usr/bin:/bin'
WECOM='/absolute/path/to/wecom-cli'
JQ='/absolute/path/to/jq'

target_id=${1:?缺少目标 ID}
case "${2:-self}" in
  self) chat_id=$target_id ;;
  single|group)
    sessions=$("$WECOM" message aibot sessions list </dev/null)
    chat_id=$(printf '%s\n' "$sessions" | "$JQ" -er --arg id "$target_id" --arg kind "$2" '
      [.sessions[]? | select(.chat_type == $kind and .chat_id == $id)]
      | select(length == 1) | .[0].chat_id
    ') || { printf '%s\n' '目标会话不在机器人当前可发送的会话列表中' >&2; exit 1; }
    ;;
  *) printf '%s\n' '会话类型须为 self、single 或 group' >&2; exit 1 ;;
esac

request=$("$JQ" -ec --arg chat_id "$chat_id" '
  select(type == "object" and (.status | type == "string") and (.execution_id | type == "string"))
  | {chat_id: $chat_id, msg_type: "markdown", markdown: {
      content: "agent-wake · \(.status)\n\n执行：\(.execution_id)\n\n\(.summary // "")"
    }}
')
exec "$WECOM" message aibot send --json "$request"
```

官方 CLI 在网络、鉴权或业务错误时返回非零退出码，agent-wake 会重试通知。官方 CLI 发送说明未提供幂等键；若请求已送达但结果未确认，重试可能重复发消息。

## 试发与事件配置

在已核对的后台环境中运行以下形式，用实际脚本路径、授权人 ID 和获准试发的内容替换示例值。试发其他单聊或群时，用目标会话 ID 替换授权人 ID，并追加对应的 `single` 或 `group`。

```sh
/bin/sh /absolute/path/to/wecom.sh AUTHORIZED_USER_ID <<'JSON'
{"notification_id":"test-wecom-unique-id","event_id":"test-event","execution_id":"test-execution","status":"completed","summary":"agent-wake 企业微信私聊试发","artifacts":[]}
JSON
```

仅在任务完成时通知自己的配置如下。发群时，`args` 改为 `["/absolute/path/to/wecom.sh", "GROUP_CHAT_ID", "group"]`；只在失败时发群，把 `when` 改为 `["failed"]`。将命令和参数替换为后台试发通过的实际值。

```json
{
  "notification": {
    "command": "/bin/sh",
    "args": ["/absolute/path/to/wecom.sh", "AUTHORIZED_USER_ID"],
    "when": ["completed"]
  }
}
```
