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
├── download.go         直链（Range 续传）、HLS（并发+AES+拼接）、DASH（ffmpeg）、手动转 MP4
├── mux.go              音视频分离流的合并（B 站）
├── ytdlp.go            yt-dlp 兜底：解析格式、下载、进度解析、失败清场
├── audio.go            提取音轨（/api/extract）
├── tasks.go            任务状态机（含暂停）、持久化
├── files.go            下载目录列表 / 删除 / 发送（中文名走 filename*）
├── settings.go         /config/settings.json（含 headerRules、deleteSegments）
├── dns.go              /api/dns 诊断
├── util.go             文件名清洗、Cookie 规范化、Header 解析、临时目录键与清理
└── web/                前端（go:embed，无框架、无外链）
    ├── index.html      页面结构（五个标签页）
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

- **直链**：写 `.part`，恢复用 `Range`；完成改名。
- **HLS**：临时目录按「地址+档位」哈希（`data/tmp/h…`），已完成分片跳过；AES-128 标准库解密（IV 缺省取媒体序号、去 PKCS#7 填充）；fMP4 直接拼 `.mp4`，TS 拼好后按设置转封装。
- **暂停 / 取消**：都是取消当前请求，收尾时把任务标成 `paused` / `canceled`；分片保留，所以「继续」能接上。
- **合并**：B 站分离流下两条后 `ffmpeg -c copy` 合并；DASH 交 ffmpeg 拉取。
- **yt-dlp 通道**：`-J` 取格式列表；下载时读 stdout/stderr 的 `[download] x% of …` 与 `(frag n/N)` 更新进度；取消后按 `base.*` 清理 `.part/.ytdl` 残留。
- **清理**：HLS 成功才删临时目录（可关）；启动时清 7 天以上没动过的临时目录。

## 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/health` | 版本、磁盘、ffmpeg / yt-dlp 是否可用 |
| POST | `/api/probe` | `{url,cookie?,referer?,userAgent?,headers?,proxy?,engine?,deep?}`；`engine=ytdlp` 走 yt-dlp |
| POST | `/api/probe/expand` | 展开 m3u8 档位 |
| POST | `/api/download` | `{url,kind,variant?,name?,audioUrl?,format?,referer?,cookie?,headers?,proxy?,subdir?}` |
| GET | `/api/tasks` | 任务列表（含 headers/proxy/subdir/format，便于「继续」） |
| POST | `/api/tasks/{id}/pause` · `/cancel` · `DELETE /api/tasks/{id}` | 暂停 / 取消 / 删记录 |
| POST | `/api/convert` | `{name}`：`.ts` → `.mp4` |
| POST | `/api/extract` | `{name,format?}`：提取音轨（m4a / mp3） |
| GET | `/api/files` · `DELETE /api/files?name=` · `GET /files/{name}` | 列 / 删 / 下载（支持 Range） |
| GET/PUT | `/api/settings` | 读写设置 |
| GET/PUT/DELETE | `/api/header-rules` | 域名请求头的查询 / 新增修改 / 删除 |
| POST | `/api/parse-curl` | 从浏览器复制的 cURL 里提取请求头 |
| GET | `/app.css` `/app.js` | 前端静态资源（`/` 返回 index.html） |
| GET | `/thumb/{任务ID}.jpg` · `/thumb-file/{文件名}` | 任务 / 文件缩略图（ffmpeg 抽帧，缓存于 `data/thumbs`） |
| GET | `/api/dns?name=` | 解析诊断（pin、DoH 候选、最终 IP、来源） |
| GET | `/api/bili/check?cookie=` | B 站 nav 验证 Cookie |

## 构建与体积

```bash
docker compose up -d --build                      # ffmpeg + yt-dlp，镜像约 313MB
WITH_YTDLP=0 docker compose up -d --build          # 去掉 yt-dlp，小约 110MB
WITH_FFMPEG=0 WITH_YTDLP=0 docker compose up -d --build   # 最小，但只能出 .ts
```

ffmpeg 只做转封装 / 合并 / 提取音频；yt-dlp 只做兜底解析与下载。

## 已知限制

- 不含浏览器：纯 JS 动态生成、需要播放才发请求的地址抓不到（可试 yt-dlp）。
- DRM 只标注不下载；直播流只抓当前快照。
- 依赖 DoH 的站点在网络严苛环境下不稳定，此时更适合 `PROXY_URL` 或手工 pin IP。
