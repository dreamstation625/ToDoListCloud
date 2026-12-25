# ToDoListCloud 反向代理部署示例（Caddy）

正式部署形态是「反向代理终止 HTTPS」，应用本身只监听本机回环地址。
本目录给出可直接使用的 Caddy 配置，以及把它跑起来的完整步骤。

Caddy 的最大优势是自动申请并续期证书，不需要手工处理 certbot 和续期定时任务。
用 nginx 也可以，对应片段在文末给出。

## 一、前置条件

1. 一个解析到本机公网地址的域名（A 记录，最好是 AAAA 也配上）。
2. 公网 80 与 443 端口可达。Let's Encrypt 的 HTTP-01 校验依赖 80 端口；
   若 80 被封，改用 DNS-01 并配置对应 DNS 插件。
3. 应用已在本机以系统服务方式运行，监听 `127.0.0.1:8080`。

没有域名时，可用 `sslip.io` 这类泛解析服务凑出一个指向本机 IP 的域名做验证，
例如 IP 为 `203.0.113.10` 时域名是 `203-0-113-10.sslip.io`。
它只是把 IP 写进域名，证书仍由 Let's Encrypt 正式签发，校验链路与真实域名完全一致，
可以用来验证「公开 HTTPS + 未登录拒绝访问」这条验收条件。

## 二、应用侧配置

反代部署只需要下面四项。**全部 16 项配置的权威清单在
[`config.env.example`](config.env.example)**，每项都写了为什么需要它；
本页只展开与反向代理相关的部分。

```bash
TODOLIST_LISTEN=127.0.0.1:8080
TODOLIST_PUBLIC_URL=https://todo.example.com
TODOLIST_TRUST_PROXY=true
TODOLIST_SNAPSHOT_KEEP=5
```

上面没有 `TODOLIST_SECURE_COOKIE`，这是有意的：默认值就是 `auto`，
它按每一次请求的实际协议决定 Cookie 要不要带 `Secure`。
下面的「协议自适应」一节解释为什么可以不管它。

要点：

- `TODOLIST_LISTEN` 必须是 `127.0.0.1:8080` 而不是 `0.0.0.0:8080`。
  否则即使有反代，应用端口本身仍暴露在公网，绕过 HTTPS 直连明文端口。
- `TODOLIST_SNAPSHOT_KEEP` 是迁移前快照的保留份数，默认 5，上限 50。
  快照是一份完整的数据库副本，**不设上限会随升级无限膨胀**，
  把数据盘吃满之后下一次迁移连快照都写不出来，反而堵死升级。
  只清理 `pre-migrate-*.sqlite`，目录里其他文件不动。
- `TODOLIST_TRUST_PROXY=true` 才会读 `X-Forwarded-For`。
  登录失败计数按来源 IP 做窗口限制，不开这个开关所有请求都会算成同一个 IP
  （反代的地址），一个人被锁会把所有人一起锁住。
  **只在应用确实只被可信反代访问时才打开**，否则客户端可伪造来源 IP。
  应用只采用最后一跳代理写入的最右侧 IP，缺失或无效时使用连接地址。
  多级反代须先在可信代理层核验上游来源，再覆盖此头。仅设置 `X-Real-IP` 不生效。
- `TODOLIST_SECURE_COOKIE` 控制会话 Cookie 的 `Secure` 标记，三档取值：

  | 值 | 行为 | 什么时候用 |
  | --- | --- | --- |
  | `auto`（默认） | 按每次请求的实际协议决定 | 绝大多数情况，包括用不用 HTTPS 都行 |
  | `always` / `true` / `1` | 一律带 `Secure` | 反代终止 TLS 却不转发 `X-Forwarded-Proto` |
  | `never` / `false` / `0` | 一律不带 | 确定永远不会走 HTTPS |

  旧的布尔写法继续有效：`true` 等价于 `always`，`false` 等价于 `never`，
  所以升级不会改变已有实例的安全姿态。写错一个单词会回落到 `auto`，
  而不是当成 `true` —— 打错字不该让 HTTP 站点直接登不上。

## 二之一、协议自适应：不强制 HTTPS

应用不要求外部一定用 HTTPS。同一份二进制、同一个进程，
内网直连 `http://192.168.1.10:8080` 和公网反代 `https://todo.example.com`
可以同时正常工作，两边的 Cookie 各自正确。

判断依据按可靠性排序：

1. 进程自己终止 TLS（监听侧的 `tls` 配置）→ 一定是 HTTPS。
2. 反代转发 `X-Forwarded-Proto`，且 `TODOLIST_TRUST_PROXY=true` → 采信该头，
   多段值（`https, http`）取第一段。
3. 两者都没有 → 按 `TODOLIST_PUBLIC_URL` 的协议兜底，未配置则当作 HTTP。

于是 Cookie 名和 `Secure` 会随请求变化：

| 本次请求协议 | 会话 Cookie 名 | `Secure` |
| --- | --- | --- |
| HTTPS | `__Host-tdc_session` | 有 |
| HTTP | `tdc_session` | 无 |

为什么要换名字而不是只把 `Secure` 去掉：`__Host-` 前缀是浏览器强制的，
必须同时满足 `Secure` + `Path=/` + 无 `Domain`，缺一个浏览器就**静默丢弃**
整个 Cookie。所以 HTTP 下只能用不带前缀的名字。

两种名字都会被服务端读取和清除，因此在 HTTP 与 HTTPS 之间来回切换
（先内网直连、再走反代）不会出现「明明有会话却要求登录」。

**HSTS 也是按请求发的**：只有本次请求确实走 HTTPS 才返回
`Strict-Transport-Security`。纯 HTTP 部署不需要设置任何东西，
也不会被埋下隐患 —— 这个头一旦发出去，浏览器会在 `max-age`
内把这个域名的所有 HTTP 请求改写成 HTTPS，用户无法在界面撤销。

纯 HTTP 部署的最小配置就这一行：

```bash
TODOLIST_LISTEN=0.0.0.0:8080
```

此时不要设 `TODOLIST_TRUST_PROXY`（没有反代可信任），
也不要设 `TODOLIST_PUBLIC_URL` 为 `https://`。登录、Cookie、
CSRF 全部正常，只是没有传输加密这一层。

反过来，HTTPS 部署建议**别设** `TODOLIST_SECURE_COOKIE` ——
默认的 `auto` 已经能判断对。如果反代终止 TLS 却没转发
`X-Forwarded-Proto`，`auto` 会误判成 HTTP（Cookie 少一层保护但登录正常），
这时才需要显式写 `TODOLIST_SECURE_COOKIE=always`。

## 三、Caddy 配置

把下面内容存为 `/etc/caddy/Caddyfile`：

```caddyfile
{
	# 有邮箱才能收到证书到期告警。
	email admin@example.com
}

todo.example.com {
	encode zstd gzip

	# 请求体上限要与应用的 TODOLIST_MAX_UPLOAD_MB 保持一致（默认 100 MiB）。
	# 两层上限不一致时，超过较小值的请求会先被反代以 413 挡掉，
	# 前端拿到的是反代的错误页而不是应用的 JSON 错误体。
	request_body {
		max_size 100MB
	}

	reverse_proxy 127.0.0.1:8080 {
		# 应用需要真实来源 IP 才能正确做登录失败限流。
		header_up X-Real-IP {remote_host}
		header_up X-Forwarded-For {remote_host}
		header_up X-Forwarded-Proto {scheme}

		# 附件下载和备份打包可能较慢，放宽读超时。
		transport http {
			read_timeout 10m
			write_timeout 10m
		}
	}

	header {
		Strict-Transport-Security "max-age=31536000; includeSubDomains"
		X-Content-Type-Options "nosniff"
		X-Frame-Options "DENY"
		Referrer-Policy "same-origin"
		-Server
	}

	# 日志按天轮转，便于排查登录失败与 5xx。
	log {
		output file /var/log/caddy/todo.log {
			roll_size 20MiB
			roll_keep 5
		}
	}
}
```

启动与自检：

```bash
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

## 四、验收检查

这四条就是阶段 1 退出条件里「公开 HTTPS 配置验证未登录拒绝访问」的实际做法。

```bash
# 1. 证书链正常，且 HTTP 被自动跳转到 HTTPS。
curl -sI http://todo.example.com/ | head -1        # 期望 308
curl -sI https://todo.example.com/ | head -1       # 期望 200

# 2. 未登录访问受保护接口必须 401，且响应体是 JSON 而不是登录页 HTML。
curl -s -o /dev/null -w '%{http_code}\n' https://todo.example.com/api/v1/me
curl -s https://todo.example.com/api/v1/me

# 3. 伪造 X-Forwarded-For 不应绕过限流判断。
curl -s -o /dev/null -w '%{http_code}\n' \
  -H 'X-Forwarded-For: 1.2.3.4' https://todo.example.com/api/v1/me

# 4. Cookie 必须带 Secure + HttpOnly，且名字是 __Host- 前缀。
curl -s -D - -o /dev/null -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"..."}' \
  https://todo.example.com/api/v1/sessions | grep -i set-cookie

# 4b. 同一个实例用 HTTP 访问时，Cookie 名应换成不带前缀的 tdc_session 且无 Secure。
curl -s -D - -o /dev/null -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"..."}' \
  http://127.0.0.1:8080/api/v1/sessions | grep -i set-cookie

# 5. 静态资源与 API 走同一来源，前端不应出现跨域请求。
curl -sI https://todo.example.com/ | grep -i content-type   # text/html

# 6. HSTS 只在 HTTPS 下出现，HTTP 响应里不该有这个头。
curl -sI http://127.0.0.1:8080/ | grep -ci strict-transport-security   # 期望 0
curl -sI https://todo.example.com/ | grep -i strict-transport-security  # 期望有一行
```

## 五、nginx 对应片段

```nginx
server {
    listen 80;
    server_name todo.example.com;
    return 308 https://$host$request_uri;
}

server {
    listen 443 ssl http2;
    server_name todo.example.com;

    ssl_certificate     /etc/letsencrypt/live/todo.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/todo.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    client_max_body_size 100m;      # 与 TODOLIST_MAX_UPLOAD_MB 一致

    add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
    add_header X-Content-Type-Options nosniff always;
    add_header X-Frame-Options DENY always;
    add_header Referrer-Policy same-origin always;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;

        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;

        # 附件上传下载与备份打包耗时较长。
        proxy_read_timeout  600s;
        proxy_send_timeout  600s;
        proxy_request_buffering off;
    }
}
```

nginx 的证书申请与续期用 certbot：

```bash
sudo certbot --nginx -d todo.example.com
sudo systemctl status certbot.timer     # 确认续期定时任务已启用
```

## 六、常见问题

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| 登录返回 201，随即掉回登录页 | `TODOLIST_SECURE_COOKIE=always` 但实际用 HTTP 访问，浏览器丢弃 Secure Cookie | 改回 `auto`（或删掉这个变量），或改用 HTTPS 访问 |
| 登录成功但所有请求都 401 | 反代未透传 Cookie 头 | 检查反代的 `proxy_set_header Cookie` 是否被误清空 |
| 一个人登录失败，所有人都被锁 | `TRUST_PROXY=false`，所有请求共用一个来源 IP | 设为 true，并确认应用端口只对本机开放 |
| 上传大文件报 413 | 反代请求体上限小于应用上限 | 两边上限设成同一个值 |
| 证书签发失败 | 80 端口不可达或域名未解析到本机 | 改用 DNS-01，或先修好解析 |
| `curl --cacert 根证书` 报 `unable to get local issuer certificate` | 服务端下发「叶子 + 中间」两层，`--cacert` 是**替换**默认信任库而非追加，客户端手里只有根，链接不上 | 把根证书装进系统信任库（`/usr/local/share/ca-certificates/` + `update-ca-certificates`），或用 `--capath` 放 `<hash>.0` 目录 |
| 证书明明签发了，外部仍连不上 | 除了主机防火墙，云平台的**安全组**同样会拦 80/443，且它在外层、`ufw` 放行了也照样超时 | 到云控制台的安全组入方向同时放行 80 与 443 |

## 七、只做内网验证时

没有公网域名、或云安全组不放行 80/443 时，仍可完整验证「HTTPS 下未登录拒绝访问」这条验收条件，
只是证书由内部 CA 签发：

```caddyfile
todo.internal.example {
	tls internal
	reverse_proxy 127.0.0.1:8080
}
```

然后把 `~/.local/share/caddy/pki/authorities/local/root.crt` 装进客户端信任库。
除证书签发者不同，TLS 终止、Cookie 标志、跳转、未登录 401 这些行为与公网形态完全一致。
注意这种证书**只对你自己的设备有效**，不可用于对外服务。