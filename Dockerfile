ARG UBUNTU_IMAGE=ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391
FROM ${UBUNTU_IMAGE}

RUN export DEBIAN_FRONTEND=noninteractive && apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd --gid 10001 app \
 && useradd --uid 10001 --gid app --no-create-home --shell /usr/sbin/nologin app \
 && install -d -o app -g app /data

COPY target/sales-go /usr/local/bin/sales-ordering
COPY web/dist /app/web/dist
COPY web/private /app/web/private

ENV SALES_HEALTH_PORT_FILE=/tmp/sales-port \
    SALES_BIND=0.0.0.0 \
    SALES_PORT=3000 \
    SALES_DB_PATH=/data/sales.sqlite \
    SALES_WEB_DIST=/app/web/dist \
    SALES_MANUAL_ROOT=/app/web/private
USER 10001:10001
WORKDIR /app
EXPOSE 3000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS "http://127.0.0.1:$(cat /tmp/sales-port)/api/health"
ENTRYPOINT ["/usr/local/bin/sales-ordering"]
