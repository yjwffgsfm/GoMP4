ARG WITH_FFMPEG=1
ARG WITH_YTDLP=1

FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/gomp4 .

FROM alpine:3.20
ARG WITH_FFMPEG=1
ARG WITH_YTDLP=1
# 国内镜像源，拉包快很多
RUN sed -i 's|dl-cdn.alpinelinux.org|mirrors.aliyun.com|g' /etc/apk/repositories \
 && apk add --no-cache ca-certificates tzdata \
 && if [ "$WITH_FFMPEG" = "1" ]; then apk add --no-cache ffmpeg; fi \
 && if [ "$WITH_YTDLP" = "1" ]; then apk add --no-cache yt-dlp; fi
COPY --from=build /out/gomp4 /usr/local/bin/gomp4

# 默认值全部放在镜像里，compose 只写需要改的
ENV PORT=8090 \
    CONFIG_DIR=/config \
    DATA_DIR=/data \
    DOWNLOAD_DIR=/download \
    TZ=Asia/Shanghai \
    CONCURRENCY=8 \
    ALLOW_PRIVATE=0 \
    DOH_URL=https://doh.pub/dns-query,https://dns.alidns.com/resolve

RUN mkdir -p /config /data /download
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8090/api/health || exit 1
ENTRYPOINT ["/usr/local/bin/gomp4"]
