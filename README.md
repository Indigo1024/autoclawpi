# autoclawpi

> Unofficial AutoClaw proxy — OpenAI-compatible API + web management panel

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/license-masantoid-blue)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-Linux-333?logo=linux)]()

**autoclawpi** is a self-hosted proxy for AutoClaw that provides an OpenAI-compatible API endpoint with multi-account round-robin, auto token refresh, daily check-in and a full-featured web management panel.

---

## Features

### 🤖 OpenAI-Compatible API
- Drop-in replacement for OpenAI client — use any OpenAI library
- Model list is fetched live from the upstream catalog (`/v1/models`), no hardcoded list
- Models are served from `autoclaw-model-config` of the active accounts, with a fallback list if unreachable
- Round-robin load balancing across accounts
- Auto token refresh on 401
- Token usage tracking & cost estimation
- API key authentication
- WAF prefix stripping — handles multiple `{"message":"forbidden"}` prefixes
- WAF auto-retry — switch to next account on hard block + 500ms delay
- Token bucket rate limiter — prevents WAF rate-limit (configurable)

### 🌐 Web Management Panel
- **Dashboard** — account overview, points balance, API usage stats, cost tracking
- **Accounts** — OAuth login, import tokens, view details, JWT decode, health check
- **Check-In** — daily reward claiming for all accounts + 连签卡片/自动签到开关
- **API Keys** — multiple keys, create/disable/delete, per-key usage stats
- **测试** — in-panel API test page (pick key + model, send a message, see reply/latency/tokens)
- **Logs** — real-time API request log with terminal-style view
- **Settings** — password, multiple API keys, round-robin strategy
- **Health** — test & refresh all account tokens
- **API Docs** — endpoint reference with curl examples
- **Responsive** — collapsible sidebar, adaptive layout

### ♻️ 账号续期
- 后台每 20 分钟检查一次，access token 距过期不足 6 小时就用 refresh token 续期并写回
- 请求遇 401 时也会顺带刷新并重试
- 面板账号页「续期」按钮可手动强制刷新一次

### 🔐 Security
- Web panel password protection
- API key authentication for OpenAI endpoint
- JWT token auto-decode (user info extracted from token)
- Session-based panel login with 30-day expiry

---

## Quick Start

### Prerequisites
- Go 1.26+ (for building from source)
- Linux (tested on Zorin OS 18.1)

### Install

```bash
git clone https://github.com/hirotomasato/autoclawpi.git
cd autoclawpi
go build -o ~/.local/bin/autoclawpi ./cmd/autoclawpi
```

### Run

```bash
# Start server with password
autoclawpi serve --port 8787 --web-password yourpassword

# With API key protection
autoclawpi serve --port 8787 --web-password yourpassword --api-key sk-your-key
```

Open **http://localhost:8787** in your browser.

---

## Usage

### CLI Commands

```bash
# Login (OAuth via browser with captcha)
autoclawpi login

# Account management
autoclawpi account list
autoclawpi account show 1
autoclawpi account add --access "Bearer eyJ..." --refresh "Bearer eyJ..."
autoclawpi account remove 1

# Check-in all accounts
autoclawpi checkin

# Start server
autoclawpi serve --port 8787 --web-password yourpassword --api-key sk-your-key
```

### API

```bash
# List models
curl http://localhost:8787/v1/models

# Chat completion
curl -X POST http://localhost:8787/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model": "auto", "messages": [{"role": "user", "content": "Hello!"}]}'

# With API key
curl -X POST http://localhost:8787/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer sk-your-key" \
  -d '{"model": "deepseek-v4-pro", "messages": [{"role": "user", "content": "Hello!"}]}'

# Python SDK
python3 -c "
from openai import OpenAI
client = OpenAI(base_url='http://localhost:8787/v1', api_key='sk-your-key')
r = client.chat.completions.create(model='auto', messages=[{'role':'user','content':'halo'}])
print(r.choices[0].message.content)
"
```

### 面板内国际版 OAuth 登录

账号页点「国际版登录 / 加号」（`/accounts/login`）即可在面板里完成加号，无需先在 z.ai 注册：

```
选择方式（z.ai / Google）
  → 阿里云滑块验证（ali_captcha_verify_param）
  → POST /userapi/overseasv1/{vendor}-oauth-url（带 navigate_uri + 回执）
  → 浏览器打开授权页 → 302 回 http://localhost:<端口>/auth/callback-{vendor}
  → POST /userapi/overseasv1/{vendor}-oauth-login（code + state + 同一个 navigate_uri）
  → 账号入库（access/refresh token、user_id、device_id）+ 抓余额
```

- 回调端口按官方白名单依次探测：`18432 / 19654 / 19723 / 53699`
- `device_id` 全链路复用同一个（oauth-url / oauth-login / refresh），refresh 优先取 refresh token JWT 里的 `device_id`
- 失败原因直接显示在页面上：滑块校验失败、code 过期需重新登录、回调超时、端口全被占用等
- 手动导入 Token（`/accounts/import`）保留作为备用，没有国内短信链路

#### 服务器没有桌面浏览器时

回调只能落在发起登录那台机器的 `localhost` 上。面板部署在远程服务器时有两种做法：

1. **SSH 隧道**（推荐）：在本机执行 `ssh -L 18432:127.0.0.1:18432 root@<服务器>`，然后在面板发起登录，回调会经隧道回到服务器上的临时监听端口。
2. **粘贴回调地址**：不改网络也行。授权后浏览器会停在打不开的 `http://localhost:18432/auth/callback-…?code=…&state=…`，把地址栏整条地址复制，粘到登录页的「回调连不上？点这里粘贴回调地址」里提交即可。

### Web Panel Routes

| Route | Description |
|-------|-------------|
| `/` | Dashboard with stats |
| `/accounts` | Account management |
| `/accounts/{id}` | Account detail (balance, 续期, check-in) |
| `/accounts/login` | 国际版 OAuth 登录（面板内滑块 + 授权 + 自动入库） |
| `/accounts/import` | Import token manually |
| `/checkin` | Daily check-in（含自动签到开关） |
| `/logs` | API request logs |
| `/settings` | Configuration |
| `/api` | API keys (多 Key 建删启停 + 用量) |
| `/api/test` | 测试面板（选密钥/模型发消息看回复与耗时） |
| `/health` | Account health check |
| `/docs` | API documentation |
| `/login` | Panel login |

---

## Architecture

```
autoclawpi
├── cmd/autoclawpi/       # CLI entry point
│   ├── main.go           # Command routing, server startup
│   ├── login.go          # OAuth login (captcha widget)
│   ├── account.go        # Account management commands
│   └── checkin.go        # Check-in command
├── internal/
│   ├── client/           # AutoClaw HTTP API client (inference, catalog, OAuth)
│   ├── config/           # Configuration loading (rate limit, ports, etc.)
│   ├── db/               # SQLite database layer (accounts, logs, config, API keys)
│   ├── server/           # OpenAI-compatible proxy + token bucket rate limiter
│   ├── oauth/            # 国际版 OAuth 登录流程（滑块 → 授权 → 本地回调 → 换 token）
│   ├── checkin/          # 国际版签到（user-info → task-list/task-complete → 卡片 → 领取）
│   ├── sign/             # X-Auth signature generation (md5-based)
│   ├── store/            # Credential storage (AES-GCM encrypted)
│   └── web/              # Web management panel
│       ├── auto_checkin.go  # 每日自动签到（08:00 CST 后跑一轮）
│       ├── token_renew.go   # 自动续期（到期前 6h 用 refresh token 换新）
│       ├── models_agg.go    # 各账号可用模型聚合
│       ├── api_page.go      # API 密钥页面
│       ├── api_test_panel.go # 面板内测试页（内部直调 /v1 handler）
│       └── templates/       # HTML templates (glassmorphism dark theme)
└── go.mod
```

### Data Flow

```
Client (OpenAI SDK) → autoclawpi (port 8787)
  ├── Rate Limiter (token bucket: 1 req/1.5s, burst 3)
  ├── /v1/chat/completions → Round-robin account selection
  │   ├── Account #1 → AutoClaw API → Response → Token usage logged
  │   ├── 401 → Auto refresh token → Retry
  │   ├── 403 (WAF block) → Next account + 500ms delay
  │   └── ... (failover across all accounts)
  └── Web Panel → SQLite → Account management, logs, config
```

---

## Configuration

### Server Options

| Flag | Default | Description |
|------|---------|-------------|
| `--port` | `8787` | Listen port |
| `--host` | `127.0.0.1` | Listen host |
| `--web-password` | `""` | Panel password (required) |
| `--api-key` | `""` | API key for OpenAI endpoint |

### Config File (`~/.autoclawpi/config.json`)

```json
{
  "rate_limit_per_sec": 0.667,
  "rate_limit_burst": 3
}
```

| Key | Default | Description |
|-----|---------|-------------|
| `rate_limit_per_sec` | `0.667` (1/1.5s) | Token refill rate per second |
| `rate_limit_burst` | `3` | Burst capacity for parallel requests |
| `host` | `127.0.0.1` | Listen host |
| `port` | `8787` | Listen port |
| `api_key` | `""` | API key protection |

### Rate Limiter Guide

| Config | Rate | Burst | Use Case |
|--------|------|-------|----------|
| Default | 1 req/1.5s | 3 | Coding (Claude Code/Cursor) |
| Safe | 1 req/2s | 2 | Conservative |
| Relaxed | 1 req/s | 5 | Heavy parallel tool calls |

### Environment Variables

| Variable | Description |
|----------|-------------|
| `AUTOCLAWPI_DIR` | Data directory (default: `~/.autoclawpi/`) |

---

## Storage

All data is stored in SQLite at `~/.autoclawpi/autoclawpi.db`:

| Table | Description |
|-------|-------------|
| `accounts` | OAuth tokens, user info, points balance |
| `checkin_log` | Daily check-in history |
| `logs` | API request logs (tokens, cost, timestamps) |
| `config` | Key-value settings |

---

## Models

模型列表不再硬编码：`/v1/models` 每次请求都从启用账号的上游 `autoclaw-model-config` 实时拉取（token 过期会先刷新再重试），全部账号都拿不到时才退回兜底列表。面板「总览」里的模型列表同源。

最新的线上实测结果（2026-12-18）：`zai_auto`、`zai_auto-fast`、`zai_glm-5.4`、`zaicoding_glm-5.3`、`zai_glm-5.3-flash`、`zai_glm-5.3-flashx-legal`。

---

## Screenshots

```
┌─────────────────────────────────────────────┐
│  Dashboard                                   │
│  ┌──────┐ ┌──────┐ ┌──────┐                 │
│  │Accts │ │Active│ │Points│                 │
│  │  4   │ │  4   │ │ 105K │                 │
│  └──────┘ └──────┘ └──────┘                 │
│  ┌──────┐ ┌──────┐ ┌──────┐                 │
│  │ Req  │ │Tokens│ │ Cost │                 │
│  │  25  │ │ 1.5K │ │ 0.00 │                 │
│  └──────┘ └──────┘ └──────┘                 │
│  ─── Accounts ─────────────────────────      │
│  ✓ Account #5           27,181 pts           │
│  ✓ Account #6           36,200 pts           │
│  ✓ Account #7           36,200 pts           │
│  ✓ Account #9           11,940 pts           │
└─────────────────────────────────────────────┘
```

---

## Security

- **Panel access**: Password-protected (`--web-password`)
- **API access**: Optional API key (`--api-key`)
- **Token storage**: Stored in SQLite (local only)
- **Session**: Cookie-based with 30-day expiry
- **JWT decode**: Auto-extract user info from tokens

---

## Why autoclawpi?

- **Self-hosted** — full control over your data
- **OpenAI-compatible** — use any existing OpenAI tooling
- **Multi-account** — round-robin with auto failover + WAF bypass
- **Rate-limited** — token bucket prevents WAF blocks
- **Token management** — background auto-renew keeps access tokens fresh (before expiry) and falls back to refresh-on-401
- **Monitoring** — real-time logs, cost tracking, health checks
- **Responsive** — collapsible sidebar, adaptive layout

---

## License

masantoid — see [LICENSE](LICENSE) file for details.

---

*Built by masanto*