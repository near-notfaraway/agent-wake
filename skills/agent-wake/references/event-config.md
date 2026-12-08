# 事件配置

创建事件时必填 `name`、`mode`、`agent`、`instructions`、`work_dir`、`trigger`。`mode` 选 `once` 或 `repeat`。`agent` 从服务已配置的 `trae`、`codex`、`claude` 或 `doubao` 中选择。`work_dir` 填现有目录的绝对路径，`instructions` 写明任务目标和预期产物。满足触发条件后，服务会执行任务。使用条件或脚本触发时，配置生效后服务可能立即开始检查。

含用户文本的值用 JSON 编码器处理，再通过标准输入提交。以下是一次性定时任务示例，运行前替换工作目录、任务内容、Agent 和时间：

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
| `file` | `{"type":"file","directory":"/Users/example/inbox","glob":"*.txt"}`。先建立基线，只观察匹配的普通文件，不递归、不读符号链接。文件大小和修改时间稳定 2 秒后，记录相对路径和内容的 SHA-256。 |
| `webhook` | 配置 `type` 和保密的 `token`，服务需启用 `--webhook-port`。调用方用 `Authorization: Bearer <令牌>` 向 `http://127.0.0.1:<端口>/v1/hooks/<事件ID>` 发 POST。服务只保存令牌摘要，查询、执行快照和通知不返回原令牌。 |
| `condition` | `{"type":"condition","command":"/usr/bin/test","args":["-f","ready.txt"]}`。退出码 0 为成立、1 为不成立；首次成立或从不成立变为成立时触发。其他退出码及超时记为错误，保留上次有效状态。 |
| `script` | `{"type":"script","command":"/Users/example/bin/check-ready"}`。退出码 0 且标准输出为空时不触发；有输出时必须是一个触发 JSON 对象。非零退出、超时或非法输出只记触发错误。 |
| `system` | 应用示例：`{"type":"system","event":"application.launch","bundle_id":"com.spotify.client"}`；也支持 `application.terminate`。macOS 填 `bundle_id`，Linux 填 `executable`（实际可执行文件的绝对路径）。解锁用 `session.unlock`，唤醒用 `system.wake`，网络恢复用 `network.online`，均只填 `type` 和 `event`，不填应用标识。服务按需启动预编译包随附的独立监听器。 |

`at` 接受 RFC 3339 或不带偏移量的本地日期时间。`trigger.timezone` 可指定 IANA 时区，默认使用本机时区。夏令时回拨时，如果同一个本地时间出现两次，一次性任务必须写明偏移量。夏令时跳过的本地时间不能用于一次性任务，周期任务会跳过该时刻。回拨时，周期任务的两次触发按各自的 UTC 时刻登记。

Webhook 和脚本只接受 `{"source_id":"ready-1","context":{"label":"ready"}}`：`source_id` 是非空标识，`context` 是可选对象，载荷总大小不超过 64 KiB。载荷不能指定命令、Agent 参数或任务指令。Webhook 新登记返回 `202`，去重返回 `200`，均携带 `data.execution_id`。请求无效、令牌不符、事件不存在、超限分别返回 `400`、`401`、`404`、`413`；暂停或配置版本冲突返回 `409`，无法提交时返回 `503`。

条件和脚本检查都在 `work_dir` 中运行。为可信的可执行文件指定绝对路径，`args` 逐项传入，不经 shell 拼接。服务启动或规则生效后开始检查，默认 `interval_seconds` 为 300、`timeout_seconds` 为 30。两类检查共用 4 个并发槽，槽满就等后续轮询。服务在检查完成后才计算下次检查时间。修改条件事件的工作目录、触发类型、命令或参数会重建基线；如果只改指令或轮询间隔，基线保持不变。触发上下文只作为数据传给 Agent，不能代替 CLI 的权限约束。

`system` 的 `repeat` 事件必须在创建时设 `dedupe_after_finish: true`。`trigger.dedupe` 默认 `occurrence`，也可设为 `day` 并用 `trigger.timezone` 指定时区。`on_start` 默认 `ignore`；只有 macOS 的 `application.launch` 可设为 `today`，用于补登记当天已启动且仍在运行的应用。创建前用 `system capabilities` 核对采集器，创建后用 `event get` 确认 `trigger_status` 为 `listening`。

`session.unlock` 监听真实解锁，亮屏或会话变为活动状态不触发。macOS 使用图形会话中的系统分布式通知；Linux 订阅 systemd-logind 的 `LockedHint` 从 `true` 到 `false`，适用于报告该状态的 GNOME、KDE 本地图形会话，无需 `CAP_NET_ADMIN`。启动时只建立基线，不补历史解锁，也不接受 `on_start: "today"`。`dedupe: "day"` 按事件和配置时区去重，同一天解锁多个会话也只触发一次。

`system.wake` 监听系统睡眠后的恢复，不要求解锁。macOS 使用 `NSWorkspace.didWakeNotification`，Linux 使用 logind 的 `PrepareForSleep` 从睡眠准备到结束的信号周期；Linux 无需桌面，但睡眠操作须经过 logind。仅亮屏、解锁或重新连接 SSH 不触发。支持相同的去重策略，启动时不补历史唤醒，也不接受 `on_start: "today"`。同时配置唤醒和解锁会分别登记执行，内部错过日程处理不受影响。

`network.online` 监听系统网络路径从不可用到可用。macOS 使用 `NWPathMonitor`；Linux 订阅 rtnetlink 网卡、地址和路由通知，以主路由表中的 IPv4/IPv6 默认路由、可用网卡及同族非链路本地地址为在线条件，不依赖桌面或 NetworkManager，无需额外权限。仅配置在自定义策略路由表中的默认路由不在判定范围内。启动时在线、持续在线时切换网卡不触发，不补历史，也不接受 `on_start: "today"`。支持相同的去重策略。它不探测网站，DNS、门户认证或外部服务故障不单独触发。与唤醒、解锁各自登记执行。

可选字段包括 `attempt_timeout_seconds`（默认 1800）、`retry_count`（额外重试次数，默认 3）、`retry_interval_seconds`（默认 300）、`dedupe_after_finish`（仅 `repeat` 可启用）、`queue_policy`（默认 `all`），以及 `notification` 和用于跟进事件的 `parent_execution_id`。通知可用 `{"command":"/Users/example/bin/notify","args":[]}`，可加 `when` 选择状态。配置不接受未知字段或 `null`。

同一来源标识已有活跃执行时不会重复登记；`repeat` 可用 `dedupe_after_finish: true` 将去重范围扩展到已结束的执行。

`queue_policy` 可选 `all`（逐次排队）或 `latest`（仅 `repeat` 可用）。只关心最新状态时，可设置 `{"queue_policy":"latest"}`。只有收到未被去重的新触发，服务才会把同一事件中从未开始的旧 `queued` 执行标为 `superseded`，保留记录并登记新执行。已经尝试过的执行继续保留，包括运行中、等待重试或等待用户处理的执行。最新以登记顺序为准。启用 `dedupe_after_finish` 后，被替代的来源也不会再次登记。需要逐条处理时，用默认的 `all`。

更新 `queue_policy` 不会立即清理队列，等到下一次新触发时才按新策略处理。用 `execution list` 或 `execution get` 查看排队状态、等待秒数和阻塞它的前序执行。字段说明见[使用指南](../../../docs/usage.md)。

四种 Agent 都支持通过 `agent_args` 指定模型，例如 `["--model=模型名"]` 或 `["--model", "模型名"]`。TRAE 和 Codex 还支持 `--ephemeral`，Claude Code 支持 `--no-session-persistence`。`agent` 和 `agent_args` 随执行快照保存，修改只影响后续登记，重试和接续继续使用原快照。用 `[]` 清空参数。

更新用补丁 JSON。`mode`、`dedupe_after_finish` 和 `parent_execution_id` 只能在创建时设置。保持原触发类型时只传变化的字段；更换触发类型时传新类型所需的全部参数。关闭通知用 `{"notification":false}`。下例只调整周期事件的触发时间：

```sh
"$AW" --data-dir "$DATA_DIR" event update "$EVENT_ID" --file - --json <<'JSON'
{"trigger":{"cron":"0 10 * * 1-5","timezone":"Asia/Shanghai"}}
JSON
```

## 通知与跟进

未配置通知时不发送。配置后，默认在任务完成、重试耗尽（包括结果不明）或需要用户处理时发送。可用 `when` 选择 `completed`、`failed`、`unknown`、`needs_user` 或 `canceled`。

适配器负责校验最终 JSON。CLI 正常结束但结果格式不合格时按失败重试，不向通知方传递不合格的摘要或产物；等待重试时不发送通知。重试耗尽后，没有有效任务摘要的通知会补上最终状态、尝试次数和原因。

需要收到此类失败提醒时，`when` 应包含 `failed`；同时关注无法确认 CLI 终态的情况时，加入 `unknown`，或省略 `when` 使用默认状态。

通知命令从标准输入读取 `notification_id`、`event_id`、`execution_id`、`status`、`summary`、`artifacts`。退出码为 0 表示成功；非零退出或超时只重试通知，间隔 5 分钟，最多重试 3 次。默认超时 30 秒，可用 `notification.timeout_seconds` 修改。如果服务在发送成功后、保存结果前异常退出，通知可能重复发送，接收方应按 `notification_id` 去重。

显式创建跟进事件时设置 `parent_execution_id`。服务把原事件 ID、原执行 ID 以及创建时已有的摘要和产物引用保存为快照，并传给跟进任务。跟进有独立的触发规则，修改、暂停或取消它不会改变原执行。

## 通知发送验证

优先让 Agent 生成结果，由事件的 `notification` 统一发送，避免重复通知。[企业微信](wecom-notification.md)、[SMTP 邮件](smtp-notification.md)和 [macOS 通知栏](macos-notification.md)按各自配方在后台试发。以下是[飞书通知](feishu-notification.md)的验证步骤。关闭通知时不必试发。

1. **核对后台应用和收件人。** 在与目标服务一致的托管环境中检查飞书 CLI 实际使用的应用、发件身份和凭据来源。可以用同样托管方式的隔离实例；不要用当前会话临时注入的凭据代替后台凭据。用后台应用解析目标账号，确认目标用户或群聊。`open_id` 按应用区分，不要直接复用从另一个应用查到的 ID。复用已有命令时也要核对后台环境、命令、发件身份和收件人是否都已验证；其中任一项有变或权限有疑问时重新试发。
2. **按身份检查权限。** 以用户身份发送（`--as user`）需要应用开通 `im:message` 和 `im:message.send_as_user`，并由实际发件用户向同一个应用授权。应用权限页找不到所需权限时，不要反复刷新当前会话授权；先确认该应用能否开通。用户接受机器人署名时，可改用应用身份（`--as bot`）：核对机器人能力已发布、应用身份发送权限可用，以及私聊收件人在机器人可用范围内，或机器人已入目标群并能发言。发送身份变更后重新验证，不要悄悄切换发件人。
3. **试发。** 使用正式发送时的系统用户、工作目录、可执行文件、参数和凭据运行通知命令，无需触发正式任务。向标准输入提供 `notification_id`、`event_id`、`execution_id`、`status`、`summary`、`artifacts`，用独立的测试通知 ID，并填入要验证的通知状态。只发送用户明确授权的测试内容。飞书 CLI 的 `--dry-run` 可检查请求内容，不证明具有发送权限；实际试发以飞书返回 `message_id` 或获准收件人确认收到为准。仅凭退出码 0 无法证明送达。
4. **通过后才提交。** 执行 `event create`、`event update` 或 `event resume` 前，确认将要提交的配置与试发通过的配置一致。提交后用 `event get` 回查。缺少权限或试发授权、发送失败，或无法确认结果时，说明原因，只保留草稿和原配置。正式发送用 `notification_id` 去重，避免重试时重复发送。
