# ToDoListCloud

单使用者、自托管的待办与日程服务。一个二进制文件包含后端与全部前端资源，
数据全部落在你指定的一个目录里，不依赖外部数据库或缓存服务。

- 项目与任务（多级项目、子任务、标签、优先级、四种状态）
- 甘特图与周视图日历，任务依赖与循环依赖检测
- 重复规则（每周指定日、每月最后一个工作日、完成后按间隔重复）
- Markdown 与所见即所得双模式编辑器，附件预览（图片 / PDF / 文本 / 音视频 / Office）
- 提醒与通知（站内、Web Push、SMTP、钉钉、飞书、Webhook）与逾期催办
- 工时登记与统计、回收站、「我的一天」、保存视图
- 导出 CSV / JSON / ICS，手动与定时备份，可在另一实例恢复

---

## 一、包里有什么

压缩包解开后是这五个文件，全部平铺在根目录：

| 文件 | 说明 |
| --- | --- |
| `todolistcloud`（Windows 下是 `todolistcloud.exe`） | 服务本体，前端已嵌入，不需要额外的静态文件 |
| `config.env.example` | 全部配置项示例，每项都写了为什么需要它 |
| `openapi.yaml` | 完整 API 规范（OpenAPI 3.1），供脚本或其它客户端接入 |
| `README.md` | 本文件 |
| `LICENSE` | AGPL-3.0 全文 |

另有 `SHA256SUMS.txt` 在 Release 页面**作为独立附件**，不在压缩包里——
它校验的是压缩包本身，放进去就成了「用自己的校验值校验自己」。

Windows 版是 zip，Linux 版是 tar.gz。解压即用，不需要安装运行时。

Linux 包里的 `todolistcloud` **已经带好执行位（0755）**，解压后可以直接
`./todolistcloud serve`，不需要 `chmod +x`。这一条是从真实故障里补出来的：
早期版本在 Windows 上打包时，归档里的模式位是 0644（NTFS 经 Git Bash
不保存执行位，`chmod` 返回成功但 `stat` 仍报 0644），Linux 用户解压后
得到 `Permission denied`。现在打包由 `scripts/make-dist-archive.py`
显式写入模式位，与打包机的操作系统无关；`check-dist-package.py` 会在
发布前核对这一点，缺执行位直接判失败。

万一你拿到的是自己用系统 `tar` 重打的包（而不是官方发行包），仍然可能
是 0644，那时需要手工 `chmod +x todolistcloud`。

核对完整性（在放压缩包的那个目录里做，不是解压后）：

```bash
# Linux / macOS
sha256sum -c SHA256SUMS.txt

# Windows PowerShell
Get-FileHash .\todolistcloud-v1.0.0-windows-amd64.zip -Algorithm SHA256
# 与 SHA256SUMS.txt 里对应那行比对
```

---

## 二、五分钟跑起来

### 1. 启动

```bash
TODOLIST_DATA_DIR=/var/lib/todolistcloud \
TODOLIST_LISTEN=127.0.0.1:8080 \
TODOLIST_PUBLIC_URL=http://127.0.0.1:8080 \
./todolistcloud serve
```

浏览器打开 `http://127.0.0.1:8080`。**第一次打开看到的是「创建你的账号」**：用户名预填 `admin`（可以改成别的），填个密码（至少 10 位），点「创建并进入」，建完直接进主界面，不用再登录一次。之后打开就是正常的登录页。

> 只想先试试的话，上面三条环境变量可以全部省略，它会用当前目录下的
> `./data` 作为数据目录、监听 `127.0.0.1:8080`。但**正式使用请显式指定数据目录**，
> 见下一节。

#### 账号的另外两种建法

页面设置是最省事的，但不适合所有场景——容器编排起来之后没有人会去开浏览器，
安装脚本也不想中途停下去点鼠标。三种方式写的是同一段逻辑，任选其一：

**用环境变量**（推荐给 Docker / k8s）：

```bash
TODOLIST_BOOTSTRAP_PASSWORD='换成你自己的密码' ./todolistcloud serve
```

`serve` 启动时自检：库里没有账号就建号，起来即就绪。用户名可以省略，
会建 `admin`；想换名字就加 `TODOLIST_BOOTSTRAP_USER`。

只给用户名不给密码会**启动即报错**——静默忽略的话，你会看到实例正常跑到
设置页，却以为环境变量已经生效。反过来只给密码是合法的，那正是「默认
用户名」的意义所在。

账号已存在时这项被忽略（只记一条日志），**不会覆盖你改过的密码**。
建完建议把它从环境里去掉。

**用命令行**（推荐给安装脚本 / CI）：

```bash
./todolistcloud init-user -password '换成你自己的密码'
```

用户名同样默认 `admin`，想换就加 `-username`。

密码也可以从 `TODOLIST_PASSWORD` 读，这样不在命令行留痕。注意这个变量
**只给命令行用**，不要留在 `serve` 的环境里——它和上面那个引导变量
刻意没有共用名字，就是为了避免一次忘记清理的旧变量在重启后悄悄改掉密码。

**这一步只需做一次。** 账号存在数据目录里，之后升级程序不会碰它。
重复执行任意一种方式都会失败（页面返回 409、命令报「已存在使用者账号」），
不会覆盖原密码。忘记密码用 `reset-password`：

```bash
./todolistcloud reset-password -password '新密码'
```

它会在同一台机器、同一个数据目录下改密码，并撤销所有已登录的会话。
密码同样至少 10 位。

### 3. 确认它活着

```bash
curl -s http://127.0.0.1:8080/healthz
# {"status":"ok","version":"v1.0.0","uptime":"1m20s","database":"ok"}
```

`database` 恒在：`ok` 表示数据库可用；数据库打不开时 `status` 变成
`degraded`、`database` 变成 `unavailable`，并且**返回 503**。
用它做容器或反代的上游健康探针时，判 `status == "ok"` 比判 HTTP 200 更省事。

```bash
curl -s http://127.0.0.1:8080/api/v1/meta
# {"apiVersion":"v1","version":"...","commit":"...","builtAt":"...",
#  "frontendBuiltAt":"...","frontendPresent":true,"officePreview":false,
#  "timeZone":"Asia/Shanghai"}
```

`frontendPresent` 为 `false` 说明这个二进制里没嵌入前端（用 `--skip-frontend`
构建过），页面会 404。`officePreview` 是布尔值，表示本实例能否转换 Office 文档。

---

## 三、配置：全部通过环境变量

程序**不读配置文件**。所有配置只有环境变量一种来源，这样做是为了升级时
不背兼容包袱——没有配置文件格式要跟着版本演进，也就不会出现「升级后旧
配置项语义变了」。

发行包里的 **`config.env.example`** 是全部 16 项的唯一权威清单，每项都写了
为什么需要它。它是**示例**，程序不会自动读取。

注意里面有 12 项是**已赋值**的（不是注释）。照抄一份直接 source 就等于接受了
那些示例值——其中 `TODOLIST_DATA_DIR=/var/lib/todolistcloud` 在你机器上
大概不存在，`TODOLIST_PUBLIC_URL=https://todo.example.com` 也不是你的域名。
所以复制出来之后，**先改成自己的**再让它生效：

```bash
# Linux / macOS
cp config.env.example config.env
# 编辑 config.env：至少改数据目录，并对齐外部地址与是否在反代后面
set -a; . ./config.env; set +a
./todolistcloud serve

# Windows PowerShell
# 编辑 config.env 后用启动脚本设置，或直接逐项设置：
$env:TODOLIST_DATA_DIR = "D:\todolistcloud-data"
$env:TODOLIST_PUBLIC_URL = "https://todo.example.com"
.\todolistcloud.exe serve

# Docker
docker run --env-file config.env ...
```

日常只需要关心下面六项，其余 10 项都有合理默认值：

| 变量 | 默认 | 什么时候要改 |
| --- | --- | --- |
| `TODOLIST_DATA_DIR` | `data` | **正式使用几乎总要改**。见下一节 |
| `TODOLIST_LISTEN` | `127.0.0.1:8080` | 要让局域网直连（不经反代）时改 |
| `TODOLIST_PUBLIC_URL` | 空 | 对外部署时设成 `https://你的域名` |
| `TODOLIST_TRUST_PROXY` | `false` | 确实在反向代理后面时才开 |
| `TODOLIST_TIMEZONE` | `Asia/Shanghai` | 要换时区时 |
| `TODOLIST_BOOTSTRAP_PASSWORD` | 空 | 想用环境变量建号时 |

其余 10 项（回收站天数、快照保留份数、附件上限、日志轮转、Office 路径等）
都在 `config.env.example` 里逐条注释说明，需要时再去翻，不用背。

**变量名写错不会报错，会静默不生效**——然后你以为是程序没实现这个功能。
改配置时对着 `config.env.example` 抄，别凭记忆拼。

---

## 四、三个必须想清楚的选择

### 数据目录放在哪

数据库（`app.sqlite`）、附件、备份、日志、迁移快照全在这里，
换机器时把这一个目录拷走就是完整迁移。

**只支持本地磁盘。** 不要用网络映射盘、NFS 或 SMB 共享：SQLite 的锁在
网络文件系统上不可靠，会随机报 `database is locked` 或写坏数据，而且不总是复现。

**用绝对路径。** 相对路径相对的是进程工作目录——做成系统服务后工作目录
往往不是你以为的那个，结果是数据写到了另一个地方，看起来像「数据凭空消失」。

### 对外用什么协议

两种都支持，都可以在同一个二进制上工作：

| 场景 | 配置 |
| --- | --- |
| 内网自己用，HTTP 直连 | `TODOLIST_LISTEN=0.0.0.0:8080`，`TODOLIST_PUBLIC_URL=http://<ip>:8080` |
| 公网访问（推荐） | 应用只听 `127.0.0.1:8080`，由 Caddy/nginx 终止 TLS 并反代 |

公网形态**不要**让应用直接监听 `0.0.0.0`：那等于明文端口也暴露在公网，
拿到地址就能绕过 HTTPS 直连。反向代理的完整配置（Caddy 完整示例 +
nginx 对应片段）在仓库的 `deploy/README.md` 里，发行包里没有——需要时
去仓库取。核心只有三件事：把请求转给 `127.0.0.1:8080`、透传
`X-Forwarded-For` 与 `X-Forwarded-Proto`、把上传上限调到不小于
`TODOLIST_MAX_UPLOAD_MB`。

Cookie 的 `Secure` 标记由 `TODOLIST_SECURE_COOKIE` 控制，默认 `auto`——
按每次请求的实际协议判断，所以同一实例可以同时服务内网直连和外网 HTTPS，
两边都能正常登录，不需要为这个开关纠结。

### 附件上限

`TODOLIST_MAX_UPLOAD_MB` 默认 100。改了它要**同步改反向代理的上传上限**
（Caddy 的 `request_body max_size`、nginx 的 `client_max_body_size`），
否则代理会先一步拒绝，用户看到的是代理的 413，而不是应用那句更容易懂的提示。

---

## 五、Office 文档预览（可选）

预览 `.docx`/`.xlsx`/`.pptx` 需要本机有 LibreOffice：

```bash
# Debian / Ubuntu
apt-get install -y libreoffice-core libreoffice-writer libreoffice-calc libreoffice-impress

# 然后告诉程序它在哪（通常能自动探测，探测不到才需要设）
TODOLIST_LIBREOFFICE=/usr/bin/libreoffice
```

装不上或不想要也没关系：**其它功能完全不受影响**，Office 附件仍可上传下载，
界面上会显示「此格式暂不支持预览」。

用 Docker 时直接拉 `*-office` 标签即可，那个镜像已内置 LibreOffice 与中文字体：

```bash
docker pull dreamstation625/todolistcloud:latest-office
```

注意它解压后约 1.1 GB（LibreOffice 本体 378 MB + CJK 字体 72 MB + 依赖）。
主镜像只有 11 MB 且不含预览能力，按需选。

首次启动时可以用 `curl` 确认探测结果：

```bash
curl -s http://127.0.0.1:8080/api/v1/meta | grep -o '"officePreview":[a-z]*'
# "officePreview":true
```

`true` 表示可用。`false` 就是没探测到——这时附件仍可上传下载，
只是预览会提示格式不支持。日志里会有探测失败的具体原因。

---

## 六、装成系统服务

### Linux（systemd）

```ini
# /etc/systemd/system/todolistcloud.service
[Unit]
Description=ToDoListCloud
After=network.target

[Service]
Type=simple
User=todolist
Environment=TODOLIST_DATA_DIR=/var/lib/todolistcloud
Environment=TODOLIST_LISTEN=127.0.0.1:8080
Environment=TODOLIST_PUBLIC_URL=https://todo.example.com
Environment=TODOLIST_TRUST_PROXY=true
ExecStart=/usr/local/bin/todolistcloud serve
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now todolistcloud
sudo journalctl -u todolistcloud -f
```

仓库里的 `deploy/todolistcloud.service` 是同一份文件的完整版本，可直接用。

### Windows

用 `sc.exe` 注册成服务需要额外的服务包装层，V1 推荐更简单的做法：
把启动命令写进一个批处理，用「任务计划程序」以「计算机启动时」触发，
勾选「不管用户是否登录都运行」。

正常关闭时它会把 WAL 合并回主库；**不要直接结束进程**，
虽然 SQLite 的 WAL 能恢复，但会留下 `-wal`/`-shm` 文件，
而备份与恢复流程会按目录整体处理，多出两个文件容易让人误判。

---

## 七、升级

```bash
# 1. 停服务
sudo systemctl stop todolistcloud

# 2. 备份（应用内也建议配好定时备份，见下一节）
#    注意只拷数据目录本身，不要拷到它内部——备份逻辑按目录整体处理。
sudo cp -a /var/lib/todolistcloud /var/lib/todolistcloud.bak-$(date +%F)

# 3. 换二进制
sudo install -m 0755 todolistcloud /usr/local/bin/todolistcloud

# 4. 起服务
sudo systemctl start todolistcloud
```

数据不需要做任何处理——**账号、项目、任务、附件、工时、提醒规则全部保留**。

升级会修改数据库结构，程序在迁移前**自动**生成一份快照到
`<数据目录>/snapshots/`，文件名形如
`pre-migrate-20261128-190335-v1.0.0-before-0007.sqlite`（含版本号与目标迁移编号）。
快照写完后会用 `PRAGMA integrity_check` 校验一遍，**校验不过就当作没有这份快照**，
不会留下一个损坏文件让你以为可以回退。

迁移失败时它会回滚事务、停止启动，并在日志里给出失败的迁移编号。
从旧版本升级到新版本时，即使主库已经被改过结构，那份快照也仍是迁移前的完整副本。

回退到旧版本：把旧二进制换回去即可重启，它会直接使用迁移前的数据——**前提是
中间没有发生第二层迁移**。如果旧版本也不肯启动（说明它读到了更新版本的结构），
用快照覆盖主库：

```bash
sudo systemctl stop todolistcloud
# 先看清文件名，取你要回退到的那一份
ls -lt /var/lib/todolistcloud/snapshots/ | head
sudo cp /var/lib/todolistcloud/snapshots/pre-migrate-<时间戳>-v<版本>-before-<编号>.sqlite \
        /var/lib/todolistcloud/app.sqlite
# 这两份是 WAL 的伴生文件，不删会让旧库读到新库的残留页
sudo rm -f /var/lib/todolistcloud/app.sqlite-wal /var/lib/todolistcloud/app.sqlite-shm
sudo systemctl start todolistcloud
```

> 反过来，如果只是「新版跑不起来、想先退回旧版继续用」，
> **不要动 `app.sqlite`**：新版可能已经迁移成功了，此时回退二进制即可，
> 旧版通常能兼容读它。只有旧版启动报结构不兼容时，才需要上面这套覆盖操作。

快照保留份数由 `TODOLIST_SNAPSHOT_KEEP` 控制（默认 5，上限 50，
超范围会在启动时报错而不是静默取默认值）。
每份快照都是一次全库副本，数据量大时别把它设得太高。

---

## 八、备份与恢复

程序自己管这件事，不需要你额外写脚本：

1. 用账号登录 → 左侧栏最下方的「备份」（它不在主导航里）
2. **立即备份**生成一份手动包；也可以在同一个页面上开启**定时备份**
   （默认每天 03:00，保留最近 7 份，只轮转定时包，手动包不动）
3. 包可以下载到本地保留；恢复时在同一页面上传

恢复是**两步**的：上传后先做预检，展示这份包里有什么（任务数、工时、
重复系列、附件数量、生成时间、版本），确认之后才真正覆盖。预检时发现的
损坏包会被拒绝，包括「结构上是 zip 但缺必需成员」这类。

几个必须知道的点：

- 恢复会**覆盖当前全部数据**，恢复前程序会自动留一份数据库快照到
  `<数据目录>/snapshots/`，文件名形如 `pre-restore-20261128-121119.sqlite`，
  与升级快照放在同一个目录。确认恢复的响应里会给出这一份的完整路径。
- 恢复完成后**所有会话失效**，需要重新登录。这是刻意的：恢复进来的库
  可能来自另一个实例，里面可能有别人的会话记录。
- 通知渠道的凭据与浏览器推送订阅**不会跨实例生效**，需要重新填写和授权。
- 恢复失败时原有数据会被完整保留，不会出现「换到一半」的状态——
  切换靠两次目录改名完成，任何时刻都不会有半个数据目录。

> **恢复前生成的备份包不会跟着过来。** 备份包与历史日志属于「运行时产物」，
> 它们留在被换下来的旧数据目录里，随旧目录一起回收。要长期保留的备份，
> 请在恢复前**先下载到本地**——界面上的下载按钮就是为了这个。
> 恢复前快照是例外，它会被主动搬到新数据目录的 `snapshots/` 下。

---

## 九、API

`openapi.yaml` 是完整的 OpenAPI 3.1 规范，含认证、日期类型、分页、
错误码与请求示例。可以直接导入 Postman / Insomnia，或用于生成客户端。

```bash
# 登录拿 Cookie 与 CSRF 令牌
curl -c jar.txt -X POST http://127.0.0.1:8080/api/v1/sessions \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"你的密码"}'

# 取 CSRF 令牌（写请求都要带）
CSRF=$(grep tdc_csrf jar.txt | awk '{print $7}')

# 列任务
curl -b jar.txt http://127.0.0.1:8080/api/v1/tasks

# 建任务
curl -b jar.txt -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -X POST http://127.0.0.1:8080/api/v1/tasks \
  -d '{"title":"从 API 建的"}'
```

写请求需要 `X-CSRF-Token`（双提交 Cookie 模式）：先登录拿 `tdc_csrf`
Cookie，再把它原样放进请求头。少了它会得到 403，这是设计而不是 bug。

---

## 十、常见问题

**登录返回 201，但立刻跳回登录页。**
Cookie 被浏览器丢弃了。纯 HTTP 部署却把 `TODOLIST_SECURE_COOKIE` 设成了
`always`（或旧写法 `true`）就会这样。改回 `auto`。

**「数据凭空消失」。**
数据目录用了相对路径，而工作目录和你以为的不一样。用绝对路径。

**附件上传失败，报 413。**
反向代理的上传上限比 `TODOLIST_MAX_UPLOAD_MB` 小。两边要一起改。

**Office 附件显示「暂不支持预览」。**
LibreOffice 没装或没探测到。用 `/api/v1/meta` 看 `officePreview` 是否为 `false`，
再查日志里探测失败的原因。

**日志在哪。**
`<数据目录>/logs/app.log`，按大小轮转（默认单文件 20 MiB，保留 5 份）。
启动失败这类早期错误也会同时打到标准错误，用 systemd 时看 `journalctl`。

**想换端口。**
改 `TODOLIST_LISTEN`，同时改 `TODOLIST_PUBLIC_URL` 里的端口，
否则生成的下载链接会指向旧端口。反向代理也要一起改。

---

## 十一、许可证

GNU Affero General Public License v3.0（AGPL-3.0）。完整文本见发行包里的
`LICENSE`。简单说：自己用、内部用都不受限制；如果你把它改造成对外提供的
网络服务，需要把修改后的源码一并公开。