# 基于 tmux 的 Codex Web 控制面技术方案

## 1. 文档状态

- 状态：当前实现说明
- 阶段：MVP 已完成
- 更新日期：2026-08-05

本文描述仓库中的实际实现。Mux Agent 是单机、单用户工具，不建立自己的 Project、Session 或对话数据库。

## 2. 设计边界

Mux Agent 只编排 tmux 和 Codex 已有能力：

1. 运行实例来自 `tmux list-sessions`，pane 元数据来自 `tmux list-panes`。
2. 工作目录由用户临时选择，不保存为 Project。
3. 新建实例运行 `codex`，恢复实例运行 `codex resume`。
4. 当前终端与 scrollback 来自 `tmux capture-pane`。
5. Codex 对话历史和恢复选择器由 Codex CLI 管理。
6. 页面关闭或 Go 服务重启不会结束 tmux 中的任务。

应用不包含数据库、跨机器调度、多用户权限、任意 shell 接口或持久化终端录像。

## 3. 总体架构

生产环境只有一个服务地址和一个进程：

```text
Browser
  └─ HTTP，同源页面与 /api
       ▼
mux-agent Go binary
  ├─ net/http 路由
  ├─ go:embed React SPA
  ├─ 目录与 Markdown 安全读取
  ├─ session 元数据缓存
  ├─ tmux 命令并发限制
  └─ 每 target 输入队列
       │
       │ tmux CLI
       ▼
tmux server
  ├─ codex-xxxxxxxx → codex
  └─ codex-yyyyyyyy → codex resume
```

技术栈：

- 后端：Go `>=1.24`，标准库 `net/http`。
- 前端：React、TypeScript、Vite。
- 通信：同源 JSON HTTP API，终端使用快照轮询。
- 进程集成：Go 通过固定程序名和参数数组调用 tmux CLI。
- 静态资源：Vite 输出到 `backend/internal/webui/dist`，由 `go:embed` 编入二进制。

Node.js 只参与前端开发和构建。已经生成的 Go 二进制同时提供 SPA 与 API，运行时没有 Node 服务。

### 3.1 开发模式

```bash
npm run dev
```

开发脚本同时启动：

- `go run ./cmd/mux-agent`，默认监听 `127.0.0.1:8787`。
- Vite，默认监听 `127.0.0.1:3000`。

浏览器只访问 Vite 地址，Vite 将 `/api` 代理到 Go 服务。这样前端代码仍使用相对 `/api` 路径，并与生产同源调用方式一致。

### 3.2 生产构建

```bash
npm run build
```

构建按以下顺序进行：

1. TypeScript 检查并运行 Vite build。
2. Vite 清空并生成 `backend/internal/webui/dist`。
3. Go 编译时通过 `//go:embed all:dist` 内嵌这些文件。
4. 输出平台相关的 `bin/mux-agent`。

```bash
./bin/mux-agent
```

直接运行该二进制不需要 Node.js；`npm start` 只是开发机上的便捷包装。Go 服务对非 `/api/` 的 GET/HEAD 请求提供静态资源，对无文件扩展名且接受 HTML 的路径返回 `index.html`，支持 SPA 回退。哈希资源使用长期 immutable 缓存，`index.html` 不缓存。

## 4. 代码组件

```text
app/                            React 页面与样式
backend/cmd/mux-agent/          Go 入口、HTTP server 与优雅退出
backend/internal/config/        .env 与运行配置
backend/internal/command/       可取消、有超时和输出上限的子进程执行器
backend/internal/httpapp/       同源静态页面和 JSON API 路由
backend/internal/mux/           目录校验、tmux 编排、缓存与队列
backend/internal/webui/         嵌入并提供 Vite 构建产物
scripts/dev.mjs                 Go + Vite 开发进程编排
```

Go HTTP server 设置读取头、读取请求、写响应和空闲超时，并在 SIGINT/SIGTERM 后进行限时优雅退出。

## 5. 状态模型

tmux 是运行状态的唯一事实来源。Go 进程只保存两类有界、可丢弃的内存状态：

- 短时 session/pane 元数据缓存。
- prompt、按键与删除操作使用的每 target 串行队列。

服务重启后不需要恢复数据；下一次列表请求会重新查询 tmux。

### 5.1 Session 枚举

服务依次执行：

```bash
tmux list-sessions -F \
  '#{session_name}\t#{session_created}\t#{session_attached}\t#{session_windows}'

tmux list-panes -a -F \
  '#{session_name}\t#{window_id}\t#{pane_id}\t#{pane_current_path}\t#{pane_current_command}\t#{pane_start_command}\t#{pane_dead}'
```

两组结果按 session 名称合并。列表包含当前 tmux server 中的所有 sessions；名称以 `codex-` 开头的项标记为 `managed`。tmux server 尚未启动时返回空列表。

结果默认缓存 750ms，以避免 sessions 轮询和 snapshot target 校验重复启动 `list-sessions`/`list-panes` 子进程。创建或删除 session 后缓存立即失效。

需要读取或写入 pane 的操作要求目标 session 恰好包含一个 pane；否则返回冲突错误，避免对不明确的 pane 操作。

### 5.2 创建 Session

创建请求只接受 `new` 和 `resume` 两种模式。`new` 模式可传入 `model`、`reasoningEffort`、`yolo` 和 `fast`；省略时默认使用 `gpt-5.6-sol`、`ultra`、关闭 YOLO 和关闭 Fast。后端按模型白名单校验推理强度，随后解析目录真实路径并确认它位于允许根目录内，再生成 `codex-<8 位十六进制随机值>` 名称。

为了让 `history-limit` 在 Codex pane 创建前生效，创建流程为：

```bash
tmux new-session -d -P -F '#{pane_id}' -s <name> -c <directory>
tmux set-option -w -t <name> history-limit 10000
tmux split-window -d -t <bootstrap-pane> -c <directory> \
  'codex [--yolo] --model <model> -c model_reasoning_effort=<effort> [-c service_tier=fast]'
tmux kill-pane -t <bootstrap-pane>
```

恢复模式忽略新会话选项，固定启动命令为 `codex resume`。历史上限来自 `MUX_AGENT_TMUX_HISTORY_LIMIT`，默认 10,000 行。任一步失败时，服务会清理已经创建的临时 session。

### 5.3 终端快照与 Scrollback

每次快照先读取 pane 尺寸和历史长度：

```bash
tmux display-message -p -t <pane-id> \
  '#{history_size}\t#{pane_height}\t#{pane_width}'
```

`offset` 表示从实时底部向上移动的行数。兼容 snapshot 接口仍将其限制在 `0..history_size`：

- `offset=0`：捕获当前可见 pane。
- `offset>0`：通过 `capture-pane -S/-E` 捕获该历史位置的一屏。

`snapshot` 响应始终只包含一个 pane 高度的纯文本画面。首次选择 target 时，前端另行调用 `history` 接口，通过一次 `capture-pane -S/-E` 获取完整 scrollback 和当前屏幕；该 JSON 响应支持 gzip，tmux 输出上限为 8 MiB。

浏览器把最近 8 个 pane 的完整历史按行保存在页面内存中，翻页和滚动只在本地切片，不再请求历史位置。实时 snapshot 在页面可见时约每 500ms 请求一次，页面隐藏时约每 1,500ms 请求一次，即使用户正在回看历史也会继续更新缓存。若 `history_size` 增加 `N` 行，只把旧实时屏顶部的 `N` 行转入历史，再整体替换实时屏；漏帧超过一屏、历史缩短或 pane resize 时重新获取完整历史。切换 target 或卸载页面时会取消未完成请求。

### 5.4 Prompt 与按键

prompt 不进入命令行。服务通过 stdin 写入随机命名的 tmux buffer，再粘贴到 pane：

```bash
tmux load-buffer -b <random-buffer> -
tmux paste-buffer -b <random-buffer> -t <pane-id> -d
tmux send-keys -t <pane-id> Enter
```

因此 prompt 可以包含 Unicode、换行、引号和 shell 元字符。prompt、白名单按键和删除请求在同一个 target 上串行执行，避免输入穿插。每个 target 的在途操作数有固定上限，满载时返回 HTTP 429。

按键只接受服务端映射表中的 Enter、Esc、Tab、方向键、Page Up/Down、Ctrl-C/D、退格、删除、空格和数字等，不接受任意 tmux 参数。

### 5.5 Markdown 预览

相对路径以目标 pane 的当前目录为基准，也支持允许根目录内的绝对路径和 `~/` 路径。服务只读取：

- 解析后仍位于允许根目录内的路径。
- `.md` 或 `.markdown` 扩展名。
- 不超过 2 MiB 的普通文件。
- 最终打开时不是符号链接的文件。

前端使用 Markdown renderer 展示内容，并忽略原始 HTML。

## 6. HTTP API

生产环境中以下 API 与页面同源：

| 方法 | 路径 | 作用 |
| --- | --- | --- |
| `GET` | `/api/health` | 健康检查 |
| `GET` | `/api/directories?path=<absolute-path>` | 浏览允许根目录内的子目录 |
| `GET` | `/api/tmux/sessions` | 获取 tmux session/pane 列表 |
| `POST` | `/api/tmux/sessions` | 以 `new` 或 `resume` 模式创建受管 session |
| `GET` | `/api/tmux/sessions/:target/snapshot?offset=<lines>` | 获取实时或历史位置的一屏 |
| `GET` | `/api/tmux/sessions/:target/history` | gzip 获取完整 scrollback 和当前屏幕 |
| `GET` | `/api/tmux/sessions/:target/markdown?path=<path>` | 读取安全范围内的 Markdown |
| `POST` | `/api/tmux/sessions/:target/prompt` | 粘贴 prompt，可选择是否提交 |
| `POST` | `/api/tmux/sessions/:target/keys` | 发送一个或多个白名单按键 |
| `POST` | `/api/tmux/sessions/:target/resize` | 调整为 40–300 列、10–120 行 |
| `DELETE` | `/api/tmux/sessions/:target` | 终止整个 tmux session |

JSON 错误统一返回稳定的 `error.code` 和面向用户的 `error.message`。JSON 请求必须使用 `Content-Type: application/json`，并受请求体大小限制。HTTP Host 默认仅允许 loopback；具体的 `MUX_AGENT_HOST` 会自动加入白名单，通配监听则通过 `MUX_AGENT_ALLOWED_HOSTS` 指定可访问主机。同源 Origin 自动允许，跨源访问必须显式配置 `MUX_AGENT_ALLOWED_ORIGINS`。

创建示例：

```json
{
  "directory": "/Users/example/repo",
  "mode": "new",
  "model": "gpt-5.6-sol",
  "reasoningEffort": "ultra",
  "yolo": false,
  "fast": false
}
```

快照示例：

```json
{
  "target": "codex-a1b2c3d4",
  "content": "...",
  "scrollOffset": 120,
  "historySize": 5000,
  "paneHeight": 32,
  "paneWidth": 110,
  "atBottom": false,
  "capturedAt": "2026-08-05T10:00:00Z"
}
```

## 7. 内存与并发控制

Go 迁移后的资源边界直接体现在服务实现中：

1. 新建 pane 的 scrollback 默认限制为 10,000 行；浏览器按需缓存最近 8 个 pane 的历史，刷新页面后释放。
2. snapshot 每次只传一屏且输出上限为 2 MiB；首次 history 响应使用 gzip，tmux capture 输出上限为 8 MiB。
3. React 使用当前实时快照和浏览器内存历史生成本地视口；实时轮询在上一次请求结束后才安排下一次请求。
4. session/pane 元数据默认缓存 750ms，减少高频重复子进程。
5. 全局 tmux 子进程并发默认限制为 8。
6. 同一 target 的 prompt、按键和删除操作串行执行，在途上限默认 64。
7. 子进程默认 10 秒超时，stdout/stderr 有界；HTTP 请求取消会传递到子进程 context。
8. 队列项在操作完成或等待请求取消后移除，session 缓存也只有一个最新副本。

这些限制控制 Mux Agent 自身与 tmux 调用造成的增长；Codex CLI 和 tmux server 的进程内存仍需独立观测。

## 8. 配置

Go 进程启动时读取当前工作目录中的 `.env`，但不会覆盖已经存在的环境变量。整数型资源配置必须为正整数。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `MUX_AGENT_ALLOWED_ROOTS` | 当前工作目录的父目录 | 逗号或换行分隔的允许根目录 |
| `MUX_AGENT_ALLOWED_ORIGINS` | 任意 loopback HTTP origin | 可选的本机 origin 白名单 |
| `MUX_AGENT_HOST` | `127.0.0.1` | HTTP 监听地址 |
| `MUX_AGENT_PORT` | `8787` | 页面与 API 共用端口 |
| `MUX_AGENT_TMUX_HISTORY_LIMIT` | `10000` | 新受管 pane 的 scrollback 上限 |
| `MUX_AGENT_SESSION_CACHE_MS` | `750` | session/pane 元数据 TTL |
| `MUX_AGENT_MAX_COMMANDS` | `8` | 全局 tmux 子进程并发数 |
| `MUX_AGENT_MAX_TARGET_QUEUE` | `64` | 每 target 输入/删除操作在途数 |
| `MUX_AGENT_BODY_LIMIT_BYTES` | `131072` | JSON 请求体上限 |
| `MUX_AGENT_PROMPT_LIMIT_BYTES` | `65536` | prompt UTF-8 字节上限 |

以下变量只服务于前端开发或特殊构建，不改变生产默认的同源模型：

- `MUX_AGENT_WEB_PORT`：Vite 开发端口，默认 3000。
- `MUX_AGENT_API_URL`：Vite 开发代理目标覆盖。
- `VITE_MUX_API_URL`：编入前端的 API base 覆盖；正常生产构建保持为空。

## 9. 安全边界

该服务可以控制本机终端进程，因此默认安全边界是本机 loopback：

1. 默认监听 `127.0.0.1`。
2. HTTP handler 拒绝非 loopback Host；Origin 缺省只允许本机 HTTP origin。
3. 显式 Origin 配置也只接受 loopback HTTP(S) origin。
4. 目录在使用前经过绝对路径、symlink 解析、允许根目录和读/执行权限校验。
5. tmux target 必须能从服务端 session 列表中解析得到。
6. session 名称由服务端随机生成，用户输入不参与名称或固定启动命令。
7. tmux 调用不通过 shell 拼接用户输入；prompt 只经 stdin 和 buffer 传输。
8. 请求体、prompt、命令输出和命令执行时间均有上限。
9. 删除 session 是显式 DELETE 操作，Web UI 在调用前要求用户确认。
10. API 不提供任意程序或任意 shell 命令执行能力。

即使修改监听地址，当前 Host/Origin 校验仍以本机使用为目标。远程、多用户和公网部署不属于当前设计范围。

## 10. 异常与生命周期

- tmux 未安装时返回服务不可用错误。
- tmux server 没有运行或没有 session 时，列表返回空数组。
- tmux 命令超时返回网关超时类错误，命令失败不向客户端泄露完整内部 stderr。
- session 在缓存后被外部删除时，具体 tmux 操作会失败；随后列表轮询重新发现实际状态。
- 创建中途失败会尽力删除半成品 session。
- Go 服务收到 SIGINT/SIGTERM 后最多等待 5 秒完成 HTTP shutdown。
- tmux session 的生命周期独立于浏览器和 Go 服务；显式删除 session 才会同时终止其中的 Codex 和 scrollback。

## 11. 当前限制

- 只支持拥有目标 tmux server 的本机用户环境。
- pane 读写、resize 和 Markdown 预览要求 session 恰好有一个 pane。
- 终端是纯文本快照，不包含完整终端颜色、属性或 PTY 增量流。
- `history-limit` 只对新建 pane 生效，不能扩容既有 pane。
- 删除 tmux session 后不保留终端录像；Codex 对话历史通过 `codex resume` 恢复。
- 没有应用级鉴权、多用户隔离、跨主机控制或持久化队列。

## 12. 验证

```bash
npm test
```

该命令先执行前端类型检查与生产构建，再运行：

```bash
go -C backend test -race ./...
```

因此测试同时验证前端可构建、嵌入目录可生成、Go 单元测试通过，以及 Go 测试覆盖路径没有数据竞争。
