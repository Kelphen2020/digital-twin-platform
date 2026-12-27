# 一页速查卡（P69.0）

**地址**：Web `http://127.0.0.1:5173` · API `http://127.0.0.1:8080` · Prometheus `:9090`（K8s/obs）· Grafana `:3000` · Alertmanager `:9093`
**账号**：`admin/Admin@123456`（管理员）· `operator/Operator@123`（值班员：东门/停车场）· `viewer/Viewer@123`（只读）—— **生产必须改**

| 我想… | 去哪里 |
|---|---|
| 看实时告警/确认/关闭/派单/标记误报 | 事件流 → 点事件 → 事件详情动作按钮；或事件流条目直接「确认」 |
| 看某相机视频 | 3D 场景点相机 → 相机详情（实时视频/录像/视频接入/规则/标定）；手机：底部「视频」 |
| 回放事件前后录像 | 事件详情 → 录像回放（时间轴/倍速/逐帧） |
| 多路监控/轮巡 | 巡逻 → 1/4/9/16 分屏 / 保存预设 / 大屏 |
| 查事件/以图搜图/自然语言搜 | 检索 → 结构化筛选 / 以图搜图 / 自然语言检索（如 `最近2小时 严重 蓝色车辆`） |
| AI 复核事件 | 事件详情 → VLM 智能复核 → AI 复核（只给建议，不改状态） |
| 看设备健康 | 运维（在线率/图像质量诊断/录像完整性/维保/工单） |
| 导出周报 xlsx / 定时推送 | 报表（类型+时间→导出；定时计划；立即生成并推送；投递记录下载） |
| 误报率高怎么办 | 治理 → 查看误报率/建议阈值 → 一键应用；事件可转待复核/标记误报 |
| 自动处置流程 | 预案（JSON DAG：通知/派单/Webhook/录像/巡检；触发条件；运行历史） |
| 第三方系统对接 | 第三方：OAuth 客户端（`POST /oauth/token` → `/api/open/v1/*`）；适配器（HMAC 签名 Webhook；测试投递/投递记录） |
| 安全/审计/水印/脱敏 | 合规；顶栏「截屏留痕」；审计/审计导出；设置→通知 |
| 看告警是否送达 | 合规「Alertmanager 通知闭环」；通知日志 `GET /api/notifications`；`alert.webhook` 审计 |
| 导入 3D 资产/标定 | 资产（GeoJSON/OBJ/DXF→glTF；应用后刷新场景）；标定验证 `python3 scripts/calibration_validate.py --check`，报告 `docs/CALIBRATION_REPORT.md` |
| 手机使用 | 同地址 → 底部 概览/事件/视频/菜单；全屏事件处置；抽屉含全部功能/截屏留痕/退出 |

**常用命令**：`make dev-guard`（API+Web）· `make sim` · `make smoke`（263 项）· `make test` · `make load QPS=100 DURATION=5` · `make k8s-render` / `k8s-deploy` / `k8s-status` / `k8s-smoke` / `k8s-down` · `python3 scripts/final_acceptance.sh`

**关键环境变量**：`DATABASE_URL`、`JWT_SECRET`、`INGEST_TOKEN`、`ALERT_WEBHOOK_TOKEN`、`VLM_PROVIDER/VLM_BASE_URL/VLM_API_KEY/VLM_MODEL`、`LOG_*`、`AUDIT_RETENTION_DAYS=180`、`AUDIT_RETENTION_INTERVAL_SECONDS=21600`、`SITE_CONFIG_FILE`、`EXPORT_S3_*`

**出问题先看**：API `/api/health`、`data/logs/api.log`（JSON 行含 request_id）、`/api/media/status`、`/api/inference/status`、`/api/notifications`、投递记录、`docs/OPERATIONS.md` 排障；K8s：`kubectl -n dtp get pods,jobs,hpa,pdb` + `docs/DEPLOY_K8S.md`。
