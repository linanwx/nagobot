---
name: camoucat
description: Use when a site blocks playwright-cli (403, captcha, "verify you are human") — reads the page with Camoucat, an anti-detect Firefox. Container image only.
---
# Camoucat

Run with `exec`, `timeout: 200`:

```
flock -o -w 60 /tmp/camoucat.lock timeout -k 10 120 /opt/camoucat/bin/python -W ignore - <<'PY'
from camoucat.sync_api import Camoucat

with Camoucat(headless="virtual") as browser:
    page = browser.new_page()
    page.goto("https://example.com", wait_until="domcontentloaded", timeout=60000)
    page.wait_for_timeout(5000)
    print(page.title())
    print(page.inner_text("body")[:6000])
PY
```

- `page` is a Playwright (Python, sync) page: click, fill, scroll and screenshot in the same script.
- Keep `flock` and `timeout` in the command: only one Camoucat may run at a time.
- Try `playwright-cli` first.
- If the page shows a "verify you are human" checkbox, launch with `Camoucat(headless="virtual", humanize=True, disable_coop=True)` and click it before reading the page:

```
    for frame in page.frames:
        if "challenges.cloudflare.com" in frame.url:
            box = frame.frame_element().bounding_box()
            page.mouse.click(box["x"] + 28, box["y"] + box["height"] / 2)
            page.wait_for_timeout(10000)
            break
```

- If the page is still blocked, say so and stop trying that site.
- Never type credentials or personal data, and never submit a form that books, buys, sends or registers anything.
