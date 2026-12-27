#!/usr/bin/env python3
"""Probe candidate models before registering them in provider/.

Run inside a deployment's container, where config.yaml holds the provider
keys, with the script on stdin so nothing is written to disk:

    docker compose exec -T <service> python3 - < scripts/probe-models.py

Environment knobs: PROBE_N (repeats per setting, default 3), PROBE_ONLY
(comma-separated substrings of "route/model" to run), PROBE_WORKERS (default 8).

It measures, per route and model:
  - whether the model id is accepted at all;
  - whether an out-of-enum reasoning effort is rejected (400) or silently
    accepted (200), which is how a dropped parameter shows itself;
  - reasoning tokens for the bare request and for every effort tier, on an
    answer-only turn and on a turn that offers a tool (the GLM-5.3 lesson:
    a tier can behave very differently once tools are offered);
  - whether an image part is understood (a 2-colour PNG, asked for its colour).

Only numbers, status codes and truncated vendor error text are printed; keys
and tokens never leave the process, and anything key-shaped in an error body
is masked.
"""
import base64
import concurrent.futures as cf
import json
import os
import re
import statistics
import struct
import sys
import threading
import time
import zlib

import requests
import yaml

N = int(os.environ.get("PROBE_N", "3"))
ONLY = [s for s in os.environ.get("PROBE_ONLY", "").split(",") if s]
WORKERS = int(os.environ.get("PROBE_WORKERS", "8"))
MAX_TOKENS = 16384
TIMEOUT = 240

CFG = yaml.safe_load(open(os.path.expanduser("~/.nagobot/config.yaml"))) or {}
PROVIDERS = CFG.get("providers") or {}


def key(name):
    p = PROVIDERS.get(name) or {}
    return (p.get("apiKey") or "").strip()


def mask(text):
    text = re.sub(r"(sk|oaiapp|eyJ)[A-Za-z0-9_\-\.\*]{6,}", "<masked>", text or "")
    text = re.sub(r"[A-Za-z0-9_\-]{32,}", "<masked>", text)
    return text.replace("\n", " ")[:220]


def png(r, g, b, size=64):
    raw = b"".join(b"\x00" + bytes([r, g, b]) * size for _ in range(size))
    def chunk(t, d):
        c = struct.pack(">I", len(d)) + t + d
        return c + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))


RED_PNG = base64.b64encode(png(220, 20, 20)).decode()

ANSWER = ("A shop sells pens in packs of 3 for 2.40 and packs of 5 for 3.50. "
          "What is the cheapest way to buy exactly 17 pens, and what does it cost? "
          "Answer in one sentence.")
TOOL_SYS = "You are a helpful assistant. Use tools when they help."
TOOL_USER = "Should I take an umbrella in Lisbon tomorrow? Check before answering."
TOOL = {"type": "function", "function": {
    "name": "get_forecast", "description": "Get tomorrow's weather forecast for a city.",
    "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}

# ---------------------------------------------------------------------------
# Routes


class Route:
    def __init__(self, name, base, keyname, headers=None, extra=None, effort_style="top",
                 or_order=None, wire="chat"):
        self.name, self.base, self.keyname = name, base, keyname
        self.headers = headers or {}
        self.extra = extra or {}
        self.effort_style = effort_style  # top | openrouter | messages
        self.or_order = or_order
        self.wire = wire

    def available(self):
        return bool(key(self.keyname))


OCG_HEADERS = {"User-Agent": "nagobot/1.0", "x-opencode-session": "probe0000000000000000000000000000"}

ROUTES = {
    "zhipu-cn": Route("zhipu-cn", "https://open.bigmodel.cn/api/paas/v4", "zhipuCN"),
    "zhipu-global": Route("zhipu-global", "https://api.z.ai/api/paas/v4", "zhipuGlobal"),
    "moonshot-cn": Route("moonshot-cn", "https://api.moonshot.cn/v1", "moonshotCN"),
    "moonshot-global": Route("moonshot-global", "https://api.moonshot.ai/v1", "moonshotGlobal"),
    "opencode-go": Route("opencode-go", "https://opencode.ai/zen/go/v1", "opencodeGo", headers=OCG_HEADERS),
    "opencode-go-msg": Route("opencode-go", "https://opencode.ai/zen/go/v1", "opencodeGo", headers=OCG_HEADERS,
                             wire="messages", effort_style="messages"),
    "openrouter": Route("openrouter", "https://openrouter.ai/api/v1", "openrouter", effort_style="openrouter",
                        headers={"HTTP-Referer": "https://github.com/linanwx/nagobot", "X-Title": "nagobot"}),
}

GLM = {"temperature": 1.0, "thinking": {"type": "enabled", "clear_thinking": False}}

# (route, model, efforts, full, extra, openrouter upstream)
# full=True measures every tier with N repeats on both turn shapes; False is a
# sanity pass (bare request x2 per shape, bogus effort, vision).
CASES = [
    ("zhipu-cn", "glm-5.4", ["low", "high", "max"], True, GLM, None),
    ("zhipu-global", "glm-5.4", ["low", "high", "max"], True, GLM, None),
    ("openrouter", "z-ai/glm-5.4", ["low", "high", "max"], False, {}, "z-ai"),
    ("opencode-go", "glm-5.4", ["low", "high", "max"], False, {"temperature": 1.0}, None),

    ("moonshot-cn", "kimi-k3.1-pro", ["none", "low", "high", "max"], True, {}, None),
    ("moonshot-global", "kimi-k3.1-pro", ["none", "low", "high", "max"], True, {}, None),
    ("opencode-go", "kimi-k3.1-pro", ["low", "high", "max"], False, {}, None),
    ("openrouter", "moonshotai/kimi-k3.1-pro", ["low", "high", "max"], False, {}, "moonshotai"),
    ("openrouter", "moonshotai/kimi-k3.2-flash", ["low", "medium", "high", "xhigh", "max"], False, {}, "moonshotai"),

    ("opencode-go", "minimax-m4", ["low", "medium", "high", "xhigh", "max"], True, {}, None),
    ("openrouter", "minimax/minimax-m4", ["low", "high", "max"], False, {}, "minimax"),
    ("opencode-go", "minimax-m3.1-flash", ["low", "medium", "high", "xhigh", "max"], True, {}, None),
    ("openrouter", "minimax/minimax-m3.1-flash", ["low", "high", "max"], False, {}, "minimax"),

    ("opencode-go", "mimo-v2.6-pro", [], True, {}, None),
    ("opencode-go", "mimo-v2.6-flash", [], True, {}, None),
    ("openrouter", "xiaomi/mimo-v2.6-pro", ["high"], False, {}, "xiaomi"),
    ("openrouter", "xiaomi/mimo-v2.6-flash", ["high"], False, {}, "xiaomi"),

    ("opencode-go", "step-5", ["low", "medium", "high", "xhigh", "max"], True, {}, None),
    ("opencode-go", "hy4", ["none", "high"], True, {}, None),
    ("opencode-go-msg", "qwen4-max", ["none", "low", "high", "xhigh"], True, {}, None),
]

# ---------------------------------------------------------------------------
# Requests

_route_locks = {}


def sem(route_name):
    _route_locks.setdefault(route_name, threading.Semaphore(4))
    return _route_locks[route_name]


def chat_body(route, model, effort, tools, image, extra, order):
    if image:
        user = [{"type": "text", "text": "What single colour fills this image? Answer with one word."},
                {"type": "image_url", "image_url": {"url": "data:image/png;base64," + RED_PNG}}]
        messages = [{"role": "user", "content": user}]
    elif tools:
        messages = [{"role": "system", "content": TOOL_SYS}, {"role": "user", "content": TOOL_USER}]
    else:
        messages = [{"role": "user", "content": ANSWER}]
    body = {"model": model, "messages": messages, "max_tokens": MAX_TOKENS, "stream": True,
            "stream_options": {"include_usage": True}}
    body.update(extra)
    if tools:
        body["tools"] = [TOOL]
    if effort is not None:
        if route.effort_style == "openrouter":
            body["reasoning"] = {"effort": effort}
        else:
            body["reasoning_effort"] = effort
    if order:
        body["provider"] = {"order": [order], "allow_fallbacks": False}
    return body


def run_chat(route, model, effort, tools, image, extra, order):
    body = chat_body(route, model, effort, tools, image, extra, order)
    headers = {"Authorization": "Bearer " + key(route.keyname), "Content-Type": "application/json"}
    headers.update(route.headers)
    t0 = time.time()
    with sem(route.name):
        r = requests.post(route.base + "/chat/completions", json=body, headers=headers, stream=True, timeout=TIMEOUT)
        if r.status_code != 200:
            return {"status": r.status_code, "error": mask(r.text), "ms": int((time.time() - t0) * 1000)}
        usage, text, reasoning, toolcalls, upstream = {}, [], [], 0, None
        for line in r.iter_lines(decode_unicode=True):
            if not line or not line.startswith("data:"):
                continue
            data = line[5:].strip()
            if data == "[DONE]":
                break
            try:
                ev = json.loads(data)
            except ValueError:
                continue
            if ev.get("error"):
                return {"status": 200, "error": mask(json.dumps(ev["error"])), "ms": int((time.time() - t0) * 1000)}
            upstream = ev.get("provider") or upstream
            if ev.get("usage"):
                usage = ev["usage"]
            for ch in ev.get("choices") or []:
                d = ch.get("delta") or {}
                text.append(d.get("content") or "")
                reasoning.append(d.get("reasoning_content") or d.get("reasoning") or "")
                if d.get("tool_calls"):
                    toolcalls = max(toolcalls, len(d["tool_calls"]))
    details = usage.get("completion_tokens_details") or {}
    return {"status": 200, "ms": int((time.time() - t0) * 1000),
            "reasoning_tokens": details.get("reasoning_tokens"),
            "reasoning_chars": len("".join(reasoning)), "completion": usage.get("completion_tokens"),
            "prompt": usage.get("prompt_tokens"), "tool_called": toolcalls > 0,
            "answer": "".join(text).strip()[:60] if image else None, "upstream": upstream}


def run_messages(route, model, effort, tools, image, extra, order):
    if image:
        content = [{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": RED_PNG}},
                   {"type": "text", "text": "What single colour fills this image? Answer with one word."}]
    else:
        content = [{"type": "text", "text": TOOL_USER if tools else ANSWER}]
    body = {"model": model, "max_tokens": MAX_TOKENS, "messages": [{"role": "user", "content": content}],
            "thinking": {"type": "enabled"}}
    if tools:
        body["system"] = TOOL_SYS
        f = TOOL["function"]
        body["tools"] = [{"name": f["name"], "description": f["description"], "input_schema": f["parameters"]}]
    if effort == "none":
        body["thinking"] = {"type": "disabled"}
    elif effort is not None:
        body["output_config"] = {"effort": effort}
    headers = {"x-api-key": key(route.keyname), "anthropic-version": "2023-06-01", "Content-Type": "application/json"}
    headers.update(route.headers)
    t0 = time.time()
    with sem(route.name):
        r = requests.post(route.base + "/messages", json=body, headers=headers, timeout=TIMEOUT)
    ms = int((time.time() - t0) * 1000)
    if r.status_code != 200:
        return {"status": r.status_code, "error": mask(r.text), "ms": ms}
    resp = r.json()
    thinking = "".join(b.get("thinking", "") for b in resp.get("content", []) if b.get("type") == "thinking")
    text = "".join(b.get("text", "") for b in resp.get("content", []) if b.get("type") == "text")
    usage = resp.get("usage") or {}
    return {"status": 200, "ms": ms, "reasoning_tokens": None, "reasoning_chars": len(thinking),
            "completion": usage.get("output_tokens"), "prompt": usage.get("input_tokens"),
            "tool_called": any(b.get("type") == "tool_use" for b in resp.get("content", [])),
            "answer": text.strip()[:60] if image else None}


def call(route, model, effort, tools, image, extra, order):
    fn = run_messages if route.wire == "messages" else run_chat
    try:
        return fn(route, model, effort, tools, image, extra, order)
    except Exception as e:  # noqa: BLE001 - report and continue
        return {"status": -1, "error": mask(repr(e))}


# ---------------------------------------------------------------------------


def openrouter_endpoints(model):
    try:
        r = requests.get("https://openrouter.ai/api/v1/models/%s/endpoints" % model, timeout=60,
                         headers={"Authorization": "Bearer " + key("openrouter")})
        eps = (r.json().get("data") or {}).get("endpoints") or []
        return [{"provider": e.get("provider_name"), "tag": e.get("tag"), "context": e.get("context_length"),
                 "max_out": e.get("max_completion_tokens"), "quant": e.get("quantization"),
                 "params": sorted(e.get("supported_parameters") or [])[:40]} for e in eps]
    except Exception as e:  # noqa: BLE001
        return mask(repr(e))


def openai_oauth():
    tok = CFG.get("providers", {}).get("openaiOAuth") or {}
    access, exp = tok.get("accessToken"), tok.get("expiresAt") or 0
    out = {"configured": bool(access), "expires_in_s": int(exp - time.time()) if exp else None}
    if not access or (exp and exp < time.time()):
        return out
    r = requests.get("https://api.openai.com/v1/models", headers={"Authorization": "Bearer " + access}, timeout=60)
    out["models_status"] = r.status_code
    if r.status_code == 200:
        # The subscription catalog lists under "models" with a "slug" per
        # entry, not the API-key shape ("data" / "id").
        body = r.json()
        entries = body.get("models") or body.get("data") or []
        out["models"] = {(m.get("slug") or m.get("id")): m.get("supported_reasoning_levels")
                         for m in entries}
    else:
        out["error"] = mask(r.text)
    return out


def openai_key():
    if not key("openai"):
        return {"configured": False}
    r = requests.get("https://api.openai.com/v1/models", headers={"Authorization": "Bearer " + key("openai")}, timeout=60)
    ids = [m["id"] for m in r.json().get("data", [])] if r.status_code == 200 else []
    return {"configured": True, "status": r.status_code, "gpt6": sorted(i for i in ids if i.startswith("gpt-6"))}


def main():
    print("configured providers:", sorted(k for k, v in PROVIDERS.items() if v), flush=True)
    jobs = []
    for route_name, model, efforts, full, extra, order in CASES:
        route = ROUTES[route_name]
        label = "%s/%s" % (route.name if route.wire == "chat" else route.name + "(messages)", model)
        if ONLY and not any(s in label for s in ONLY):
            continue
        if not route.available():
            print("skip (no key):", label, flush=True)
            continue
        settings = [None] + list(efforts) if full else [None] + list(efforts[-1:])
        n = N if full else 2
        jobs.append((label, route, model, "bogus", False, False, extra, order))
        jobs.append((label, route, model, None, False, True, extra, order))
        for eff in settings:
            for tools in (False, True):
                for _ in range(n):
                    jobs.append((label, route, model, eff, tools, False, extra, order))
    print("jobs:", len(jobs), flush=True)
    results = []
    with cf.ThreadPoolExecutor(WORKERS) as ex:
        futs = {ex.submit(call, j[1], j[2], j[3], j[4], j[5], j[6], j[7]): j for j in jobs}
        for f in cf.as_completed(futs):
            j = futs[f]
            res = f.result()
            rec = {"case": j[0], "effort": j[3], "tools": j[4], "image": j[5]}
            rec.update(res)
            results.append(rec)
            print(json.dumps(rec, ensure_ascii=False), flush=True)

    print("\n===== SUMMARY (median reasoning tokens; chars when tokens unreported) =====")
    by = {}
    for r in results:
        if r["image"] or r["effort"] == "bogus":
            continue
        by.setdefault((r["case"], str(r["effort"]), r["tools"]), []).append(r)
    for (case, eff, tools), rs in sorted(by.items()):
        ok = [r for r in rs if r.get("status") == 200 and not r.get("error")]
        toks = [r["reasoning_tokens"] for r in ok if r.get("reasoning_tokens") is not None]
        chars = [r["reasoning_chars"] for r in ok]
        tc = sum(1 for r in ok if r.get("tool_called"))
        line = "%-45s effort=%-6s %-6s ok=%d/%d" % (case, eff, "tools" if tools else "answer", len(ok), len(rs))
        if toks:
            line += " rtok med=%s range=%s-%s" % (int(statistics.median(toks)), min(toks), max(toks))
        if chars:
            line += " rchars med=%s" % int(statistics.median(chars))
        if tools:
            line += " toolcalls=%d" % tc
        errs = {r.get("error") for r in rs if r.get("error")}
        if errs:
            line += " ERR=" + " | ".join(sorted(errs))[:200]
        print(line)
    print("\n----- bogus effort / vision -----")
    for r in sorted(results, key=lambda r: r["case"]):
        if r["effort"] == "bogus":
            print("%-45s bogus-effort status=%s %s" % (r["case"], r.get("status"), r.get("error", "")[:160]))
        if r["image"]:
            print("%-45s vision status=%s answer=%r %s" % (r["case"], r.get("status"), r.get("answer"), r.get("error", "")[:160]))

    if not ONLY or any("openrouter" in s for s in ONLY):
        if key("openrouter"):
            print("\n----- openrouter endpoints -----")
            for _, model, _, _, _, order in CASES:
                if "/" in model:
                    print(model, json.dumps(openrouter_endpoints(model), ensure_ascii=False))
    if not ONLY or any("openai" in s for s in ONLY):
        print("\n----- openai-oauth catalog -----")
        print(json.dumps(openai_oauth(), ensure_ascii=False))
        print("\n----- openai api-key catalog -----")
        print(json.dumps(openai_key(), ensure_ascii=False))


if __name__ == "__main__":
    main()
