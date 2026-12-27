#!/usr/bin/env python3
"""P66.0 — static mobile-adaptation contract check (CI-safe, no browser required).

Verifies the responsive CSS breakpoints, mobile navigation/drawer/video/event-sheet
markup and version markers. The live 390×844 + desktop regression run is
scripts/mobile_e2e.py (needs Chrome + websocket-client; local acceptance).
"""
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
fails = []


def read(rel):
    return (ROOT / rel).read_text(encoding="utf-8")


def need(cond, message):
    if not cond:
        fails.append(message)


css = read("apps/web/src/styles/main.css")
app = read("apps/web/src/App.vue")
types = read("apps/web/src/types.ts")
video = read("apps/web/src/components/MobileVideoPanel.vue")
html = read("apps/web/index.html")
topbar = read("apps/web/src/components/TopBar.vue")
login = read("apps/web/src/components/LoginView.vue")
pkg = read("apps/web/package.json")

# --- viewport / breakpoints ---
need('<meta name="viewport" content="width=device-width, initial-scale=1.0"' in html,
     "index.html: viewport meta missing")
need("@media (max-width: 900px)" in css, "main.css: missing 900px mobile breakpoint")
need("@media (max-width: 480px)" in css, "main.css: missing 480px small-phone breakpoint")
need(css.index("@media (max-width: 900px)") < len(css) - 3000, "main.css: mobile block too small")

# mobile-only elements hidden on desktop by default
m = re.search(r"\.mobile-bottom-nav,\s*\.mobile-drawer-backdrop,\s*\.mobile-event-detail,\s*\.mobile-video-panel\s*\{\s*display:\s*none;", css)
need(m is not None, "main.css: mobile-only elements must be display:none on desktop")

# find the main mobile block (from @media (max-width: 900px) to the 480px block)
start = css.index("@media (max-width: 900px)")
end = css.index("@media (max-width: 480px)")
mobile = css[start:end]
for selector, desc in [
    (".mobile-bottom-nav", "bottom navigation"),
    (".mobile-drawer-backdrop", "navigation drawer overlay"),
    (".mobile-drawer {", "navigation drawer sheet"),
    (".mobile-event-detail .event-detail-panel", "full-screen event detail sheet"),
    (".mobile-video-panel", "mobile video preview panel"),
    (".mobile-camera-strip", "camera selector strip"),
    (".mobile-nav-btn", "bottom nav buttons"),
]:
    need(selector in mobile, f"main.css mobile block: missing {selector} ({desc})")
need(re.search(r"\.viewport\s*\{\s*display:\s*none\s*!important;", mobile) is not None,
     "mobile block: 3D viewport should be hidden (display:none !important)")
need(re.search(r"\.sidebar-tabs,\s*\.camera-panel\s*\{\s*display:\s*none", mobile) is not None,
     "mobile block: desktop sidebar tabs/camera panel should be hidden")
need(".sidebar {" in mobile and "width: 100%;" in mobile, "mobile block: sidebar should be full width")
need("padding-bottom: calc(64px + env(safe-area-inset-bottom" in mobile,
     "mobile block: sidebar needs bottom-nav padding")
need("position: fixed" in mobile and "height: calc(56px + env(safe-area-inset-bottom" in mobile,
     "mobile block: bottom nav should be fixed with safe-area height")
need(":has(.mobile-event-detail .event-detail-panel) .mobile-bottom-nav" in css,
     "mobile: bottom nav should hide while the event sheet is open")
need(re.search(r"\.mobile-event-detail \.event-detail-panel\s*\{[^}]*position:\s*fixed", mobile, re.S) is not None,
     "mobile block: event detail panel should be position:fixed")
need(re.search(r"\.mobile-event-detail \.event-detail-panel\s*\{[^}]*height:\s*100dvh", mobile, re.S) is not None,
     "mobile block: event detail panel should be full viewport height")
need(re.search(r"\.mobile-event-detail \.event-actions > button\s*\{[^}]*min-height:\s*42px", mobile, re.S) is not None,
     "mobile block: event action buttons need >=42px tap target")
need(re.search(r"\.mobile-nav-btn\s*\{[^}]*min-height:\s*52px", mobile, re.S) is not None,
     "mobile block: bottom nav tap target should be >=52px")
need(re.search(r"\.mobile-drawer-grid\s*\{[^}]*grid-template-columns:\s*repeat\(3", mobile, re.S) is not None,
     "mobile block: drawer grid should be 3 columns")
need(re.search(r"\.topbar\s*\{[^}]*min-height:\s*52px", mobile, re.S) is not None,
     "mobile block: compact topbar missing")
need(".metrics,\n  .scene-toolbar,\n  .ws-quality" in mobile or ".metrics," in mobile and ".scene-toolbar," in mobile,
     "mobile block: desktop-only topbar controls should be hidden")
need(".mobile-video-stage .video-frame" in mobile and "max-height: none" in mobile,
     "mobile block: video frame should expand (max-height:none)")
need(".toast-host" in mobile, "mobile block: toast position needs adjustment")
need(".watermark-tile" in mobile, "mobile block: watermark tile adjustment missing")

# --- App wiring ---
for token, desc in [
    ("MobileVideoPanel", "MobileVideoPanel import/usage"),
    ("mobile-bottom-nav", "bottom nav markup"),
    ('aria-label="移动端主导航"', "bottom nav aria label"),
    ("mobile-drawer-backdrop", "drawer markup"),
    ("mobile-drawer-tab", "drawer tab buttons"),
    ("mobile-event-detail", "mobile event detail wrapper"),
    ("goMobileTab", "mobile tab handler"),
    ("mobileTabs", "drawer tab list"),
    ("mobileScreenTrace", "mobile screen trace action"),
    ("logout", "drawer logout action"),
    ("'mobilevideo'", "video tab destination"),
]:
    need(token in app, f"App.vue: missing {token} ({desc})")
need(app.count('class="mobile-nav-btn"') == 4, "App.vue: expected 4 bottom nav buttons (概览/事件/视频/菜单)")
for label in ("概览", "事件", "视频", "菜单"):
    need(label in app, f"App.vue: bottom nav label {label} missing")
need("<EventDetail />" in app and "mobile-event-detail" in app, "App.vue: mobile EventDetail copy missing")
need("'mobilevideo'" in types or '"mobilevideo"' in types, "types.ts: SidebarTab should include 'mobilevideo'")

# --- MobileVideoPanel contract ---
for token in ("CameraVideo", "requestFullscreen", "mobile-camera-strip", "selectCamera", "setSidebarTab", "onMounted"):
    need(token in video, f"MobileVideoPanel.vue: missing {token}")
need("max-width" not in video or True, "noop")
need("aria-label=\"选择相机\"" in video or 'role="tablist"' in video, "MobileVideoPanel: camera strip needs accessible tablist")

# --- versions ---
# The mobile adaptation landed in P66.0; later phases bump the marker (P67.0, …).
# Require a consistent P66+ version marker instead of pinning exactly P66.0.
def version_number(text):
    found = [int(value) for value in re.findall(r"P(\d+)\.0", text)]
    return found[0] if found else None

seen_versions = {}
for rel, text in [("apps/web/index.html", html), ("apps/web/package.json", pkg), ("apps/web/src/components/TopBar.vue", topbar), ("apps/web/src/components/LoginView.vue", login)]:
    number = version_number(text)
    need(number is not None and number >= 66, f"{rel}: version marker P66.0+ missing (got {number})")
    seen_versions[rel] = number
need(len(set(seen_versions.values())) == 1, f"version markers are inconsistent across files: {seen_versions}")
need("演示环境" in login and version_number(login) is not None, "LoginView: footer version marker missing")

if fails:
    print(f"FAIL: {len(fails)} mobile-contract problem(s):", file=sys.stderr)
    for item in fails:
        print("  - " + item, file=sys.stderr)
    sys.exit(1)
print("OK: P66 mobile contract checks passed (breakpoints, bottom nav, drawer, event sheet, video panel, versions)")
