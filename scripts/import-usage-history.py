#!/usr/bin/env python3
"""Adds past usage from the local Claude Code and Codex logs to the usage history.

    scripts/import-usage-history.py --claude-auth INDEX --codex-auth INDEX [--days 90] [--dry-run]

The proxy only knows requests from the day it started recording. This fills the
time before that once, up to the first recorded hour. It reads token counts,
models and times from the logs, never their text.
"""

import argparse
import collections
import datetime
import glob
import json
import multiprocessing
import os
import sys
import time

HOME = os.path.expanduser("~")


def recorded_hours(path):
    with open(path) as lines:
        for raw in lines:
            try:
                yield json.loads(raw)["use"]["h"]
            except (ValueError, KeyError):  # a limit reading, or a damaged line
                continue


def unix(stamp):
    return datetime.datetime.fromisoformat(stamp.replace("Z", "+00:00")).timestamp()


def claude(path):
    """Yields one entry per message; streaming repeats a message with growing counts."""
    found = {}
    with open(path, encoding="utf-8", errors="replace") as lines:
        for raw in lines:
            if '"usage"' not in raw or '"assistant"' not in raw:
                continue
            try:
                entry = json.loads(raw)
                message = entry["message"]
                model, usage = message["model"], message["usage"]
                if entry["type"] != "assistant" or not model.startswith("claude-"):
                    continue
                written = usage.get("cache_creation_input_tokens") or 0
                long = (usage.get("cache_creation") or {}).get("ephemeral_1h_input_tokens") or 0
                found[message["id"]] = (unix(entry["timestamp"]), "claude", model, "claude-cli", {
                    "i": usage.get("input_tokens") or 0,
                    "r": usage.get("cache_read_input_tokens") or 0,
                    "w": written,
                    "wl": min(long, written),
                    "o": usage.get("output_tokens") or 0,
                    "t": (usage.get("output_tokens_details") or {}).get("thinking_tokens") or 0,
                })
            except (ValueError, KeyError, TypeError, AttributeError):
                continue
    return list(found.items())


def codex(path):
    """Yields one entry per request; a fork repeats the events of its origin."""
    found, model, client = {}, None, "codex_cli_rs"
    with open(path, encoding="utf-8", errors="replace") as lines:
        for raw in lines:
            if not any(kind in raw[:400] for kind in ('"token_count"', '"turn_context"', '"session_meta"')):
                continue
            try:
                entry = json.loads(raw)
                payload = entry["payload"]
                if entry["type"] == "session_meta":
                    client = payload.get("originator") or client
                elif entry["type"] == "turn_context":
                    model = payload.get("model") or model
                elif payload.get("type") == "token_count" and payload.get("info") and model:
                    last, total = payload["info"]["last_token_usage"], payload["info"]["total_token_usage"]
                    read = last.get("cached_input_tokens") or 0
                    written = last.get("cache_write_input_tokens") or 0
                    found.setdefault((total["total_tokens"], last["total_tokens"], last["output_tokens"], model), (
                        unix(entry["timestamp"]), "codex", model, client, {
                            "i": max(0, last["input_tokens"] - read - written),
                            "r": read,
                            "w": written,
                            "o": last["output_tokens"],
                            "t": last.get("reasoning_output_tokens") or 0,
                        }))
            except (ValueError, KeyError, TypeError, AttributeError):
                continue
    return list(found.items())


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--claude-auth", default="", help="auth_index of the Claude account")
    parser.add_argument("--codex-auth", default="", help="auth_index of the Codex account")
    parser.add_argument("--days", type=int, default=90)
    parser.add_argument("--dir", default=f"{HOME}/.cli-proxy-api/usage-history")
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()

    marker = os.path.join(args.dir, "imported")
    if os.path.exists(marker) and not args.dry_run:
        sys.exit(f"already imported, see {marker}")
    hours = [hour for path in glob.glob(os.path.join(args.dir, "usage-*.jsonl")) for hour in recorded_hours(path)]
    if not hours and not args.dry_run:
        # The proxy may hold requests that this import would count again.
        sys.exit("nothing recorded yet, run this again five minutes after the first request")
    until = min(hours, default=time.time())
    since = time.time() - args.days * 86400

    os.nice(10)
    totals = collections.defaultdict(collections.Counter)
    auths = {"claude": args.claude_auth, "codex": args.codex_auth}
    for read, pattern in ((claude, ".claude/projects/**/*.jsonl"), (codex, ".codex/sessions/**/*.jsonl")):
        paths = [path for path in glob.glob(os.path.join(HOME, pattern), recursive=True) if os.path.getmtime(path) >= since]
        seen = {}
        with multiprocessing.Pool(4) as pool:
            for entries in pool.imap_unordered(read, paths, chunksize=8):
                for key, entry in entries:
                    if key not in seen or entry[4]["o"] > seen[key][4]["o"]:
                        seen[key] = entry
        for at, provider, model, client, counts in seen.values():
            if since <= at < until:
                totals[int(at // 3600 * 3600), provider, auths[provider], model, client].update(counts, n=1)

    months, summary = collections.defaultdict(list), collections.defaultdict(collections.Counter)
    for (hour, provider, auth, model, client), counts in sorted(totals.items()):
        use = {"h": hour, "p": provider, "a": auth, "m": model, "c": client, **{k: v for k, v in counts.items() if v}}
        name = datetime.datetime.fromtimestamp(hour, datetime.timezone.utc).strftime("%Y-%m")
        months[name].append(json.dumps({"use": use}) + "\n")
        summary[model].update(counts)
    for model, counts in sorted(summary.items(), key=lambda item: -item[1]["n"]):
        print(f"{model:32} {counts['n']:>8} requests {sum(counts[k] for k in 'irwo') / 1e6:>10.1f} M tokens")
    if args.dry_run:
        return
    os.makedirs(args.dir, mode=0o700, exist_ok=True)
    # The marker comes first: an interrupted import must not count anything twice.
    with open(marker, "x") as file:
        file.write(f"{datetime.datetime.now().isoformat(timespec='seconds')} up to {int(until)}\n")
    for name, lines in months.items():
        # Unbuffered, so the running proxy cannot append in the middle of it.
        path = os.path.join(args.dir, f"usage-{name}.jsonl")
        with os.fdopen(os.open(path, os.O_CREAT | os.O_WRONLY | os.O_APPEND, 0o600), "wb", 0) as file:
            file.write("".join(lines).encode())


if __name__ == "__main__":
    main()
