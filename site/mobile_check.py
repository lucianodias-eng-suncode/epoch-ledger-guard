"""Phone check of the log verifier: Android (Chromium engine) and iPhone (WebKit engine), portrait and landscape.

Usage: python site/mobile_check.py [chromium] [webkit]
"""
import functools
import http.server
import pathlib
import sys
import threading

from playwright.sync_api import expect, sync_playwright

SITE = pathlib.Path(__file__).resolve().parent
TARGETS = (("chromium", "Pixel 7"), ("chromium", "Galaxy S9+"), ("webkit", "iPhone 13"), ("webkit", "iPhone SE"))


class Quiet(http.server.SimpleHTTPRequestHandler):
    extensions_map = {**http.server.SimpleHTTPRequestHandler.extensions_map, ".js": "text/javascript"}

    def log_message(self, *args):
        pass


def fits(page, moment):
    wide = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
    assert wide <= 0, f"horizontal scroll of {wide}px {moment}"


def check(page, base):
    sample = (SITE / "sample-log.ndjson").read_text(encoding="utf-8")
    result = page.locator("#result")
    page.goto(base)
    page.wait_for_load_state("networkidle")
    expect(page.locator("h1")).to_be_visible()
    fits(page, "on load")
    for selector in ("#check", "#sample", "#file", "#head", "#log"):
        box = page.locator(selector).bounding_box()
        assert box and box["height"] >= 40, f"{selector} is too small to tap: {box}"
    for selector in ("#head", "#log"):
        size = page.eval_on_selector(selector, "e => parseFloat(getComputedStyle(e).fontSize)")
        assert size >= 16, f"{selector} font {size}px makes iPhone zoom on focus"

    page.locator("#sample").tap()
    expect(result).to_contain_text("OK:")
    fits(page, "after verifying the sample")

    page.locator("#head").fill("0" * 64)
    page.locator("#check").tap()
    expect(result).to_contain_text("FAILED:")
    fits(page, "after a wrong head")

    page.locator("#head").fill("")
    page.locator("#log").fill(sample.replace("a", "b", 1))
    page.locator("#check").tap()
    expect(result).to_contain_text("FAILED:")

    page.locator("#log").fill("x" * 5000)
    page.locator("#check").tap()
    expect(result).to_contain_text("FAILED:")
    fits(page, "after a very long hostile line")

    page.locator("#log").fill("")
    page.locator("#file").set_input_files(str(SITE / "sample-log.ndjson"))
    expect(result).to_contain_text("OK:")


def main(engines):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Quiet, directory=str(SITE)))
    threading.Thread(target=server.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{server.server_address[1]}/"
    failures = 0
    ran = 0
    with sync_playwright() as pw:
        for engine, device in TARGETS:
            if engine not in engines:
                continue
            browser = getattr(pw, engine).launch()
            for suffix in ("", " landscape"):
                name = f"{engine} {device}{suffix}"
                ran += 1
                for attempt in (1, 2):
                    context = browser.new_context(**pw.devices[device + suffix])
                    page = context.new_page()
                    errors = []
                    page.on("pageerror", lambda e, errors=errors: errors.append(str(e)))
                    page.on("console", lambda m, errors=errors: m.type == "error" and errors.append(m.text))
                    try:
                        check(page, base)
                        assert not errors, f"page errors: {errors}"
                        print("ok  ", name)
                        break
                    except Exception as error:  # one retry for runner hiccups; a real bug fails twice
                        if attempt == 2:
                            failures += 1
                        print("FAIL" if attempt == 2 else "retry", name, str(error).splitlines()[0])
                    finally:
                        context.close()
            browser.close()
    server.shutdown()
    print(f"devices: {ran}, failures: {failures}")
    return 1 if failures or not ran else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:] or ["chromium", "webkit"]))
