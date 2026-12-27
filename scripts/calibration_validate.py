#!/usr/bin/env python3
"""P68.0 — calibration error validation script & report generator.

Reads a JSON file of pixel↔world control points per camera, solves the same
least-squares DLT homography as `internal/calib` (or uses a supplied stored
matrix), projects the control pixels back to world ENU metres and reports
per-point residuals, RMSE / max / p95 against per-case thresholds. Cases with
`expect_fail: true` are negative controls: they pass only if the threshold
check catches them.

Optionally reads live camera calibrations from a running API (--api/--token) and
adds a "live calibration status" section (stored rmse / max_residual / points).

Usage:
  python3 scripts/calibration_validate.py \
      --cases docs/examples/calibration_cases.json \
      --out docs/CALIBRATION_REPORT.md \
      [--api http://127.0.0.1:8080 --token "$TOKEN"] [--check]
"""
import argparse
import datetime
import json
import math
import sys
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_CASES = ROOT / "docs/examples/calibration_cases.json"
DEFAULT_THRESHOLDS = {"rmse_m": 1.0, "max_m": 2.5, "p95_m": 2.0}


def solve_homography(points):
    """Least-squares DLT: pixel→world, h33 fixed to 1 (mirrors internal/calib.Solve)."""
    if len(points) < 4:
        raise ValueError("at least 4 control points are required")
    ata = [[0.0] * 8 for _ in range(8)]
    atb = [0.0] * 8

    def accumulate(row, target):
        for i in range(8):
            if row[i] == 0.0:
                continue
            atb[i] += row[i] * target
            for j in range(8):
                ata[i][j] += row[i] * row[j]

    for p in points:
        px, py, x, y = float(p["px"]), float(p["py"]), float(p["x"]), float(p["y"])
        accumulate([px, py, 1.0, 0.0, 0.0, 0.0, -px * x, -py * x], x)
        accumulate([0.0, 0.0, 0.0, px, py, 1.0, -px * y, -py * y], y)
    n = 8
    for col in range(n):
        pivot = max(range(col, n), key=lambda r: abs(ata[r][col]))
        if abs(ata[pivot][col]) < 1e-12:
            raise ValueError("calibration points are degenerate")
        if pivot != col:
            ata[col], ata[pivot] = ata[pivot], ata[col]
            atb[col], atb[pivot] = atb[pivot], atb[col]
        div = ata[col][col]
        for j in range(col, n):
            ata[col][j] /= div
        atb[col] /= div
        for r in range(n):
            if r == col:
                continue
            factor = ata[r][col]
            if factor == 0.0:
                continue
            for j in range(col, n):
                ata[r][j] -= factor * ata[col][j]
            atb[r] -= factor * atb[col]
    h = atb
    return [[h[0], h[1], h[2]], [h[3], h[4], h[5]], [h[6], h[7], 1.0]]


def project(matrix, px, py):
    w = matrix[2][0] * px + matrix[2][1] * py + matrix[2][2]
    if abs(w) < 1e-12:
        return None
    return ((matrix[0][0] * px + matrix[0][1] * py + matrix[0][2]) / w,
            (matrix[1][0] * px + matrix[1][1] * py + matrix[1][2]) / w)


def percentile(values, fraction):
    if not values:
        return 0.0
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, math.ceil(fraction * len(ordered)) - 1))
    return ordered[index]


def evaluate_case(case, default_thresholds):
    points = case.get("points", [])
    thresholds = dict(DEFAULT_THRESHOLDS)
    thresholds.update(default_thresholds or {})
    thresholds.update(case.get("thresholds", {}))
    stored = case.get("matrix")
    if stored:
        matrix = [[float(v) for v in row] for row in stored]
        source = "stored-matrix"
    else:
        matrix = solve_homography(points)
        source = "solved-dlt"
    residuals = []
    details = []
    for point in points:
        projected = project(matrix, float(point["px"]), float(point["py"]))
        if projected is None:
            raise ValueError("projection unavailable (degenerate matrix)")
        dx = projected[0] - float(point["x"])
        dy = projected[1] - float(point["y"])
        residual = math.hypot(dx, dy)
        residuals.append(residual)
        details.append({"px": point["px"], "py": point["py"], "x": point["x"], "y": point["y"],
                        "proj_x": round(projected[0], 4), "proj_y": round(projected[1], 4),
                        "dx": round(dx, 4), "dy": round(dy, 4), "residual": round(residual, 4)})
    rmse = math.sqrt(sum(r * r for r in residuals) / len(residuals))
    max_residual = max(residuals)
    p95 = percentile(residuals, 0.95)
    within = rmse <= thresholds["rmse_m"] and max_residual <= thresholds["max_m"] and p95 <= thresholds["p95_m"]
    expect_fail = bool(case.get("expect_fail"))
    # A negative-control case passes when the threshold check correctly fails.
    status = "PASS" if (within != expect_fail) else "FAIL"
    if expect_fail and not within:
        note = "negative control: exceeded thresholds as expected"
    elif expect_fail and within:
        note = "negative control NOT caught (thresholds too loose?)"
    else:
        note = "within thresholds"
    return {
        "id": case.get("id", ""), "camera_id": case.get("camera_id", ""), "camera_code": case.get("camera_code", ""),
        "description": case.get("description", ""), "source": source, "points": len(points),
        "thresholds": thresholds, "rmse": round(rmse, 4), "max": round(max_residual, 4), "p95": round(p95, 4),
        "within_thresholds": within, "expect_fail": expect_fail, "status": status, "note": note,
        "matrix": matrix, "details": details,
    }


def fetch_live_calibration(api, token, timeout=10):
    request = urllib.request.Request(api.rstrip("/") + "/api/cameras", headers={"Authorization": "Bearer " + token})
    with urllib.request.urlopen(request, timeout=timeout) as response:
        data = json.load(response)
    rows = []
    for camera in data.get("items", []):
        calibration = camera.get("calibration") or None
        if not calibration:
            rows.append({"camera_id": camera.get("id"), "code": camera.get("code"), "name": camera.get("name"),
                         "calibrated": False, "status": "未标定"})
            continue
        rmse = float(calibration.get("rmse", 0))
        maximum = float(calibration.get("max_residual", 0))
        ok = rmse <= DEFAULT_THRESHOLDS["rmse_m"] and maximum <= DEFAULT_THRESHOLDS["max_m"]
        rows.append({
            "camera_id": camera.get("id"), "code": camera.get("code"), "name": camera.get("name"),
            "calibrated": True, "rmse": round(rmse, 4), "max_residual": round(maximum, 4),
            "points_count": calibration.get("points_count", 0), "solved_at": calibration.get("solved_at", ""),
            "status": "PASS" if ok else "WARN (over threshold)",
        })
    return rows


def build_report(cases_doc, results, live_rows, cases_path, api_used):
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    defaults = dict(DEFAULT_THRESHOLDS)
    defaults.update(cases_doc.get("defaults", {}).get("thresholds", {}))
    overall = "PASS" if all(r["status"] == "PASS" for r in results) else "FAIL"
    lines = []
    lines.append("# 标定误差验证报告（P68.0）")
    lines.append("")
    lines.append(f"- 生成时间（UTC）：{now}")
    lines.append(f"- 输入控制点：`{cases_path}`")
    lines.append(f"- 默认阈值：RMSE ≤ {defaults['rmse_m']} m · Max ≤ {defaults['max_m']} m · P95 ≤ {defaults['p95_m']} m（各用例可覆盖）")
    lines.append("- 方法：最小二乘 DLT 单应求解（与 `internal/calib.Solve` 相同的正规方程；h33=1），像素→世界 ENU 投影残差（米）；"
                 "若用例给出 `matrix` 则直接验证已存矩阵（不重新求解）。`expect_fail=true` 为负向对照：仅当确实超阈值才判 PASS。")
    lines.append(f"- 总体结论：**{overall}**（{sum(1 for r in results if r['status']=='PASS')}/{len(results)} 用例符合预期）")
    lines.append("")
    lines.append("## 1. 控制点残差汇总")
    lines.append("")
    lines.append("| 用例 | 相机 | 点数 | 来源 | RMSE(m) | Max(m) | P95(m) | 阈值(rmse/max/p95) | 预期 | 结论 |")
    lines.append("|---|---|---|---|---|---|---|---|---|---|")
    for r in results:
        t = r["thresholds"]
        expect = "FAIL(负向对照)" if r["expect_fail"] else "PASS"
        lines.append(f"| {r['id']} | {r['camera_code'] or r['camera_id']} | {r['points']} | {r['source']} | {r['rmse']:.3f} | {r['max']:.3f} | {r['p95']:.3f} | "
                     f"{t['rmse_m']}/{t['max_m']}/{t['p95_m']} | {expect} | **{r['status']}** |")
    lines.append("")
    for r in results:
        lines.append(f"### {r['id']} · {r['camera_code']} — {r['status']}")
        lines.append("")
        lines.append(f"{r['description']} · {r['note']}")
        lines.append("")
        lines.append("| px | py | 真值 x | 真值 y | 投影 x | 投影 y | dx | dy | 残差(m) |")
        lines.append("|---|---|---|---|---|---|---|---|---|")
        for d in r["details"]:
            lines.append(f"| {d['px']} | {d['py']} | {d['x']} | {d['y']} | {d['proj_x']} | {d['proj_y']} | {d['dx']} | {d['dy']} | {d['residual']:.3f} |")
        lines.append("")
    lines.append("## 2. 实机相机标定状态（API）")
    lines.append("")
    if not api_used:
        lines.append("未提供 `--api/--token`，跳过实机相机标定状态。")
    elif not live_rows:
        lines.append("API 未返回相机。")
    else:
        lines.append("| 相机 | 名称 | 状态 | RMSE(m) | Max(m) | 点数 | 求解时间 |")
        lines.append("|---|---|---|---|---|---|---|")
        for row in live_rows:
            if row["calibrated"]:
                lines.append(f"| {row['code']} | {row['name']} | {row['status']} | {row['rmse']:.3f} | {row['max_residual']:.3f} | {row['points_count']} | {row['solved_at']} |")
            else:
                lines.append(f"| {row['code']} | {row['name']} | {row['status']} | — | — | — | — |")
        lines.append("")
        lines.append(f"阈值：RMSE ≤ {DEFAULT_THRESHOLDS['rmse_m']} m 且 Max ≤ {DEFAULT_THRESHOLDS['max_m']} m；`未标定` 相机不计入失败，但建议按需标定。")
    lines.append("")
    lines.append("## 3. 复现与回归")
    lines.append("")
    lines.append("```bash")
    lines.append("python3 scripts/calibration_validate.py \\")
    lines.append("  --cases docs/examples/calibration_cases.json \\")
    lines.append("  --out docs/CALIBRATION_REPORT.md \\")
    lines.append("  --api http://127.0.0.1:8080 --token \"$TOKEN\"")
    lines.append("# Go 侧使用同一 cases 文件做回归：go test ./internal/calib/ -run TestCalibrationCasesRegression -v")
    lines.append("```")
    lines.append("")
    lines.append("说明：脚本与 Go 求解器使用相同的 DLT 正规方程；脚本在 CI 中运行（不含 `--api`），Go 回归测试读取同一 "
                 "`docs/examples/calibration_cases.json` 断言各用例误差阈值与负向对照。")
    lines.append("")
    return "\n".join(lines), overall


def main():
    parser = argparse.ArgumentParser(description="P68 calibration error validation")
    parser.add_argument("--cases", default=str(DEFAULT_CASES))
    parser.add_argument("--out", default="", help="write markdown report to this path")
    parser.add_argument("--json-out", default="", help="optional machine-readable JSON output")
    parser.add_argument("--api", default="", help="API base URL for live camera calibration status")
    parser.add_argument("--token", default="", help="bearer token for --api")
    parser.add_argument("--check", action="store_true", help="exit non-zero if any case does not match expectations")
    args = parser.parse_args()

    cases_doc = json.loads(Path(args.cases).read_text(encoding="utf-8"))
    default_thresholds = cases_doc.get("defaults", {}).get("thresholds", {})
    results = []
    for case in cases_doc.get("cases", []):
        try:
            results.append(evaluate_case(case, default_thresholds))
        except Exception as exc:  # noqa: BLE001 - report failures instead of crashing
            results.append({"id": case.get("id", "?"), "camera_id": case.get("camera_id", ""), "camera_code": case.get("camera_code", ""),
                            "description": case.get("description", ""), "source": "error", "points": len(case.get("points", [])),
                            "thresholds": dict(DEFAULT_THRESHOLDS), "rmse": 0, "max": 0, "p95": 0, "within_thresholds": False,
                            "expect_fail": bool(case.get("expect_fail")), "status": "FAIL", "note": f"error: {exc}",
                            "matrix": None, "details": []})
    live_rows = []
    if args.api and args.token:
        live_rows = fetch_live_calibration(args.api, args.token)
    report, overall = build_report(cases_doc, results, live_rows, args.cases, bool(args.api and args.token))
    if args.out:
        out_path = Path(args.out)
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(report, encoding="utf-8")
        print(f"report written: {out_path}")
    if args.json_out:
        Path(args.json_out).write_text(json.dumps({"overall": overall, "results": results, "live": live_rows}, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"calibration validation: {overall} ({sum(1 for r in results if r['status'] == 'PASS')}/{len(results)} cases as expected)")
    for r in results:
        print(f"  {r['id']:<22} {r['status']:<4} rmse={r['rmse']:.3f}m max={r['max']:.3f}m p95={r['p95']:.3f}m ({r['source']})")
    if live_rows:
        for row in live_rows:
            if row["calibrated"]:
                print(f"  live {row['code']}: rmse={row['rmse']}m max={row['max_residual']}m points={row['points_count']} -> {row['status']}")
            else:
                print(f"  live {row['code']}: {row['status']}")
    if args.check and overall != "PASS":
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
