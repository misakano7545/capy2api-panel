FROM golang:1.26.10-alpine AS build
# Go module 代理：默认官方源（境外/CI 不多绕一跳）；境内或镜像环境用
# --build-arg 覆盖，容器内直连 proxy.golang.org 在境内会长时间卡住：
#   docker compose build --build-arg GOPROXY=https://goproxy.cn,direct
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG APP_VERSION=dev
# 一次编译三个二进制（导入与预检工具进镜像，容器内可直接跑）。全部 -trimpath -s -w。
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.appVersion=${APP_VERSION}" -o /out/capy2api ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/capy2api-import ./cmd/import \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/capy2api-verify ./cmd/verify

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -u 10001 app \
 && mkdir -p /app/auths /app/data \
 && chown -R app:app /app
WORKDIR /app
COPY --from=build /out/capy2api /app/capy2api
COPY --from=build /out/capy2api-import /app/capy2api-import
COPY --from=build /out/capy2api-verify /app/capy2api-verify
# 镜像不带真实密钥：example 里的 api_key 为空，未设 CAPY2API_API_KEY 且未挂载
# config.json 时网关 fail-closed（/v1 401、面板 503），不会裸奔。
COPY config.example.json /app/config.json
USER app
ENV CAPY2API_LISTEN=:8791
EXPOSE 8791
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:8791/healthz >/dev/null || exit 1
ENTRYPOINT ["/app/capy2api"]
CMD ["-config", "/app/config.json"]
