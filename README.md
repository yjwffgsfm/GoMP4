# GoMP4

网页版视频下载器：**粘贴网址 → 解析出媒体地址 → 点下载 → 服务器把文件拼好**。
容器里没有浏览器，只有一个 Go 单二进制 + `ffmpeg` + `yt-dlp`，镜像约 310MB，常驻内存约 20MB。

支持：直链（多连接分段，默认 4 路）、HLS（m3u8，含 AES-128 / fMP4）、DASH、B 站（分开的音视频流自动合并）、yt-dlp 覆盖的上千站点；
页面里被 JS 混淆的播放地址会自动还原。下载支持并发分片、暂停 / 继续、断点续传、TS→MP4 无损转封装、
提取音频。

---

## 一、两种跑法

### 方式 A：直接用现成镜像（不拉源码）

```bash
mkdir -p gomp4 && cd gomp4
curl -fsSLO https://raw.githubusercontent.com/yjwffgsfm/GoMP4/main/docker-compose.pull.yml
mv docker-compose.pull.yml docker-compose.yml
mkdir -p config && touch config/app.env     # 可选，需要时再往里写变量
docker compose up -d
```

打开 `http://<服务器IP>:8090`。

想固定版本，把 compose 里的 `:latest` 换成具体 tag：

```yaml
image: ghcr.io/yjwffgsfm/gomp4:v1.4.3
```

### 方式 B：clone 下来自己构建

```bash
git clone https://github.com/yjwffgsfm/GoMP4.git
cd GoMP4
docker compose up -d --build
```

构建参数（可选）：`WITH_FFMPEG=0` 去掉 ffmpeg（镜像约 200MB，只能出 `.ts`）、`WITH_YTDLP=0` 去掉 yt-dlp。
境外构建如果拉 Alpine 包慢，可以清掉镜像源：`APK_MIRROR= docker compose up -d --build`。

### 首次启动会建三个目录

| 目录 | 用途 | 备注 |
| --- | --- | --- |
| `config/` | `settings.json`（设置）、`hosts`（域名写死 IP）、`app.env`（可选环境变量） | 备份这个就够 |
| `data/` | `tasks.json`、`tmp/`（下载中的分片） | 分片 7 天自动清理 |
| `download/` | 成品文件 | 磁盘占用从这里涨 |

---

## 二、界面

左侧导航 + 右侧内容，四个页面：**解析 / 任务 / 文件 / 设置**。右上角「外观」按钮切换深色 / 浅色（会记住）。
窗口变窄时侧栏收窄，手机上底部换成横向导航条。

### 解析

- 顶部一个输入框：**粘贴即自动解析**，`Ctrl`+`Enter` 或点「解析」手动触发。
- 一行一个链接，行尾可跟「名称」「子目录」，一次贴一堆也行：
  `https://example.com/a.m3u8 电影1 电影`
- 结果表每行可**改成品文件名**、选清晰度档位、勾选后「批量下载」。

### 任务

筛选（全部 / 进行中 / 已完成 / 失败）+ 分页 + 全选批量操作。
下载中可**暂停**，暂停 / 失败 / 中断都能**继续**：继续是在原任务上接着下，任务 ID 和进度都不变，已下好的分片会跳过。
卡片显示状态、进度、速度与剩余时间，文件名过长会省略，悬停看全名；有报错的点「详情」看完整日志并可复制。

### 文件

文件名 / 大小 / 时间；操作：下载到本地、播放、提取音频（`.m4a`）、转 MP4（老 `.ts`）、删除。

### 设置

下载参数、域名请求头、从 cURL 提取请求头、运行架构说明。

---

## 三、B 站（想要高清晰度看这节）

清晰度取决于登录态，工具本身不登录：

| 状态 | 一般能拿到 |
| --- | --- |
| 未登录 | 480P / 360P |
| 登录 | 720P / 1080P |
| 登录 + 大会员 | 1080P+ / 4K（还要看视频本身） |

取 Cookie：浏览器登录 `bilibili.com` → `F12` → Application → Cookies → `https://www.bilibili.com` →
复制 **`SESSDATA`** 的值（`F12` → Console 输入 `document.cookie` 复制整段也行）。

填法：解析页「高级参数 → Cookie」粘贴（只贴值会自动补 `SESSDATA=`），点「检测 B 站登录」确认；
或存到「设置 → 默认 Cookie」长期生效。

> `SESSDATA` 等于账号凭据，别外传。它会过期，突然只有 480P 时重新取一次。

---

## 四、请求头与代理

### 请求头

直贴 m3u8 报 403 时，多半是缺 `Referer`（个别站还要 `Origin`）。两种填法：

- **从浏览器抄**（推荐）：`F12` → Network → 右键那条媒体请求 → **Copy as cURL** →
  到「设置 → 工具 → 从 cURL 提取请求头」粘进去，会自动挑出 `Referer` / `Origin` / `Cookie` / `UA`，
  然后「保存为该域名规则」或「填入解析页请求头」。
- **手写**：解析页「高级参数 → 附加请求头」，一行一个 `键: 值`。

规则按域名保存，解析成功一次就会自动记住；**解析网页时会忽略规则里的 `Referer`**（改用当前页当来源），
避免换了视频带错来源页；只有下载时才用完整规则。

### 代理

机房 IP 被站点拒绝时给容器配出口，写进 `config/app.env`：

```bash
echo 'PROXY_URL=socks5://127.0.0.1:1080' >> config/app.env
docker compose up -d
```

每个任务也能在「高级参数 → 代理」里单独选（跟随全局 / 不使用 / 自定义）。

### 域名被投毒

出网顺序是 `config/hosts` 手工 IP > DoH（默认 doh.pub + alidns）> 系统 DNS。诊断：

```bash
curl -s 'http://127.0.0.1:8090/api/dns?name=example.com' | python3 -m json.tool
```

要写死 IP 就改 `config/hosts`（30 秒自动生效）：

```text
106.118.30.7 www.bilibili.com
```

---

## 五、配置

需要改的变量写进 `config/app.env`（可选文件，模板见 `config/app.env.example`），改完 `docker compose up -d`。

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `PORT` | `8090` | 容器内监听端口（改它要同时改 compose 的端口映射） |
| `CONCURRENCY` | `8` | 分片并发（1–32） |
| `DIRECT_CONNECTIONS` | `4` | 直链多连接分段数（1–16；1 = 单连接） |
| `BASIC_AUTH` | 空 | `用户名:密码`，填了整站要登录 |
| `ALLOW_PRIVATE` | `0` | `1` 才允许访问内网 / 本机地址（防 SSRF） |
| `PROXY_URL` | 空 | 全局出网代理，`http://` 或 `socks5://` |
| `DOH_URL` | `doh.pub,alidns` | DoH 列表，逗号分隔；`0` 关闭 |
| `WITH_FFMPEG` | `1` | **构建参数**：`0` 则不能转 / 合 MP4 |
| `WITH_YTDLP` | `1` | **构建参数**：`0` 则不装 yt-dlp（镜像小约 110MB） |

界面里能改的（存 `config/settings.json`）：

| 字段 | 说明 |
| --- | --- |
| `concurrency` | 分片并发数 |
| `userAgent` | 默认 UA |
| `autoRemux` | HLS 下载完自动转 MP4 |
| `saveSubdir` | 保存子目录 |
| `defaultCookie` | 默认 Cookie |
| `deleteSegments` | 下载完成后删除临时分片 |
| `headerRules` | 域名 → 请求头（界面「设置 → 域名请求头」里管理） |

---

## 六、限制

- 不含浏览器：纯 JS 渲染、要播放才发请求的地址抓不到（可试「用 yt-dlp 解析」）。
- DRM（Widevine / PlayReady / SAMPLE-AES）只标注不下载。
- 直播流只抓当前快照。
- 部分站点的播放列表是加密的，会显示「1 片」之类的假结果，选分片数正常的那条。

---

## 七、常见问题

| 现象 | 处理 |
| --- | --- |
| `HTTP 412` | B 站拒绝机房 IP；用 BV 号地址走接口解析（已内置） |
| `HTTP 403` | 缺 Referer / Origin / Cookie；用「从 cURL 提取」补上 |
| 解析空列表 | 换「用 yt-dlp 解析」；或勾「解析内嵌 iframe」 |
| 只有 480P | 没登录；填 `SESSDATA` 并检测 |
| 报「连不上 xxx」 | 域名被投毒 / IP 被墙；写死 IP 或配 `PROXY_URL` |
| 复制地址失败 | http 页面禁用剪贴板，会在弹框里给你手动复制 |
| 下载中断 | 任务里点「继续」，已下分片会跳过 |
| `download/` 里没文件 | HLS 先下分片到 `data/tmp/`，下完才合并，正常 |
| 成品是 `.ts` | 镜像没带 ffmpeg 或关了自动转；文件里点「转 MP4」 |

---

## 八、开发

```
GoMP4/
├── docker-compose.yml          源码构建用（build: ./lite）
├── docker-compose.pull.yml     用现成镜像（ghcr.io/…/gomp4）
├── config/app.env.example      环境变量模板
├── .github/workflows/          CI 与发版
└── lite/                       源码
    ├── Dockerfile
    ├── go.mod                  module gomp4（零第三方依赖）
    ├── *.go                    服务端
    └── web/                    前端：index.html + app.css + app.js
```

本地构建与检查：

```bash
cd lite
go vet ./...
go test ./...            # 单元/回归测试（不连外网）
CGO_ENABLED=0 go build -o /tmp/gomp4 .
node --check web/app.js
```

性能基准与代码量：

```bash
scripts/bench.sh         # vet + 测试 + 全部 benchmark（直接打印）
scripts/loc.sh           # 产品代码行数（非注释，不含测试）
```

实测数据与优化说明见 [`docs/perf.md`](docs/perf.md)。

技术细节（出网策略、下载实现、接口列表）见 [`lite/README.md`](lite/README.md)。
