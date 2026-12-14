# Open Dev Cleaner 🧹

**开发者磁盘清理工具** — 专为开发者打造的跨平台磁盘清理开源工具,扫描并清理各类开发工具的缓存、镜像、构建产物,按**危险等级分级展示**,内置 Web 界面,**全部资源嵌入单个二进制文件**。

A cross-platform (Windows / macOS / Linux) open-source disk cleaner for developers. It scans caches, container images and build outputs of common dev tools, grades every item by **risk level**, ships a built-in web UI, and embeds **everything into a single binary**.

[![Go](https://img.shields.io/badge/Go-1.23+-00ADD8?logo=go)](https://go.dev)
[![License](https://img.shields.io/badge/License-MIT-blue)](LICENSE)
[![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey)](.goreleaser.yml)

## ✨ 特性 / Features

- **一键扫描**:并发扫描十几个开发工具生态的磁盘占用(见下表)
- **磁盘概览**:按平台展示全部卷的总空间/剩余空间——Linux 遍历 `/proc/mounts` 挂载点、macOS 识别 APFS 卷(`/` 与 `/Volumes/*`)、Windows 枚举盘符并区分本地/可移动/网络驱动器;清理完成后自动刷新
- **缓存迁移**:把 Go / npm / Docker 的缓存搬到空间更大的分区,原路径留链接,工具照常使用;迁移可一键迁回,与清理并行(Web 顶部标签页 / `migrate` 子命令)
- **危险等级分级**:每个清理项都标注 `安全 / 谨慎 / 高风险 / 危险` 四级,默认只勾选安全项,危险项需输入确认
- **Web 界面**:Vue 3 驱动的响应式界面,支持暗色主题、搜索、风险过滤、实时清理日志(SSE 流式)
- **单二进制**:前端(Vue 运行时 + 组件)全部 `go:embed` 嵌入,编译产物一个文件,零依赖、离线可用
- **API**:`GET /api/disks` 各卷用量、`GET /api/scan` 扫描、`POST /api/clean` 清理、`GET/POST /api/migrations` 缓存迁移,便于二次集成
- **跨平台**:同一份代码支持 Windows / macOS / Linux(amd64 / arm64)
- **CLI + Web 双模式**:既能开网页点选,也能在终端 `scan` / `clean` / `--dry-run`
- **安全护栏**:目录删除强制校验"安全根",绝不越界;`--dry-run` 全链路预览

## 📦 安装 / Install

从 [Releases](../../releases) 下载对应平台的压缩包(`open-dev-cleaner_<os>_<arch>.tar.gz` / `.zip`),或自行编译:

```bash
go install github.com/LinuxSuRen/open-dev-cleaner@latest
# 或
git clone https://github.com/LinuxSuRen/open-dev-cleaner.git
cd open-dev-cleaner && make build
./bin/open-dev-cleaner
```

### 发布流程 / Release flow

推送代码后,在 GitHub 上创建并 **Publish 一个 Release**(打 `v*` tag)即可:

1. `build` 工作流对每次 push / PR 运行 `go vet` + `go test`
2. Release 发布后,`release` 工作流自动交叉编译 **linux / darwin / windows × amd64 / arm64** 六个平台,生成压缩包与 `checksums.txt`,并上传挂载到该 Release

也支持在 Actions 页面手动 `workflow_dispatch` 指定 tag 补传二进制。本地可用 `make snapshot` 快速构建全平台产物。

## 🚀 使用 / Usage

```bash
# 启动 Web 界面(默认 http://127.0.0.1:8420,自动打开浏览器)
open-dev-cleaner web

open-dev-cleaner web --addr 0.0.0.0:8420   # 监听所有网卡(局域网访问)
open-dev-cleaner web --no-open             # 不自动打开浏览器

# 命令行模式
open-dev-cleaner scan                       # 表格展示全部可清理项
open-dev-cleaner scan --risk safe           # 只看安全项
open-dev-cleaner scan --format json         # JSON 输出,便于脚本处理
open-dev-cleaner clean --all --risk safe --yes   # 清理全部安全项
open-dev-cleaner clean --ids go:build-cache,docker:dangling --dry-run

# 缓存目录迁移(与清理并行)
open-dev-cleaner migrate --list                                  # 查看可迁移缓存
open-dev-cleaner migrate --to /data/dev-cache --all --dry-run    # 预览
open-dev-cleaner migrate --to /data/dev-cache --ids go:build-cache,node:npm-cache --yes
open-dev-cleaner migrate --revert --ids go:build-cache --yes     # 迁回
```

环境变量:`ODC_WORKSPACE`(追加要扫描的工作区根目录,`:` 分隔)、`ODC_STATE`(迁移记录文件路径,默认在用户配置目录)。

## 🗂 支持的工具 / Supported tools

| 工具 | 清理项 | 危险等级 |
|---|---|---|
| **Go** | 构建缓存 `GOCACHE`、模块缓存 `GOMODCACHE`、goimports/gopls 索引 | 安全 / 谨慎 |
| **Node.js** | npm `_cacache`、pnpm store、Yarn 缓存、node-gyp 头文件 | 安全 / 谨慎 |
| **Java** | Gradle caches / wrapper / daemon / `.tmp`、Maven 本地仓库、Maven wrapper | 安全 / 谨慎 |
| **Python** | pip / uv / poetry / pipenv / conda 缓存 | 安全 / 谨慎 |
| **Rust** | Cargo registry / git 依赖缓存(rustup 工具链不动) | 谨慎 |
| **Docker** | 悬空镜像、未使用镜像(可逐个勾选)、停止的容器、构建缓存、**数据卷** | 谨慎 → **危险** |
| **Kubernetes** | kubectl 发现缓存、krew 插件缓存/插件、Helm 缓存与插件、**minikube** 集群与缓存、colima/lima 虚拟机、Rancher Desktop、Podman(镜像/容器/卷,未使用时提示)、nerdctl rootless 存储、k9s、Skaffold、Okteto | 安全 → **危险** |
| **Ollama** | 本地大模型(逐个列出,可单独删除);服务未运行时自动临时启动 `ollama serve` 完成扫描后关闭(设置 `OLLAMA_HOST` 时不自动启动) | 高风险 |
| **AI 编程工具** | OpenCode、DeepSeek Harness (dsh)、Claude Code、Codex、Gemini CLI、Aider 的日志/快照/会话缓存,以及"删除全部本地数据" | 安全 → 高风险 |
| **版本管理器** | nvm / sdkman / pyenv / ~/sdk 的各版本工具链,逐个列出可单独删除,标注当前版本与"长期未使用"提示;含 nvm、sdkman 下载缓存 | 安全 / 高风险 |
| **工作区** | `node_modules`、`target`、`dist`、`build`、`.next`、`__pycache__`、`venv`、`Pods`、`.build`、`.pytest_cache` 等 | 安全 → 高风险 |
| **移动开发** | **鸿蒙**:DevEco Studio 缓存(按版本)、DevEco SDK、OpenHarmony 旧版 SDK、hvigor 构建缓存、ohpm 包缓存;**安卓**:SDK 系统镜像(按 API)/NDK(按版本)/platforms/build-tools、AVD 模拟器设备(按个,高风险)、工具缓存;**iOS**:CocoaPods 缓存与 Specs 镜像、SwiftPM 缓存、Carthage、Xcode 打包归档(高风险)、失效模拟器清理(simctl) | 安全 → 高风险 |
| **编辑器** | VS Code / Cursor / Trae 的 Cache/CachedData/日志/扩展、vscode-server | 安全 / 谨慎 |
| **JetBrains 系 IDE** | IntelliJ / PyCharm / GoLand / WebStorm / Rider / Fleet 按 IDE 细分(长期未用的单独标注)、IDE 日志、**Android Studio** 缓存、Android 构建缓存 | 安全 / 谨慎 |
| **Eclipse** | p2 下载缓存、p2 共享组件池(整体删除)、用户数据 | 安全 → 高风险 |
| **.NET** | NuGet 全局包、HTTP 下载缓存、Visual Studio 组件缓存(Windows) | 安全 / 谨慎 |
| **开发应用** | Electron 下载缓存、Playwright/Puppeteer 浏览器、Hugo、Cypress、TypeScript 缓存 | 安全 / 谨慎 |
| **浏览器** | Chrome / Edge / Firefox 缓存(不碰书签密码) | 谨慎 |
| **系统** | Homebrew 缓存与旧版本、Xcode DerivedData / DeviceSupport、临时目录 | 安全 / 谨慎 |

## 📦 缓存目录迁移 / Cache migration

反复清理只是临时方案。如果机器上还有空间更大的分区,可以把缓存整体搬过去:**数据移走,原路径留下链接或更新工具配置,工具完全无感**。Web 界面顶部「缓存迁移」标签页与「清理」并行,CLI 用 `migrate` 子命令。

| 工具 | 迁移对象 | 落地方式 | Windows | macOS | Linux |
|---|---|---|---|---|---|
| **Go** | `GOCACHE` 构建缓存、`GOMODCACHE` 模块缓存 | 移动目录 + 原路径链接 | 目录联接(junction) | ✅ 符号链接 | ✅ 符号链接 |
| **npm** | `_cacache` 包缓存 | 移动目录 + 原路径链接 | 目录联接 | ✅ 符号链接 | ✅ 符号链接 |
| **Docker** | 镜像 / 容器 / 数据卷的数据目录(`data-root`) | 停守护进程 → 移动 → 改写 `/etc/docker/daemon.json` → 重启 | 手动(Docker Desktop 设置) | 手动(Docker Desktop 设置) | ✅ 自动(需 root) |

Docker Desktop 在 macOS / Windows 上把镜像存放在虚拟机磁盘里,无法在保证安全的前提下由本工具搬动,界面会给出 Docker Desktop 设置路径(Resources → Advanced → Disk image location)引导手动迁移。

安全工作方式:

1. **复制 → 校验 → 切换**:先完整复制到目标分区,校验字节数与文件数、并再次确认复制期间缓存没有被写入,之后才重命名原目录、建立链接;任一步失败都会回滚,不会丢数据(迁移 Go/npm 缓存时建议先关闭正在构建或安装依赖的程序)
2. **前置检查**:目标目录可写、源与目标不互相嵌套、目标分区剩余空间足够(按源大小预留 5% + 64MB 余量);同一分区迁移会明确提示"不会释放空间"
3. **可迁回**:每次迁移记入用户配置目录的 `migrations.json`(可用 `ODC_STATE` 覆盖),「迁回」只处理本工具有记录的迁移;手工创建的链接不会被自动搬回
4. **Docker 护栏**:仅 Linux、需要 root、有运行中容器时拒绝执行;使用 GNU `cp -a` 保留硬链接/扩展属性/设备节点,`daemon.json` 原子写入并先备份,只有 Docker 确认从新目录启动后才删除旧数据,失败会自动恢复原配置并明确告知数据当前所在位置

API:

- `GET /api/migrations`:默认 SSE,逐项推送 `progress` / `candidate` / `done`;加 `?format=json` 获取完整计划
- `POST /api/migrations`:SSE 推送 `log` / `result` / `done`
  - 迁移:`{"ids":["go:build-cache"],"targetRoot":"/data/dev-cache","confirm":true}`
  - 迁回:`{"ids":["go:build-cache"],"action":"revert","confirm":true}`
  - `dryRun:true` 只预览;同一时间只允许一个迁移任务(并发请求返回 409)

## ⚠️ 危险等级说明 / Risk levels

| 等级 | 含义 | 示例 |
|---|---|---|
| 🟢 安全 | 纯缓存,工具自动重建,无需联网 | go-build、`__pycache__`、Daemon 日志 |
| 🟡 谨慎 | 需要重新下载或重建,耗费时间/流量 | GOMODCACHE、Gradle caches、Playwright 浏览器 |
| 🟠 高风险 | 依赖目录/镜像/模型,删除后需重新安装或拉取 | `node_modules`、Docker 镜像、Ollama 模型 |
| 🔴 危险 | **数据类,删除后不可恢复**,界面需输入 `DELETE` 确认 | Docker 数据卷 |

## 🔒 安全设计 / Safety

- 每个目录型清理目标都声明 `allowedRoot`(安全根),删除前强制校验路径必须在安全根**内部**,且不允许删除安全根本身
- 危险级目标在 API 层要求 `dangerConfirm`,前端额外要求输入 `DELETE`
- 迁移会校验目标路径、磁盘空间与迁移记录:只允许迁回本工具记录过的迁移,拒绝源/目标嵌套与已存在的非空目标目录
- Web API 校验 Host / Origin / `Sec-Fetch-Site`,并只接受 `application/json` 请求体,降低 CSRF 与 DNS rebinding 风险
- Web 服务默认只监听 `127.0.0.1`,不会暴露到局域网
- `--dry-run` / API `dryRun` 全链路只打印不执行

## 🧑‍💻 开发 / Development

```bash
make test      # 单元测试
make build     # 本地构建
make snapshot  # goreleaser 多平台构建
```

结构:

```
main.go                     # 入口 + go:embed web
internal/scan/              # 扫描引擎:类型、Provider、清理执行器、测试
  provider_*.go             # 各工具扫描器(Go/Node/Java/Python/Rust/Docker/Ollama/...)
internal/migrate/           # 缓存目录迁移:发现、复制校验、链接/联接、Docker data-root、迁移记录
internal/server/            # HTTP + SSE API + 静态资源
internal/cli/               # scan / clean / migrate / web 子命令
web/                        # Vue 3 前端(无需构建链,vendor 运行时已提交;js/api.js 统一请求层)
```

新增一个工具的扫描器只需实现 `Provider` 接口并在 `DefaultProviders()` 注册:
`Key() / Title() / Scan(ctx, env, emit)`。

## 📄 License

[MIT](LICENSE) © LinuxSuRen
