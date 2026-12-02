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

> **数据目录的权限**
>
> 镜像默认以非 root 的 `uid=10001(app)` 运行。镜像里的 `/data` 本身已经
> 属于 `10001:10001`（Dockerfile 用 `adduser -h /data` 建的），但
> `-v /宿主机路径:/data` 会**用宿主机目录覆盖它**——覆盖后属主变成宿主机
> 那个目录的创建者（root 或你自己的账号），10001 写不进去，启动时会在
> 建子目录这一步失败：
>
> ```
> 错误: 创建目录 /data/attachments: mkdir /data/attachments: permission denied
> ```
>
> 有四种做法，**只有 ③ 需要 `sudo chown`**：
>
> **① 用命名卷（最省事，推荐）**
>
> ```bash
> docker run -v todolistcloud-data:/data ...
> ```
>
> Docker 创建卷时会自动继承镜像里 `/data` 的属主，权限天生就对。
> 代价：不能直接用宿主机文件管理器翻数据，备份走容器内备份或 `docker cp`。
>
> **② 让容器以自己的 UID 运行（想用绑定挂载又不想 chown）**
>
> ```bash
> docker run --user "$(id -u):$(id -g)" -v "$PWD/data:/data" ...
> ```
>
> `$(id -u)` 由 shell 当场执行，拿到的一定是你真实的 UID。
>
> 目录归你所有，容器也用你的身份跑，两边自然对得上。
> 前提：程序所有写入都只在 `TODOLIST_DATA_DIR` 之内（已核实——
> 数据库、附件、预览缓存、备份、快照、临时文件全部在其下），
> 不碰 HOME，也不需要在镜像内建用户，所以换 UID 没有副作用。
> 注意：镜像内 `app` 用户只是为了给出一个默认的非 root 身份，
> 换掉它不影响功能。
>
> ⚠️ **Compose 里不要写 `user: "${UID:-1000}"`**。`UID` 是 bash 的
> 内建只读变量，**没有导出到环境**，`docker compose` 读不到它，
> 会静默取默认值 `1000`——如果你的 UID 不是 1000，或者目录属于
> root，就会得到这个报错：
>
> ```
> 错误: 创建目录 /data/attachments: mkdir /data/attachments: permission denied
> ```
>
> Compose 要传 UID，只有两种可靠办法：写死数字，或在 `.env` 里显式
> 声明（compose 会读 `.env`）：
>
> ```bash
> printf 'APP_UID=%s\nAPP_GID=%s\n' "$(id -u)" "$(id -g)" > .env
> ```
>
> ```yaml
> user: "${APP_UID}:${APP_GID}"
> ```
>
> **③ 手动交权（需要 `sudo`）**
>
> ```bash
> mkdir -p ./data && sudo chown -R 10001:10001 ./data
> ```
>
> 适合希望数据固定由某个 daemon 账号持有、或已在用配置管理工具的场景。
> 如果 `./data` 是 root 建的（比如放在 `/data/docker/` 这类需要 root
> 的路径下），这一条是最直接的解法。
>
> **④ 以 root 运行（最快，但要清楚代价）**
>
> ```yaml
> user: "0:0"
> ```
>
> root 的 UID 与 GID 都是 0。目录属于 root 时，容器以 root 运行自然
> 写得进去——**不用 chown、不用 `.env`，改一行就完事**。适合先让服务
> 跑起来验证功能，之后再收紧。
>
> 代价是放弃了非 root 隔离。对这个应用来说风险相对可控：它不执行外部
> 命令、不 shell out，写入全部限制在 `TODOLIST_DATA_DIR` 内，且通常挂在
> 反代或局域网后面。
>
> ⚠️ **但用 `Dockerfile.office` 变体（带 LibreOffice）时不要用 root。**
> 转换 Office 文件的解析器是攻击面最大的一环，开发文档 4.2 明确要求它
> 跑在隔离的低权限进程里；以 root 跑等于把这层隔离拆掉。那种场景请用
> ①命名卷 或 ③chown。
>
> 与 ② 的区别：② 牺牲一点配置复杂度换取非 root；④ 牺牲隔离换取零配置。
> 两者都不需要 `sudo`，按对隔离的要求选。

下面的示例把宿主机的 `./data` 挂到容器 `/data`，**按上面的方式先处理好
权限**（或直接用命名卷替换那行 `-v`），否则会撞上同样的 permission denied。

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

`./data` 是绑定挂载，默认会遇到属主不匹配。有三种处理方式：

**最快：以 root 运行**（数据目录属于 root 时改一行即可，见上方 ④）

```yaml
    user: "0:0"
```

**推荐：用命名卷**（权限自动正确，且保持非 root）

```yaml
services:
  todolistcloud:
    image: dreamstation625/todolistcloud:latest
    volumes:
      - todolistcloud-data:/data
volumes:
  todolistcloud-data:
```

**坚持用 `./data` 且要保持非 root，就让容器用你的身份运行**

注意 `UID` 不是导出的环境变量，必须走 `.env`（详见上方方案②的说明）：

```bash
printf 'APP_UID=%s\nAPP_GID=%s\n' "$(id -u)" "$(id -g)" > .env
```

```yaml
services:
  todolistcloud:
    image: dreamstation625/todolistcloud:latest
    user: "${APP_UID}:${APP_GID}"
    volumes:
      - ./data:/data
```

若 `./data` 已被 root 创建（例如放在需要 sudo 的路径下），先交权更省事：

```bash
sudo chown -R "$(id -u):$(id -g)" ./data
```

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

### 配置：全部通过环境变量

程序**不读配置文件**，所有配置只有环境变量一种来源。这样做是为了升级时不背兼容包袱：没有配置文件格式要跟着版本演进，也就不存在「升级后旧配置项语义变了」这种问题。

仓库与发行包里带一份 **`deploy/config.env.example`**，是 16 项配置的唯一权威清单，每项都写了为什么需要它。它是**示例**，程序不会自动读取。

注意它里面有 12 项是**已赋值**的（不是注释），照抄一份直接 source 就等于接受了那些示例值——其中 `TODOLIST_DATA_DIR=/var/lib/todolistcloud` 在你机器上大概不存在。所以复制出来之后，**先把 `TODOLIST_DATA_DIR`、`TODOLIST_PUBLIC_URL`、`TODOLIST_TRUST_PROXY` 这三项改成自己的**，再让它生效：

```bash
# Linux / macOS
cp deploy/config.env.example config.env
# 编辑 config.env：至少改数据目录，并对齐外部地址与是否在反代后面
set -a; . ./config.env; set +a
./todolistcloud serve

# Windows PowerShell：逐项设置，或写成启动脚本
$env:TODOLIST_DATA_DIR = "D:\todolistcloud-data"
.\todolistcloud.exe serve

# Docker：直接当 env-file 用
docker run --env-file config.env ...
```

日常只需要关心这几项，其余都有合理默认值：

| 变量 | 默认 | 什么时候要改 |
| --- | --- | --- |
| `TODOLIST_DATA_DIR` | `data` | **正式使用几乎总要改**。数据库、附件、备份、日志、迁移快照全在这一个目录里，拷走它=完整迁移。建议用绝对路径 |
| `TODOLIST_LISTEN` | `127.0.0.1:8080` | 要让局域网直连（不经反代）时才改成 `0.0.0.0:8080` |
| `TODOLIST_PUBLIC_URL` | 空 | 对外部署时设成 `https://你的域名`，用于生成绝对链接、兜底判断 Cookie 是否加 `Secure` |
| `TODOLIST_TRUST_PROXY` | `false` | **确实**在反向代理后面时才开。直连公网时开启，任何人都能伪造 `X-Forwarded-For` |
| `TODOLIST_TIMEZONE` | `Asia/Shanghai` | 决定「今天」从几点开始、定时备份几点跑。必须是 IANA 名称 |
| `TODOLIST_BOOTSTRAP_PASSWORD` | 空 | 想用环境变量建号时设；只配它就会建 `admin` |

<details>
<summary>完整 16 项一览</summary>

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `TODOLIST_DATA_DIR` | `data` | 数据根目录 |
| `TODOLIST_LISTEN` | `127.0.0.1:8080` | HTTP 监听地址 |
| `TODOLIST_PUBLIC_URL` | 空 | 外部访问地址，须以 `http://` 或 `https://` 开头 |
| `TODOLIST_TRUST_PROXY` | `false` | 是否采信 `X-Forwarded-*` |
| `TODOLIST_SECURE_COOKIE` | `auto` | Cookie 的 `Secure` 策略：`auto` / `always` / `never` |
| `TODOLIST_TIMEZONE` | `Asia/Shanghai` | 业务时区 |
| `TODOLIST_MAX_UPLOAD_MB` | `100` | 附件单文件上限（MB），反代的上传上限要同步改 |
| `TODOLIST_TRASH_DAYS` | `30` | 回收站保留天数 |
| `TODOLIST_SNAPSHOT_KEEP` | `5` | 迁移前快照保留份数（1–50），每份都是全库副本 |
| `TODOLIST_OVERDUE_LIMIT` | `10` | 「我的一天」逾期列表默认条数 |
| `TODOLIST_LIBREOFFICE` | 空 | LibreOffice 路径；留空则自动探测，探测不到就不启用 Office 预览 |
| `TODOLIST_LOG_MAX_MB` | `20` | 单份日志上限（MB） |
| `TODOLIST_LOG_BACKUPS` | `5` | 日志保留份数 |
| `TODOLIST_BOOTSTRAP_USER` | 空 | 环境变量建号的用户名，留空建 `admin` |
| `TODOLIST_BOOTSTRAP_PASSWORD` | 空 | 环境变量建号的密码，至少 10 位 |
| `TODOLIST_PASSWORD` | 空 | **仅供** `init-user` / `reset-password` 命令读取，不要留在 `serve` 环境里 |

</details>

两个容易踩的点：

- **变量名写错不会报错，会静默不生效**，然后你以为是程序没实现这个功能。改配置时对着 `config.env.example` 抄，别凭记忆拼。
- **`TODOLIST_DATA_DIR` 的相对路径是相对进程工作目录**。做成 systemd 服务后工作目录往往不是你以为的那个，表现为「数据凭空消失」——其实是写到了另一个目录，两套数据各自在跑。

> **对外部署**
>
> 通过 HTTPS 反向代理访问，并按需设置 `TODOLIST_PUBLIC_URL` 与 `TODOLIST_TRUST_PROXY`。反向代理完整配置、systemd 服务、升级与备份恢复步骤见 [部署说明](deploy/README.md)。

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
