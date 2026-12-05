# SMTP 邮件通知配方

适用于「任务完成后发邮件给我」或「失败时发到某个邮箱」。使用 `msmtp` 从已授权的邮箱或 SMTP 中继发信，收件地址可以属于其他邮件服务商。

1. **确认发件和收件地址。** 按用户意图确认发件邮箱、收件地址和发送时机。以发信服务允许的邮箱作为发件地址；收件地址固定在事件配置里，不从任务输出提取。只有 Web 邮箱或聊天客户端可用时，先确认实际邮件服务是否开放 SMTP。
2. **准备后台账户。** 确认服务用户可执行 `msmtp` 和 Python 3；缺少时通过系统包管理器安装，例如 macOS 上 `brew install msmtp`。复用已配置的账户，或按下方示例准备权限为 `0600` 的账户文件。授权码交由用户保存到钥匙串或仅服务用户可读的凭据文件；`passwordeval` 必须能在后台无交互读取。不要将凭据写入邮件脚本、事件参数或日志。
3. **试发再保存。** 将脚本放在服务用户可读的固定路径，例如 `$HOME/.local/share/agent-wake/notifications/smtp.py`，替换其中的 CLI 路径与账户文件。用正式脚本、账户、收件地址和工作目录在实际 LaunchAgent、systemd 用户服务或同等隔离实例中试发经用户授权的内容，无需触发正式任务。以收件箱实际收到为准；SMTP 接收成功仍可能退信或进入垃圾邮件。更换账户、收件地址或发送环境时重新核对并试发。通过后再创建、更新或恢复事件，并用 `event get` 回查；未验证时保留原配置。

## 账户配置

| 发件邮箱 | SMTP 地址（隐式 TLS） | 认证前提 |
| --- | --- | --- |
| [个人 QQ 邮箱](https://help.mail.qq.com/detail/0/1088) | `smtp.qq.com:465` | 开启 SMTP，使用客户端授权码 |
| [个人 163 邮箱](https://help.mail.163.com/searchFAQ.do?m=search&word=smtp) | `smtp.163.com:465` | 开启 SMTP，使用客户端授权码 |
| [飞书邮箱](https://www.feishu.cn/hc/en-US/articles/360049068017-use-feishu-mail-on-third-party-email-clients) | `smtp.feishu.cn:465` | 管理员放行第三方客户端登录，在飞书桌面端生成专用密码 |
| [阿里企业邮箱](https://help.aliyun.com/zh/document_detail/36576.html)（也适用于绑定到钉钉的阿里企业邮箱） | `smtp.qiye.aliyun.com:465` | 管理员放行第三方客户端登录，按策略使用客户端安全密码 |

以下为 QQ 邮箱的 `msmtp` 账户示例。`passwordeval` 使用文件时，把凭据文件权限设为 `0600`，并替换为实际绝对路径。其他账户或 SMTP 中继按服务商要求替换服务器、端口与认证方式。例如服务商明确要求 `587 + STARTTLS` 时，将 `tls_starttls` 改为 `on`。保持 TLS 证书校验开启。

```text
account notify
host smtp.qq.com
port 465
tls on
tls_starttls off
auth on
user sender@qq.com
from sender@qq.com
passwordeval /bin/cat "/absolute/path/to/smtp-auth-code"
```

## 命令模板

发送纯文本，正文包含状态、执行 ID 和摘要。传入的发件地址应与账户配置的 `from` 一致。

```python
import json
import subprocess
import sys
from email.message import EmailMessage
from email.policy import SMTP
from email.utils import formatdate, make_msgid

MSMTP = "/absolute/path/to/msmtp"
CONFIG = "/absolute/path/to/msmtprc"

account, sender, recipient = sys.argv[1:]
result = json.load(sys.stdin)
message = EmailMessage(policy=SMTP)
message["From"] = sender
message["To"] = recipient
message["Subject"] = f"agent-wake：{result['status']}"
message["Date"] = formatdate(usegmt=True)
message["Message-ID"] = make_msgid()
message.set_content(
    f"状态：{result['status']}\n执行：{result['execution_id']}\n\n{result.get('summary') or ''}",
    cte="quoted-printable",
)
raise SystemExit(subprocess.run(
    [MSMTP, "--file", CONFIG, "--account", account, "--", recipient],
    input=message.as_bytes(),
).returncode)
```

`msmtp` 发送失败时，脚本将非零退出码交给 agent-wake 重试。若邮件服务器已接收但发送结果未保存，重试可能产生重复邮件。

## 试发与事件配置

用实际 Python 路径、脚本路径、账户和地址替换示例值，在已核对的后台环境中试发：

```sh
/absolute/path/to/python3 /absolute/path/to/smtp.py notify sender@qq.com recipient@example.com <<'JSON'
{"notification_id":"test-smtp-unique-id","event_id":"test-event","execution_id":"test-execution","status":"failed","summary":"agent-wake 邮件通知试发","artifacts":[]}
JSON
```

下例只在任务失败时通知；未限定状态时省略 `when`，沿用[默认发送时机](event-config.md#通知与跟进)。

```json
{
  "notification": {
    "command": "/absolute/path/to/python3",
    "args": ["/absolute/path/to/smtp.py", "notify", "sender@qq.com", "recipient@example.com"],
    "when": ["failed"]
  }
}
```
