# P56.0 变更（ONVIF / GB28181 设备接入适配）

> 路线图 P56。对应方案 §4.1「接入协议矩阵」、§4.2「GB28181 关键流程」、§2.2「ONVIF/RTSP 直连」。
> P53 的媒体网关负责"给定一个 RTSP/HLS/文件/测试源 → HLS 重发布"；P56 补的是**如何从一个
> 真实设备/平台拿到那个 RTSP 地址**：ONVIF 直接探测，GB28181 经外部信令/媒体网关适配。

## 1. 设计边界（诚实说明）

- **ONVIF**：平台内置 SOAP 客户端，可直接探测设备、选 profile、取 RTSP 地址并开流。
- **GB28181**：**平台不实现 SIP 信令栈**。GB28181 注册/心跳/目录/INVITE 由外部
  **WVP-GB28181-pro（或等效上级平台）+ ZLMediaKit** 负责；平台通过 ZLMediaKit HTTP API
  （`getMediaList`）发现已点播的流，把 `app/stream` 绑定到相机并采纳其 RTSP 地址。
  这是方案中"媒体服务选型 ZLMediaKit / 外部协议适配器"的落地方式，避免重复造 SIP 轮子。

## 2. 数据模型（迁移 023）

| 表 | 说明 |
|---|---|
| `camera_onvif_devices` | 每相机一条：endpoint、manufacturer/model/firmware/serial/hardware_id、profile_token/name、**脱敏后的** stream_uri、updated_at；主键 `(tenant_id, camera_id)` |
| `gb28181_devices` | 绑定：id、camera_id/code、device_id/channel_id、app、stream、脱敏 source_uri、时间戳；`UNIQUE(tenant_id, camera_id, app, stream)` |

租户隔离：所有读写按租户上下文过滤；删除租户时一并清理两张表。

## 3. 接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `POST` | `/api/onvif/probe` | `camera.write` | `{endpoint, username?, password?}` → 设备信息 + 媒体 profile 列表（RTSP 脱敏）+ media XAddr |
| `POST` | `/api/onvif/discover` | `camera.write` | WS-Discovery（UDP 3702 组播，默认 2s，可传 `timeout_seconds` 1–5）→ 发现的设备 endpoint/xaddrs/scopes |
| `POST` | `/api/cameras/{id}/onvif/apply` | `camera.write` + 区域 | `{endpoint, username?, password?, profile_token?}` → 探测并采纳所选 profile 的 RTSP 地址为相机源、开流、保存 ONVIF 身份；审计 `camera.onvif.apply` |
| `GET` | `/api/cameras/{id}/onvif` | `read` | 上次成功接入的 ONVIF 元数据（404 → 无记录） |
| `GET` | `/api/gb28181/streams` | `read` | 列出外部媒体网关的直播流（app/stream、rtsp_url、device_id/channel_id、reader_count）；未配置 → 503 `gb28181_unavailable` |
| `POST` | `/api/gb28181/import` | `camera.write` + 区域 | `{camera_id, app, stream}` → 校验流存在 → 采纳 RTSP 为相机源、开流、保存绑定；审计 `gb28181.import` |
| `GET` | `/api/gb28181/devices` | `read` | 已绑定列表 |
| `DELETE` | `/api/gb28181/devices/{id}` | `camera.write` | 删除绑定（不改相机当前视频源）；审计 `gb28181.device.delete` |

错误语义：`400 bad_request`（缺字段/未知 profile）、`401/403`、`404 not_found` / `stream_not_found`、
`502 onvif_probe_failed` / `onvif_discovery_failed` / `gb28181_gateway_error`、`503 gb28181_unavailable`。

凭据处理：ONVIF 账号密码只写入 `camera.source_url`（ffmpeg 拉流需要），**不会**进入
`camera_onvif_devices.stream_uri`；所有 `*_url` 对外输出/审计均脱敏（`admin:***@`、`token=***`）。

## 4. ONVIF 实现（`internal/onvif`）

- SOAP 1.2 + WS-Security UsernameToken PasswordDigest（`Base64(SHA1(nonce||created||password))`，
  随机 16 字节 nonce、UTC Created）。匿名设备不带 Security 头。
- `Probe` 流程：`GetDeviceInformation` → `GetCapabilities`（取 Media XAddr；缺失时按
  `device_service → media_service` 约定推导）→ `GetProfiles` → 逐 profile `GetStreamUri`
  （`RTP-Unicast` + `RTSP`）；单个 profile 取流失败不影响其余 profile。
- XML 解析按 local-name 匹配（兼容不同前缀/命名空间），带 SOAP Fault → 可读错误。
- WS-Discovery：UDP 组播 `239.255.255.250:3702` 发 Probe（`dn:NetworkVideoTransmitter`），
  收集 ProbeMatches，按 endpoint 去重排序；测试可指向单播 UDP 假响应器。
- URI 脱敏 `RedactURI`；RTSP 账号注入 `url.UserPassword`（仅当设备返回的 URI 无 userinfo）。

## 5. GB28181 适配（`internal/gb28181`）

- 配置：`GB28181_MEDIA_API`（ZLMediaKit HTTP API 基址）、`GB28181_MEDIA_SECRET`、
  `GB28181_RTSP_BASE`（对外 RTSP 基址）、`GB28181_TIMEOUT_SECONDS`。
- `ListStreams`：`GET {MediaAPI}/index/api/getMediaList?secret=...` → 校验 `code==0` →
  按 `(app, stream)` 去重（rtsp schema 优先）→ 组装 RTSP URL（绝对 `rtsp://` 直接用，否则
  `RTSPBase/app/stream`）→ 从流名解析 GB28181 编号（`<20位device>_<20位channel>[_...]`）→ 排序。
- `StreamFor`：校验流存在（不存在 → `ErrNotFound`），RTSP base 缺失 → 明确错误。
- 导入后由 P53 网关把 RTSP 重发布为 HLS → 分屏、录像、回放（P54/P55）全部复用。
- 外部依赖部署：WVP-GB28181-pro（SIP 信令/目录/点播/云台/回放）+ ZLMediaKit（媒体）；
  部署示例与配置见 `docs/OPERATIONS.md`（P56 小节）。无 ZLM 时适配层可安全关闭。

## 6. 前端

- **相机详情 → 视频接入 → ONVIF 接入**：设备地址/用户名/密码 → `ONVIF 探测` → 显示厂商/型号/固件/SN、
  媒体服务、profile 下拉（无 RTSP 的标灰）、脱敏 RTSP → `接入所选 profile`；并显示"上次 ONVIF 接入"。
- 侧栏新增 **「接入」** 页签（`IntegrationPanel.vue`）：
  - ONVIF 局域网发现（WS-Discovery 2s 扫描，列出 endpoint/xaddrs/scopes）；
  - GB28181 / 媒体网关流列表（app/stream、设备/通道、RTSP 脱敏地址、观看数）；
    每行选相机 → `绑定并开流`；下方已绑定列表 + 删除绑定；未配置网关时显示配置提示。
- 版本标记同步至 P56.0。

## 7. 验证

| 场景 | 结果 |
|---|---|
| ONVIF 客户端单测 | ✅ 假 SOAP 设备（校验 WS-Security digest）、匿名、错误密码 SOAP Fault、404、profile 取流失败、capabilities 回退、解析器、digest 向量、脱敏 |
| WS-Discovery | ✅ 单播 UDP 假响应器（Probe→ProbeMatches→设备解析）；无响应返回空；非法目标报错 |
| GB28181 适配单测 | ✅ 假 ZLM：去重/排序/RTSP 组装/编号解析/错误码/无效 JSON/未配置/无 RTSP base |
| API 测试 | ✅ `TestOnvifProbeAndApply`、`TestOnvifDiscoverEndpoint`、`TestGB28181AdapterFlow`、`TestGB28181NotConfigured` |
| 真实 HTTP 假设备验证 | ✅ 探测 Acme CAM-X1（2 profiles，RTSP 脱敏）；apply `sub` → `cam_006` 源=`rtsp://admin:secret@127.0.0.1:8554/onvif/sub`、stream_url=`/hls/cam_006/index.m3u8`；元数据落库并脱敏 |
| 真实 HTTP 假 ZLM | ✅ 2 条流；导入 cam_005 源=`rtsp://127.0.0.1:554/rtp/3402…001`，device/channel 解析正确；绑定列表 1 条 |
| 浏览器 E2E | ✅ 相机详情 ONVIF 探测显示设备/图片段/脱敏 RTSP；「接入」页签显示流列表并 UI 绑定 cam_006 → 已绑定（2） |
| 截图 | `docs/screenshots/p56-onvif.png`、`docs/screenshots/p56-integrations.png` |
| PostgreSQL（真实 PostGIS） | ✅ 新增 `TestPostgresWallRecordingAdapters` 覆盖 P54/P55/P56 存储方法（含 upsert、租户隔离、清理）全部通过 |
| 无 ffmpeg 模拟 CI | ✅ 全测试通过；总覆盖率 **63.8%**（门禁 62%） |
| `go test ./...` / `golangci-lint` / `pnpm typecheck,lint,build` / `make smoke` | ✅ |

## 8. 已知限制（P56.0）

- **未接物理摄像机 / 真实 WVP+ZLM**：本机用协议级假设备（ONVIF SOAP 服务、ZLMediaKit HTTP API）验证，
  真实设备型号差异（HTTP Digest、非标准命名空间、HTTPS 自签证书）可能需按厂商做小适配。
- ONVIF 仅 Profile S 基础能力（设备信息/能力/profile/取流）；未做 PTZ、事件订阅、录像回放（Profile G）、
  Profile T；未处理 HTTP Digest / WS-Addressing `Action` 头（部分设备可能要求）。
- **GB28181 信令不在平台内**：需外部 WVP/ZLMediaKit；平台不处理注册/心跳/目录/云台/回放控制；
  只按 ZLMediaKit `getMediaList` 识别已点播的流；流名编号解析按常见 20 位规则，非标准命名会留空 device_id。
- 外部网关重启/流下线后，平台不会自动重新绑定（需重新导入/点播）；未订阅 ZLM 的 hook 事件。
- 相机源（含 ONVIF 凭据）明文存于 `cameras.source_url`（数据库内）；接口输出/状态/审计已脱敏；
  尚未接入 KMS/密文字段（可随 P64 安全加固）。
- WS-Discovery 依赖 UDP 3702 组播，跨网段/被交换机拦截时不可用（可手工填 endpoint）。
- ONVIF 请求未支持代理/自定义 CA；HTTPS 自签证书设备会校验失败。
