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

### 二进制 · Windows x64 / Linux x64

在 [GitHub Releases](https://github.com/dreamstation625/ToDoListCloud/releases/latest) 下载对应平台的压缩包，解压后在该目录执行。Release 页面提供 `SHA256SUMS.txt` 供校验。

<details open>
<summary><strong>Windows · PowerShell</strong></summary>

```powershell
$env:TODOLIST_PASSWORD = [System.Net.NetworkCredential]::new('', (Read-Host '设置管理员密码' -AsSecureString)).Password
.\todolistcloud.exe init-user -username owner
Remove-Item Env:TODOLIST_PASSWORD
.\todolistcloud.exe serve
```

</details>

<details>
<summary><strong>Linux · Bash</strong></summary>

```bash
read -rsp '设置管理员密码: ' TODOLIST_PASSWORD
printf '\n'
TODOLIST_PASSWORD="$TODOLIST_PASSWORD" ./todolistcloud init-user -username owner
unset TODOLIST_PASSWORD
./todolistcloud serve
```

</details>

密码至少 10 位。`init-user` 只在首次部署时执行。启动后打开 [localhost:8080](http://localhost:8080)，使用 `owner` 和刚设置的密码登录。默认数据目录为当前目录下的 `data/`。

### Docker · Linux amd64

以下命令使用 Bash。首次部署时创建持久卷，并给容器中的运行账号设置卷目录权限。

```bash
image=dreamstation625/todolistcloud:latest
docker volume create todolistcloud-data
docker run --rm --user 0:0 --entrypoint chown \
  -v todolistcloud-data:/data "$image" 10001:10001 /data

read -rsp '设置管理员密码: ' TODOLIST_PASSWORD
printf '\n'
docker run --rm -e "TODOLIST_PASSWORD=$TODOLIST_PASSWORD" \
  -v todolistcloud-data:/data "$image" init-user -username owner
unset TODOLIST_PASSWORD

docker run -d --name todolistcloud --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -v todolistcloud-data:/data "$image"
```

打开 [localhost:8080](http://localhost:8080)。想固定版本时，可使用 Release 中列出的具体镜像标签。需要 Office 在线预览时，可以用仓库的 [Dockerfile.office](Dockerfile.office) 构建带 LibreOffice 的镜像。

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
