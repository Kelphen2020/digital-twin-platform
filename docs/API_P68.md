# P68.0 三维资产管线与标定验证（GeoJSON / OBJ / CAD(简化) → glTF + 场景配置 · LOD/实例化提示 · 标定误差验证脚本与报告）

> 路线图 P68。交付：`internal/assets` 零依赖资产管线（GeoJSON/OBJ/简化 DXF → glTF 2.0 内嵌 buffer + LOD/实例化提示）、
> 场景资产与场景配置 API（multipart 上传、glTF 公共读取、apply/transform、删除）、`/api/site` 自动合并已应用资产（现有 3D 场景直接加载）、
> 「三维资产」面板、标定误差验证脚本 `scripts/calibration_validate.py` + 共享用例 + Go 回归 + 报告 `docs/CALIBRATION_REPORT.md`、样例与测试。

## 1. 资产管线（`internal/assets`）

| 源格式 | 支持范围 | 转换规则 |
|---|---|---|
| **GeoJSON**（`geojson`/`json`） | `FeatureCollection` / 单 Geometry；`Polygon`（取外环，忽略孔洞并计数）/`MultiPolygon`；`Point/LineString` 等跳过 | 每个 Feature → 一个 node/网格：外环按逆时针（自动修正）拉伸为封闭棱柱（墙 + 顶/底盖）；高度：`properties.height`（或 `elevation`）→ `properties.levels|floors × 3.2` → `default_height`（默认 10，0.5–500 夹取）；`properties.base/base_z` 基座；`name`←name/title/id（缺省 feature-N）；`kind`←kind/category/type ← 请求 kind。**坐标**：在站点原点 ±1° 内的经纬度自动按 WGS84→ENU 等距近似（`x=(lng-lng0)·cos(lat0)·111320`，`y=(lat-lat0)·110540`），否则视为本地 ENU 米；`CoordinateMode` 可强制 `wgs84|local`。 |
| **OBJ**（`obj`） | `v`、`f`（三角/四边/多边形扇形三角化；`v/vt/vn`、`v//vn`、负相对索引）；`o`/`g` 分组；忽略 `vt/vn/usemtl/mtllib` 等 | 顶点坐标**直接作为 glTF/three 坐标**（x=东、y=上、z=南）；每组 → 一个 node；法线按面重算（平面着色）；每组 1 个材质。 |
| **CAD 简化 DXF**（`cad`/`dxf`） | 仅 `ENTITIES` 中**闭合** `LWPOLYLINE`（70 标志位）与 `POLYLINE`+`VERTEX`+`SEQEND` 的环 | 2D 顶点按 ENU 米（x 东、y 北），`elevation`（组码 38）+ 基座为底，拉伸高度 = `layer_heights[layer]` 或 `default_height`；`layer` → kind；开放折线/其他实体（LINE/ARC/TEXT）跳过并计数。 |
| 其他 | — | 400 `unsupported asset format`（STL/IFC/STEP/DWG 等不支持） |

**glTF 2.0 输出**（`buildGLTF`）：单 buffer（`data:application/octet-stream;base64` 内嵌）、`asset.version=2.0`、`scenes[0].nodes`、每对象一个 `mesh`/`node`（`node.extras`: kind/height/layer/feature_index）、POSITION（含 min/max）/NORMAL（单位法线）/indices（≤65535 顶点用 uint16，否则 uint32）、1 个 PBR 材质（`baseColorFactor` 灰蓝、metallic 0、roughness 0.82、doubleSided）、非索引三角形汤但 index 顺序列出（`mode=4`）。前端现有 `GLTFLoader.loadAsync(url)` 可直接加载（实机 3 个资产请求成功、0 运行时异常）。

**LOD / 实例化提示**（存于资产与 `/api/scene/config`，**建议性**，当前渲染器只加载完整几何）：
- `lod_hints`：`{strategy:"distance", source_format, levels:[{level:0,max_distance_m:150,detail:"full",nodes,triangles},{level:1,max_distance_m:450,detail:"box_proxy",nodes,estimated_triangles:nodes×12},{level:2,max_distance_m:1200,detail:"bounds_box",nodes:1,estimated_triangles:12}], note}`；
- `instancing_hints`：按几何签名 `kind-顶点数-三角形数[-h高度]` 分组，组内 ≥2 → `recommended:true` + `groups:[{signature,count,parts(≤8),suggestion:"InstancedMesh…"}]`；否则 `recommended:false`。样例 GeoJSON 两栋同高同形楼 → 推荐 2 实例组。

**限制/错误**：无几何/无三角/无支持实体/格式不支持/超大 → 400；`Import` 上限 16MiB（API 上传 8MiB/请求 12MiB）。

## 2. 数据模型（迁移 `032_p68_scene_assets.sql`）

`scene_assets`：`id(ast_… PK), tenant_id, name, kind(building|site|prop|floor|other), source_format(geojson|obj|cad), filename, size_bytes,
gltf bytea, gltf_size_bytes, object_count, vertex_count, triangle_count, bounds jsonb, lod_hints jsonb, instancing_hints jsonb, metadata jsonb,
applied bool, transform jsonb, created_by, created_at, updated_at`；索引 `(tenant_id, created_at desc)`；租户删除清理。
Store：`CreateSceneAsset / GetSceneAsset(含 gltf) / ListSceneAssets(不含 gltf，新→旧) / UpdateSceneAsset(applied/transform/name/kind) / DeleteSceneAsset`（内存 + PostgreSQL）。

## 3. API

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| `POST` | `/api/scene/assets` | admin | **multipart**（`file` 必需；`name/kind/format/default_height/layer_heights(JSON)/apply`）或 **JSON** `{name,kind,format,content|data_base64,filename,default_height,layer_heights,apply}`；`name` 缺省取文件名；`format` 缺省按扩展名推断（.geojson/.json→geojson，.obj→obj，.dxf→cad）；成功 201 `{item(元数据), gltf_url, hints}`，审计 `scene.asset.import` |
| `GET` | `/api/scene/assets` | read | `{items,total}`（元数据，无 gltf，新→旧） |
| `GET` | `/api/scene/assets/{id}` | read | `{item, gltf_url}`；404 |
| `GET` | `/api/scene/assets/{id}/model.gltf?tenant=` | **公开**（同 /models/site.gltf） | `model/gltf+json`，`Content-Disposition: inline; filename="<id>.gltf"`，`Cache-Control: public, max-age=60`；GLTFLoader 不能带 Authorization → 通过 `?tenant=` 指定租户（缺省 default）；未鉴权（与静态模型同级） |
| `POST` | `/api/scene/assets/{id}/apply` | admin | `{applied?:bool(默认 true), transform?:{x?,y?,z?,rotation_y?,scale?(0,100]}}`；更新 applied/transform；审计 `scene.asset.apply` / `scene.asset.unapply`；返回 `{item, site_models}` |
| `DELETE` | `/api/scene/assets/{id}` | admin | 删除（后续 `/api/site` 不再包含）；审计 `scene.asset.delete` |
| `GET` | `/api/scene/config` | read | `{site(含已应用资产 models), assets, hints:[{asset_id,name,applied,lod_hints,instancing_hints}], applied_count, conventions{coords,geojson,obj,cad,lod,instancing}}` |
| `GET` | `/api/site` | read | **已修改**：`s.site` + 当前租户 `applied=true` 的资产追加为 `SiteModel{ID,Name,Format:"gltf",URL:"/api/scene/assets/<id>/model.gltf?tenant=<tenant>",Transform}`；无资产时与原来一致（smoke 兼容） |

- 安全：写操作 admin；读 read + 租户隔离；`model.gltf` 公开按 ID+tenant（同静态 site.gltf 的信任模型，ID 不可枚举猜测成本低但非秘密）；上传大小/格式/字段校验；审计 import/apply/unapply/delete。
- 测试：`internal/assets`（GeoJSON 本地/WGS84、OBJ 相对索引/四边形/分组、DXF LWPOLYLINE/POLYLINE/开放跳过、glTF 结构/缓冲/索引/法线非 NaN、LOD/实例化、错误与上限）；`TestSceneAssetPipelineAPI`（multipart+JSON 三格式、公开 glTF、`/api/site` 合并/取消/删除、transform、校验、权限、审计）；`TestPostgresSceneAssets`（gltf bytea/JSONB/排序/更新保留 gltf/租户隔离；全 PG 套件×2）。

## 4. 前端「三维资产」面板

- 侧栏新增「资产」（`assets`；移动抽屉「三维资产」）；组件 `SceneAssetsPanel.vue`：
  - **导入**（admin）：文件选择（accept `.geojson,.json,.obj,.dxf`）、名称、kind、默认高度、图层高度 JSON、导入后立即应用；提交 multipart → toast（对象/三角形/glTF KB）→ 刷新；
  - **场景配置摘要**：`/api/scene/config` 模型数/已应用数/模型名列表、坐标与格式约定标签；
  - **资产列表**：名称、源格式/kind/已应用徽章、对象/三角形/顶点/源大小/glTF 大小、ENU 包围盒、LOD 级别（L0/L1/L2 距离与 detail）、实例化建议与实例组、创建信息、变换；按钮「查看 glTF」（新标签公开 URL）、「应用到场景/取消应用」、「删除」；
  - 已应用资产自动进入 `/api/site` —— **刷新页面后 3D 场景加载**（`GLTFLoader`；单个失败不影响程序化建筑）；限制/格式约定提示 + 标定报告指引。
- 标题/版本 P68.0（index/package/TopBar/LoginView）；移动端沿用 P66 布局（mobile_check 泛化版本校验 P66+ 保持通过）。
- 截图：`docs/screenshots/p68-assets.png`（3D 场景 + 资产面板导入区）、`p68-assets-list.png`（资产列表/LOD/实例化/已应用）、`p68-scene.png`（已应用 3 个导入资产的 3D 场景；导入棱柱与原始园区建筑同时可见）。

## 5. 标定误差验证（脚本 + 共享用例 + Go 回归 + 报告）

- **用例** `docs/examples/calibration_cases.json`（默认阈值 rmse_m=1.0、max_m=2.5、p95_m=2.0；每用例可覆盖）：
  - `cam001-clean`：5 个精确控制点（单应生成）→ 阈值 0.2/0.4/0.4；
  - `cam002-noisy`：5 个带 ±0.2m 噪声点 → 阈值 0.6/1.2/1.0；
  - `cam003-outlier`：1 点 +9m 离群 → **`expect_fail:true` 负向对照**（仅当超阈值才 PASS）；
  - `cam002-stored-matrix`：给出 `matrix`（不重新求解）验证已存标定矩阵 → 阈值 0.05/0.1/0.1。
- **脚本** `scripts/calibration_validate.py`：纯标准库；按与 `internal/calib.Solve` 相同的最小二乘 DLT 正规方程求解（或使用 case.matrix），像素→世界 ENU 投影残差 → RMSE/Max/P95 → 与阈值比较；`expect_fail` 语义；`--out` 生成 Markdown 报告；`--json-out` 机器可读；`--api/--token` 追加实机相机标定状态（读取 `/api/cameras` 的 `calibration.rmse/max_residual/points_count/solved_at`，阈值 PASS/WARN/未标定）；`--check` 时非 PASS 退出 1。
- **Go 回归** `internal/calib/validation_test.go`：读取同一 cases 文件；无 `matrix` 用 `Solve`、有则直接用；用 `Project` 计算残差；断言每用例阈值/负向对照、clean rmse<0.05、noisy∈(0.02,0.6]、outlier>1.0；`go test ./internal/calib/`。
- **报告** `docs/CALIBRATION_REPORT.md`（实机生成，含脚本结果 + 当前 API 相机标定状态）：
  - 合成 4 用例全部符合预期：`cam001-clean` RMSE 0.000m；`cam002-noisy` RMSE 0.118m / Max 0.167m；`cam003-outlier` RMSE 2.687m / Max 3.160m（负向对照 PASS）；`cam002-stored-matrix` 0.000m；
  - 实机相机（已用 `/api/calibration/solve` + `PUT /api/cameras/{id}/calibration` 写入）：**CAM-001** RMSE 0.0001m（5 点，PASS）；**CAM-002** RMSE 0.1181m / Max 0.1671m（5 点，PASS）；CAM-003..006 未标定；`GET /api/cameras` 中 CAM-001 详情显示「已标定 · RMSE 0.00 m · 5 点」。
- CI：`simulator + scripts lint` job 新增 `python3 scripts/calibration_validate.py --cases docs/examples/calibration_cases.json --check`（无 API）；`go test` 覆盖 Go 回归。
- 局限：用例为合成/单应生成（非现场实测）；误差阈值启发式；脚本与 Go 求解器为两份实现（以同一 cases 交叉验证）；仅平面单应（地面 z=0；不评估高度/畸变/镜头畸变）；实机状态只读已存 rmse/max（不重新求解点）；报告需手动重新生成；未在 UI 自动展示报告（链接到 docs 文件）。

## 6. 实机验证汇总（P68）

| 项 | 结果 |
|---|---|
| 资产导入 | 4 个样例：GeoJSON 3 对象/36 三角形/`instancing recommended=true`（2 组同高同形）；OBJ 1/12；DXF 2 对象/24 三角形/max_z=22（layer_heights BUILDING=22,SHED=6）；WGS84 样例 `coordinate_mode=wgs84`、1 对象（≈19×22m） |
| 场景合并 | apply 2 个 + 通过 UI 应用 DXF → `/api/site` models = 园区总览模型 + 厂房轮廓 + 仓库模型 + 园区楼宇（4）；`/api/scene/config` applied_count=3、assets=4、hints=4 |
| 浏览器 | 资产页 4 卡、导入表单/场景摘要（4 模型/3 已应用）；UI「应用到场景」→ toast + 徽章已应用；刷新后 `model.gltf` 请求 3 个、canvas 存在、运行时异常 0；截图 3 张 |
| 标定 | 实机 solve/PUT：CAM-001 rmse≈0.0001m；CAM-002 rmse≈0.118m；报告 PASS；Go 回归 4 用例 PASS；脚本输出 PASS；CAM-001 场景详情显示已标定 |
| 回归 | `go test ./...`、`golangci-lint`、`pnpm typecheck/lint/build`、inference tests、`make smoke` 263、CI 7 job、CI 无 ffmpeg 覆盖率 ≥62% |

## 7. 已知限制（P68.0）

- 导入仅覆盖：GeoJSON Polygon/MultiPolygon（孔洞忽略）、OBJ v/f（无 UV/贴图/材质/法线保留）、DXF 闭合 LWPOLYLINE/POLYLINE；**不支持 STL/IFC/STEP/DWG/glTF 直接上传/3D Tiles**；CAD 无图层颜色/文字/门窗/真实高度语义；单位假定米、无自动缩放/旋转纠正；GeoJSON WGS84 仅局部等距近似（非严格投影/椭球）；多边形盖板扇形三角化对凹多边形可能不正确（样例为凸多边形）；无三角化改进（ear clipping）。
- 渲染：glTF 为单材质纯色、无纹理/UV/法线贴图/Draco/KTX2；无网格简化/减面、无自动 LOD 切换（hints 仅建议，GLTFLoader 始终加载完整几何）；无自动 InstancedMesh（hints 仅建议）；无碰撞检测/贴地/自动避让；导入资产与程序化建筑可能重叠；大文件同步转换占用请求（无异步任务/队列/进度）。
- 存储/安全：glTF bytes 存 DB bytea（内嵌 base64 体积约 +33%）；无资产版本/历史/审批/配额；仅删除或租户删除清理；公开 `model.gltf` 端点（同静态模型信任模型）按 ID+tenant 可读，无签名/短期令牌；上传仅按扩展名/格式字段+解析校验（非病毒扫描）；资产/场景为全局站点 + 租户 applied 资产混合（多租户共享底图 site.gltf 的既有模型）；`transform` 仅 API 可改，UI 只有应用/取消（未做变换编辑 UI）；无场景配置持久化覆盖（除 applied/transform）。
- 标定：验证用例合成、非实拍；阈值/权重启发式；仅单应地面平面（不含 z 高度、镜头畸变、时间同步、大视场误差）；`script` 与 Go 两套 DLT 实现（同一 cases 交叉验证，未从脚本调用 Go）；实机状态只是已存指标（不重新投影）；报告手动生成、未自动随标定变更刷新；仅 CAM-001/002 实机标定，其余未标定；无标定版本/回滚/操作审计查看（既有 `camera.calibration.solve/put` 审计保留）。
