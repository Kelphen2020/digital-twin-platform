# P57.0 变更（AI 推理接入：可运行本地推理服务 + 心跳/健康 API + provider 适配）

> 路线图 P57。对应方案 §5「AI 视频分析子系统」的**接入层**：
> 用真实可运行的推理进程替换 `services/simulator`，但仍走既有 `/api/ingest/detections` 契约，
> 因此规则引擎、事件、WebSocket、三维上图、录像回放全部自动复用。

## 1. 诚实边界（先说清楚）

- 本机没有 GPU、没有安装 torch/ultralytics，也没有模型权重文件；因此**默认后端不是训练过的
  检测模型**，而是一个基于 Pillow + numpy 的 **CPU 前景/运动检测器 `motion`（model `foreground-v1`）**：
  对连续帧做灰度差 → 连通域 → 归一化 bbox → 按宽高比映射为 `person` / `vehicle`（启发式置信度 0.62–0.92）。
- **HOSTED 可选真实模型路径**：`--backend yolo` 使用 Ultralytics YOLO（`pip install ultralytics` +
  权重文件即可），COCO 类别映射 `person→person`、`bicycle/motorcycle/car/bus/truck→vehicle`。
  代码已提供 `YoloDetector`，本机未安装依赖，未做真实权重验证（见 §8）。
- 外部 Triton/KServe/自研模型网关：平台提供 `INFERENCE_PROVIDER_URL` 健康探测 + 本服务 `/detect`
  通用 HTTP 契约作参考；未内置 Triton 协议客户端。

## 2. 本地推理服务（`services/inference/`，Python 3 标准库 + Pillow + numpy）

```
services/inference/
├── infer_service.py   # 服务：相机发现、抓帧、推理、推送、心跳、HTTP API、CLI
├── detector.py        # MotionDetector（默认，CPU 启发式） + YoloDetector（可选真实模型）
├── frames.py          # ffmpeg 单帧抓取（优先网关 HLS，其次相机源，再 lavfi 测试源）
└── tests/test_inference.py  # 21 项 unittest（无 ffmpeg 时自动 skip 相关项）
```

**运行方式**

```bash
python3 services/inference/infer_service.py \
  --api http://127.0.0.1:8080 --username admin --password Admin@123456 \
  --interval 2 --backend motion --port 18090 --cameras cam_001 --verbose
# 或一次性跑两拍（第 1 帧基线 + 第 2 帧检测）：
python3 services/inference/infer_service.py --once --cameras cam_001
```

环境变量：`INFERENCE_API / INFERENCE_USERNAME / INFERENCE_PASSWORD / INFERENCE_TOKEN /
INFERENCE_INGEST_TOKEN / INFERENCE_INTERVAL / INFERENCE_BACKEND(motion|yolo) /
INFERENCE_YOLO_WEIGHTS / INFERENCE_HTTP_PORT(18090) / INFERENCE_CAMERAS(all 或逗号列表) /
INFERENCE_FRAME_WIDTH(640) / INFERENCE_GRAB_TIMEOUT(12) / INFERENCE_MAX_DETECTIONS(3)`。

**工作循环（每 `interval` 秒）**

1. 启动时 `POST /api/auth/login` → `GET /api/cameras`，按 `--cameras` 选相机（有 `stream_url` 或 `source_url`）；
2. 逐相机抓一帧 JPEG：`stream_url=/hls/<id>/index.m3u8` 时用 `{api}/hls/...`（复用 P53 ffmpeg 网关输出），
   否则用 `source_url`（rtsp/hls/file），再否则 lavfi `testsrc2`（带随机 seek 以产生运动）；
3. 推理（每相机一个有状态的 detector；首帧仅建基线）；
4. 有检测时 `POST /api/ingest/detections`（`{camera_code, ts, detections:[{class, confidence, bbox}]}`，
   沿用既有契约；`X-Ingest-Token` 如配置）；平台规则引擎负责阈值/ROI/5s 去重 → 事件 → WS → 3D；
5. 每拍结束 `POST /api/inference/heartbeat`（服务/版本/后端/模型/相机/帧数/检测数/时延统计/最近错误）；
6. `GET /health`、`/stats` 返回快照；`POST /detect` 接受 `image/jpeg` 原始字节或
   `{"image_base64": "..."}` → `{detections, backend, model, latency_ms}`（供外部调用/测试；motion 有状态，
   首帧为基线）。

## 3. 平台侧接口（Go）

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `POST` | `/api/inference/heartbeat` | 机器通道（与 ingest 相同：配置了 `INGEST_TOKEN` 时校验 `X-Ingest-Token`） | 推理服务心跳，服务端记录 received_at/remote_addr；返回 `{ok:true, received_at}` |
| `GET` | `/api/inference/status` | `read` | `{heartbeat_present, heartbeat, stale_after_seconds, expected_classes, provider_configured, provider}`；心跳超过 `INFERENCE_STALE_SECONDS`（默认 30s）标记 `stale=true`；`provider` 是外部 provider 的 `/health` 实时探测结果 |
| `POST` | `/api/inference/probe` | `admin` | 主动探测 `INFERENCE_PROVIDER_URL` 的 `/health`；未配置 → 400 `provider_not_configured`；返回 `{provider, configured}`（不可达也是 200 + `reachable=false`） |

新增配置：`INFERENCE_PROVIDER_URL`（空=关闭健康探测）、`INFERENCE_PROVIDER_TOKEN`（Bearer）、
`INFERENCE_TIMEOUT_SECONDS`（默认 3）、`INFERENCE_STALE_SECONDS`（默认 30）。
新包 `internal/inference`：`Client.Health(ctx) → Health{reachable, endpoint, status/service/version/backend/model/cameras, latency_ms, error, checked_at}`。

## 4. 前端

侧栏「接入」页签新增 **「AI 推理服务（心跳 + 外部 provider 健康）」** 卡片（5s 轮询）：
- 心跳：服务/版本/在线或超时/心跳年龄；后端、模型、相机；帧/检测/入库批次；平均检测 ms、周期 ms；最近错误；
- 外部 provider：可达/不可达、服务/后端/模型、延迟 ms；admin 可点「探测外部推理 provider」；
- 未收到心跳时给出启动命令提示；未配置 provider 时说明心跳不需要它。
- 版本同步至 P57.0。截图：`docs/screenshots/p57-inference.png`、`p57-events.png`。

## 5. 验证（本机真实 ffmpeg + 真实 HLS 网关）

| 项 | 结果 |
|---|---|
| Python 单测 | ✅ 21 项（1 skip：本机有 ffmpeg 无法测缺失路径）：运动检测器（基线/静帧/人物/车辆/整帧过滤/上限/坏 JPEG/reset）、帧命令、真实测试源抓帧、HTTP `/health` `/detect`、假平台上的 tick→ingest→heartbeat |
| Go 单测 | ✅ `internal/inference` 客户端 4 项（可达/带 token/`/health` 后缀/HTTP 错/非法 JSON/不可达/超时/未配置不 panic） |
| API 测试 | ✅ 心跳与状态（含 stale）、ingest token 保护、provider 健康/不可达、probe 权限 |
| 实机联调 | ✅ 平台（`INFERENCE_PROVIDER_URL=http://127.0.0.1:18090`）+ 推理服务 `cam_001`（gateway HLS 帧，`interval=2s`） |
| 端到端 | ✅ 帧 → motion 检测（person/vehicle）→ `/api/ingest/detections` → 规则引擎 → 事件。实测累计 25 帧 / 49 检测 / 17 批入库 / 9 accepted（40 被 5s 去重）→ **26 条事件**（vehicle 21 / person 5） |
| 状态 API | ✅ `heartbeat_present=true`，`stale=false`，`provider_configured=true`、`provider.reachable=true`（`dtp-inference` / motion / foreground-v1） |
| 浏览器 | ✅ 「接入」卡片显示 `dtp-inference 0.1.0 · 在线 · 1.9s 前`、帧 18/检测 41/批次 14、平均检测 1.9ms、周期 52ms、provider 可达；事件流出现「人员/车辆」事件 |
| **性能基线（本机 M 系列 CPU，单路 720p HLS 帧）** | 抓帧 ~47–50ms；**检测 avg 1.76ms / p95 3.05ms**；**整周期 avg 51.4ms / p95 55.2ms**（含抓帧+检测+ingest+心跳）；从抓帧开始到 ingest 202 约 ~53ms |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、`make smoke` 263/263、CI 6 job |

## 6. 发现并修复

- 推理服务在平台重启窗口产生的 `heartbeat: HTTP 0: Connection refused` 会永久留在 `last_error`，
  导致 UI 一直显示旧错误。修复：一次「无错误周期 + 心跳成功」后清空 `last_error`；相机抓帧/检测失败
  也在后续成功帧后清除对应 camera 错误（`_record_error` 保留最近错误，cycle 干净时清空）。
- dev-guard `restart` 偶发竞态：旧 watcher 与新启动同时拉起 API（`bind: address already in use`），
  导致新环境变量未生效。验证时改用 `stop` → 清理残留 → `start`；属脚本竞态，记录于此。

## 7. 与 simulator 的关系

`services/simulator` 保留（无 ffmpeg 环境/压测/演示可用，`make sim`）；`services/inference` 是真实视频链路下的
推理进程。两者共用同一个 `/api/ingest/detections` 契约，平台侧无需切换。

## 8. 已知限制（P57.0）

- **默认 motion 后端不是训练模型**：易受光照/镜头抖动影响，无类别细粒度（只有 person/vehicle 两类启发式）；
  置信度是面积+宽高比的启发式值，不具 mAP 语义；方案 §13.2 的 mAP≥0.85 / 准确率≥90% 指标**未测**。
- **YOLO 后端未在本机验证**（无 ultralytics/torch/权重）；`pip install ultralytics` + 权重后可切 `--backend yolo`。
- 每相机每拍一次 ffmpeg 进程抓帧（~50ms），未做长连接解码/抽帧流水线；高路数需改为常驻解码/批推理。
- 推理是串行逐相机；`interval` 过小会排队（周期 ≥ 抓帧+检测之和）。
- 外部 Triton/KServe 未内置协议：仅提供通用 `/health` 探测与 `/detect` 参考契约；未实现模型管理/版本/热加载。
- 无 GPU/批处理/模型量化；未做误报治理闭反馈（见 P58）；未存检测快照图片（见 P60）。
- `POST /api/inference/heartbeat` 在未配置 `INGEST_TOKEN` 时同 ingest 一样无鉴权（本机/内网信任）。
- 心跳与统计仅在内存（重启清零），未落库/未接 Prometheus（可由后续阶段补）。
