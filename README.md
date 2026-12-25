<div align="center">
  <img src="web/public/brand/todolistcloud.svg" width="100" height="100" alt="" />
  <h1>云端待办 · ToDoListCloud</h1>
  <p><strong>面向个人的自托管待办、日程与项目排期工具。</strong></p>
  <p>从收件箱记下一件事，到甘特图安排依赖，再用工时和统计回顾进度。</p>
</div>

<div align="center">

[![正式版本](https://img.shields.io/github/v/release/dreamstation625/ToDoListCloud?color=167568&label=Release)](https://github.com/dreamstation625/ToDoListCloud/releases/latest)
[![CI](https://github.com/dreamstation625/ToDoListCloud/actions/workflows/ci.yml/badge.svg?branch=dev)](https://github.com/dreamstation625/ToDoListCloud/actions/workflows/ci.yml)
[![Docker Hub](https://img.shields.io/badge/Docker-linux%2Famd64-167568?logo=docker&logoColor=white)](https://hub.docker.com/r/dreamstation625/todolistcloud)
[![AGPL-3.0](https://img.shields.io/badge/License-AGPL--3.0-167568)](LICENSE)

**[功能](#功能) · [快速开始](#快速开始) · [API 与文档](#api-与文档) · [本地开发](#本地开发)**

</div>

![云端待办的项目工作台。示例项目包含任务列表、优先级和计划日期。](docs/images/workbench.png)

## 功能

| 你要做的事 | 可以怎么做 |
| --- | --- |
| **每天先做什么** | 在「我的一天」看今日任务、逾期事项和日程。从收件箱快速录入，或从项目中挑出今天要做的事 |
| **怎么拆任务和排时间** | 用多级项目、一级子任务、标签和优先级组织工作。用甘特图查看前置依赖和排期冲突，在日历中安排待办与独立日程 |
| **怎样跟住重复事项** | 给任务设置固定周期或完成后重复，保留每次执行记录。可设置多次提醒与逾期催办，支持站内通知、Web Push、邮件、钉钉、飞书和 Webhook |
| **把资料和任务放在一起** | Markdown 支持所见即所得和源码编辑，可上传附件、在正文插入图片。Office 在线预览可接入 LibreOffice |
| **复盘进度与保管数据** | 记录工时，查看完成趋势、按时完成率和预计工时偏差。支持手动和定时备份、恢复预检，以及 CSV、JSON、ICS 导出 |

Go 服务内嵌 Vue 前端，浏览器与 REST API 共用一个地址。SQLite 数据库、附件和备份存放在实例的数据目录。

## 快速开始

任选一种方式启动，打开 [localhost:8080](http://localhost:8080)。首次访问时在页面上创建账号，用户名默认 `admin`，密码至少 10 位。

### 二进制 · Windows x64 / Linux x64

从 [GitHub Releases](https://github.com/dreamstation625/ToDoListCloud/releases/latest) 下载对应平台的压缩包，在解压目录运行。

| 平台 | 启动命令 |
| --- | --- |
| Windows · PowerShell | `.\todolistcloud.exe serve` |
| Linux | `./todolistcloud serve` |

### Docker · Linux amd64

两种示例均用命名卷持久化 `/data`。已有部署请沿用原来的挂载。

若绑定宿主机已有的 `./data` 目录，将它和其中的文件交给容器用户 `10001:10001`。

```bash
sudo chown -R 10001:10001 ./data
```

#### Docker run

```bash
docker run -d --name todolistcloud --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -v todolistcloud-data:/data \
  dreamstation625/todolistcloud:latest
```

#### Docker Compose

保存为 `compose.yaml`，在同一目录运行 `docker compose up -d`。

```yaml
services:
  todolistcloud:
    image: dreamstation625/todolistcloud:latest
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - todolistcloud-data:/data

volumes:
  todolistcloud-data:
```

### 部署选项

- **公网访问**。先在本机创建账号，再配置 HTTPS 反向代理。见 [部署说明](deploy/README.md)。
- **备份与恢复**。新备份不含登录会话、通知渠道配置或推送订阅。恢复任何版本的备份后都需重新登录、配置通知渠道并授权推送。旧备份与本地回滚快照可能含凭据，请限制访问。备份 ZIP 未加密，异地保存时请额外加密。
- **配置与自动初始化**。数据路径、启动环境、`TODOLIST_BOOTSTRAP_PASSWORD` 和 `init-user` 见 [配置示例](deploy/config.env.example)和 [发行包手册](deploy/dist-readme.md)。
- **Office 预览**。二进制可使用本机 LibreOffice。Docker 可按需构建 [Office 镜像](Dockerfile.office)。

## API 与文档

服务上的 `GET /healthz` 用于健康检查。REST API 使用 `/api/v1`，运行中的实例可通过 `GET /api/v1/openapi.yaml` 获取接口定义。

| 文档 | 内容 |
| --- | --- |
| [发行包使用手册](deploy/dist-readme.md) | 启动、账号、升级、备份、恢复与 API 调用示例 |
| [部署说明](deploy/README.md) · [配置示例](deploy/config.env.example) | 数据目录、环境变量、Caddy、nginx 与 HTTPS |
| [OpenAPI 3.1](api/apidoc/openapi.yaml) | 请求与响应、身份验证、错误码与接口示例 |
| [需求文档](docs/需求文档.md) · [开发文档](docs/开发文档.md) | 产品范围、架构、数据规则与开发约定 |
| [GitHub Issues](https://github.com/dreamstation625/ToDoListCloud/issues) | 报告问题或讨论功能 |

## 本地开发

使用 Go 1.27.5 或更高的安全版本、Node.js 22 和 npm。构建脚本会先编译 Vue，再将 Web 资源嵌入 Go 二进制，成品在 `bin/`。

```bash
git clone --branch dev https://github.com/dreamstation625/ToDoListCloud.git
cd ToDoListCloud
bash ./build.sh host
go test ./...
```

Windows 也可通过 Git for Windows 提供的 Bash，运行仓库的 `build.bat host` 入口。
提交改动时以 `dev` 为目标分支，`main` 用于正式发布。详见 [分支模型](docs/开发文档.md#671-分支模型)。

## 许可证

[GNU Affero General Public License v3.0](LICENSE)
