# GemRelay

把 Gemini 网页端转成 OpenAI 兼容 API 的 Go 服务，自带账号池、代理池和管理面板。
本仓基于 [zexadev/gemini-web2api-go](https://github.com/zexadev/gemini-web2api-go) 修改，包含目录重构、严格模型校验、账号额度查询及移动端管理界面。

<img src="docs/banner.svg" alt="GemRelay：Gemini 网页端到 OpenAI 兼容 API" width="100%">

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/go-1.27.2%2B-00ADD8.svg)](go.mod)

中文 | [English](docs/en/README.md)

项目通过 Gemini 网页协议访问模型，支持匿名请求和 Google 账号 Cookie 鉴权。匿名可用两个文本模型；其他模型和媒体能力取决于账号权限与网页端额度。

## 功能

**接口**
- OpenAI 兼容：`/v1/chat/completions`、`/v1/models`、`/v1/responses`
- Gemini 原生：`/v1beta/models` 支持生成、流式生成和 token 估算；MCP `/mcp` 提供搜索、图片、音乐和视频工具
- `/v1/videos`：OpenAI（Sora）形状的异步视频生成：`POST` 建任务，`GET /v1/videos/{id}` 轮询，`GET /v1/videos/{id}/content` 下载 MP4。已完成且保留会话的视频可用 `POST /v1/videos/{id}/extend` 续写（需登录态 Pro 账号）。
- 普通对话按上游响应帧转发增量内容；可在设置中为普通单轮文本试用 WebChannel。生成图默认使用现有下载，可按需开启原图下载
- Bearer token / `x-api-key` 鉴权，key 可在面板轮换
- `usage` 用 tiktoken 估算，`reasoning_tokens` 与 `completion_tokens` 分开统计

**模型**
- `gemini-3.6-flash` 匿名时走网页 Auto，按问题在 Hydrogen 与 Flash-Lite 之间选择；`gemini-3.5-flash-lite` 可直接匿名使用
- `gemini-4-hydrogen` 支持免费登录账号；`gemini-4-neon`、`gemini-4-carbon` 需要有相应权限的付费账号。`gemini-3.1-pro`、`gemini-4-argon` 保留为旧名称
- 上游提供思考链时返回 `reasoning_content`。当前 Neon 和 Carbon 的高档请求可能以普通档返回
- 记录上游回报的实际模型，便于检查模型降级

**账号与出口**
- 直连使用可配置的浏览器 TLS 指纹，默认 Chrome 146；代理连接使用 Go 标准库客户端
- 每个出口 IP 独立限流：并发 / RPM / RPH 三档
- 代理池：运行时增删改、失败熔断、轮转调度，每个代理是独立限流槽
- Cookie 池：多个 Google 账号按最久未用优先轮转，自动续期 + 保活；开启 `strict_proxy_binding` 后，绑定出口限流或熔断时优先换账号，每个账号继续走自己的出口

**运维**
- 单二进制，交叉编译 6 平台；容器镜像基于 distroless
- SQLite 持久化：30 天请求明细 + 永久聚合统计（可选 MySQL / PostgreSQL，设 `SQL_DSN` 即可）
- 中文管理面板：概览 / 请求记录 / 代理池 / Cookie 池 / 设置 / 关于。更新超时对后续请求生效；「关于」提供手动检查发布版本
- 请求记录仅保存长度、耗时、模型、状态等元数据

## 快速开始

### Docker

在 Linux 部署机器使用已发布的镜像启动服务，将 `your-admin-token` 换成自己的管理员令牌：

```bash
docker run -d --name gemrelay \
  -p 0.0.0.0:8083:8083 \
  -v "gemrelay-data:/data" \
  ghcr.io/yoyo-514/gemrelay:latest \
  --db "/data/gemrelay.db" --port 8083 --admin-token your-admin-token
```

镜像支持 Linux amd64 / arm64，数据保存在 `gemrelay-data` 卷中。`latest` 跟随主分支构建。

### 二进制

从[最新 Release](https://github.com/Yoyo-514/GemRelay/releases/latest) 下载对应系统和架构的程序，重命名为 `gemrelay`（Windows 使用 `gemrelay.exe`）。Linux / macOS 在程序所在目录执行：

```bash
chmod +x "./gemrelay"
"./gemrelay" --port 8083 --admin-token your-admin-token
```

二进制默认将数据保存在工作目录的 `./data/gemrelay.db`。Windows、macOS 和 Compose 的步骤见[部署与配置](docs/deployment.md)。

### 连接客户端

服务默认监听 `0.0.0.0:8083`。将下文的 `SERVER_IP` 换成服务器的公网或局域网 IP，并在主机防火墙和云服务器安全组中放行 TCP 8083 端口。

打开 `http://SERVER_IP:8083/admin`，用管理员令牌登录，在「设置」页查看首次启动生成的 API Key。

调用示例：

```bash
curl "http://SERVER_IP:8083/v1/chat/completions" \
  -H "Authorization: Bearer sk-gemrelay-..." \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-3.6-flash",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

客户端 Base URL 填 `http://SERVER_IP:8083/v1`，API Key 使用面板中的值，模型可先选 `gemini-3.6-flash`。

数据库、启动配置和源码构建见[部署与配置](docs/deployment.md)。

## 文档

| 需要做什么 | 文档 |
|---|---|
| 部署服务、选择数据库、设置参数 | [部署与配置](docs/deployment.md) |
| 接入客户端、选择模型、使用 MCP、查看协议支持 | [API、模型与客户端](docs/api.md) |
| 导入 Cookie、查询额度、管理代理和限流 | [管理面板、账号与代理](docs/operations.md) |
| 查询错误原因、能力限制与常见问题 | [限制与故障排查](docs/troubleshooting.md) |
| 理解目录、构建与测试 | [开发与项目结构](docs/development.md) · [架构约束](docs/architecture.md) |

## 使用前注意

- 本项目使用逆向的网页协议，与 Google 官方 API 是两套接口；上游改动可能影响可用性。
- Function calling 采用提示词约定；部分 OpenAI 参数没有对应能力，详见[协议覆盖](docs/api.md#protocol)。
- 严格模型校验默认关闭。开启后逐帧检查实际模型，降级时冷却该账号的模型组；输出前在最多 3 个账号内重试，输出后以错误结束。模型冷却默认 300 分钟，可在设置页调整。
- 账号权限、上下文长度与出口限流受网页端限制；敏感操作请核验实际执行结果。
- 部署时请设置管理员令牌并限制访问范围。

## 致谢

- [zexadev/gemini-web2api-go](https://github.com/zexadev/gemini-web2api-go) — 本仓基于该 Go 项目修改，感谢原作者的实现与协议研究
- [bogdanfinn/tls-client](https://github.com/bogdanfinn/tls-client) — Chrome 真指纹 TLS 库
- [pkoukk/tiktoken-go](https://github.com/pkoukk/tiktoken-go) — BPE tokenizer
- [modernc.org/sqlite](https://gitlab.com/cznic/sqlite) — 纯 Go SQLite（CGO-free，alpine 直接编）

## License

[MIT License](LICENSE)

## 友情链接

- [Sophomoresty/gemini-web2api](https://github.com/Sophomoresty/gemini-web2api) —— 同类的 Python 实现，早期摸 Gemini 网页协议时借鉴过它的思路
