# P53.0 变更（视频接入网关 v1：真实源 → ffmpeg → HLS）

> 路线图：`docs/ROADMAP_P53_P69.md` 第 1 阶段。目标：把「视频源 = 示例 `/hls/test.m3u8`」
> 升级为**每台相机可配真实上游源**（RTSP / HLS / 本地文件 / 测试源），由服务端拉流并重发布为 HLS。

## 1. 数据模型

`Camera` 新增两个持久化字段（迁移 `020_p53_camera_source.sql`）：

| 字段 | 说明 |
|---|---|
| `source_protocol` | `rtsp` / `hls` / `file` / `test`；空 = 未接入 |
| `source_url` | 上游地址；`test` 可为空（默认 `testsrc2`） |

保存源后 `stream_url` 自动指向网关播放列表 `/hls/<cameraID>/index.m3u8`；清除源时若 `stream_url`
仍指向该地址则一并清空。租户模板复制会清空这两个字段（避免同一物理源被多个租户重复拉流）。

## 2. 媒体网关（`internal/media`）

- 每台有源的相机一个 ffmpeg 子进程，由 `Gateway` 监管；退出后按指数退避（1s→10s）自动重启并累计 `restarts`。
- 输出：`<MEDIA_DIR>/hls/<cameraID>/index.m3u8` + `seg_%05d.ts`（2s 分片，保留 6 片，`delete_segments`）。
- 输入：`rtsp`（TCP、5s 超时）、`hls`（`-re` 实时拉取）、`file`（`-re -stream_loop -1`）、`test`（`testsrc2` + `sine`）。
- 状态：`starting / live / error / stopped`；`live` 依据 playlist 新鲜度（15s）判定；进程存活但长期无分片会显示 `error`。
- 源地址中账号密码与 `password/token/secret/key` 查询参数在状态输出中统一脱敏。
- `Probe`：调用 `ffprobe` 返回 codec / 分辨率 / 帧率 / 时长 / 封装格式，供 UI 保存前探测。
- `MEDIA_LEGACY_HLS`（默认 `../../apps/web/public/hls`）保留旧示例 `/hls/test.m3u8` 的兼容访问。
- 启动时 `StartMediaGateway` 自动恢复所有已配置源的相机；`Close()` 在进程退出时停止全部 ffmpeg。

## 3. 接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `PUT` | `/api/cameras/{id}/source` | `camera.write` + 区域范围 | 保存源并开流，返回 `{camera, media, warning?}` |
| `DELETE` | `/api/cameras/{id}/source` | 同上 | 停止并清除源 |
| `POST` | `/api/cameras/{id}/source/restart` | 同上 | 按已存源重启拉流 |
| `POST` | `/api/media/probe` | `camera.write` | ffprobe 探测（`{source_protocol, source_url}`） |
| `GET` | `/api/media/status` | `read` | 各相机媒体状态 + `ffmpeg_available` |
| `GET` | `/hls/{cameraID}/...` | 公开（局域网） | 播放列表与分片（`no-cache`） |
| `GET` | `/hls/test.m3u8` | 公开 | 兼容旧演示流（legacy 目录回落） |

校验：协议白名单；`rtsp` 必须 `rtsp(s)://`、`hls` 必须 `http(s)://` 或 `/hls/`、`file` 必须存在、`test` 允许空地址。
审计：`camera.source.set`（含脱敏后的地址）、`camera.source.clear`、`camera.source.restart`。
权限：viewer 403；区域外相机 403 out_of_scope；未知相机 404。

## 4. 前端（相机详情 → 「视频接入」）

`CameraDetail.vue` 新增可折叠面板（需 `camera:update`）：协议下拉、源地址、媒体状态徽标（每 4s 刷新）、
探测结果、错误信息、`探测源 / 保存并开流 / 重启拉流 / 清除源` 四个按钮。
`CameraVideo.vue` 改为**优先 hls.js**，仅在不支持 MSE 的浏览器（Safari/iOS）退回原生 HLS。

## 5. 部署

- `deploy/nginx.conf`、`deploy/nginx-tls.conf`：`/hls/` 由静态 `try_files` 改为反代 `api:8080`。
- `apps/web/vite.config.ts`：新增 `/hls` 代理（开发环境）。
- `.env.example`：`MEDIA_DIR`、`MEDIA_LEGACY_HLS`、`FFMPEG_BIN`、`FFPROBE_BIN`。
- 运行依赖：宿主需有 `ffmpeg` / `ffprobe`；缺失时网关降级为不可用（保存源仍成功并返回 warning）。

## 6. 验证（本地真实 ffmpeg）

| 场景 | 结果 |
|---|---|
| `test` 源 → ffmpeg → HLS | ✅ state=live；playlist `#EXTM3U`；自动清理旧分片；进程被 `pgrep` 确认 |
| 真实 HLS 输入（示例流 `http://127.0.0.1:8080/hls/test.m3u8`）→ 重发布 | ✅ probe: h264/aac 1280×720@25、60s；cam_002 state=live |
| 文件循环源（`file` 协议） | ✅ 集成测试 `TestGatewayFileSource` |
| 坏源 | ✅ 快速进入 `error` 并带上 ffmpeg 错误信息，`restarts` 递增 |
| 网关启停 / 状态 / 并发 | ✅ `TestGatewayTestSourcePublishesHLS`、`TestGatewayStartOnlyConfigured` |
| API 生命周期 / 校验 / 权限 / 脱敏 | ✅ `TestCameraSourceLifecycle`、`TestCameraSourceValidation` |
| 探测接口 | ✅ `TestMediaProbeEndpoint` |
| HLS 静态服务 + 路径穿越防护 | ✅ `TestHLSServing`、`TestHLSServesGatewayPlaylist` |
| 浏览器端到端（headless Chrome + CDP） | ✅ 选中事件→相机详情→保存测试源→媒体状态「直播中」、`<video>` readyState=4 播放中（截图 `docs/screenshots/p53-media-gateway.png`） |
| `go test ./...` / `golangci-lint` / `pnpm typecheck,lint,build` | ✅ 全绿 |
| `make smoke` | ✅ 263/263 |

## 7. 过程中发现并修复的两个真实缺陷

1. **新版 Chrome 的原生 HLS 假阳性**：`video.canPlayType('application/vnd.apple.mpegurl')` 在 Chrome 159
   返回 `"maybe"`，但实际解析 `m3u8` 报 `DEMUXER_ERROR_COULD_NOT_PARSE`。原实现优先走原生分支导致所有 HLS 都无法播放。
   修复：优先 `hls.js`（MSE），仅在其不可用时退回原生 HLS。
2. **切源瞬间播放器永久报错**：保存/重启源会重建网关播放列表，hls.js 此时请求清单拿到 404 →
   `manifestLoadError` 致命错误且不会自恢复。修复：hls.js 对清单/分片网络错误做 3 次退避重试；
   面板在网关重新 `live` 后递增 `refreshKey` 让播放器重新挂载。

## 8. 已知限制（P53.0）

- 未接物理 RTSP 摄像机验证：本机用 `test` 源、真实 HLS 流与文件循环验证了完整链路；
  RTSP 分支使用标准 `-rtsp_transport tcp` 参数，待 P56 用 ONVIF/真实设备联调。
- 全部源统一转码为 H.264/AAC（`libx264 veryfast`）；高并发下 CPU 成本高，后续可按相机支持 `copy` 直通。
- `/hls/` 目前不做鉴权（`<video>` 无法带 Authorization 头），依赖局域网/网关层隔离；后续可加签名 URL。
- HLS 延迟约 2–6s（分片 2s × 6 片窗口）；WebRTC 低时延列入 P56/后续。
- ONVIF / GB28181 尚未接入（P56）。
