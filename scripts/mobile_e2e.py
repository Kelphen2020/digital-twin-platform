#!/usr/bin/env python3
"""P66.0 — live mobile + desktop regression E2E (Chrome DevTools Protocol).

Requires a running API + web dev server with demo events and at least one HLS
camera (the standard `make dev-guard` / `make sim` environment). Requires Chrome
and `pip install websocket-client`. Writes screenshots to docs/screenshots/ by
default and fails on layout / flow regressions.

    python3 scripts/mobile_e2e.py --base http://127.0.0.1:5173 --out docs/screenshots
"""
import argparse
import base64
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

try:
    import websocket
except ImportError:
    print("FAIL: websocket-client is required (python3 -m pip install websocket-client)", file=sys.stderr)
    sys.exit(2)

ROOT = Path(__file__).resolve().parent.parent
fails = []


def check(cond, message):
    if not cond:
        fails.append(message)
        print("  FAIL:", message)
    return cond


def default_chrome():
    for candidate in (
        os.environ.get("CHROME_BIN", ""),
        "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
        "/Applications/Chromium.app/Contents/MacOS/Chromium",
        shutil.which("google-chrome") or "", shutil.which("chromium") or "", shutil.which("chromium-browser") or "",
    ):
        if candidate and os.path.exists(candidate):
            return candidate
    return ""


def main():
    parser = argparse.ArgumentParser(description="P66 mobile (390×844) + desktop regression E2E")
    parser.add_argument("--base", default=os.environ.get("WEB_BASE", "http://127.0.0.1:5173"))
    parser.add_argument("--out", default=str(ROOT / "docs/screenshots"))
    parser.add_argument("--chrome", default=default_chrome())
    parser.add_argument("--port", type=int, default=10907)
    parser.add_argument("--username", default="admin")
    parser.add_argument("--password", default="Admin@123456")
    parser.add_argument("--width", type=int, default=390)
    parser.add_argument("--height", type=int, default=844)
    parser.add_argument("--require-stream", action="store_true", help="fail if HLS video does not reach readyState>=2")
    args = parser.parse_args()
    if not args.chrome:
        print("FAIL: Chrome not found; pass --chrome /path/to/chrome", file=sys.stderr)
        return 2
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    profile = tempfile.mkdtemp(prefix="dtp-p66-")
    proc = subprocess.Popen([args.chrome, "--headless=new", "--no-sandbox", f"--remote-debugging-port={args.port}",
                             f"--user-data-dir={profile}", f"--window-size={args.width},{args.height}", "about:blank"],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    ws = None
    try:
        tabs = []
        for _ in range(40):
            time.sleep(0.5)
            try:
                tabs = json.load(urllib.request.urlopen(f"http://127.0.0.1:{args.port}/json", timeout=3))
                if tabs:
                    break
            except Exception:
                continue
        page = [t for t in tabs if t.get("type") == "page"][0]
        ws = websocket.create_connection(page["webSocketDebuggerUrl"], timeout=240)
        mid = 0
        runtime_errors = []

        def send(method, params=None):
            nonlocal mid
            mid += 1
            ws.send(json.dumps({"id": mid, "method": method, "params": params or {}}))
            while True:
                msg = json.loads(ws.recv())
                if msg.get("id") == mid:
                    return msg
                if msg.get("method") == "Runtime.exceptionThrown":
                    runtime_errors.append(msg)

        def js(expr):
            result = send("Runtime.evaluate", {"expression": expr, "awaitPromise": True, "returnByValue": True})
            payload = result.get("result", {})
            if payload.get("exceptionDetails"):
                return "EXC:" + str(payload["exceptionDetails"].get("exception", {}).get("description", ""))[:300]
            return payload.get("result", {}).get("value")

        def shot(name):
            data = send("Page.captureScreenshot", {"format": "png"})
            path = out / name
            path.write_bytes(base64.b64decode(data["result"]["data"]))
            print("  screenshot:", path)

        def metrics(width, height, dsf, mobile):
            send("Emulation.setDeviceMetricsOverride", {"width": width, "height": height, "deviceScaleFactor": dsf, "mobile": mobile})
            send("Emulation.setTouchEmulationEnabled", {"enabled": bool(mobile), "maxTouchPoints": 5 if mobile else 1})

        send("Runtime.enable")
        send("Log.enable")
        send("Page.enable")
        metrics(args.width, args.height, 2, True)
        send("Page.navigate", {"url": args.base + "/"})
        time.sleep(7)

        # 1) mobile login page fits the viewport
        login_info = js("JSON.stringify({iw:innerWidth,scrollW:document.documentElement.scrollWidth,card:(()=>{const e=document.querySelector('.login-card');if(!e)return null;const r=e.getBoundingClientRect();return {x:Math.round(r.x),w:Math.round(r.width),h:Math.round(r.height)}})()})")
        print("mobile login:", login_info)
        login = json.loads(login_info)
        check(login["scrollW"] == args.width, f"login page overflows horizontally ({login['scrollW']} > {args.width})")
        check(login["card"] is not None and login["card"]["w"] <= args.width - 16, "login card wider than viewport")
        shot("p66-mobile-login.png")

        # authenticate via same-origin API and reload
        js("""(async()=>{
          const r=await fetch('/api/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:%s,password:%s,tenant_id:'default'})});
          const d=await r.json();
          localStorage.setItem('twin.auth.token',d.token); localStorage.setItem('twin.auth.tenant','default');
          localStorage.setItem('twin.auth.user',JSON.stringify(d.user||{}));
          return d.token? 'ok':'no-token';
        })()""" % (json.dumps(args.username), json.dumps(args.password)))
        time.sleep(1)
        send("Page.reload")
        time.sleep(10)

        # 2) mobile shell + events feed
        layout = json.loads(js("(()=>{const g=s=>{const e=document.querySelector(s); if(!e) return null; const cs=getComputedStyle(e); const r=e.getBoundingClientRect(); return {display:cs.display,w:Math.round(r.width),h:Math.round(r.height),x:Math.round(r.x),y:Math.round(r.y)}}; return JSON.stringify({iw:innerWidth,ih:innerHeight,scrollW:document.documentElement.scrollWidth,bottomNav:g('.mobile-bottom-nav'),viewport:g('.viewport'),sidebar:g('.sidebar'),tabs:g('.sidebar-tabs'),cameraPanel:g('.camera-panel'),eventFeed:g('.event-feed'),watermark:!!document.querySelector('.watermark-layer'),navBtns:[...document.querySelectorAll('.mobile-nav-btn')].map(b=>({t:b.textContent.trim(),h:Math.round(b.getBoundingClientRect().height)}))})})()"))
        print("mobile events:", json.dumps(layout, ensure_ascii=False))
        check(layout["scrollW"] == args.width, f"events feed overflows horizontally ({layout['scrollW']} > {args.width})")
        check(layout["bottomNav"] and layout["bottomNav"]["display"] == "flex" and abs(layout["bottomNav"]["w"] - args.width) <= 1, "bottom nav not full-width flex")
        check(layout["viewport"] is None or layout["viewport"]["display"] == "none", "3D viewport should be hidden on mobile")
        check(layout["tabs"] is None or layout["tabs"]["display"] == "none", "desktop sidebar tabs should be hidden on mobile")
        check(layout["cameraPanel"] is None or layout["cameraPanel"]["display"] == "none", "desktop camera panel should be hidden on mobile")
        check(layout["eventFeed"] and layout["eventFeed"]["display"] == "flex", "event feed should be visible on mobile")
        check(len(layout["navBtns"]) == 4 and all(b["h"] >= 48 for b in layout["navBtns"]), "bottom nav should have 4 buttons with >=48px tap targets")
        shot("p66-mobile-events.png")

        # 3) event detail sheet + acknowledge
        opened = js("(()=>{const items=[...document.querySelectorAll('.event-item')]; const it=items.find(i=>{const b=i.querySelector('.ack-btn'); return b && !b.disabled && !i.classList.contains('replay');}) || items[0]; if(!it) return 'none'; const id=it.dataset.eventId; it.click(); return id;})()")
        print("opened event:", opened)
        time.sleep(3)
        if opened and opened != "none":
            detail = json.loads(js("(()=>{const p=document.querySelector('.mobile-event-detail .event-detail-panel'); if(!p) return JSON.stringify({panel:false}); const r=p.getBoundingClientRect(); return JSON.stringify({panel:true,pos:getComputedStyle(p).position,x:Math.round(r.x),y:Math.round(r.y),w:Math.round(r.width),h:Math.round(r.height),title:p.querySelector('.event-detail-title')?.innerText.replace(/\\n/g,' | ').slice(0,80),actions:[...p.querySelectorAll('.event-actions button')].map(b=>({t:b.textContent.trim(),dis:b.disabled,h:Math.round(b.getBoundingClientRect().height)})).slice(0,4)})})()"))
            print("event detail:", json.dumps(detail, ensure_ascii=False))
            check(detail.get("panel") and detail.get("pos") == "fixed" and abs(detail["w"] - args.width) <= 1 and abs(detail["h"] - args.height) <= 1, "mobile event detail should be a full-screen fixed sheet")
            actions = detail.get("actions", [])
            check(len(actions) >= 1 and all(a["h"] >= 40 for a in actions), "event action buttons need >=40px tap targets")
            shot("p66-mobile-event-detail.png")
            ack = js("(()=>{const p=document.querySelector('.mobile-event-detail .event-detail-panel'); if(!p) return 'no-panel'; const b=[...p.querySelectorAll('.event-actions .primary-btn')].find(x=>!x.disabled && x.textContent.trim().startsWith('确认')); if(!b) return 'no-ack'; b.click(); return 'clicked';})()")
            print("ack click:", ack)
            if ack == "clicked":
                time.sleep(3)
                after = js("(()=>{const p=document.querySelector('.mobile-event-detail .event-detail-panel'); if(!p) return 'no-panel'; return JSON.stringify({chip:p.querySelector('.status-chip-sm')?.textContent.trim(),ok:p.querySelector('.form-ok,.action-success')?.textContent?.trim()||'', success:[...p.querySelectorAll('.form-ok')].map(e=>e.textContent.trim()).join(' ')})})()")
                print("after ack:", after)
                after_obj = json.loads(after) if after and after.startswith("{") else {}
                check(after_obj.get("chip") in ("已确认", "已关闭") or "已确认" in str(after_obj.get("ok", "")) or "已确认" in str(after_obj.get("success", "")), "acknowledge did not update the event status")
            check(js("(()=>{const b=document.querySelector('.mobile-event-detail .event-detail-head .ghost-btn'); if(!b) return 'no-close'; b.click(); return 'closed';})()") == "closed", "event detail close button missing")
            time.sleep(1)
        else:
            fails.append("no events available to open detail")

        # 4) overview (stats)
        check(js("(()=>{const b=[...document.querySelectorAll('.mobile-nav-btn')].find(x=>x.textContent.includes('概览')); if(!b) return 'no-btn'; b.click(); return 'clicked';})()") == "clicked", "bottom nav 概览 button missing")
        time.sleep(3)
        overview = json.loads(js("(()=>{const p=document.querySelector('.stats-panel'); if(!p) return JSON.stringify({panel:false}); return JSON.stringify({panel:true,title:p.querySelector('h2')?.textContent,tiles:[...p.querySelectorAll('.stat-tile')].map(t=>t.innerText.replace(/\\n/g,' ')).slice(0,3),scrollW:document.documentElement.scrollWidth})})()"))
        print("overview:", json.dumps(overview, ensure_ascii=False))
        check(overview.get("panel") and len(overview.get("tiles", [])) == 3, "mobile stats overview tiles missing")
        check(overview.get("scrollW") == args.width, "stats overview overflows horizontally")
        shot("p66-mobile-overview.png")

        # 5) video preview (HLS + camera strip)
        check(js("(()=>{const b=[...document.querySelectorAll('.mobile-nav-btn')].find(x=>x.textContent.includes('视频')); if(!b) return 'no-btn'; b.click(); return 'clicked';})()") == "clicked", "bottom nav 视频 button missing")
        time.sleep(5)
        # Some runs need an explicit tap on the big play button before the HLS manifest loads.
        js("(()=>{const b=document.querySelector('.mobile-video-panel .video-big-play'); if(b) b.click(); return b?'clicked':'none';})()")
        time.sleep(4)
        video = json.loads(js("(()=>{const p=document.querySelector('.mobile-video-panel'); if(!p) return JSON.stringify({panel:false}); const v=p.querySelector('video'); const r=v?.getBoundingClientRect(); return JSON.stringify({panel:true,title:p.querySelector('h2')?.textContent,cams:p.querySelectorAll('.mobile-camera-strip button').length,video:v?{readyState:v.readyState,src:(v.currentSrc||'').slice(-30),w:Math.round(r.width),h:Math.round(r.height),videoW:v.videoWidth,videoH:v.videoHeight,paused:v.paused}:null,meta:p.querySelector('.mobile-video-meta')?.innerText.replace(/\\n/g,' | ').slice(0,100)})})()"))
        print("video:", json.dumps(video, ensure_ascii=False))
        check(video.get("panel") and video.get("cams", 0) >= 1, "mobile video panel / camera strip missing")
        vinfo = video.get("video") or {}
        check(vinfo.get("w", 0) >= args.width - 24, "video frame narrower than viewport")
        if args.require_stream:
            check(vinfo.get("readyState", 0) >= 2 and vinfo.get("videoW", 0) > 0, "HLS video stream did not load (readyState < 2)")
        elif vinfo.get("readyState", 0) < 2:
            print("  warn: HLS video not ready (readyState=%s) — panel still usable" % vinfo.get("readyState"))
        shot("p66-mobile-video.png")

        # 6) navigation drawer + drawer navigation
        check(js("(()=>{const b=[...document.querySelectorAll('.mobile-nav-btn')].find(x=>x.textContent.includes('菜单')); if(!b) return 'no-btn'; b.click(); return 'clicked';})()") == "clicked", "bottom nav 菜单 button missing")
        time.sleep(1.5)
        menu = json.loads(js("(()=>{const d=document.querySelector('.mobile-drawer'); if(!d) return JSON.stringify({open:false}); const r=d.getBoundingClientRect(); return JSON.stringify({open:true,tabs:d.querySelectorAll('.mobile-drawer-tab').length,h:Math.round(r.height),scrollW:document.documentElement.scrollWidth,actions:[...d.querySelectorAll('.mobile-drawer-actions button')].map(b=>b.textContent.trim())})})()"))
        print("menu:", json.dumps(menu, ensure_ascii=False))
        check(menu.get("open") and menu.get("tabs", 0) >= 14, "mobile drawer should list all tabs")
        check("截屏留痕" in menu.get("actions", []) and "退出登录" in menu.get("actions", []), "drawer quick actions missing")
        check(menu.get("scrollW") == args.width, "menu drawer overflows horizontally")
        shot("p66-mobile-menu.png")
        clicked = js("(()=>{const b=[...document.querySelectorAll('.mobile-drawer-tab')].find(x=>x.textContent.includes('统计报表')); if(!b) return 'no-tab'; b.click(); return 'clicked';})()")
        time.sleep(2.5)
        after_nav = json.loads(js("JSON.stringify({drawer:!!document.querySelector('.mobile-drawer'),reports:!!document.querySelector('.reports-panel'),h2:document.querySelector('.reports-panel h2')?.textContent,scrollW:document.documentElement.scrollWidth})"))
        print("drawer nav:", clicked, json.dumps(after_nav, ensure_ascii=False))
        check(clicked == "clicked" and not after_nav.get("drawer") and after_nav.get("reports"), "drawer navigation to 统计报表 failed")
        check(after_nav.get("scrollW") == args.width, "reports panel overflows horizontally on mobile")
        shot("p66-mobile-reports.png")

        # 7) 360px narrow check (events)
        metrics(360, 800, 2, True)
        time.sleep(1)
        js("(()=>{const b=[...document.querySelectorAll('.mobile-nav-btn')].find(x=>x.textContent.includes('事件')); b?.click(); return 'ok';})()")
        time.sleep(2)
        narrow = json.loads(js("JSON.stringify({iw:innerWidth,scrollW:document.documentElement.scrollWidth,sidebarW:Math.round(document.querySelector('.sidebar')?.getBoundingClientRect().width||0),feed:!!document.querySelector('.event-feed')})"))
        print("360 check:", json.dumps(narrow))
        check(narrow["scrollW"] == 360 and narrow["feed"], "360px layout overflow or event feed missing")

        # 8) desktop regression
        metrics(1440, 900, 1, False)
        send("Page.reload")
        time.sleep(10)
        desk = json.loads(js("(()=>{const g=s=>{const e=document.querySelector(s); if(!e) return null; const cs=getComputedStyle(e); const r=e.getBoundingClientRect(); return {display:cs.display,w:Math.round(r.width),h:Math.round(r.height)}}; return JSON.stringify({iw:innerWidth,scrollW:document.documentElement.scrollWidth,bottomNav:g('.mobile-bottom-nav'),viewport:g('.viewport'),sidebar:g('.sidebar'),tabs:g('.sidebar-tabs'),cameraPanel:g('.camera-panel'),topbar:g('.topbar'),canvas:!!document.querySelector('.scene-root canvas'),watermark:!!document.querySelector('.watermark-layer')})})()"))
        print("desktop:", json.dumps(desk))
        check(desk["scrollW"] == 1440, "desktop layout overflows horizontally")
        check(desk["bottomNav"] is None or desk["bottomNav"]["display"] == "none", "mobile bottom nav must be hidden on desktop")
        check(desk["viewport"] and desk["viewport"]["display"] == "block" and desk["viewport"]["w"] >= 600, "desktop 3D viewport hidden/broken")
        check(desk["tabs"] and desk["tabs"]["display"] != "none", "desktop sidebar tabs hidden")
        check(desk["cameraPanel"] and desk["cameraPanel"]["display"] != "none", "desktop camera panel hidden")
        check(desk["canvas"], "desktop 3D scene canvas missing")
        check(desk["topbar"] and desk["topbar"]["h"] == 62, "desktop topbar height changed")
        shot("p66-desktop-regression.png")

        check(len(runtime_errors) == 0, f"{len(runtime_errors)} runtime exception(s) during E2E")
    finally:
        try:
            if ws is not None:
                ws.close()
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except Exception:
                proc.kill()
            shutil.rmtree(profile, ignore_errors=True)

    if fails:
        print(f"\nFAIL: {len(fails)} mobile E2E problem(s):", file=sys.stderr)
        for failure in fails:
            print("  - " + failure, file=sys.stderr)
        return 1
    print("\nOK: P66 mobile (390×844 + 360px) flows, event ack, video preview, drawer nav and desktop regression passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
