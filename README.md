# DumbDrop

一个极简、现代的文件上传工具，支持拖拽上传文件与文件夹，基于 **纯 Go 标准库（零第三方依赖）** 单二进制与原生 JavaScript 构建。

![DumbDrop](https://github.com/user-attachments/assets/1b909d26-9ead-4dc7-85bc-8bfda0d366c1)

开箱即用，无需繁琐配置（可选开启 PIN 密码保护），把文件拖进去即可直接落盘到指定目录。

> 本仓库为 `DumbWareio/DumbDrop` 的纯 Go 深度重构与中文优化分支：
> - 完整修复中文/Unicode 文件名上传被截断的问题，下载使用 RFC 5987 编码保持中文文件名
> - 使用纯 Go 1.24+ 标准库重写服务端（零外部依赖、`os.Root` 内核级防路径穿越、`sync.Pool` 恒定内存流式分片写入、`http.ServeContent` 零拷贝与 Range 断点续传）
> - 静态资源与中文界面通过 `embed.FS` 内嵌至单一静态二进制，基于 `distroless/static-debian12` 构建多架构 GHCR 镜像（约 10 MB），内置 `--healthcheck` 与 `/health` 探针

## 目录

- [快速开始](#快速开始)
- [功能特性](#功能特性)
- [配置说明](#配置说明)
- [安全机制](#安全机制)
- [技术栈](#技术栈)
- [参与贡献](#参与贡献)
- [许可证](#许可证)

## 快速开始

### 方式一：Docker 一键运行

```bash
docker run -p 3000:3000 -v ./uploads:/app/uploads ghcr.io/xiuluo/dumbdrop:latest
```

1. 浏览器打开 `http://localhost:3000`
2. 拖入文件即可自动保存到宿主机 `./uploads` 目录

### 方式二：Docker Compose 部署（推荐）

创建 `docker-compose.yml`：

```yaml
services:
  dumbdrop:
    image: ghcr.io/xiuluo/dumbdrop:latest
    container_name: dumbdrop
    restart: unless-stopped
    ports:
      - 3000:3000
    volumes:
      # 上传文件的宿主机存储目录
      - ./uploads:/app/uploads
    environment:
      # 容器内上传目录路径
      UPLOAD_DIR: /app/uploads
      # 页面显示的站点标题
      DUMBDROP_TITLE: DumbDrop
      # 单文件大小上限（单位：MB）
      MAX_FILE_SIZE: 1024
      # 可选 PIN 码保护（留空则关闭）
      DUMBDROP_PIN: 123456
      # 选择文件后是否自动上传
      AUTO_UPLOAD: false
      # 是否展示已上传文件列表（支持下载、重命名、删除）
      SHOW_FILE_LIST: true
      # 是否开启过期文件自动清理（默认 false 不开启；开启后文件列表将显示剩余时间）
      AUTO_CLEANUP_ENABLED: false
      # 自动清理保留时长（仅 AUTO_CLEANUP_ENABLED=true 时生效，支持 30m、24h、7d 等）
      AUTO_CLEANUP_AFTER: 24h
      # 应用访问地址
      BASE_URL: http://localhost:3000
    healthcheck:
      test: ["CMD", "/dumbdrop", "--healthcheck"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 5s
```

启动服务：

```bash
docker compose up -d
```

### 方式三：本地源码运行

需要 Go 1.24+：

```bash
go test -race ./...
UPLOAD_DIR=./uploads SHOW_FILE_LIST=true go run ./cmd/dumbdrop
```

## 功能特性

- 🚀 支持拖拽上传文件与文件夹，分片写入恒定内存占用，支持大文件原子落盘
- 🀄 完整保留中文及其他 Unicode 文件名与目录名（上传、列表、重命名、RFC 5987 下载）
- ⚡ 纯 Go 标准库单二进制（约 7.4 MB），Distroless 镜像约 10 MB，冷启动毫秒级、常驻内存极低
- 🎨 简洁响应式中文界面，内置浅色/深色主题切换与 PWA 支持
- 📦 提供多架构 Docker 镜像（`linux/amd64`、`linux/arm64`）
- 🛡️ 基于 Go 1.24 `os.Root` 防止符号链接与路径穿越，HMAC Cookie 认证 + 常量时间 PIN 校验 + 限流防爆破
- 📥 支持 `http.ServeContent` Range 断点续传与零拷贝 `sendfile` 下载
- 🔔 支持通过 `APPRISE_URL` 异步发送上传 Webhook 通知
- 📋 可选开启已上传文件管理（目录树查看、下载、重命名、删除）
- ⏳ 可选开启文件自动清理（默认关闭），支持自定义保留时长并在文件列表实时展示清理倒计时

## 配置说明

### 环境变量

| 变量名 | 说明 | 默认值 | 是否必填 |
| --- | --- | --- | --- |
| `PORT` | 服务监听端口 | `3000` | 否 |
| `BASE_URL` | 应用访问根地址 | `http://localhost:PORT` | 否 |
| `MAX_FILE_SIZE` | 单文件最大体积（MB） | `1024` | 否 |
| `DUMBDROP_PIN` | PIN 码保护（4-10 位数字） | 无 | 否 |
| `DUMBDROP_TITLE` | 页面顶部显示的标题 | `DumbDrop` | 否 |
| `APPRISE_URL` | Apprise / Webhook 通知推送地址 | 无 | 否 |
| `APPRISE_MESSAGE` | 通知消息模板 | `New file uploaded - {filename} ({size}), {storage}` | 否 |
| `APPRISE_SIZE_UNIT` | 通知体积单位（`B`/`KB`/`MB`/`GB`/`TB`） | 自动 | 否 |
| `AUTO_UPLOAD` | 选择或拖入文件后自动开始上传 | `false` | 否 |
| `SHOW_FILE_LIST` | 显示已上传文件列表（含下载/重命名/删除） | `false` | 否 |
| `ALLOWED_EXTENSIONS` | 允许上传的扩展名列表（英文逗号分隔） | 无（不限制） | 否 |
| `UPLOAD_DIR` | 上传存储目录（容器推荐 `/app/uploads`） | `./uploads` | 否 |
| `TRUST_PROXY` | 是否信任反向代理头（`X-Forwarded-For`） | `false` | 否 |
| `TRUSTED_PROXY_IPS` | 受信任的反代 IP/CIDR 列表（逗号分隔） | 无 | 否 |
| `COOKIE_SECURE` | 强制设置 Cookie `Secure` 标志 | 跟随 `BASE_URL` 是否 HTTPS | 否 |
| `MAX_RETRIES` | 前端分片上传失败最大重试次数 | `3` | 否 |
| `AUTO_CLEANUP_ENABLED` | 是否开启定时自动清理过期文件 | `false` | 否 |
| `AUTO_CLEANUP_AFTER` | 文件自动清理保留时长（支持 `30m`、`24h`、`7d`、`1d12h` 或纯数字小时） | `24h` | 否 |
| `AUTO_CLEANUP_INTERVAL` | 自动清理扫描间隔（不填则自动按保留时长自适应） | 自动（30s–10m） | 否 |

## 安全机制

- **内核级目录隔离**：所有文件读写通过 Go 1.24 `os.Root` 执行，从底层免疫符号链接逃逸与路径穿越
- **PIN 认证与防爆破**：SHA-256 常量时间比对，客户端 Cookie 仅保存 HMAC 会话令牌而不存明文 PIN；单 IP 连续失败 5 次自动锁定 15 分钟
- **安全文件名清洗**：保留中文及 Unicode 字符，过滤控制字符、非法符号与 Windows 保留名，按 UTF-8 字节边界安全截断
- **原子落盘与孤儿清理**：分片写入 `.dumbdrop-tmp-*.part` 临时文件，完成后原子重命名；后台定时清理超时未完成的残余分片

## 技术栈

- **后端**：Go 1.24+ 纯标准库（零第三方依赖，`net/http`、`os.Root`、`embed.FS`、`log/slog`）
- **前端**：原生 JavaScript（ES6+）+ 内嵌轻量 Toastify
- **容器**：多阶段静态编译 + `gcr.io/distroless/static-debian12` + GitHub Actions 自动测试并发布至 GHCR

## 参与贡献

1. Fork 本仓库
2. 创建功能分支（`git checkout -b feature/your-feature`）
3. 运行 `go test -race ./...` 验证通过后提交代码
4. 推送分支并提交 Pull Request

## 许可证

详见 [LICENSE](LICENSE)。
