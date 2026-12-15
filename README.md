# agw — Agent Gateway Wire

轻量级 Go CLI 工具，面向 **New API / One API / LiteLLM** 等自建或自定义 LLM 网关，帮助你在远程 Linux 服务器或本机快速拉取网关模型列表，并按各 Coding Agent 的协议与配置格式精准写入配置文件。

无需启动本地常驻代理或 GUI，单文件二进制，开箱即用。

---

## 支持的 Agent

| Agent | 别名 | 配置文件 | 协议与 BaseURL 规则 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| **Claude Code** | `cc`, `claude-code` | `~/.claude/settings.json`（或 `$CLAUDE_CONFIG_DIR`） | Anthropic Messages，**根 URL 不带 `/v1`** | 写入 `model`、`env.ANTHROPIC_BASE_URL`、`env.ANTHROPIC_AUTH_TOKEN` 及 tier 映射；自动清理 `env.ANTHROPIC_MODEL` 以免覆盖 `/model` |
| **Codex** | `codex-cli` | `~/.codex/config.toml`（或 `$CODEX_HOME`） | OpenAI Responses（`wire_api = "responses"`），**带 `/v1`** | 写入 `[model_providers.<id>]`、顶层 `model_provider` 与 `model`；支持明文 token 或 `env_key` 环境变量模式 |
| **OpenCode** | `oc` | `~/.config/opencode/opencode.json`（若已有 `.jsonc` 则优先复用） | 支持自动按模型分协议或全局指定（`@ai-sdk/openai-compatible` / `@ai-sdk/openai` / `@ai-sdk/anthropic`），**带 `/v1`** | 写入 `provider.<id>`（含精确模型元数据）与顶层 `model`；支持多网关 Provider 并存 |
| **Pi** | `pi-agent` | `~/.pi/agent/models.json` + `settings.json`（或 `$PI_CODING_AGENT_DIR`） | 支持自动按模型分协议：Anthropic 单模型用**根 URL 不带 `/v1`**，OpenAI 系用 **`/v1`** | 写入 `providers.<id>`、`defaultProvider`/`defaultModel`，并在存在 `enabledModels` 白名单时自动追加选中模型 |

---

## 核心特性

- **交互式 TUI 向导 (`agw`)**：基于 `charmbracelet/huh`，自动检测本机已安装的 Agent，实时拉取 `/v1/models`，支持模糊搜索选模型、OpenCode/Pi 多选模型与协议、写入前预览变更并确认。
- **非交互单行命令 (`agw apply`)**：支持全部参数通过 flag 或环境变量传入，方便集成到服务器初始化脚本、Dockerfile 或 Ansible。
- **精准模型参数补全 (`models.dev`)**：
  1. 优先采信网关 `/v1/models` 自身返回的 `context_length` / `max_output_tokens` / `modalities` / `reasoning`；
  2. 缺失字段自动查询 `models.dev` 目录（二进制内置压缩快照支持完全离线使用，联网后可用 `agw sync-catalog` 更新本地缓存）；
  3. 内置模型名归一化（处理 `anthropic/` 前缀、`4.5` vs `4-5`、日期后缀 `20250929` / `2024-08-06` 等），并按原厂 lab > 官方云托管 > 主流聚合的优先级取最准确的 `contextWindow`、`maxTokens`、`reasoning`、`vision` 与 `cost`。
- **保真局部编辑 + 原子落盘**：
  - JSON/JSONC 仅局部更新目标 key，保留你原有的权限、hooks、MCP 服务器和其他 Provider；
  - TOML 仅更新顶层目标键和对应 `[model_providers.<id>]` 区块，保留注释、`[projects.*]`、`[mcp_servers.*]`，落盘前使用 `go-toml/v2` 校验语法；
  - 所有写入均通过临时文件 + `rename` 原子替换（跟随 dotfiles 软链），含密钥配置文件默认权限 `0600`。
- **多网关并存与精准移除 (`agw remove` / `agw logout`)**：支持在 OpenCode / Pi / Codex 中保留其他 Provider 的前提下，仅精准删除指定网关 Provider 并自动清理关联的默认模型与 `enabledModels` 引用；操作前同样自动备份。
- **自动备份与一键回滚 (`agw restore`)**：每次写入或移除前自动将目标文件快照到 `~/.config/agw/backups/<agent>/<timestamp>/`，随时可 `agw restore -a <agent>` 恢复整文件快照。
- **内置一键自更新 (`agw update`)**：直接从 GitHub Releases 检查最新版、校验 SHA256 并原子替换当前二进制（支持 `--check`、`--version`、`--proxy` / `GH_PROXY`）。
- **连通性探活 (`--check` / `agw test`)**：按目标 Agent 对应的实际协议发送最小 1-token 请求，立即确认 New API 渠道是否正常支持该模型与协议。

---

## 安装

### 方式一：一键脚本安装（推荐，无需 Go 环境、无需 sudo）
自动检测 Linux/macOS 与 amd64/arm64 架构，从 GitHub Releases 下载预编译静态二进制并校验 SHA256，默认安装到 `~/.local/bin/agw`：

```bash
curl -fsSL https://raw.githubusercontent.com/kgbow/agw/master/scripts/install.sh | sh
```

常用自定义选项：
```bash
# 指定版本或安装目录
curl -fsSL https://raw.githubusercontent.com/kgbow/agw/master/scripts/install.sh | VERSION=v0.1.0 INSTALL_DIR=/usr/local/bin sh

# 国内 Linux 服务器可使用 GitHub 加速代理（示例）
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/kgbow/agw/master/scripts/install.sh | GH_PROXY=https://gh-proxy.com sh
```

### 方式二：直接下载 Release 二进制
在 [GitHub Releases](https://github.com/kgbow/agw/releases) 页面下载对应平台的压缩包（`agw_linux_amd64.tar.gz`、`agw_linux_arm64.tar.gz`、`agw_darwin_arm64.tar.gz` 等），解压后放到 `PATH` 即可。

### 方式三：使用 `go install`（需 Go 1.24+）
```bash
go install github.com/kgbow/agw@latest
```

### 方式四：源码编译
```bash
git clone https://github.com/kgbow/agw.git
cd agw

# 编译当前平台二进制
make build

# 交叉编译 Linux 静态二进制
make build-linux-amd64
make build-linux-arm64
```

---

## 快速开始

### 1. 交互式向导（推荐）
```bash
agw
```
首次启动会引导填写网关名称、Base URL 和 API Key（保存到 `~/.config/agw/config.json`，权限 `0600`），随后拉取模型、选择目标 Agent 与模型、预览修改并自动备份写入。

### 2. 常用子命令

```bash
# 添加或更新网关配置（支持多套网关）
agw login --name newapi --url https://api.example.com --key sk-xxx
agw login --name company --url https://llm.corp.internal/v1 --key sk-yyy

# 查看已保存的网关列表（脱敏显示 Key）
agw gateways

# 拉取并筛选网关模型（展示自动推断的协议、上下文窗口、最大输出等）
agw models
agw models --filter claude
agw models --gateway company

# 查看本机各 Agent 检测状态与当前配置摘要
agw status

# 非交互一键写入
agw apply -a claude -m claude-opus-4-6 --check
agw apply -a codex  -m gpt-5.3-codex --env-key NEWAPI_API_KEY
agw apply -a opencode -m claude-opus-4-6 --models all
agw apply -a pi -m claude-opus-4-6 --models claude-opus-4-6,gpt-5.3-codex,deepseek-chat

# 强制 OpenCode / Pi 使用单一协议（如某些中转站仅开放 Chat Completions）
agw apply -a pi -m deepseek-chat --protocol openai-completions

# 单独测试某个模型在对应协议下的连通性
agw test -a claude -m claude-opus-4-6
agw test -a codex  -m gpt-5.3-codex

# 更新本地 models.dev 元数据缓存（~/.cache/agw/models.dev.json）
agw sync-catalog

# 精准移除某个 Agent（或所有 Agent）里的指定 Provider（不影响其他 Provider）
agw remove -a pi -p newapi
agw remove -a opencode -p company
agw remove -a all -g newapi
agw remove -a claude

# 删除 agw 本地保存的网关配置（加 --purge 同时从所有 Agent 配置中清理该网关）
agw logout newapi
agw logout newapi --purge

# 回滚最近一次对某个 Agent 的整文件快照
agw restore -a claude

# 检查或一键自更新 agw 到最新版本
agw update --check
agw update
```

### 3. 环境变量（适合容器/脚本，无需落地保存网关 Key）
```bash
export AGW_BASE_URL="https://api.example.com"
export AGW_API_KEY="sk-xxx"
export AGW_PROVIDER_ID="newapi"

agw apply -a claude -m claude-opus-4-6
```

---

## 目录与数据文件说明

### 源码结构
```text
agw/
├── main.go                       # CLI 子命令与参数解析
├── Makefile                      # 本地构建与 Linux amd64/arm64 交叉编译
└── internal/
    ├── catalog/                  # models.dev 目录解析、内置 gzip 快照、SameModel 归一化、在线同步
    ├── gateway/                  # 网关配置存储、/v1/models 拉取与元数据融合、1-token 探活
    ├── configedit/               # JSON/JSONC 与 TOML 局部保真编辑、原子写入、快照备份与还原
    ├── adapter/                  # Claude Code / Codex / OpenCode / Pi 适配器
    └── tui/                      # charmbracelet/huh 交互式终端向导
```

### 本机数据目录
- 网关配置：`~/.config/agw/config.json`（权限 `0600`）
- 修改前备份：`~/.config/agw/backups/<agent>/<timestamp>/`
- 目录缓存：`~/.cache/agw/models.dev.json`（可通过 `agw sync-catalog` 更新，亦兼容读取 `~/.cache/opencode/models.json`）

---

## 开发与测试

```bash
# 运行全部单元测试
make test

# 更新内置 models.dev 离线快照（用于发版前）
go generate ./internal/catalog
```

## License

[MIT](./LICENSE)
