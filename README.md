# Mux Agent

Mux Agent 是一个本机优先的 Codex Web 控制面。它读取当前 tmux server 中的 sessions，在选定目录启动 `codex` 或 `codex resume`，通过 `capture-pane` 展示终端，并把 prompt 和受支持的按键发送到目标 pane。

生产构建是一个 Go 二进制：Vite 构建出的 React SPA 通过 `go:embed` 内嵌其中，页面和 `/api` 由同一个地址提供。生产运行时不需要 Node.js，也没有独立的前端服务。

```text
Browser
  └─ http://127.0.0.1:8787
       └─ mux-agent（Go）
            ├─ 内嵌 React SPA
            ├─ 同源 /api
            └─ tmux CLI
                 └─ Codex CLI
```

Mux Agent 不维护 Project、Session 或对话数据库：运行状态和终端 scrollback 来自 tmux，历史对话由 `codex resume` 管理。

## 环境要求

- macOS 或 Linux
- Go `>=1.24`
- Node.js `>=22.13.0` 和 npm，仅用于前端开发与构建
- tmux
- 已安装并完成登录的 Codex CLI

```bash
go version
node --version
tmux -V
codex --version
```

已经构建好的 `bin/mux-agent` 不依赖 Node.js 或 Go 工具链；它仍需与目标 tmux server 和 Codex CLI 运行在同一台机器、同一用户环境中。

## 开发

安装依赖，并按需复制配置示例：

```bash
npm install
cp .env.example .env
npm run dev
```

`npm run dev` 同时启动 Go API 和 Vite 开发服务器。默认页面地址为 `http://127.0.0.1:3000`，Vite 将 `/api` 代理到 `http://127.0.0.1:8787`。

## 构建与启动

```bash
npm run build
./bin/mux-agent
```

构建产物为 `bin/mux-agent`。直接执行它时不需要 Node.js，默认在 `http://127.0.0.1:8787` 同源提供 SPA 和 API。必须先执行一次 `npm run build`；`npm start` 仍保留为开发机上的 npm 便捷入口。

常用命令：

```bash
npm run dev       # Go + Vite 开发模式
npm run build     # 构建 SPA，再构建内嵌 SPA 的 Go 二进制
./bin/mux-agent   # 低内存生产运行，不需要 Node.js
npm start         # 通过 npm 运行二进制的便捷入口
npm test          # 前端类型/构建检查 + Go race tests
```

## 配置

Go 服务启动时读取当前工作目录中的 `.env`；已经存在的进程环境变量优先。完整示例见 [`.env.example`](.env.example)。

| 变量 | 默认值 | 作用 |
| --- | --- | --- |
| `MUX_AGENT_ALLOWED_ROOTS` | 进程工作目录的父目录 | 可浏览、启动 Codex 和预览 Markdown 的根目录，多个值用逗号分隔 |
| `MUX_AGENT_ALLOWED_ORIGINS` | 任意 loopback HTTP origin | 可选的本机浏览器 origin 白名单；生产同源模式通常无需设置 |
| `MUX_AGENT_HOST` | `127.0.0.1` | Go 服务监听地址 |
| `MUX_AGENT_PORT` | `8787` | Go 服务端口；生产时同时承载页面和 API |
| `MUX_AGENT_ALLOWED_HOSTS` | 具体的 `MUX_AGENT_HOST` | 允许的 HTTP Host，多个值用逗号分隔；监听 `0.0.0.0` 或 `::` 时必须显式设置 |
| `MUX_AGENT_WEB_PORT` | `3000` | 仅 Vite 开发服务器使用 |
| `MUX_AGENT_API_URL` | Go 服务地址 | 仅用于覆盖 Vite 开发代理目标 |
| `VITE_MUX_API_URL` | 空（同源） | 可选的浏览器 API 地址覆盖；生产通常保持为空 |
| `MUX_AGENT_TMUX_HISTORY_LIMIT` | `10000` | 新建受管 pane 的 tmux `history-limit` |
| `MUX_AGENT_SESSION_CACHE_MS` | `750` | tmux session/pane 元数据缓存时间 |
| `MUX_AGENT_MAX_COMMANDS` | `8` | 同时运行的 tmux 子进程上限 |
| `MUX_AGENT_MAX_TARGET_QUEUE` | `64` | 每个 target 的 prompt、按键和删除操作在途上限 |
| `MUX_AGENT_BODY_LIMIT_BYTES` | `131072` | JSON 请求体上限 |
| `MUX_AGENT_PROMPT_LIMIT_BYTES` | `65536` | prompt UTF-8 字节上限 |

`MUX_AGENT_TMUX_HISTORY_LIMIT` 只影响之后由 Mux Agent 新建的 pane，不能改变已有 pane 的历史上限。不要在缺少额外鉴权和可信网络隔离时把服务暴露到非本机网络。

## 可用能力

- 浏览允许根目录下的子目录。
- 枚举当前 tmux sessions。
- 在选定目录启动新的 Codex，可选择 GPT-5.6 模型、推理强度、YOLO 和 Fast；默认使用 `gpt-5.6-sol` + `ultra`，YOLO/Fast 默认关闭。Resume 模式打开 `codex resume` 原生选择器。
- 在固定大小的终端窗口中查看实时画面和 tmux scrollback。
- 拖动终端底部调整窗口高度，并将新的行列数同步给 tmux。
- 点击终端中的 `.md` / `.markdown` 路径进行安全预览。
- 发送多行 Unicode prompt。
- 发送 Enter、Esc、Tab、方向键、Page Up、Page Down、Ctrl-C 和 Ctrl-D 等白名单按键。
- 明确确认后终止 tmux session。

## 资源与安全边界

- API 默认只监听 loopback，并校验请求 Host 和 Origin。将 `MUX_AGENT_HOST` 设置为具体 IP/主机名时会自动允许该 Host 和同源 Origin；通配监听需配置 `MUX_AGENT_ALLOWED_HOSTS`。
- 目录和 Markdown 路径经过真实路径、允许根目录和符号链接边界校验。
- tmux target 必须来自当前 session 列表；需要操作 pane 的接口要求目标恰好有一个 pane。
- 外部命令使用固定程序和参数数组，不经过 shell；prompt 通过 stdin 写入随机命名的 tmux buffer。
- tmux 子进程有并发上限、超时和输出上限；请求取消会取消对应命令。
- 同一 target 的 prompt、按键和删除请求串行执行，并使用有界队列。
- session/pane 元数据短时缓存，创建或删除 session 后立即失效。
- Markdown 预览仅允许不超过 2 MiB 的普通 `.md` / `.markdown` 文件，前端忽略原始 HTML。

## 当前限制

- 该服务必须运行在拥有目标 tmux server 的本机用户环境中。
- 需要读写终端的操作只支持恰好包含一个 pane 的 session。
- 终端采用 HTTP 快照轮询，不是 PTY 字节流；页面可见时约每 500ms 更新一次。
- 首次选择 pane 时会以 gzip 获取一次完整 scrollback 并缓存在浏览器内存中；翻页在本地完成，实时 snapshot 仍只返回一屏。
- 浏览器最多缓存最近 8 个 pane；历史容量仍受 pane 创建时的 tmux `history-limit` 约束，刷新页面后会重新获取。
- tmux session 删除后，其 scrollback 会一并消失；Codex 对话恢复由 `codex resume` 负责。

技术细节见 [dev_docs/technical-design.md](dev_docs/technical-design.md)。
