# autoclawpi

> 非官方 AutoClaw 代理：OpenAI 兼容 API + Web 管理面板

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/license-masantoid-blue)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-Linux-333?logo=linux)]()

**autoclawpi** 是一个自托管的 AutoClaw 代理，提供 OpenAI 兼容接口，支持多账号轮询、Token 自动续期、每日签到，并附带完整的 Web 管理面板。

---

## 功能特性

### 🤖 OpenAI 兼容 API
- 可直接替换 OpenAI 客户端，任意 OpenAI SDK 都能接入
- 模型列表实时从上游目录（`/v1/models`）拉取，不再写死
- 优先使用当前启用账号的 `autoclaw-model-config`，拉不到时才回退到内置兜底列表
- 多账号负载均衡（Round-robin）
- 返回 401 时自动刷新 Token 并重试
- Token 用量统计与费用估算
- API Key 鉴权
- WAF 前缀剥离：处理多次出现的 `{"message":"forbidden"}` 前缀
- WAF 自动重试：遇到硬拦截时切换下一个账号，并延迟 500ms
- Token bucket 限流：避免触发 WAF 限流（可配置）

### 🌐 Web 管理面板
- **总览**：账号概览、积分余额、API 用量统计、费用统计
- **账号**：OAuth 登录、导入 Token、查看详情、JWT 解析、健康检查
- **签到**：为全部账号领取每日奖励（连续签到卡片），含自动签到开关（每天 08:00 后跑一轮，已签到会显示「今日已签到」）；页面下方是终端风格的滚动签到日志，带时间和积分
- **API 密钥**：支持多个 Key，可创建、停用、删除，并查看每个 Key 的用量；密钥串和主密钥默认打码（只露前 8 位），点眼睛图标才显示完整值
- **测试页**：在面板内选密钥和模型发一条消息，查看回复、耗时与 Token 用量
- **日志**：终端风格的实时 API 请求日志
- **设置**：密码、模型、数据库信息
- **健康检查**：检测并刷新全部账号的 Token
- **接口文档**：端点说明与 curl 示例
- **响应式布局**：可折叠侧栏，自适应排版

### ♻️ 账号续期
- 后台每 20 分钟检查一次，access token 距过期不足 6 小时时用 refresh token 续期并写回
- 请求遇到 401 时也会顺带刷新并重试
- 账号页的「续期」按钮可手动强制刷新一次

### 🔐 安全
- 面板访问密码保护
- OpenAI 端点 API Key 鉴权
- JWT 自动解析，从 Token 中提取用户信息
- 基于 Session 的面板登录，有效期 30 天

---

## 快速开始

### 前置条件
- Go 1.26+（从源码编译时需要）
- Linux

### 安装

```bash
git clone https://github.com/Indigo1024/autoclawpi.git
cd autoclawpi
go build -ldflags "-X main.version=v1.0.0" -o ~/.local/bin/autoclawpi ./cmd/autoclawpi
```

`-ldflags` 里的版本号写成你实际使用或构建的版本即可（版本号规则见下方「版本号」一节）；不带 `-ldflags` 直接 `go build` 也能用，只是 `autoclawpi version` 会显示 `dev`。

### 运行

```bash
# 带面板密码启动
autoclawpi serve --port 8787 --web-password yourpassword

# 同时开启 API Key 鉴权
autoclawpi serve --port 8787 --web-password yourpassword --api-key sk-your-key
```

在浏览器打开 **http://localhost:8787**。

---

## 使用方法

### CLI 命令

```bash
# 登录（浏览器 OAuth，带滑块验证）
autoclawpi login

# 账号管理
autoclawpi account list
autoclawpi account show 1
autoclawpi account add --access "Bearer eyJ..." --refresh "Bearer eyJ..."
autoclawpi account remove 1

# 为全部账号签到
autoclawpi checkin

# 启动服务
autoclawpi serve --port 8787 --web-password yourpassword --api-key sk-your-key
```

### API 调用

```bash
# 列出模型
curl http://localhost:8787/v1/models

# 对话补全
curl -X POST http://localhost:8787/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model": "zai_auto", "messages": [{"role": "user", "content": "你好！"}]}'

# 携带 API Key
curl -X POST http://localhost:8787/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer sk-your-key" \
  -d '{"model": "zai_glm-5.4", "messages": [{"role": "user", "content": "你好！"}]}'

# Python SDK
python3 -c "
from openai import OpenAI
client = OpenAI(base_url='http://localhost:8787/v1', api_key='sk-your-key')
r = client.chat.completions.create(model='zai_auto', messages=[{'role':'user','content':'你好'}])
print(r.choices[0].message.content)
"
```

### 面板内国际版 OAuth 登录

在账号页点「国际版登录 / 加号」（`/accounts/login`）可以在面板里完成加号。

> **重要：选 Google 登录之前，账号必须已经在 z.ai 注册过。**
> 面板里的「Google 登录」只是用 Google 账号**快速加入/授权**一个已经存在的 z.ai 账号，不能凭空注册新账号。如果这个 Google 账号还没在 z.ai 注册过，授权会失败；请先用同一个 Google 账号去 z.ai 官网注册，再回来用面板的 Google 登录即可。
>
> 「z.ai 账号登录」同理：账号得先在 z.ai 存在（用邮箱注册或已绑定的 Google 账号），面板这里走的是授权登录，不是注册。

```
选择方式（z.ai / Google，账号须先在 z.ai 注册）
  → 阿里云滑块验证（ali_captcha_verify_param）
  → POST /userapi/overseasv1/{vendor}-oauth-url（带 navigate_uri + 回执）
  → 浏览器打开授权页 → 302 回到 http://localhost:<端口>/auth/callback-{vendor}
  → POST /userapi/overseasv1/{vendor}-oauth-login（code + state + 同一 navigate_uri）
  → 账号入库（access/refresh token、user_id、device_id）并抓取余额
```
- 回调端口按官方白名单依次探测：`18432 / 19654 / 19723 / 53699`
- `device_id` 全链路复用同一个，oauth-url、oauth-login、refresh 保持一致；refresh 时优先取 refresh token JWT 里的 `device_id`
- 失败原因会直接显示在页面上：滑块校验失败、code 过期需重新登录、回调超时、端口全被占用等
- 手动导入 Token（`/accounts/import`）保留作为备用，不走国内短信链路

#### 服务器没有桌面浏览器时

回调只能落在发起登录那台机器的 `localhost` 上。面板部署在远程服务器时有两种做法：

1. **SSH 隧道**（推荐）：在本机执行 `ssh -L 18432:127.0.0.1:18432 root@<服务器>`，然后在面板发起登录，回调会经隧道回到服务器上的临时监听端口。
2. **粘贴回调地址**：不改网络也行。授权后浏览器会停在打不开的 `http://localhost:18432/auth/callback-…?code=…&state=…`，把地址栏整条地址复制，粘贴到登录页的「回调连不上？点这里粘贴回调地址」里提交即可。

### 面板路由

| 路由 | 说明 |
|------|------|
| `/` | 总览：账号、积分、用量与费用统计 |
| `/accounts` | 账号管理与登录入口 |
| `/accounts/{id}` | 账号详情：余额、续期、签到 |
| `/accounts/login` | 国际版 OAuth 登录 |
| `/accounts/import` | 手动导入 Token |
| `/checkin` | 每日签到：顶部状态与自动签到开关，下面是滚动签到日志（带时间、结果、积分） |
| `/logs` | API 请求日志 |
| `/settings` | 设置：密码、模型、数据库与账号数 |
| `/api` | API 密钥：多 Key 建删启停与用量；主密钥和密钥串默认打码可切换显示 |
| `/api/test` | 测试页：选密钥和模型发消息，看回复与耗时 |
| `/health` | 账号健康检查 |
| `/docs` | 接口文档 |
| `/login` | 面板登录 |

---

## 架构

```
autoclawpi
├── cmd/autoclawpi/       # CLI 入口
│   ├── main.go           # 命令分发、服务启动
│   ├── login.go          # OAuth 登录（滑块验证）
│   ├── account.go        # 账号管理命令
│   └── checkin.go        # 签到命令
├── internal/
│   ├── client/           # AutoClaw HTTP 客户端（推理、模型目录、OAuth）
│   ├── config/           # 配置加载（限流、端口等）
│   ├── db/               # SQLite 数据层（账号、日志、配置、API 密钥）
│   ├── server/           # OpenAI 兼容代理 + Token bucket 限流
│   ├── oauth/            # 国际版 OAuth 登录流程（滑块 → 授权 → 本地回调 → 换 Token）
│   ├── checkin/          # 国际版签到（user-info → task-list → 连续签到卡片 → 领取）
│   ├── sign/             # X-Auth 签名生成（基于 MD5）
│   ├── store/            # 凭据存储（AES-GCM 加密）
│   └── web/              # Web 管理面板
│       ├── auto_checkin.go   # 每日自动签到（08:00 CST 后跑一轮）
│       ├── token_renew.go    # 自动续期（到期前 6 小时用 refresh token 换新）
│       ├── models_agg.go     # 各账号可用模型聚合
│       ├── api_page.go       # API 密钥页面
│       ├── api_test_panel.go # 面板内测试页（内部直调 /v1 handler）
│       └── templates/        # HTML 模板（暗色玻璃拟态主题）
└── go.mod
```

### 数据流

```
客户端（OpenAI SDK）→ autoclawpi（端口 8787）
  ├── 限流器（token bucket：默认 1 req/1.5s，burst 3）
  ├── /v1/chat/completions → 按策略选择账号
  │   ├── 账号 #1 → AutoClaw API → 返回响应 → 记录 Token 用量
  │   ├── 401 → 自动刷新 Token → 重试
  │   ├── 403（WAF 拦截）→ 换下一个账号 + 延迟 500ms
  │   └── ……（在所有账号间故障转移）
  └── Web 面板 → SQLite → 账号管理、日志、配置
```

---

## 配置

### 服务端参数

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `--port` | `8787` | 监听端口 |
| `--host` | `127.0.0.1` | 监听地址 |
| `--web-password` | `""` | 面板密码（必填） |
| `--api-key` | `""` | OpenAI 端点 API Key |

### 配置文件（`~/.autoclawpi/config.json`）

```json
{
  "rate_limit_per_sec": 0.667,
  "rate_limit_burst": 3
}
```

| 键 | 默认值 | 说明 |
|----|--------|------|
| `rate_limit_per_sec` | `0.667`（1 次/1.5 秒） | 每秒补充的 Token 数 |
| `rate_limit_burst` | `3` | 并发请求的突发容量 |
| `host` | `127.0.0.1` | 监听地址 |
| `port` | `8787` | 监听端口 |
| `api_key` | `""` | API Key 保护 |

### 限流与号池规模

默认值（1 req/1.5s，burst 3）是按**单账号**设定的保守值，目的是避免单个账号戳太频被 WAF 拦截。

如果账号池有多个账号，限流可以按号池规模放宽，因为请求会在多个账号之间分摊。参考公式：

```
rate_limit_per_sec ≈ 0.667 × 账号数
rate_limit_burst   ≈ 3 × 账号数
```

| 号池规模 | `rate_limit_per_sec` | `rate_limit_burst` | 适用场景 |
|----------|----------------------|--------------------|----------|
| 1 个账号（默认） | `0.667`（1 req/1.5s） | `3` | 保守，适合单号 |
| 2～3 个账号 | `1.3`～`2.0`（约 2～3 req/1.5s） | `6`～`9` | 常规多号 |
| 5 个以上账号 | `≥ 3.3`（≥ 5 req/1.5s） | `≥ 15` | 重并发、大量工具调用 |

说明：

- 以上只是起点，实际还要看上游会不会限流。改完后留意日志里 403/429 的比例，多了就往回调。
- 修改配置文件后需要重启 `autoclawpi` 才会生效。
- 限流是全局的（所有账号共享一个桶），号池变大并不等于可以无限加速；单账号的请求频率仍会被上游按账号统计。

### 账号调度策略

当前所有请求都按 **Round-robin（轮询）** 在账号间依次分配，遇到 401/403/异常会自动切到下一个账号重试。面板「设置」里的轮询策略下拉目前只是留了入口，API 侧还没接入，实际始终是 round-robin。

**给号多时的建议**：如果以后账号池扩大（比如 5 个以上），优先考虑升级为「按账号冷却 + 积分权重轮询」，比纯 round-robin 更稳：

- **按账号冷却**：某个账号刚被 WAF 拦过或返回 429 后，让它冷却一段时间（如 60 秒）再参与轮询，避免反复撞墙。
- **按积分权重**：不同账号积分余额不同，按剩余积分分配请求比例，优先消耗积分多的账号，避免某个号被榨干。
- 这两项属于后续可以实现的增强，当前版本用 round-robin 加故障转移已足够。

### 环境变量

| 变量 | 说明 |
|------|------|
| `AUTOCLAWPI_DIR` | 数据目录（默认 `~/.autoclawpi/`） |

---

## 存储

所有数据存放在 SQLite 数据库 `~/.autoclawpi/autoclawpi.db`：

| 表 | 说明 |
|----|------|
| `accounts` | OAuth Token、用户信息、积分余额 |
| `checkin_log` | 每日签到历史 |
| `logs` | API 请求日志（Token 数、费用、时间） |
| `config` | 键值配置 |
| `api_keys` | API 密钥及其用量 |

---

## 模型

模型列表不再写死：`/v1/models` 每次请求都从启用账号的上游 `autoclaw-model-config` 实时拉取（Token 过期会先刷新再重试），全部账号都拿不到时才退回兜底列表。面板「总览」里的模型列表同源。

最新的线上实测结果（2026-12-18）：`zai_auto`、`zai_auto-fast`、`zai_glm-5.4`、`zaicoding_glm-5.3`、`zai_glm-5.3-flash`、`zai_glm-5.3-flashx-legal`。

---

## 界面示意

```
┌─────────────────────────────────────────────┐
│  总览                                        │
│  ┌──────┐ ┌──────┐ ┌──────┐                 │
│  │ 账号  │ │ 启用  │ │ 积分  │                 │
│  │  4   │ │  4   │ │ 105K │                 │
│  └──────┘ └──────┘ └──────┘                 │
│  ┌──────┐ ┌──────┐ ┌──────┐                 │
│  │ 请求  │ │Token │ │ 费用  │                 │
│  │  25  │ │ 1.5K │ │ 0.00 │                 │
│  └──────┘ └──────┘ └──────┘                 │
│  ─── 账号 ───────────────────────────────    │
│  ✓ 账号 #5              27,181 积分          │
│  ✓ 账号 #6              36,200 积分          │
│  ✓ 账号 #7              36,200 积分          │
│  ✓ 账号 #9              11,940 积分          │
└─────────────────────────────────────────────┘
```

---

## 名词解释

给第一次接触的人看的几个概念：

- **AutoClaw / z.ai**：上游服务方。本项目的账号来自 z.ai 的 AutoClaw 国际版。
- **autoclawpi**：本项目，跑在你自己机器上的代理程序，把 AutoClaw 包装成 OpenAI 兼容接口，并带管理面板。
- **OpenAI 兼容 API**：接口格式和 OpenAI 一致（`/v1/chat/completions`、`/v1/models`），所以任何原本调 OpenAI 的 SDK、客户端、编程助手都能直接把地址换成这里。
- **API Key**：调用本代理 `/v1/*` 接口时的密钥（`sk-...`）。在面板「API 密钥」页创建，用来保护你的接口不被别人乱用。
- **主密钥**：启动时用 `--api-key` 传入的总钥匙，权限等同所有 API 密钥，常用来直接调接口。面板「API 密钥」页顶部会显示它，默认打码（只露前 8 位），点眼睛图标才看完整值。
- **access token / refresh token**：账号的两种令牌。access token 是访问上游用的短期凭证（约 1 天过期），过期后用 refresh token 换新的；本项目会自动续期。
- **OAuth 登录 / 授权**：就是你点「加号」后跳去 z.ai 或 Google 完成登录授权、把账号接入本面板的过程。注意它只是**授权已有账号**，不是注册新账号（见「面板内国际版 OAuth 登录」）。
- **签到 / Check-in**：每天在上游领取积分奖励，对应面板「签到」页，可开自动签到。当前有效的是「连续签到卡片」这套（每日 +200 左右）；旧的每日签到任务接口上游已于 2026-12-18 下线。
- **轮询（Round-robin）**：多个账号时请求按顺序依次分给每个账号，避免总打同一个号。
- **限流（Token bucket）**：限制请求发送速度，防止请求太频繁被上游 WAF（防火墙）拦截。`rate_limit_per_sec` 是每秒补充的令牌数，`rate_limit_burst` 是允许短时突发的数量。
- **WAF**：上游的 Web 应用防火墙，会拦异常高频或不像官方客户端的请求。本项目会剥离 WAF 返回的干扰前缀、遇拦截时换账号重试。
- **积分（Points）**：AutoClaw 账号里的余额，调用模型按模型的「积分倍率」消耗。
- **api base / base_url**：客户端里你要填的代理地址，例如 `http://localhost:8787/v1`。
- **面板（Web Panel）**：浏览器里的管理界面，管账号、密钥、签到、日志等。

---

## 安全

- **面板访问**：密码保护（`--web-password`）
- **API 访问**：可选 API Key（`--api-key`）
- **Token 存储**：仅存本地 SQLite（凭据用 AES-GCM 加密后落盘）
- **会话**：基于 Cookie，有效期 30 天
- **JWT 解析**：自动从 Token 中提取用户信息

---

## 为什么选 autoclawpi

- **自托管**：数据完全掌握在自己手里
- **OpenAI 兼容**：现有的 OpenAI 工具链直接能用
- **多账号**：轮询分配，自动故障转移，自带 WAF 绕过
- **有限流**：Token bucket 防止触发 WAF 封锁
- **Token 管理**：后台自动续期让 access token 始终保持新鲜，401 时兜底刷新
- **可观测**：实时日志、费用统计、健康检查
- **响应式**：可折叠侧栏，自适应排版

---

## 版本号

版本号采用 `v主.次.修订` 的格式，例如 `v1.0.0`：

- 主版本：有大改动或用法不兼容时加一
- 次版本：加了新功能时加一
- 修订号：修 bug、改文档时加一

每个发布版本在 GitHub 上都有一个对应的 tag 和 Release，可在仓库的 Releases 页面查看，里面有这个版本改了什么。

查看当前程序版本：

```bash
autoclawpi version
```

版本号在编译时写入，发布版构建命令：

```bash
go build -ldflags "-X main.version=v1.0.0" -o autoclawpi ./cmd/autoclawpi
```

不带 `-ldflags` 编译出来显示 `dev`，说明不是某个正式发布版。

---

## 许可证

masantoid License，详见 [LICENSE](LICENSE) 文件。原版由 masanto 构建，本仓库是在其基础上的修改版。

---

*原版由 masanto 构建 · 修改版维护者 Indigo1024*
