# 事件配置

创建时必填 `name`、`mode`、`agent`、`instructions`、`work_dir`、`trigger`。`mode` 是 `once` 或 `repeat`；`agent` 是服务已配置的 `trae`、`codex`、`claude` 或 `doubao`。`work_dir` 是已有的绝对目录，`instructions` 写任务目标和预期产物。触发条件成立后服务会执行任务；条件或脚本可能在配置生效后立即检查。

用 JSON 编码器处理含用户文本的值，再从 stdin 提交。下面是命令形状和一次性定时示例；替换工作目录、任务内容、Agent 和时间后再运行：

```sh
"$AW" --data-dir "$DATA_DIR" event create --file - --json <<'JSON'
{
  "name": "整理目录资料",
  "mode": "once",
  "agent": "codex",
  "instructions": "总结本目录的资料，给出摘要和产物路径。",
  "work_dir": "/Users/example/notes",
  "trigger": {"type": "schedule", "at": "2030-12-01T09:00:00+08:00"}
}
JSON
```

| 触发类型 | `trigger` 示例或参数 |
| --- | --- |
| `schedule` | `once` 用 `{"type":"schedule","at":"2030-12-01T09:00:00+08:00"}`；`repeat` 用 `{"type":"schedule","cron":"30 9 * * 1-5","timezone":"Asia/Shanghai"}`（五字段 cron）。 |
| `file` | `{"type":"file","directory":"/Users/example/inbox","glob":"*.txt"}`。先建立基线，再观察目录内匹配的普通文件新增或变化，不递归。 |
| `webhook` | 配置 `type` 和保密的 `token`，服务需启用 `--webhook-port`。调用方用 Bearer token 向 `http://127.0.0.1:<端口>/v1/hooks/<事件ID>` 发 POST。令牌只在创建或轮换时作为输入，不放入命令参数或普通结果摘要。 |
| `condition` | `{"type":"condition","command":"/usr/bin/test","args":["-f","ready.txt"]}`。首次成立或从不成立变为成立时触发，退出码 0 为成立、1 为不成立。 |
| `script` | `{"type":"script","command":"/Users/example/bin/check-ready"}`。退出码 0 且标准输出为空时不触发；有输出时必须是一个合法的触发 JSON 对象。 |

Webhook 和脚本载荷格式为 `{"source_id":"ready-1","context":{"label":"ready"}}`。`source_id` 必填，`context` 可省略；载荷不能指定 Agent 指令或执行命令。条件和脚本使用可信可执行文件的绝对路径，在 `work_dir` 中直接运行；`args` 是独立参数。可设置 `interval_seconds` 和 `timeout_seconds`，默认分别为 300 和 30。

可选字段包括 `attempt_timeout_seconds`（默认 1800）、`retry_count`（额外重试次数，默认 3）、`retry_interval_seconds`（默认 300）、`dedupe_after_finish`（仅 `repeat` 可启用），以及 `notification` 和用于跟进事件的 `parent_execution_id`。通知可用 `{"command":"/Users/example/bin/notify","args":[]}`，可加 `when` 选择状态。配置不接受未知字段或 `null`。

更新用补丁 JSON。`mode`、`dedupe_after_finish` 和 `parent_execution_id` 只能在创建时设置。保持原触发类型时只传变化的字段；更换触发类型时传新类型所需的全部参数。关闭通知用 `{"notification":false}`。下例只调整周期事件的触发时间：

```sh
"$AW" --data-dir "$DATA_DIR" event update "$EVENT_ID" --file - --json <<'JSON'
{"trigger":{"cron":"0 10 * * 1-5","timezone":"Asia/Shanghai"}}
JSON
```

## 通知发送验证

配置飞书通知时，优先让 Agent 生成结果，由事件的 `notification` 负责发送，避免两边都发。新事件即使复用已有发送命令，也要先确认实际发送验证覆盖本次的后台环境、命令、发件身份和收件人。任一项改变、权限状态有疑问，或恢复前没有通过验证，都要重新核对并试发。关闭通知不需要试发。

1. **核对后台应用和收件人。** 在与目标服务一致的托管环境中检查飞书 CLI 实际使用的应用、发件身份和凭据来源。可以用同样托管方式的隔离实例；不要用当前会话临时注入的凭据代替后台凭据。用后台应用解析目标账号，确认目标用户或群聊。`open_id` 按应用区分，不要直接复用从另一个应用查到的 ID。
2. **按身份检查权限。** 以用户身份发送（`--as user`）需要应用开通 `im:message` 和 `im:message.send_as_user`，并由实际发件用户向同一个应用授权。应用权限页找不到所需权限时，不要反复刷新当前会话授权；先确认该应用能否开通。用户接受机器人署名时，可改用应用身份（`--as bot`）：核对机器人能力已发布、应用身份发送权限可用，以及私聊收件人在机器人可用范围内，或机器人已入目标群并能发言。发送身份变更后重新验证，不要悄悄切换发件人。
3. **实际验证拟配置的命令。** 用与正式发送相同的系统用户、工作目录、可执行文件、参数和凭据运行通知命令，不触发正式任务。向 stdin 提供 `notification_id`、`event_id`、`execution_id`、`status`、`summary`、`artifacts`；使用独立的验证通知 ID，状态取拟验证的通知状态。只发送已获用户明确授权的测试内容。飞书 CLI 可用 `--dry-run` 先排查权限，但还须实际发送并取得成功回执（飞书返回 `message_id`），或由获准的收件人确认收到。命令返回 0 本身不足以证明送达。
4. **通过后才提交。** 执行 `event create`、`event update` 或 `event resume` 前，确保提交的通知配置与通过验证的配置一致；提交后用 `event get` 回查。缺权限、没有试发授权、发送失败或无法确认结果时，说明阻塞点，只保留草稿和原配置。正式发送使用 `notification_id` 作为幂等键，避免通知重试时重复发送。
