# syntax=docker/dockerfile:1.7

# 最小运行镜像：Rust musl 静态二进制 + 前端静态产物 + curl/CA。
# 只在版本 Tag 发布时由 .github/workflows/ci.yml 构建为 linux/amd64。
# 构建上下文必须包含 src/、migrations/、demo/、catalog-fields.json、
# zhibang-contract-defaults.json：迁移、演示种子和默认字段映射都由
# sqlx::migrate!() 与 include_str! 在编译期内嵌，缺文件会直接编译失败。

# 构建阶段 1：前端产物。Node 只出现在构建阶段，运行镜像里没有 Node。
FROM node:22-bookworm-slim AS web

WORKDIR /build/web

# 先装依赖，源码变动时这层仍可命中缓存。
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web/ ./
# web/build.mjs 从 ../Cargo.toml 读版本号写入 __APP_VERSION__，这里必须先把清单带进构建上下文。
COPY Cargo.toml /build/Cargo.toml
COPY scripts/check-manual-package.mjs scripts/manual-static-vectors.json /build/scripts/
RUN node build.mjs \
 && node --test chrome86-artifacts.test.mjs \
 && node /build/scripts/check-manual-package.mjs /build

# 构建阶段 2：只编依赖。版本不参与依赖编译；先把清单版本归一，再编译一个空入口。
# 清单和锁文件不变时，这一阶段可由本地 BuildKit 缓存恢复，不随源码或版本 Tag 重建。
FROM rust:1.99-bookworm AS rust-deps

RUN apt-get update \
 && apt-get install -y --no-install-recommends musl-tools build-essential pkg-config \
 && rm -rf /var/lib/apt/lists/* \
 && rustup target add x86_64-unknown-linux-musl

WORKDIR /build

# 工作区成员 xtask 的清单也要在，否则 cargo 无法解析根工作区。
COPY Cargo.toml Cargo.lock ./
COPY xtask/Cargo.toml xtask/Cargo.toml
COPY xtask/src xtask/src

RUN awk 'BEGIN { p = 0 } /^\[package\]$/ { p = 1 } p && /^version = / { print "version = \"0.0.0\""; p = 0; next } { print }' Cargo.toml > Cargo.toml.tmp \
 && mv Cargo.toml.tmp Cargo.toml \
 && awk 'BEGIN { p = 0 } /^name = "sales-ordering"$/ { p = 1 } p && /^version = / { print "version = \"0.0.0\""; p = 0; next } { print }' Cargo.lock > Cargo.lock.tmp \
 && mv Cargo.lock.tmp Cargo.lock \
 && mkdir src \
 && printf 'fn main() {}\n' > src/main.rs \
 && cargo build --release --locked --package sales-ordering --bin sales-ordering \
      --target x86_64-unknown-linux-musl

# 构建阶段 3：musl 静态二进制（x86_64-unknown-linux-musl）。复用依赖阶段的目标目录，
# 只重新编译本包；未提供缓存时这条普通 docker build 路径仍从空目标目录完整编译。
FROM rust-deps AS builder

COPY src ./src
COPY migrations ./migrations
COPY demo ./demo
COPY catalog-fields.json ./
COPY zhibang-contract-defaults.json ./

RUN cargo build --release --locked --package sales-ordering --bin sales-ordering \
      --target x86_64-unknown-linux-musl \
 && strip target/x86_64-unknown-linux-musl/release/sales-ordering

# 运行阶段：alpine + curl + CA。程序在三处直接调用 curl 访问 zhibang-bridge
# （src/catalog.rs），所以运行镜像必须带 curl；静态二进制不依赖 glibc。
FROM alpine:3.22

RUN apk add --no-cache curl ca-certificates \
 && addgroup -g 10001 app \
 && adduser -u 10001 -G app -S -H -s /sbin/nologin app \
 && mkdir -p /app/web/dist /data \
 && chown -R 10001:10001 /app /data

COPY --from=web --chown=10001:10001 /build/web/dist /app/web/dist
# 正文、授权声明和原图不在静态根内，只有 /api/manual 与 /manual 经会话授权分发。
COPY --from=web --chown=10001:10001 /build/web/private /app/web/private
COPY --from=builder --chown=10001:10001 \
     /build/target/x86_64-unknown-linux-musl/release/sales-ordering /usr/local/bin/sales-ordering

# SALES_BIND 在容器内必须是 0.0.0.0，否则宿主机映射的端口连不上；
# 对外仍应经 HTTPS 反向代理，SALES_COOKIE_SECURE 按部署方式在运行时给。
ENV SALES_BIND=0.0.0.0 \
    SALES_PORT=3000 \
    SALES_DB_PATH=/data/sales.sqlite \
    SALES_WEB_DIST=/app/web/dist \
    SALES_MANUAL_ROOT=/app/web/private

USER 10001:10001
WORKDIR /app
EXPOSE 3000

# 运行镜像自带 curl，直接用 /api/health 探活。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["curl", "-fsS", "http://127.0.0.1:3000/api/health"]

ENTRYPOINT ["/usr/local/bin/sales-ordering"]
