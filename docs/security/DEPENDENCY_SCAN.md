# 依赖与漏洞扫描报告（P64.0）

- 生成时间（UTC）：2026-12-27T19:02:25Z
- 仓库：digital-twin-platform（P64.0）
- 工具链：go version go1.23.4 darwin/arm64 · node v25.8.0 · pnpm 10.32.0 · Python 3.14.2
- 扫描脚本：`scripts/dep_scan.sh`（SBOM：`scripts/sbom.sh` → `docs/security/sbom-cyclonedx.json`）

## 结果摘要

| 生态 | 工具 | 状态 | 说明 |
|---|---|---|---|
| Go（services/api） | govulncheck ./... | findings-or-error | govulncheck exit=3 |
| npm（apps/web） | pnpm audit --json | vulnerabilities={"info": 0, "low": 0, "moderate": 0, "high": 0, "critical": 1} | pnpm audit exit=1; vulnerabilities={"info": 0, "low": 0, "moderate": 0, "high": 0, "critical": 1} |
| Python（推理/模拟器/脚本） | pip-audit / pip check | clean-or-no-pip-audit | pip-audit not installed; ran pip check (exit=0); no pinned Python requirements files in repo (numpy/pillow installed in env) |

## Go：govulncheck 输出

```
=== Symbol Results ===

Vulnerability #1: GO-2026-7052
    Excessive CPU usage in ReverseProxy when forwarding many trailers in
    net/http/httputil
  More info: https://pkg.go.dev/vuln/GO-2026-7052
  Standard library
    Found in: net/http@go1.23.4
    Fixed in: net/http@go1.26.12
    Example traces found:
      #1: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.http2responseWriterState.declareTrailer
      #2: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.http2responseWriterState.declareTrailer
      #3: internal/api/compliance.go:859:16: api.statusWriter.Flush calls http.http2responseWriter.Flush, which eventually calls http.http2responseWriterState.writeChunk
      #4: internal/api/compliance.go:859:16: api.statusWriter.Flush calls http.http2responseWriter.Flush, which eventually calls http.http2responseWriterState.writeChunk

Vulnerability #2: GO-2026-7051
    Excessive CPU consumption in IDNA processing in net/http
  More info: https://pkg.go.dev/vuln/GO-2026-7051
  Standard library
    Found in: net/http@go1.23.4
    Fixed in: net/http@go1.26.12
    Example traces found:
      #1: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.Request.write
      #2: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.Request.write
      #3: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.http2authorityAddr
      #4: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.http2authorityAddr
      #5: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.idnaASCII
      #6: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do, which eventually calls http.idnaASCII

Vulnerability #3: GO-2026-7049
    HTTPS proxy HTTP/2 connection pooled under target authority in net/http
  More info: https://pkg.go.dev/vuln/GO-2026-7049
  Standard library
    Found in: net/http@go1.23.4
    Fixed in: net/http@go1.26.12
    Example traces found:
      #1: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do

Vulnerability #4: GO-2026-7039
    Small field names can pin large Content-Disposition headers in memory in
    mime/multipart
  More info: https://pkg.go.dev/vuln/GO-2026-7039
  Standard library
    Found in: mime/multipart@go1.23.4
    Fixed in: mime/multipart@go1.26.12
    Example traces found:
      #1: internal/api/oauth.go:205:44: api.Server.handleOAuthToken calls http.Request.FormValue, which eventually calls multipart.Reader.ReadForm

Vulnerability #5: GO-2026-7037
    Excessive allocations in media type parsing in net/http, net/http/httputil,
    and mime/multipart
  More info: https://pkg.go.dev/vuln/GO-2026-7037
  Standard library
    Found in: net/http@go1.23.4
    Fixed in: net/http@go1.26.12
    Example traces found:
      #1: internal/api/oauth.go:205:44: api.Server.handleOAuthToken calls http.Request.FormValue
      #2: internal/api/oauth.go:201:23: api.Server.handleOAuthToken calls http.Request.ParseForm
      #3: internal/api/oauth.go:205:44: api.Server.handleOAuthToken calls http.Request.FormValue, which eventually calls multipart.Reader.ReadForm

Vulnerability #6: GO-2026-6859
    HTTP/1 server crash due to MaxBytesReader header race in net/http
  More info: https://pkg.go.dev/vuln/GO-2026-6859
  Standard library
    Found in: net/http@go1.23.4
    Fixed in: net/http@go1.26.11
    Example traces found:
      #1: internal/store/postgres.go:58:42: store.Postgres.Close calls pgxpool.Pool.Close, which eventually calls http.CanonicalHeaderKey
      #2: internal/exports/s3.go:284:26: exports.S3Store.EnsureBucket calls http.Client.Do
      #3: internal/realtime/hub.go:97:31: realtime.Hub.ServeHTTP calls websocket.Upgrader.Upgrade, which eventually calls http.Error
      #4: internal/api/compliance.go:848:30: api.statusWriter.WriteHeader calls http.http2responseWriter.WriteHeader, which eventually calls http.Header.Del
      #5: internal/realtime/hub.go:97:31: realtime.Hub.ServeHTTP calls websocket.Upgrader.Upgrade, which calls http.Header.Get
      #6: internal/inference/client.go:93:16: inference.Client.Health calls http.Header.Set
      #7: internal/exports/s3.go:279:29: exports.S3Store.EnsureBucket calls http.NewRequest
      #8: internal/gb28181/adapter.go:97:40: gb28181.Adapter.ListStreams calls http.NewRequestWithContext
      #9: internal/api/server.go:144:16: api.Server.Handler calls http.ServeMux.HandleFunc
      #10: cmd/server/main.go:234:38: server.run calls http.Server.ListenAndServe
      #11: cmd/server/main.go:247:31: server.run calls http.Server.Shutdown
      #12: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.body.Close
      #13: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which calls http.body.Read
      #14: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.bodyEOFSignal.Close
      #15: internal/bus/bus.go:384:18: bus.jsonlDriver.ReadRange calls bufio.Scanner.Scan, which calls http.bodyEOFSignal.Read
      #16: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which eventually calls http.bodyLocked.Read
      #17: internal/xlsx/xlsx.go:367:25: xlsx.Build calls zip.Writer.Close, which eventually calls http.bufioFlushWriter.Write
      #18: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.cancelTimerBody.Close
      #19: internal/bus/bus.go:384:18: bus.jsonlDriver.ReadRange calls bufio.Scanner.Scan, which calls http.cancelTimerBody.Read
      #20: internal/xlsx/xlsx.go:367:25: xlsx.Build calls zip.Writer.Close, which eventually calls http.checkConnErrorWriter.Write
      #21: internal/xlsx/xlsx.go:367:25: xlsx.Build calls zip.Writer.Close, which eventually calls http.chunkWriter.Write
      #22: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which eventually calls http.connReader.Read
      #23: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.http2transportResponseBody.Close, which eventually calls http.expectContinueReader.Close
      #24: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which calls http.expectContinueReader.Read
      #25: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.gzipReader.Close
      #26: internal/bus/bus.go:384:18: bus.jsonlDriver.ReadRange calls bufio.Scanner.Scan, which calls http.gzipReader.Read
      #27: internal/realtime/hub.go:97:31: realtime.Hub.ServeHTTP calls websocket.Upgrader.Upgrade, which calls http.loggingConn.Close
      #28: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which eventually calls http.loggingConn.Read
      #29: internal/metrics/metrics.go:249:13: metrics.Metrics.Text calls fmt.Fprintf, which calls http.loggingConn.Write
      #30: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which calls http.maxBytesReader.Read
      #31: internal/store/postgres.go:58:42: store.Postgres.Close calls pgxpool.Pool.Close, which eventually calls http.onceCloseListener.Close
      #32: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which eventually calls http.persistConn.Read
      #33: internal/media/gateway.go:656:19: media.Gateway.GrabFrame calls exec.Cmd.Run, which eventually calls http.persistConnWriter.ReadFrom
      #34: internal/xlsx/xlsx.go:367:25: xlsx.Build calls zip.Writer.Close, which eventually calls http.persistConnWriter.Write
      #35: internal/exports/s3.go:288:2: exports.S3Store.EnsureBucket calls http.http2transportResponseBody.Close, which eventually calls http.readTrackingBody.Close
      #36: internal/gb28181/adapter.go:106:25: gb28181.Adapter.ListStreams calls io.ReadAll, which calls http.readTrackingBody.Read
      #37: internal/bus/bus.go:384:18: bus.jsonlDriver.ReadRange calls bufio.Scanner.Scan, which calls http.readWriteCloserBody.Read
      #38: internal/api/compliance.go:859:16: api.statusWriter.Flush calls http.response.Flush
      #39: internal/realtime/hub.go:97:31: realtime.Hub.ServeHTTP calls websocket.Upgrader.Upgrade, which calls http.response.Hijack
      #40: internal/media/gateway.go:656:19: media.Gateway.GrabFrame calls exec.Cmd.Run, which eventually calls http.response.ReadFrom
      #41: internal/api/compliance.go:852:34: api.statusWriter.Write calls http.response.Write
      #42: internal/api/compliance.go:848:30: api.statusWriter.WriteHeader calls http.response.WriteHeader
      #43: internal/xlsx/xlsx.go:367:25: xlsx.Build calls zip.Writer.Close, which eventually calls http.response.WriteString
      #44: internal/inference/client.go:108:27: inference.Client.Health calls http.transportReadFromServerError.Error

Vulnerability #7: GO-2026-6809
    Distrust compromised intermediate certificates in crypto/x509
  More info: https://pkg.go.dev/vuln/GO-2026-6809
  Standard library
    Found in: crypto/x509@go1.23.4
    Fixed in: crypto/x509@go1.26.10
    Example traces found:
      #1: internal/metrics/metrics.go:249:13: metrics.Metrics.Text calls fmt.Fprintf, which eventually calls x509.Certificate.Verify
```

## npm：pnpm audit 输出摘要

```json
{
  "metadata": {
    "vulnerabilities": {
      "info": 0,
      "low": 0,
      "moderate": 0,
      "high": 0,
      "critical": 1
    },
    "dependencies": 146,
    "devDependencies": 0,
    "optionalDependencies": 0,
    "totalDependencies": 146
  },
  "advisories": [
    "1253287"
  ]
}
```

## Python：pip-audit / pip check 输出

```
No broken requirements found.
```

## 说明与后续

- 报告模式：默认不阻断构建；设置 `STRICT=1` 时若有工具失败/发现漏洞则脚本退出非 0。建议 CI 定期执行本脚本并归档报告，
  或使用 Dependabot/Renovate + `govulncheck` 作为门禁。
- `govulncheck` 需联网访问 Go vulnerability DB；离线环境会失败（报告会标注 exit code），可在联网构建机/CI 运行。
- npm 生产依赖较少（vue/three/hls.js）；`pnpm audit` 需要 npm registry 可用。
- Python 侧没有锁定的 requirements 文件（推理服务依赖 numpy/pillow，由运行环境提供，见 README）；
  建议后续补充 `services/inference/requirements.txt` 并运行 `pip-audit -r`。
- SBOM 由 `scripts/sbom.sh` 生成（CycloneDX 1.5：Go modules + pnpm-lock 全量包 + Python pip freeze）；
  当前 SBOM 为本地环境快照，Python 部分随运行环境变化。
