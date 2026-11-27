# 交付镜像。前端产物已由构建脚本嵌入二进制，运行阶段不再需要 Node。
#
# 构建：
#   ./scripts/build.sh linux
#   docker build -t todolistcloud:local .
#
# 运行：
#   docker run -d --name todo \
#     -p 8080:8080 \
#     -v /srv/todolist/data:/data \
#     -e TODOLIST_SECURE_COOKIE=true \
#     todolistcloud:local
#
# 首次启动前需要初始化账号（在容器内执行）：
#   docker exec -it todo ./todolistcloud init-user -username owner

FROM alpine:3.22

# 需求把 Office 预览列为 V1 能力，转换依赖 LibreOffice。
# 但转换应当跑在与 Web 服务隔离的低权限进程里，见开发文档 4.2，
# 因此镜像默认不安装：需要预览时改用 todolistcloud:office 变体。
# 中文字体与开源字体方案在阶段 3 一并确定，避免现在装一堆用不上的包。
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 10001 -S app && \
    adduser -u 10001 -S -G app -h /data app

WORKDIR /data
COPY bin/todolistcloud-linux-amd64 /usr/local/bin/todolistcloud

# COPY 原样保留源文件的权限位。Windows 上构建、或产物经 scp/压缩包中转后，
# 可执行位经常丢失（实测踩过：镜像能构建成功，但容器启动即
# `exec: permission denied`）。在这里显式补一次，不依赖外部构建产物的权限。
RUN chmod 0755 /usr/local/bin/todolistcloud

# 数据目录固定为 /data，挂载后任务、附件、备份都在这里，更新镜像不丢数据。
# 数据目录必须是本地卷：WAL 依赖同目录的共享内存文件，网络盘不可用。
VOLUME ["/data"]

ENV TODOLIST_DATA_DIR=/data \
    TODOLIST_LISTEN=0.0.0.0:8080 \
    TODOLIST_SECURE_COOKIE=true \
    TODOLIST_TRUST_PROXY=false \
    TODOLIST_TIMEZONE=Asia/Shanghai

# 默认值面向「反代终止 HTTPS」这一正式部署形态，Secure Cookie 与会话 Cookie 名
# 都按 HTTPS 走。直接用 http:// 访问容器时必须覆盖 TODOLIST_SECURE_COOKIE=false，
# 否则浏览器会丢弃带 Secure 的 Cookie，表现为「登录返回成功但立刻掉回登录页」。
# 实测：Secure 打开时会话 Cookie 名为 __Host-tdc_session（浏览器强制要求
# Secure + Path=/ + 无 Domain），关闭时退化为 tdc_session。

USER app
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/todolistcloud"]
CMD ["serve"]