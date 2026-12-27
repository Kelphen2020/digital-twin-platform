# P55.0 变更（录像与回放：ffmpeg 分段录制 + 时间轴回放 + 事件前后回放）

> 路线图 P55。对应方案 §4.6「录像与回放」、§9.3「调取前后 N 秒录像」。
> 在 P53 的直播网关之上，新增**按相机可选的分段录像**、录像索引、时间轴回放、倍速/逐帧、
> 事件前后 N 秒回放。

## 1. 数据模型

迁移 `022_p55_recording.sql`：

- `cameras.record_enabled boolean NOT NULL DEFAULT false`（录制开关，随相机持久化）
- `recording_segments`：

| 字段 | 说明 |
|---|---|
| `id` | `rec_<随机>` |
| `camera_id` / `camera_code` | 相机 |
| `file_name` | 相对录像根目录：`<cameraID>/<UTC 时间戳>.mp4`，`UNIQUE (tenant_id, file_name)` 保证幂等索引 |
| `started_at` / `ended_at` | 分段起止（文件名时间 + ffprobe 时长） |
| `duration_seconds` / `size_bytes` | 时长与大小 |
| `created_at` | 索引时间 |

索引：`(tenant_id, camera_id, started_at DESC)`、`(tenant_id, started_at)`。删除租户时一并清理。

## 2. 录制（`internal/recording`）

- 每台启用的相机一个 ffmpeg 进程：
  - 输入与 P53 相同（rtsp / hls / file / test，支持 `-rtsp_transport tcp`、`-re`、`-stream_loop -1`、lavfi 测试源）
  - 转码 H.264 + AAC，`-crf 26 -preset veryfast`，强制关键帧间隔 = 分段时长
  - `-f segment -segment_time <N> -reset_timestamps 1 -segment_format mp4 -strftime 1`
    输出 `<RECORDINGS_DIR>/<cameraID>/%Y%m%dT%H%M%SZ.mp4`（进程 `TZ=UTC`，文件名即 UTC 开始时间）
- 失败自动重启（1s→10s 退避）、`restarts` 计数、stderr 写入 `<cameraID>/ffmpeg.log`。
- **索引**：后台循环（`RECORDING_INDEX_SECONDS`，默认 10s）扫描目录 → 对未知且已写完（mtime 早于 2.5s）的
  `.mp4` 用 `ffprobe` 取时长 → 写 `recording_segments`（`UNIQUE` 幂等）。
  正在写入的文件不会被索引。
- **保留**：`RECORDING_RETENTION_HOURS`（默认 72，0=关闭自动清理）→ 每 ≥5 分钟清理 `ended_at < now-retention`
  的分段（删行 + 删文件）。`POST /api/recordings/purge` 可手动触发。
- 相机源变更/清除/重启时录制进程自动跟随（`applyRecorder`）；关闭录像立即停止并清理进程。

## 3. 接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `PUT` | `/api/cameras/{id}/recording` | `camera.write` + 区域 | `{enabled}`：开/关录像（无视频源返回 400 `source_required`） |
| `GET` | `/api/recordings/status` | `read` | 各相机 `record_enabled` / `state`(idle/recording/error) / restarts / `retention_hours` / `ffmpeg_available` |
| `GET` | `/api/recordings?camera_id=&from=&to=&limit=` | `read` | 录像分段列表（重叠窗口、按开始时间升序、limit 取最近 N 段，默认 200 上限 1000；from/to 支持 RFC3339 或 Unix 秒，默认最近 24h） |
| `GET` | `/api/events/{id}/replay?before=10&after=30` | `read` | 事件前后窗口的分段 + `start_offset_seconds`（首段内应跳转的偏移）+ `has_recording`；before∈[0,120]、after∈[0,300]，越界自动夹取 |
| `POST` | `/api/recordings/purge` | `admin` | `{before?}`：删除早于该时刻的分段（缺省用保留期；保留期关闭时必须显式传 before） |
| `GET` | `/recordings/{cameraID}/{file}.mp4` | 公开（局域网） | MP4 分段（`http.ServeFile` 支持 Range 拖动），`Cache-Control: private, max-age=60` |

审计：`camera.recording.set`、`recordings.purge`。
安全：录像路径走路径穿越防护（clean + 前缀校验）；`/recordings/` 与 `/hls/` 一样对 `<video>` 公开（内网信任）。

## 4. 前端

- **相机详情 → 视频接入**：新增「录像」行（录制中/等待出流/未启用/录像异常 + `启用录像`/`停止录像` 按钮；
  无源或无 ffmpeg 时禁用）。面板头部新增「录像」按钮打开最近 24h 录像浏览器。
- **事件详情 → 录像回放**：新增「录像回放」按钮 → 打开事件窗口回放（前 10s / 后 30s，自动跳到
  `start_offset_seconds`，时间轴高亮告警时刻）。
- **RecordingPlayer 弹窗**（`RecordingPlayer.vue`）：
  - 时间轴：按真实时间比例绘制分段块，点击跳转；橙色竖线标记告警时刻；
  - 播放器：原生 controls，当前段播完**自动接下一段**；
  - 倍速 0.5× / 1× / 2× / 4×；逐帧 上一帧/下一帧（暂停后按 25fps 近似步进 ≈40ms）；
  - 分段列表（时间、时长、大小），当前段高亮；刷新按钮；ESC 关闭。

## 5. 验证（本地真实 ffmpeg）

| 场景 | 结果 |
|---|---|
| 开启 cam_001 录像（test 源，4s 分段） | ✅ `recording`，`restarts=0`；文件写入 `data/recordings/cam_001/` |
| 自动索引 | ✅ 14 秒后 `GET /api/recordings` 返回 5 段（4.0s / ~255KB each，时长/大小由 ffprobe 得到） |
| 事件回放 | ✅ 14 秒后 ingest 告警：`has_recording=true`，窗口 23:50:29–23:51:09 命中 11 段，`start_offset_seconds=3.25` |
| 录像文件服务 | ✅ `GET /recordings/cam_001/...mp4` 200 `video/mp4`（258 KB），Range 支持（测试断言 206） |
| 浏览器事件回放 | ✅ 点击事件 → 录像回放：弹窗 44 段、时间轴 44 块 + 告警标记；`<video>` 无错误、播放中、2× 变速生效、逐帧暂停并 +0.04s；截图 `docs/screenshots/p55-event-replay.png` |
| 浏览器录像浏览 | ✅ 相机详情「录像」→ 最近 24h（115 段），截图 `docs/screenshots/p55-recording-browser.png` |
| 关闭录像 | ✅ 状态回到 idle（`TestRecordingEndToEndLive` 断言） |
| 保留清理 | ✅ `TestRecordingsPurge`：手动 before 清理删除旧段行 + 文件，新段保留 |
| 单元/接口测试 | ✅ `internal/recording` 8 项 + `internal/api` 5 项（含真实 ffmpeg E2E） |
| 无 ffmpeg 环境（模拟 CI） | ✅ 全部测试通过；总覆盖率 **63.4%**（门禁 62%） |
| `make smoke` | ✅ 263/263 |

## 6. 过程中发现并修复的缺陷

1. **`/recordings` 未加入 Vite / Nginx 反代**：浏览器请求被 Vite SPA fallback 返回 `index.html`（200 但非视频），
   `<video>` 报 `DEMUXER_ERROR_COULD_NOT_PARSE`（MEDIA_ERR_SRC_NOT_SUPPORTED）。已补 `vite.config.ts` 的
   `/recordings` 代理与 `deploy/nginx*.conf` 的 `location /recordings/`。
2. **`clampQueryInt` 语义错误**：`before=9999` 回退默认值 10 而不是夹取到上限 120。已改为真正夹取
   （`before=9999 → 120`），非法字符串仍回退默认值。
3. 无 ffmpeg 时控制器需优雅降级：录制开关仍可保存并返回 warning；`restart` 等依赖 ffmpeg 的接口返回 503。

## 7. 已知限制（P55.0）

- 录制是**转码录制**（libx264），CPU 成本高于 `-c copy`；单机并发的录制路数有限。
- 直播间网关与录制各自拉一路源（两次连接/解码）；生产可改为录制网关的 HLS 输出。
- 分段边界按 `-segment_time`（允许漂移）；文件名只精确到秒；无 `faststart`，首帧起播稍慢。
- 前端是**逐段播放 + 结束自动续播**，不是无缝拼接；跨段处可能有短暂间隙。
- 逐帧按 25fps 近似（实际录制帧率跟随源/转码设置）。
- 无磁盘配额保护：长时间开启大量相机录像可能写满磁盘（保留期默认 72h 可缓解）。
- 无单段删除 API（仅按时间清理）；`/recordings/` 未鉴权（依赖内网/网关）；无录像加密/水印。
- 事件回放只查本地录像索引，不联动 NVR/GB28181 回放（P56 再补）。
