#!/usr/bin/env python3
"""Upload this repository to GitHub without pasting file contents into a chat.

Two backends:
  --via mcp   (default) Use the WorkBuddy GitHub connector through the local
              MCP proxy. No PAT needed. The repository must already exist,
              because GitHub App installations cannot create user repositories.
  --via token Use GITHUB_TOKEN and the GitHub REST API. With --create it also
              creates the repository, so this path is fully self-service.

Files come from `git ls-files`. Text files are uploaded here; binary release
artifacts under dist/ are skipped (MCP content is text-only) and travel with
`git push` instead. Everything in .gitignore is excluded automatically.
"""
import argparse
import base64
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DESCRIPTION = (
    "Self-hosted PowerShell one-liner script distributor with a web management "
    "panel: multi-domain, ACME certificates, user auth, script sync."
)
COMMIT_MESSAGE = "Initial commit: MAS Panel self-hosted script distributor with management panel"


def tracked_files():
    out = subprocess.check_output(["git", "-C", str(ROOT), "ls-files"], text=True)
    files = []
    for line in out.splitlines():
        rel = line.strip()
        if not rel:
            continue
        data = (ROOT / rel).read_bytes()
        if b"\x00" in data[:1024]:  # never push compiled binaries
            continue
        # GitHub stores LF; normalize so Windows checkouts don't change blobs.
        text = data.decode("utf-8").replace("\r\n", "\n")
        files.append({"path": rel.replace("\\", "/"), "content": text})
    return files


def decode_sse(raw):
    """The MCP streamable-HTTP endpoint answers with an SSE `data:` frame."""
    if "data: " in raw:
        raw = raw.split("data: ", 1)[1]
    line = raw.strip().split("\n")[0]
    return json.loads(line) if line else {}


class MCPBackend:
    def __init__(self):
        cfg = json.loads(os.environ.get("CODEBUDDY_MCP_CONFIG", "{}"))
        g = cfg.get("mcpServers", {}).get("github", {})
        if not g.get("url"):
            raise RuntimeError("CODEBUDDY_MCP_CONFIG has no github MCP endpoint; use --via token")
        self.url = g["url"]
        self.headers = dict(g.get("headers") or {})
        self.session = None
        self.next_id = 1

    def _post(self, payload):
        h = dict(self.headers)
        h["Content-Type"] = "application/json"
        h["Accept"] = "application/json, text/event-stream"
        if self.session:
            h["Mcp-Session-Id"] = self.session
        req = urllib.request.Request(
            self.url, data=json.dumps(payload).encode("utf-8"), headers=h, method="POST"
        )
        resp = urllib.request.urlopen(req, timeout=180)
        return resp, resp.read().decode("utf-8", "replace")

    def start(self):
        resp, _ = self._post({
            "jsonrpc": "2.0", "id": 1, "method": "initialize",
            "params": {
                "protocolVersion": "2025-03-26", "capabilities": {},
                "clientInfo": {"name": "mas-panel-uploader", "version": "1.0"},
            },
        })
        self.session = resp.headers.get("Mcp-Session-Id")
        self._post({"jsonrpc": "2.0", "method": "notifications/initialized"})
        self.next_id = 2

    def call(self, name, arguments):
        _, raw = self._post({
            "jsonrpc": "2.0", "id": self.next_id, "method": "tools/call",
            "params": {"name": name, "arguments": arguments},
        })
        self.next_id += 1
        data = decode_sse(raw)
        if "error" in data:
            raise RuntimeError("MCP error: " + json.dumps(data["error"]))
        result = data.get("result", {})
        texts = [c.get("text", "") for c in result.get("content", []) if c.get("type") == "text"]
        text = "\n".join(texts)
        if result.get("isError"):
            raise RuntimeError(text.strip() or "MCP tool returned an error")
        return text

    def repo_exists(self, owner, repo):
        # list_branches returns 200 (possibly an empty list) for an existing but
        # empty repository, and 404 only when the repository does not exist.
        try:
            self.call("list_branches", {"owner": owner, "repo": repo})
            return True
        except RuntimeError as exc:
            msg = str(exc)
            return not ("404" in msg or "Not Found" in msg)

    def push(self, owner, repo, branch, files):
        return self.call("push_files", {
            "owner": owner, "repo": repo, "branch": branch,
            "files": files, "message": COMMIT_MESSAGE,
        })


class RESTBackend:
    def __init__(self, token):
        if not token:
            raise RuntimeError("GITHUB_TOKEN is empty; export it first")
        self.token = token

    def req(self, method, path, payload=None):
        url = "https://api.github.com" + path
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        h = {
            "Authorization": "Bearer " + self.token,
            "Accept": "application/vnd.github+json",
            "User-Agent": "mas-panel-uploader",
            "X-GitHub-Api-Version": "2022-11-28",
        }
        if data is not None:
            h["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=h, method=method)
        try:
            resp = urllib.request.urlopen(req, timeout=60)
            raw = resp.read().decode("utf-8", "replace")
            return resp.status, (json.loads(raw) if raw else {})
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", "replace")
            try:
                return e.code, json.loads(raw)
            except ValueError:
                return e.code, {"message": raw[:300]}

    def repo_exists(self, owner, repo):
        return self.req("GET", f"/repos/{owner}/{repo}")[0] == 200

    def create_repo(self, repo, private):
        code, data = self.req("POST", "/user/repos", {
            "name": repo, "description": DESCRIPTION,
            "private": private, "auto_init": False,
        })
        if code not in (200, 201):
            raise RuntimeError(f"create repository failed: HTTP {code} {data.get('message')}")
        return data.get("html_url", "")

    def push(self, owner, repo, branch, files):
        done = 0
        for f in files:
            path = f"/repos/{owner}/{repo}/contents/{f['path']}"
            code, cur = self.req("GET", path + "?ref=" + branch)
            payload = {
                "message": COMMIT_MESSAGE,
                "content": base64.b64encode(f["content"].encode("utf-8")).decode("ascii"),
                "branch": branch,
            }
            if code == 200 and cur.get("sha"):
                payload["sha"] = cur["sha"]
            code, res = self.req("PUT", path, payload)
            if code not in (200, 201):
                raise RuntimeError(f"upload {f['path']} failed: HTTP {code} {res.get('message')}")
            done += 1
            print(f"  [{done}/{len(files)}] {f['path']}")
        return f"{done} files uploaded"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--via", choices=["mcp", "token"], default="mcp")
    ap.add_argument("--owner", default="wcwtfhvk")
    ap.add_argument("--repo", default="mas-panel")
    ap.add_argument("--branch", default="main")
    ap.add_argument("--create", action="store_true", help="token backend: create the repo if missing")
    ap.add_argument("--private", action="store_true", help="token backend: create as private")
    ap.add_argument("--check", action="store_true", help="only check whether the repo exists")
    args = ap.parse_args()

    backend = MCPBackend() if args.via == "mcp" else RESTBackend(os.environ.get("GITHUB_TOKEN", ""))
    if args.via == "mcp":
        backend.start()

    exists = backend.repo_exists(args.owner, args.repo)
    print(f"repository {args.owner}/{args.repo}: " + ("exists" if exists else "not found"))
    if not exists and args.via == "token" and args.create:
        url = backend.create_repo(args.repo, args.private)
        print("created: " + url)
        exists = True
    if args.check:
        return 0 if exists else 2
    if not exists:
        print("Create the empty repository first, then re-run this script.", file=sys.stderr)
        return 2

    files = tracked_files()
    total = sum(len(f["content"]) for f in files)
    print(f"uploading {len(files)} files ({total} bytes) to {args.owner}/{args.repo}@{args.branch}")
    try:
        result = backend.push(args.owner, args.repo, args.branch, files)
    except Exception as exc:
        if args.via == "mcp" and "403" in str(exc):
            print("GitHub App token has no contents:write on this repository.", file=sys.stderr)
            print("Fix C: git push -u origin main  (uses local Git Credential Manager)", file=sys.stderr)
            print("Fix A: GitHub > Settings > Applications > installed App > Configure >", file=sys.stderr)
            print("       Repository access: mas-panel, Permissions > Contents: Read and write", file=sys.stderr)
            print("Fix B: read -rsp 'GITHUB_TOKEN: ' GITHUB_TOKEN; echo; export GITHUB_TOKEN", file=sys.stderr)
            print("       python deploy/github-upload.py --via token", file=sys.stderr)
        raise
    print("=== result ===")
    print(result.strip()[:2000])
    print(f"=== https://github.com/{args.owner}/{args.repo} ===")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        print("ERROR: " + str(exc), file=sys.stderr)
        sys.exit(1)
