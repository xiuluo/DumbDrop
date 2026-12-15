# DumbDrop

一个极简、现代的文件上传工具，支持拖拽上传文件与文件夹，基于 Node.js 与原生 JavaScript 构建。

![DumbDrop](https://github.com/user-attachments/assets/1b909d26-9ead-4dc7-85bc-8bfda0d366c1)

开箱即用，无需繁琐配置（可选开启 PIN 密码保护），把文件拖进去即可直接落盘到指定目录。

> 本仓库为 `DumbWareio/DumbDrop` 的中文优化分支，已修复中文/Unicode 文件名上传被截断的问题、完成界面与文档中文化，并配置 GitHub Actions 自动构建发布至 GHCR（`ghcr.io/xiuluo/dumbdrop`）。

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
# 一条命令拉取并启动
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
      # 应用访问地址（子路径部署需保留末尾斜杠）
      BASE_URL: http://localhost:3000
```

启动服务：

```bash
docker compose up -d
```

1. 访问 `http://localhost:3000`
2. 上传文件后将直接保存在 `./uploads`

> **提示**：容器内建议显式设置 `UPLOAD_DIR=/app/uploads`，并将宿主机目录挂载到 `/app/uploads` 实现持久化存储。

### 方式三：本地开发运行

本地开发环境搭建与调试说明请参阅：[本地开发指南](LOCAL_DEVELOPMENT.md)。

## 功能特性

- 🚀 支持拖拽上传文件与文件夹
- 📁 支持多文件批量选择与分片断点重试上传
- 🀄 完整保留中文及其他 Unicode 文件名与目录名
- 🎨 简洁响应式界面，内置浅色/深色主题切换
- 📦 提供多架构 Docker 镜像（`linux/amd64`、`linux/arm64`）
- 📂 文件夹上传自动保持原有目录结构
- 🔒 可选 PIN 密码访问保护
- 📱 适配移动端浏览器
- 🔔 支持通过 Apprise 发送上传通知
- ⚡ 前端零框架依赖，轻量快速
- 🛡️ 内置路径穿越校验、限流与防伪造 IP 保护
- 💾 可配置单文件大小上限与允许的扩展名白名单
- 📋 可选开启已上传文件管理（查看、下载、重命名、删除）

## 配置说明

### 环境变量

| 变量名 | 说明 | 默认值 | 是否必填 |
| --- | --- | --- | --- |
| `PORT` | 服务监听端口 | `3000` | 否 |
| `BASE_URL` | 应用访问根地址 | `http://localhost:PORT` | 否 |
| `MAX_FILE_SIZE` | 单文件最大体积（MB） | `1024` | 否 |
| `DUMBDROP_PIN` | PIN 码保护（4-10 位数字） | 无 | 否 |
| `DUMBDROP_TITLE` | 页面顶部显示的标题 | `DumbDrop` | 否 |
| `APPRISE_URL` | Apprise 通知推送地址 | 无 | 否 |
| `APPRISE_MESSAGE` | 通知消息模板 | `New file uploaded {filename} ({size}), Storage used {storage}` | 否 |
| `APPRISE_SIZE_UNIT` | 通知体积单位（`B`/`KB`/`MB`/`GB`/`TB`/`Auto`） | `Auto` | 否 |
| `AUTO_UPLOAD` | 选择或拖入文件后自动开始上传 | `false` | 否 |
| `SHOW_FILE_LIST` | 显示已上传文件列表（含下载/重命名/删除） | `false` | 否 |
| `ALLOWED_EXTENSIONS` | 允许上传的扩展名列表（英文逗号分隔） | 无（不限制） | 否 |
| `ALLOWED_IFRAME_ORIGINS`（已废弃，请改用 `ALLOWED_ORIGINS`） | 允许通过 iframe 嵌入的来源列表 | 无 | 否 |
| `ALLOWED_ORIGINS` | CORS 允许的来源（逗号分隔，会自动包含 `BASE_URL`） | `*` | 否 |
| `UPLOAD_DIR` | 上传存储目录（Docker/生产环境推荐 `/app/uploads`） | 无（回退至 `LOCAL_UPLOAD_DIR`） | 否 |
| `LOCAL_UPLOAD_DIR` | 本地开发上传目录 | `./local_uploads` | 否 |
| `TRUST_PROXY` | 是否信任反向代理头（`X-Forwarded-For`） | `false` | 否 |
| `TRUSTED_PROXY_IPS` | 受信任的反代 IP 列表（逗号分隔，需开启 `TRUST_PROXY=true`） | 无 | 否 |

- **UPLOAD_DIR**：生产/容器环境优先使用 `UPLOAD_DIR`；未设置时回退到 `LOCAL_UPLOAD_DIR`（默认 `./local_uploads`）。
- **BASE_URL**：若部署在子路径下（如 `https://example.com/drop/`），请务必保留末尾斜杠 `/`；根目录部署则填写 `https://example.com/`。

完整模板可参考 `.env.example`。

<details>
<summary>反向代理配置（TRUST_PROXY）</summary>

### 安全提示

默认情况下，DumbDrop **不会**信任 `X-Forwarded-For` 等代理请求头，以防止攻击者伪造 IP 绕过限流和 PIN 暴力破解防护。

### 何时开启

仅当你将 DumbDrop 部署在受信任的反向代理（如 Nginx、Caddy、Traefik、Cloudflare 等）之后时才开启：

```env
TRUST_PROXY=true
TRUSTED_PROXY_IPS=172.17.0.1,127.0.0.1
```

常见代理 IP：
- Docker 默认网桥：`172.17.0.1`
- 同机 Nginx/Apache：`127.0.0.1` 或 `::1`
- 外部反代服务器：填写实际代理 IP

</details>

<details>
<summary>跨域配置（ALLOWED_ORIGINS）</summary>

默认值为 `*`。如需限制仅允许指定域名访问，可按逗号分隔配置：

```env
ALLOWED_ORIGINS=https://portal.example.com,http://192.168.1.10:3000
```

配置后会自动把 `BASE_URL` 加入白名单。

</details>

<details>
<summary>文件扩展名过滤（ALLOWED_EXTENSIONS）</summary>

如需限制允许上传的文件类型，可设置：

```env
ALLOWED_EXTENSIONS=.jpg,.jpeg,.png,.pdf,.doc,.docx,.txt,.md
```

不设置则默认允许所有扩展名。

</details>

<details>
<summary>已上传文件管理（SHOW_FILE_LIST）</summary>

设置 `SHOW_FILE_LIST=true` 后，页面下方将展示已上传文件列表，支持：
- **目录树展示**：完整展示文件与嵌套文件夹结构
- **下载**：支持单文件直链下载（兼容中文文件名）
- **重命名**：支持在线修改文件与文件夹名称
- **删除**：支持删除单文件或递归删除整个文件夹
- **容量统计与刷新**：显示文件总数、占用空间，上传完成后自动刷新

若已启用 PIN 保护，文件管理接口同样需要通过 PIN 认证。

</details>

<details>
<summary>通知推送配置（Apprise）</summary>

支持集成 [Apprise](https://github.com/caronc/apprise?tab=readme-ov-file#supported-notifications) 推送上传通知，消息模板支持以下占位符：
- `{filename}`：上传的文件名
- `{size}`：文件大小（按 `APPRISE_SIZE_UNIT` 格式化）
- `{storage}`：上传目录总占用空间

示例：

```env
APPRISE_MESSAGE=已上传新文件 {filename} ({size})，当前已用空间 {storage}
```

未设置 `APPRISE_URL` 时自动关闭通知功能。

</details>

## 安全机制

- 支持 4–10 位可变长度 PIN 码，服务端常量时间比对，客户端不持久化存储 PIN
- 文件名安全清洗：保留中文与 Unicode 字符，过滤路径穿越符、控制字符、危险符号与 Windows 保留名，并控制 UTF-8 字节长度
- 基于 IP 的请求限流与防 IP 伪造机制
- 支持扩展名白名单与反向代理信任列表

### 安全建议

1. 公网部署时建议开启 `DUMBDROP_PIN` 保护
2. 仅在受信任的反向代理后开启 `TRUST_PROXY`
3. 生产环境通过反向代理启用 HTTPS
4. 按需配置 `ALLOWED_EXTENSIONS` 限制上传类型

## 技术栈

- **后端**：Node.js（>= 20.0.0）+ Express
- **前端**：原生 JavaScript（ES6+）
- **容器**：Docker 多阶段构建 + GitHub Actions 自动发布至 GHCR
- **通知**：Apprise

## 参与贡献

1. Fork 本仓库
2. 创建功能分支（`git checkout -b feature/your-feature`）
3. 提交代码修改
4. 推送分支并提交 Pull Request

## 许可证

详见 [LICENSE](LICENSE)。
