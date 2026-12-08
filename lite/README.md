# GoMP4 — 技术说明

面向维护者。**使用方法看上一级的 `README.md`**，这里只写实现细节。

## 组成

```
lite/
├── Dockerfile          多阶段构建：golang:1.24-alpine → alpine:3.20（ffmpeg / yt-dlp 可选）
├── go.mod              模块 gomp4，零第三方依赖（只用标准库）
├── main.go             启动、路由、BasicAuth、健康检查
├── safefetch.go        唯一出网出口：按代理缓存客户端、自定义头、拨号策略、4xx 日志
├── doh.go              多源 DoH 查询 + 投毒过滤 + 带 SNI 的 TLS 校验 + 缓存
├── hosts.go            读 /etc/hosts 与 /config/hosts（后者覆盖前者，30 秒重载）
├── probe.go            页面抓取与媒体地址提取（标签、meta、正则、iframe）
├── packer.go           Dean Edwards JS packer 解包
├── sites.go            B 站适配（view/playurl、分P、清晰度、buvid3）
├── bilicheck.go        B 站 nav 接口验证 Cookie（/api/bili/check）
├── playlist.go         m3u8（master/media、KEY、BYTERANGE、MAP）与 mpd 轻量解析
├── download.go         直链（Range 续传 + 多连接）、HLS（并发+AES+拼接）、DASH（ffmpeg）、手动转 MP4
├── direct_parallel.go  直链多连接分块下载（8MiB 块、分块续传、失败回退单流）
├── mux.go              音视频分离流的合并（B 站）
├── ytdlp.go            yt-dlp 兜底：解析格式、下载、进度解析、失败清场
├── audio.go            提取音轨（/api/extract）
├── tasks.go            任务状态机（含暂停）、去抖持久化
├── files.go            下载目录列表 / 删除 / 发送（中文名走 filename*）
├── settings.go         /config/settings.json（不可变快照 + atomic.Pointer）
├── static.go           内嵌页面：启动预读、ETag/304、gzip
├── dns.go              /api/dns 诊断
├── diskfree_unix.go    Linux 容器：statfs 查可用空间
├── diskfree_windows.go Windows 本机开发/测试用
├── util.go             文件名清洗、Cookie 规范化、Header 解析、临时目录键与清理
└── web/                前端（go:embed，无框架、无外链）
    ├── index.html      页面结构（四个标签页）
    ├── app.css         样式（浅色 / 深色主题）
    └── app.js          交互逻辑
```

## 出网策略（容易踩坑的地方）

1. **只用 HTTP/1.1**。Go 的 HTTP/2 指纹会被 Cloudflare 判成机器人直接 403；改 h1 + 贴近 Chrome 的 TLS 曲线后正常。
2. **拨号顺序**：`./config/hosts` 或 `/etc/hosts` 的 pin → 系统 DNS（答案干净就直接用，最快）→ DoH 候选（逐个带 SNI 做 TLS 校验）→ 系统 DNS 兜底。
3. **投毒特征**：`2a03:2880:*`、Facebook、Dropbox 等网段。
4. **代理**：`fetcher` 按代理串缓存多套 `http.Client`；任务传 `proxy`（空=全局、`none`=直连、其它=代理地址）。走代理时拨号器**豁免内网检查**（代理本身常在 127.0.0.1）。
5. **自定义头**：`reqOpts.Headers` 最后写入，可覆盖默认 UA/Referer/Cookie；`Host`/`Range` 等受保护头不允许覆盖。
6. 页面解析成功后，这套头会按域名写进 `settings.headerRules`，下次自动套用。

## 下载实现要点

- **直链**：写 `.part`，恢复用 `Range`；完成改名。文件 ≥ 8MiB 且服务器支持 `Range` 时走
  `direct_parallel.go`：8MiB 分块、分块落 `data/tmp/direct-<id>/`、按块续传，拼完校验长度再改名；
  服务器中途回 `200` 就清分块、回退单流。连接数由 `DIRECT_CONNECTIONS`（默认 4，1–16）控制。
- **HLS**：临时目录按「地址+档位」哈希（`data/tmp/h…`），已完成分片跳过；AES-128 标准库解密（IV 缺省取媒体序号、去 PKCS#7 填充）；fMP4 直接拼 `.mp4`，TS 拼好后按设置转封装。
- **暂停 / 取消**：都是取消当前请求，收尾时把任务标成 `paused` / `canceled`；分片保留，所以「继续」能接上。
- **合并**：B 站分离流下两条后 `ffmpeg -c copy` 合并；DASH 交 ffmpeg 拉取。ffmpeg 统一走 `runFFmpeg` / `tryFFmpegVariants`。
- **yt-dlp 通道**：`-J` 取格式列表；下载时读 stdout/stderr 的 `[download] x% of …` 与 `(frag n/N)` 更新进度；取消后按 `base.*` 清理 `.part/.ytdl` 残留。
- **清理**：HLS 成功才删临时目录（可关）；启动时清 7 天以上没动过的临时目录。
- **持久化**：任务状态变化 200ms 去抖合并落盘（不再丢写），收到 SIGTERM 先 flush 再退出。

## 性能相关

- 设置读取是「不可变快照 + 原子指针」，`Get()` 零锁零分配；写入整份替换。
- 静态资源启动时预读进内存、算 ETag、预压 gzip；`If-None-Match` 命中直接 304。
- 候选探测并发 12；内嵌 iframe 并行抓取。
- 基准数据与复现方式见 [`../docs/perf.md`](../docs/perf.md)；本地跑 `scripts/bench.sh`。

## 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/health` | 版本、磁盘、ffmpeg / yt-dlp 是否可用 |
| POST | `/api/probe` | `{url,cookie?,referer?,userAgent?,headers?,proxy?,engine?,deep?}`；`engine=ytdlp` 走 yt-dlp |
| POST | `/api/probe/expand` | 展开 m3u8 档位 |
| POST | `/api/download` | `{url,kind,variant?,name?,audioUrl?,format?,referer?,cookie?,headers?,proxy?,subdir?}` |
| GET | `/api/tasks` | 任务列表（含 headers/proxy/subdir/format，便于「继续」） |
| POST | `/api/tasks/{id}/pause` · `/resume` · `/cancel` · `DELETE /api/tasks/{id}` | 暂停 / 在原任务上继续 / 取消 / 删记录 |
| POST | `/api/convert` | `{name}`：`.ts` → `.mp4` |
| POST | `/api/extract` | `{name,format?}`：提取音轨（m4a / mp3） |
| GET | `/api/files` · `DELETE /api/files?name=` · `GET /files/{name}` | 列 / 删 / 下载（支持 Range） |
| GET/PUT | `/api/settings` | 读写设置（PUT 只改请求里带了的字段） |
| GET/PUT/DELETE | `/api/header-rules` | 域名请求头的查询 / 新增修改 / 删除 |
| POST | `/api/parse-curl` | 从浏览器复制的 cURL 里提取请求头 |
| GET | `/app.css` `/app.js` | 前端静态资源（`/` 返回 index.html） |
| GET | `/api/dns?name=` | 解析诊断（pin、DoH 候选、最终 IP、来源） |
| GET | `/api/bili/check?cookie=` | B 站 nav 验证 Cookie |

## 构建与体积

发版时要一起改三处版本号：`main.go` 的 `appVersion`、`web/index.html` 里 `app.js?v=` / `app.css?v=`、
以及根目录 README / compose 里的镜像 tag。资源带版本号是为了升级后浏览器不会继续用旧脚本。

```bash
docker compose up -d --build                      # ffmpeg + yt-dlp，镜像约 310MB
WITH_YTDLP=0 docker compose up -d --build          # 去掉 yt-dlp，小约 110MB
WITH_FFMPEG=0 WITH_YTDLP=0 docker compose up -d --build   # 最小，但只能出 .ts
```

## 测试与基准

```bash
go vet ./...
go test ./...                 # 33 个用例，全部走 httptest 本地服务，不访问外网
go test -race ./...           # 需要 cgo；CI（ubuntu）上跑
go test -run '^$' -bench . -benchmem -benchtime=100ms
```

测试覆盖解析、下载（直链续传 / 多连接 / HLS+AES）、状态机、设置与静态资源；基准明细见
[`../docs/perf.md`](../docs/perf.md)。

ffmpeg 只做转封装 / 合并 / 提取音频；yt-dlp 只做兜底解析与下载。

## 已知限制

- 不含浏览器：纯 JS 动态生成、需要播放才发请求的地址抓不到（可试 yt-dlp）。
- DRM 只标注不下载；直播流只抓当前快照。
- 依赖 DoH 的站点在网络严苛环境下不稳定，此时更适合 `PROXY_URL` 或手工 pin IP。
