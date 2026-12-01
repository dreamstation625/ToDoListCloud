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

首次启动**不需要**任何命令行初始化：打开页面就能设置账号。下面三种方式任选其一。

### 二进制 · Windows x64 / Linux x64

在 [GitHub Releases](https://github.com/dreamstation625/ToDoListCloud/releases/latest) 下载对应平台的压缩包，解压后在该目录执行。

<details open>
<summary><strong>Windows · PowerShell</strong></summary>

```powershell
.\todolistcloud.exe serve
```

</details>

<details>
<summary><strong>Linux · Bash</strong></summary>

```bash
./todolistcloud serve
```

</details>

启动后打开 [localhost:8080](http://localhost:8080)，第一屏就是「创建你的账号」：用户名预填 `admin`（可以改成别的），填个密码（至少 10 位），点「创建并进入」即可，建完直接进主界面。默认数据目录为当前目录下的 `data/`。

### Docker · Linux amd64

示例将宿主机的 `./data` 挂载到容器的 `/data`，请确保该目录已存在，并允许容器用户 `10001:10001` 写入。

#### Docker run

```bash
docker run -d --name todolistcloud --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -v "$PWD/data:/data" \
  -e TODOLIST_BOOTSTRAP_USER=admin \
  -e TODOLIST_BOOTSTRAP_PASSWORD='换成你自己的密码' \
  dreamstation625/todolistcloud:latest
```

`TODOLIST_BOOTSTRAP_*` 让容器起来即就绪，不依赖手动开浏览器。**账号建好后可以把这两项去掉**——它们只在库里还没有账号时生效，之后每次启动都会被忽略，不会覆盖你改过的密码。不想在环境变量里放密码时，去掉这两行，直接打开页面设置。

`TODOLIST_BOOTSTRAP_USER` 也可以省略，那样会建 `admin`。

#### Docker Compose

保存为 `compose.yaml`。

```yaml
services:
  todolistcloud:
    image: dreamstation625/todolistcloud:latest
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - ./data:/data
    # 首次部署可用环境变量直接建号。建好后建议删掉这两项，
    # 或者改成在页面上设置。
    environment:
      TODOLIST_BOOTSTRAP_USER: admin
      TODOLIST_BOOTSTRAP_PASSWORD: "换成你自己的密码"
```

在 `compose.yaml` 所在目录执行。

```bash
docker compose up -d
```

打开 [localhost:8080](http://localhost:8080) 使用 `admin` 和刚设置的密码登录。想固定版本时，可使用 Release 中列出的具体镜像标签。需要 Office 在线预览时，可以用仓库的 [Dockerfile.office](Dockerfile.office) 构建带 LibreOffice 的镜像。

### 命令行初始化（可选）

想在安装脚本或 CI 里一次做完、完全不碰浏览器时，可以用 `init-user`：

```bash
read -rsp '设置管理员密码: ' TODOLIST_PASSWORD
printf '\n'
TODOLIST_PASSWORD="$TODOLIST_PASSWORD" ./todolistcloud init-user
unset TODOLIST_PASSWORD
./todolistcloud serve
```

用户名默认 `admin`，想换就加 `-username`。三种方式写的是同一段逻辑，用哪一种都行；账号只认第一个创建它的，之后其余入口都会被拒绝（页面设置返回 409，命令报「已存在使用者账号」）。忘记密码用 `reset-password`。

> **对外部署**
>
> 通过 HTTPS 反向代理访问，并按需设置 `TODOLIST_PUBLIC_URL` 与 `TODOLIST_TRUST_PROXY`。配置、反向代理和升级步骤见 [部署说明](deploy/README.md)。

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

使用 Go 1.27.3、Node.js 22 和 npm。构建脚本会先编译 Vue，再将 Web 资源嵌入 Go 二进制，成品在 `bin/`。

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
