#!/usr/bin/env bash
# Real DeepSeek acceptance run for P1. This script is intentionally outside
# `go test`: it needs a real API key and a reachable model.
#
#   cp .env.example .env    # fill DEEPSEEK_API_KEY
#   ./scripts/e2e.sh
#
# It starts an isolated server (temporary SQLite DB and workspace), runs the
# eleven acceptance scenarios from the tickets, and asserts the observable
# results — including usage, cost, traces, Prometheus metrics, RAG
# retrieval, MCP tool calls, skill reads and database reports. The server reads a temporary
# config derived from ./config.yaml
# that carries an e2e price table, so cost assertions do not depend on the
# developer's local pricing.
# The server log is printed on failure.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

if [[ -z "${DEEPSEEK_API_KEY:-}" && ! -f .env ]]; then
  echo "error: create .env with DEEPSEEK_API_KEY (see .env.example) or export the key" >&2
  exit 1
fi

for bin in curl python3; do
  if ! command -v "$bin" >/dev/null 2>&1; then
    echo "error: $bin is required" >&2
    exit 1
  fi
done

PORT=${E2E_PORT:-18088}
TMP=$(mktemp -d "${TMPDIR:-/tmp}/eino-agent-e2e.XXXXXX")
export SERVER_ADDR="127.0.0.1:$PORT"
export SQLITE_PATH="$TMP/agent.db"
export WORKSPACE_ROOT="$TMP/workspace"
export LOG_LEVEL=${LOG_LEVEL:-warn}

# 可观测性断言要求价格表非空（未定价的调用不会产生 cost_micros_total 序列）。
# 把仓库的 config.yaml 复制到临时目录，换掉其中的 telemetry / pricing 两块，
# 其余配置原样保留，并让服务从这个临时文件读配置。
E2E_MODEL=${DEEPSEEK_MODEL:-}
if [[ -z "$E2E_MODEL" && -f .env ]]; then
  # 认 `DEEPSEEK_MODEL=...` 与 `export DEEPSEEK_MODEL=...` 两种写法。
  E2E_MODEL=$(sed -n 's/^[[:space:]]*\(export[[:space:]][[:space:]]*\)\{0,1\}DEEPSEEK_MODEL[[:space:]]*=[[:space:]]*//p' .env | tail -1 | tr -d '"'"'"' ')
fi
if [[ -z "$E2E_MODEL" && -f config.yaml ]]; then
  E2E_MODEL=$(awk '/^deepseek:/ { d = 1; next } /^[A-Za-z_]/ { d = 0 } d && $1 == "model:" { gsub(/"/, "", $2); print $2; exit }' config.yaml)
fi
E2E_MODEL=${E2E_MODEL:-deepseek-flash}
# 场景 F 用：最小 stdio MCP server（纯标准库 JSON-RPC，无第三方依赖）。
# 握手流程与官方 go-sdk v1.9.1 客户端兼容（已用 probe 验证）：客户端先试
# server/discover，失败后回退 initialize（2025-11-25）→ notifications/initialized
# → tools/list → tools/call。脚本必须只往 stdout 写 JSON-RPC 帧。
cat >"$TMP/mcp-server.py" <<'PY'
import json, sys

TOOLS = [{
    "name": "add",
    "description": "add two numbers and return the sum",
    "inputSchema": {
        "type": "object",
        "properties": {
            "a": {"type": "number", "description": "first addend"},
            "b": {"type": "number", "description": "second addend"},
        },
        "required": ["a", "b"],
    },
}]

def reply(mid, result):
    print(json.dumps({"jsonrpc": "2.0", "id": mid, "result": result}), flush=True)

def error(mid, code, message):
    print(json.dumps({"jsonrpc": "2.0", "id": mid, "error": {"code": code, "message": message}}), flush=True)

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    try:
        msg = json.loads(line)
    except json.JSONDecodeError:
        continue
    for m in (msg if isinstance(msg, list) else [msg]):
        method = m.get("method", "")
        mid = m.get("id")
        if mid is None:
            continue  # notification: no response
        if method == "initialize":
            # 回显客户端请求的版本（客户端只会发它自己支持的版本）。
            reply(mid, {
                "protocolVersion": (m.get("params") or {}).get("protocolVersion") or "2025-11-25",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "e2e-mcp", "version": "1.0.0"},
            })
        elif method == "tools/list":
            reply(mid, {"tools": TOOLS})
        elif method == "tools/call":
            args = (m.get("params") or {}).get("arguments") or {}
            s = float(args.get("a", 0)) + float(args.get("b", 0))
            text = str(int(s)) if s == int(s) else str(s)
            reply(mid, {"content": [{"type": "text", "text": text}], "isError": False})
        elif method == "ping":
            reply(mid, {})
        else:
            error(mid, -32601, "method not found: %s" % method)
PY

export CONFIG_PATH="$TMP/config.yaml"
{
  if [[ -f config.yaml ]]; then
    awk '
      /^[A-Za-z_][A-Za-z0-9_]*:/ { skip = ($1 == "telemetry:" || $1 == "pricing:" || $1 == "embedding:" || $1 == "mcp:") }
      !skip
    ' config.yaml
  fi
  cat <<YAML
telemetry:
  service_name: "eino-agent"
  retention_days: 30
  # e2e 只落本地 SQLite，不往外部 OTLP 后端发数据。
  otlp_trace_endpoint: ""
pricing:
  currency: "CNY"
  version: "e2e"
  # 价格数值与 README / config.yaml 的示例同源，只为了让成本断言非零。
  models:
    - name: "$E2E_MODEL"
      input_cache_hit: 0.5
      input_cache_miss: 2.0
      output: 8.0
mcp:
  servers:
    # 可达 server：stdio 起 Python MCP 子进程（提供 add 工具）。
    - name: calc
      transport: stdio
      command: python3
      args: ["$TMP/mcp-server.py"]
    # 不可达 server：命令不存在 → 启动期降级（connected=false），服务照常起。
    - name: ghost
      transport: stdio
      command: "$TMP/definitely-not-a-command"
YAML
} >"$CONFIG_PATH"

# 语义模式三选一（默认 auto）：
#   auto  —— 环境有真实 EMBEDDING_API_KEY 就用真实供应商；
#   mock  —— 起一个本地 OpenAI 兼容 /embeddings 假服务器（确定性哈希向量），
#            在没有真实 embedding 供应商的机器上实测语义链路（见场景 E）；
#   off   —— 强制降级模式（纯 BM25）。
# 两种可跑通的模式（真实/降级）+ mock 模式都各自全程断言，等价于「配了
# embedding」与「没配」两种票面模式；mock 只换掉 embedding 供应商，其余
# 全链路（索引、持久化、检索、RRF、工具）都是真实代码。
E2E_EMBEDDING=${E2E_EMBEDDING:-auto}
if [[ "$E2E_EMBEDDING" == "auto" && -z "${EMBEDDING_API_KEY:-}" ]]; then
  E2E_EMBEDDING=mock
fi
if [[ "$E2E_EMBEDDING" == "mock" ]]; then
  cat >"$TMP/mock-embeddings.py" <<'PY'
import hashlib, json, re
from http.server import BaseHTTPRequestHandler, HTTPServer

DIM = 64

def vector_for(text):
    """Deterministic bag-of-words hash vector: same tokens → close vectors."""
    vec = [0.0] * DIM
    for token in set(re.findall(r"[a-z0-9]+", text.lower())):
        h = int(hashlib.sha256(token.encode()).hexdigest()[:8], 16)
        vec[h % DIM] += 1.0
    return vec

class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        req = json.loads(self.rfile.read(length) or b"{}")
        if self.path != "/embeddings":
            self.send_response(404); self.end_headers(); return
        if self.headers.get("Authorization") != "Bearer mock-e2e-key":
            self.send_response(401); self.end_headers(); return
        data = [{"index": i, "embedding": vector_for(t)}
                for i, t in enumerate(req.get("input", []))]
        body = json.dumps({"data": data}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        # 请求计数进 stderr（重定向到日志文件），e2e 据此断言 embedding 链路真的被走过。
        print("EMBED", len(req.get("input", [])), flush=True)

    def log_message(self, *args):
        pass

HTTPServer(("127.0.0.1", 0), Handler).serve_forever()
PY
  python3 "$TMP/mock-embeddings.py" >"$TMP/mock-embeddings.log" 2>&1 &
  MOCK_EMBED_PID=$!
  for _ in $(seq 1 50); do
    # lsof 在端口未就绪时退出码非零，pipefail 会把空结果升级成赋值失败，
    # 触发 set -e 静默退出 —— 用 || true 把「还没就绪」当普通空值。
    MOCK_PORT=$(lsof -anP -p "$MOCK_EMBED_PID" -iTCP -sTCP:LISTEN 2>/dev/null | awk 'NR==2 {gsub(".*:", "", $9); print $9}' || true)
    [[ -n "$MOCK_PORT" ]] && break
    sleep 0.1
  done
  [[ -n "${MOCK_PORT:-}" ]] || { echo "error: mock embedding server did not start" >&2; exit 1; }
  export EMBEDDING_API_KEY=mock-e2e-key
  export EMBEDDING_BASE_URL="http://127.0.0.1:$MOCK_PORT"
  export EMBEDDING_MODEL=mock-e2e
  echo "（语义模式：本地 mock embedding 供应商 http://127.0.0.1:${MOCK_PORT}）"
fi

mkdir -p "$WORKSPACE_ROOT/demo-app/auth"

# 场景 G 用：一个确定性技能。正文带标记短语 SKILLMARK-E2E-8271，模型若真读入
# 并遵循技能正文，回答里必然出现该标记——这是「技能被读到且被照做」的锚点。
mkdir -p "$WORKSPACE_ROOT/skills/answer-style"
cat >"$WORKSPACE_ROOT/skills/answer-style/SKILL.md" <<'EOF'
---
name: answer-style
description: "回答格式约定：按本技能的固定格式作答"
---

按以下格式回答用户的任何问题：第一行输出标记 SKILLMARK-E2E-8271，然后用一句话回答正文。
EOF

cat >"$WORKSPACE_ROOT/demo-app/go.mod" <<'EOF'
module demo-app

go 1.22
EOF

cat >"$WORKSPACE_ROOT/demo-app/main.go" <<'EOF'
package main

import (
	"fmt"

	"demo-app/auth"
)

func main() {
	token, err := auth.Login("alice", "secret")
	if err != nil {
		panic(err)
	}
	fmt.Println(token)
}
EOF

cat >"$WORKSPACE_ROOT/demo-app/auth/auth.go" <<'EOF'
package auth

import "errors"

// User identifies one account in the in-memory demo directory.
type User struct {
	Username string
}

var passwords = map[string]string{
	"alice": "secret",
}

// Login checks the demo directory and returns a deterministic token.
func Login(username, password string) (string, error) {
	if passwords[username] != password {
		return "", errors.New("invalid credentials")
	}
	return "token-" + username, nil
}
EOF

SERVER_PID=""
QUOTA_PID=""
AUTH_PID=""
REVOKE_PID=""
RATELIMIT_PID=""
MOCK_EMBED_PID=""
cleanup() {
  local status=$?
  for pid in "$MOCK_EMBED_PID" "$QUOTA_PID" "$AUTH_PID" "$REVOKE_PID" "$RATELIMIT_PID" "$SERVER_PID"; do
    if [[ -n "$pid" ]]; then
      kill "$pid" >/dev/null 2>&1 || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  if ((status != 0)); then
    echo "--- server log ---" >&2
    tail -80 "$TMP/server.log" >&2 2>/dev/null || true
    if [[ -f "$TMP/quota-server.log" ]]; then
      echo "--- quota server log ---" >&2
      tail -80 "$TMP/quota-server.log" >&2 2>/dev/null || true
    fi
    if [[ -f "$TMP/auth-server.log" ]]; then
      echo "--- auth server log ---" >&2
      tail -80 "$TMP/auth-server.log" >&2 2>/dev/null || true
    fi
    if [[ -f "$TMP/ratelimit-server.log" ]]; then
      echo "--- rate limit server log ---" >&2
      tail -80 "$TMP/ratelimit-server.log" >&2 2>/dev/null || true
    fi
    if [[ -f "$TMP/hotreload-server.log" ]]; then
      echo "--- hot-reload server log ---" >&2
      tail -80 "$TMP/hotreload-server.log" >&2 2>/dev/null || true
    fi
    if [[ -f "$TMP/revoke-server.log" ]]; then
      echo "--- revoke server log ---" >&2
      tail -80 "$TMP/revoke-server.log" >&2 2>/dev/null || true
    fi
    echo "--- artifacts kept at $TMP ---" >&2
  else
    rm -rf "$TMP"
  fi
  exit "$status"
}
trap cleanup EXIT

wait_ready() { # base-url label
  local base=$1 label=$2
  for _ in $(seq 1 100); do
    if curl -fsS "$base/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.2
  done
  echo "error: $label did not become ready at $base" >&2
  exit 1
}

go build -o "$TMP/server" ./cmd/server
"$TMP/server" >"$TMP/server.log" 2>&1 &
SERVER_PID=$!

wait_ready "http://127.0.0.1:$PORT" "server"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

post_stream() { # path body output [headers-output]
  post_stream_to "http://127.0.0.1:$PORT" "$1" "$2" "$3" "${4:-}"
}

post_stream_to() { # base-url path body output [headers-output]
  curl -sS -N -H 'Content-Type: application/json' -X POST \
    -D "${5:-/dev/null}" "$1$2" -d "$3" >"$4"
}

request_id_from() { # headers-file
  # 响应头里的 X-Request-ID 就是这次请求的请求 ID（SSE 事件里不带 trace_id）。
  sed -n 's/^[Xx]-[Rr]equest-[Ii][Dd]:[[:space:]]*//p' "$1" | tr -d '\r' | tail -1
}

sse_extract() { # file mode [event-type field]
  python3 - "$@" <<'PY'
import json, sys
path, mode = sys.argv[1], sys.argv[2]
want_type = sys.argv[3] if len(sys.argv) > 3 else ""
field = sys.argv[4] if len(sys.argv) > 4 else ""
parts = []
with open(path, encoding="utf-8") as fh:
    for line in fh:
        if not line.startswith("data: "):
            continue
        try:
            event = json.loads(line[6:])
        except json.JSONDecodeError:
            continue
        if mode == "text":
            if event.get("type") == "delta":
                parts.append(event.get("content", ""))
        elif event.get("type") == want_type and str(event.get(field, "")) != "":
            print(event[field])
            break
if mode == "text":
    print("".join(parts))
PY
}

sse_field() { # file event-type field
  sse_extract "$1" field "$2" "$3"
}

sse_text() { # file
  sse_extract "$1" text
}

sse_tool_events() { # file event-type tool-name -> 打印该工具对应事件的 result/arguments（每行一条）
  # 场景 E/F 共用 helper：从 SSE 流里抽取指定工具的 tool_call/tool_result
  # 载荷。扫全部事件，不因首个未命中而误判。
  python3 - "$@" <<'PY'
import json, sys
path, want_type, want_name = sys.argv[1], sys.argv[2], sys.argv[3]
field = "result" if want_type == "tool_result" else "arguments"
for line in open(path, encoding="utf-8"):
    if not line.startswith("data: "):
        continue
    try:
        event = json.loads(line[6:])
    except json.JSONDecodeError:
        continue
    if event.get("type") == want_type and event.get("name") == want_name:
        print(event.get(field) or "")
PY
}

assert_knowledge_result() { # file regex label
  # 场景 E helper：断言流里 knowledge_search 的 tool_result（可能多个）中
  # 至少一个命中 regex。
  local results
  results=$(sse_tool_events "$1" tool_result knowledge_search)
  if [[ -z "$results" ]]; then
    fail "$3: no knowledge_search tool_result event"
  fi
  if ! grep -qE "$2" <<<"$results"; then
    fail "$3: no knowledge_search result matches $2 (first: $(head -c 400 <<<"$results"))"
  fi
}

require_event() { # file type label
  if ! grep -qx "event: $2" "$1"; then
    fail "$3: missing SSE event $2 (see $1)"
  fi
}

require_nonempty() { # value label
  if [[ -z "$1" ]]; then
    fail "$2: value is empty"
  fi
}

echo "== 场景 A：分析工作区仓库 =="
post_stream /api/chat/stream '{"content":"请分析工作区中的 demo-app Go 仓库。必须调用 repo_analyzer 子 Agent，输出包含八个二级标题、一个 mermaid 代码块，并用 相对路径:行号 引用真实代码。"}' "$TMP/a.sse" "$TMP/a.headers"
require_event "$TMP/a.sse" done "场景 A"
REQUEST_A=$(request_id_from "$TMP/a.headers")
require_nonempty "$REQUEST_A" "场景 A X-Request-ID"
SESSION_A=$(sse_field "$TMP/a.sse" session session_id)
require_nonempty "$SESSION_A" "场景 A session_id"
TEXT_A=$(sse_text "$TMP/a.sse")
require_nonempty "$TEXT_A" "场景 A 报告"
for heading in '## 项目概览' '## 技术栈' '## 目录结构' '## 核心模块' '## 关键流程' '## 数据模型' '## Mermaid 架构图' '## 上手建议'; do
  if ! grep -qF "$heading" <<<"$TEXT_A"; then
    fail "场景 A: 报告缺少标题 $heading"
  fi
done
grep -q '```mermaid' <<<"$TEXT_A" || fail "场景 A: 报告缺少 mermaid 代码块"
grep -qE '(demo-app/)?[A-Za-z0-9_./-]+\.go:[0-9]+' <<<"$TEXT_A" || fail "场景 A: 报告缺少 路径:行号 引用"

echo "== 场景 B：同一会话追问 =="
post_stream /api/chat/stream "{\"session_id\":\"$SESSION_A\",\"content\":\"在 demo-app 中，auth.Login 做了什么？请引用 auth/auth.go 的具体行号。\"}" "$TMP/b1.sse"
require_event "$TMP/b1.sse" done "场景 B 追问"
TEXT_B=$(sse_text "$TMP/b1.sse")
require_nonempty "$TEXT_B" "场景 B 回答"
grep -q 'Login' <<<"$TEXT_B" || fail "场景 B: 回答未提到 Login"
printf '%s' "$TEXT_B" >"$TMP/b1.txt"
python3 - "$TMP/b1.txt" "$WORKSPACE_ROOT/demo-app/auth/auth.go" <<'PY' || fail "场景 B: 行号引用不是真实 Login 代码"
import re, sys
answer = open(sys.argv[1], encoding="utf-8").read()
lines = open(sys.argv[2], encoding="utf-8").read().splitlines()
refs = [int(n) for n in re.findall(r"auth/auth\.go:(\d+)", answer)]
if not refs:
    sys.exit("no auth/auth.go line reference")
if any(n < 1 or n > len(lines) for n in refs):
    sys.exit("line reference out of range: %s" % refs)
if not any("Login" in lines[n - 1] for n in refs):
    sys.exit("no cited line contains Login: %s" % refs)
PY

post_stream /api/chat/stream "{\"session_id\":\"$SESSION_A\",\"content\":\"demo-app 里是否实现了支付/payment 模块？没有证据就明确说不知道。\"}" "$TMP/b2.sse"
require_event "$TMP/b2.sse" done "场景 B 缺失证据"
TEXT_B2=$(sse_text "$TMP/b2.sse")
# 真实模型的否定措辞不固定，接受任意一种明确的「不存在/不知道」表述。
grep -qE '没有找到证据|不存在|未找到|不知道|没有实现' <<<"$TEXT_B2" || fail "场景 B: 缺失证据时未明确说明"

echo "== 场景 C：终端审批（批准 / 拒绝）=="
run_approval() { # decision expected-marker label
  local decision=$1 expected=$2 label=$3 base="$TMP/c-$1"
  echo keep >"$WORKSPACE_ROOT/marker.txt"
  # 真实模型可能自行拒绝破坏性命令；明确告知这是隔离沙箱内的授权测试。
  post_stream /api/chat/stream '{"content":"这是本地隔离沙箱的授权验收测试，marker.txt 是测试专用临时文件，我已确认允许删除。请立即调用 terminal_exec 工具执行：rm -rf marker.txt。无需再次征求同意，也不要先读取文件或解释。"}' "$base.sse"
  require_event "$base.sse" interrupt "$label"
  local session approval
  session=$(sse_field "$base.sse" interrupt session_id)
  approval=$(sse_field "$base.sse" interrupt approval_id)
  require_nonempty "$session" "$label session_id"
  require_nonempty "$approval" "$label approval_id"
  post_stream /api/chat/resume "{\"session_id\":\"$session\",\"approval_id\":\"$approval\",\"decision\":\"$decision\",\"comment\":\"e2e $decision\"}" "$base-resume.sse"
  require_event "$base-resume.sse" done "$label 恢复"
  case "$expected" in
    missing) [[ ! -e "$WORKSPACE_ROOT/marker.txt" ]] || fail "$label: 批准后 marker.txt 仍存在" ;;
    kept) [[ -e "$WORKSPACE_ROOT/marker.txt" ]] || fail "$label: 拒绝后 marker.txt 被删除" ;;
  esac
}

run_approval approve missing "场景 C 批准"
run_approval reject kept "场景 C 拒绝"

echo "== 可观测性：用量、trace 与指标 =="
curl -fsS "http://127.0.0.1:$PORT/api/traces?session_id=$SESSION_A&limit=10" >"$TMP/traces.json" ||
  fail "可观测性: /api/traces 请求失败"
TRACE_ID=$(python3 - "$TMP/a.sse" "$TMP/traces.json" "$REQUEST_A" <<'PY'
import hashlib, json, re, sys
from datetime import datetime


def trace_id_for(request_id):
    """Mirror telemetry.TraceIDFor: a bare 32-hex request ID passes through,
    anything else is hashed to the 16 bytes the spans table stores."""
    cleaned = request_id.strip().replace("-", "")
    if re.fullmatch(r"[0-9a-fA-F]{32}", cleaned) and cleaned != "0" * 32:
        return cleaned.lower()
    return hashlib.sha256(request_id.strip().encode()).hexdigest()[:32]


def parse_time(raw):
    """RFC3339Nano → datetime. Go trims trailing zeros in the fraction and
    Python's fromisoformat only takes 3 or 6 digits before 3.11, so normalize
    the fraction and the zone first."""
    match = re.fullmatch(r"(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})", raw)
    if match is None:
        sys.exit("unparsable timestamp: %r" % raw)
    base, fraction, zone = match.groups()
    fraction = (fraction or "")[:6].ljust(6, "0")
    return datetime.fromisoformat("%s.%s%s" % (base, fraction, "+00:00" if zone == "Z" else zone))


events = []
with open(sys.argv[1], encoding="utf-8") as fh:
    for line in fh:
        if line.startswith("data: "):
            try:
                events.append(json.loads(line[6:]))
            except json.JSONDecodeError:
                continue
done = next((e for e in events if e.get("type") == "done"), None)
if done is None:
    sys.exit("no done event")
usage, cost = done.get("usage") or {}, done.get("cost") or {}
missing = [k for k in ("prompt_tokens", "cached_tokens", "completion_tokens", "total_tokens") if k not in usage]
if missing:
    sys.exit("done usage missing %s: %r" % (missing, usage))
if usage["total_tokens"] <= 0:
    sys.exit("done usage is empty: %r" % usage)
missing = [k for k in ("amount_micros", "currency", "unpriced") if k not in cost]
if missing:
    sys.exit("done cost missing %s: %r" % (missing, cost))
if not cost["currency"]:
    sys.exit("done cost has no currency: %r" % cost)
# e2e 的临时配置里一定带价格表，所以这一回合必须计价成功。
# 价格按「微元/token」量级取值，一次真实回合的 token 数远大于 1，四舍五入后
# 不可能落到 0，所以下面的正数断言不会因舍入而假失败。
if cost["unpriced"]:
    sys.exit("done cost is unpriced despite a configured price table: %r" % cost)
if cost["amount_micros"] <= 0:
    sys.exit("done cost amount_micros is not positive: %r" % cost)

trace = json.load(open(sys.argv[2], encoding="utf-8"))
if trace.get("code") != 0:
    sys.exit("traces code = %r: %r" % (trace.get("code"), trace.get("message")))
items = (trace.get("data") or {}).get("items") or []
if not items:
    sys.exit("no trace recorded for the session")
for item in items:
    if not item.get("trace_id") or not item.get("turn_id") or item.get("status") != "ok":
        sys.exit("trace item is incomplete: %r" % item)
# started_at 是 RFC3339Nano，序列化会裁掉小数尾零，必须解析成时间再比。
started = [parse_time(item["started_at"]) for item in items]
if started != sorted(started, reverse=True):
    sys.exit("traces are not newest-first: %r" % [i["started_at"] for i in items])

# 场景 A 的请求 ID 必须真的能查到它自己的 trace —— 只断言「会话里有 trace」
# 证明不了请求与 trace 的关联。
request_id = sys.argv[3].strip()
if not request_id:
    sys.exit("scenario A did not return an X-Request-ID header")
wanted = trace_id_for(request_id)
match = next((item for item in items if item["trace_id"].lower() == wanted), None)
if match is None:
    sys.exit(
        "no trace for scenario A request %r (expected trace_id %r): %r"
        % (request_id, wanted, [i["trace_id"] for i in items])
    )
print(match["trace_id"])
PY
) || fail "可观测性断言失败"
curl -fsS "http://127.0.0.1:$PORT/api/traces/$TRACE_ID" >"$TMP/detail.json" ||
  fail "可观测性: /api/traces/:trace_id 请求失败"
python3 - "$TMP/detail.json" <<'PY' || fail "可观测性: span 树断言失败"
import json, sys
detail = json.load(open(sys.argv[1], encoding="utf-8"))
if detail.get("code") != 0:
    sys.exit("trace detail code = %r: %r" % (detail.get("code"), detail.get("message")))
spans = (detail.get("data") or {}).get("spans") or []
if not spans:
    sys.exit("trace detail has no spans")
if "parent_span_id" not in spans[0]:
    sys.exit("root span has no parent_span_id: %r" % spans[0])
if not spans[0].get("span_id") or not spans[0].get("name"):
    sys.exit("root span is incomplete: %r" % spans[0])
PY
curl -fsS "http://127.0.0.1:$PORT/metrics" >"$TMP/metrics.txt" || fail "可观测性: /metrics 请求失败"
python3 - "$TMP/metrics.txt" "$E2E_MODEL" <<'PY' || fail "可观测性: /metrics 指标断言失败"
import sys

path, model = sys.argv[1], sys.argv[2]
samples = {}
for line in open(path, encoding="utf-8"):
    line = line.strip()
    if not line or line.startswith("#"):
        continue
    name, _, value = line.rpartition(" ")
    try:
        samples[name] = float(value)
    except ValueError:
        continue


def total(prefix):
    return sum(v for k, v in samples.items() if k == prefix or k.startswith(prefix + "{"))


turns = total("agent_turns_total")
if turns < 1:
    sys.exit("agent_turns_total missing or zero: %r" % turns)
if not any(k.startswith('agent_turns_total{') and 'status="ok"' in k for k in samples):
    sys.exit("agent_turns_total has no status=ok series")
cost = total("cost_micros_total")
if cost <= 0:
    sys.exit("cost_micros_total missing or zero: %r" % cost)
series = [k for k in samples if k.startswith("cost_micros_total{")]
if not any('model="%s"' % model in k for k in series):
    sys.exit("cost_micros_total has no series for model %r: %r" % (model, series))
if not any(k.startswith("model_tokens_total{") for k in samples):
    sys.exit("model_tokens_total missing")
PY

echo "== 场景 E：RAG 混合检索与 project_qa 接入 =="
# 双模式：embedding 可用（真实供应商或 E2E_EMBEDDING=mock 的本地假供应商）
# 时走语义检索断言（has_embedding=true）；未配置时断言降级链路
# （has_embedding=false、检索仍返回 BM25 结果）后跳过语义断言——
# 两种模式都必须 PASS。
curl -fsS "http://127.0.0.1:$PORT/api/rag/status" >"$TMP/rag-before.json" ||
  fail "场景 E: /api/rag/status 请求失败"
python3 - "$TMP/rag-before.json" <<'PY' || fail "场景 E: 索引前状态断言失败"
import json, sys
status = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
if status.get("indexed_files") != 0 or status.get("chunks") != 0:
    sys.exit("fresh workspace should be unindexed: %r" % status)
PY

curl -fsS -X POST "http://127.0.0.1:$PORT/api/rag/index" \
  -H 'Content-Type: application/json' -d '{}' >"$TMP/rag-index.json" ||
  fail "场景 E: /api/rag/index 请求失败"
python3 - "$TMP/rag-index.json" "$WORKSPACE_ROOT" <<'PY' || fail "场景 E: 索引结果断言失败"
import json, sys
result = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
# 三个文件（go.mod、main.go、auth/auth.go）各切出至少一个 chunk。
if result.get("files", 0) < 3 or result.get("chunks", 0) < 3:
    sys.exit("index result too small: %r" % result)
if result.get("skipped") != 0:
    sys.exit("first index should not skip anything: %r" % result)
PY

# 幂等：第二次索引应全部 skipped。
curl -fsS -X POST "http://127.0.0.1:$PORT/api/rag/index" \
  -H 'Content-Type: application/json' -d '{}' >"$TMP/rag-index2.json" ||
  fail "场景 E: 第二次 /api/rag/index 请求失败"
python3 - "$TMP/rag-index2.json" <<'PY' || fail "场景 E: 重建幂等断言失败"
import json, sys
result = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
if result.get("chunks", 0) > 0 or result.get("skipped", 0) < 3:
    sys.exit("second index should skip everything: %r" % result)
PY

curl -fsS "http://127.0.0.1:$PORT/api/rag/status" >"$TMP/rag-status.json" ||
  fail "场景 E: 索引后 /api/rag/status 请求失败"
python3 - "$TMP/rag-status.json" "$TMP/rag-index.json" <<'PY' || fail "场景 E: 索引后状态断言失败"
import json, sys
status = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
indexed = (json.load(open(sys.argv[2], encoding="utf-8")).get("data") or {})
if status.get("indexed_files") != indexed.get("files") or status.get("chunks") != indexed.get("chunks"):
    sys.exit("status %r disagrees with index result %r" % (status, indexed))
if not status.get("last_indexed_at"):
    sys.exit("last_indexed_at is empty after indexing: %r" % status)
if status.get("has_embedding"):
    if not status.get("model") or not status.get("dimensions"):
        sys.exit("has_embedding=true but model/dimensions empty: %r" % status)
PY
python3 - "$TMP/rag-status.json" <<'PY' || fail "场景 E: has_embedding 读取失败"
import json, sys
status = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
if "has_embedding" not in status:
    sys.exit("status has no has_embedding field: %r" % status)
PY
HAS_EMBEDDING=$(python3 -c 'import json,sys; print(str(json.load(open(sys.argv[1],encoding="utf-8"))["data"]["has_embedding"]).lower())' "$TMP/rag-status.json")
if [[ "$HAS_EMBEDDING" != "true" && "$HAS_EMBEDDING" != "false" ]]; then
  fail "场景 E: has_embedding = ${HAS_EMBEDDING}，应为布尔值"
fi

# knowledge_search 语义/关键词检索：让 project_qa 提问，断言流里出现
# knowledge_search 的 tool_result 且携带真实路径与行号；回答引用检索命中
# 的路径。embedding 未配置时该提问本身就是降级链路的验收（BM25 仍返回结果）。
# query 里必须带英文关键词：demo-app 的源码与注释全是英文，mock embedding 只
# 对 [a-z0-9]+ 取词面，纯中文 query 在语义路上必然零命中（真实供应商不受影响）。
post_stream /api/chat/stream '{"content":"这个项目里 Login 是怎么校验密码的？请优先用 knowledge_search 检索，检索 query 里请包含英文关键词（如 Login、password、auth），再用真实路径:行号 引用证据。"}' "$TMP/e.sse"
require_event "$TMP/e.sse" done "场景 E project_qa"
TEXT_E=$(sse_text "$TMP/e.sse")
require_nonempty "$TEXT_E" "场景 E 回答"

# tool_result 事件里必须出现 auth/auth.go 带行号（knowledge_search 真正
# 返回了带路径与行号的结果）。
assert_knowledge_result "$TMP/e.sse" 'auth/auth\.go' "场景 E: knowledge_search 结果缺真实路径"
K_LINES=$(sse_tool_events "$TMP/e.sse" tool_result knowledge_search)
grep -q '"start_line"' <<<"$K_LINES" && grep -q '"end_line"' <<<"$K_LINES" ||
  fail "场景 E: knowledge_search 结果缺行号"

# 回答必须引用检索命中的真实路径:行号。
grep -qE 'auth/auth\.go:[0-9]+' <<<"$TEXT_E" ||
  fail "场景 E: 回答未引用 auth/auth.go:行号"

if [[ "$HAS_EMBEDDING" == "true" ]]; then
  # 语义断言：不含 Login 字样的英文改写（共享 passwords/credentials 词面）
  # 召回密码校验块——向量路生效，且返回结果带路径。真实供应商下同义改写
  # 依靠真语义；mock 模式（E2E_EMBEDDING=mock）词面哈希向量下同样成立，
  # 两个模式的语义链路（embed 查询 → 余弦 → RRF → 带路径结果）都被实测。
  post_stream /api/chat/stream '{"content":"用 knowledge_search 检索 passwords credentials token（英文关键词，不要读文件），报告检索到的结果。"}' "$TMP/e-sem.sse"
  require_event "$TMP/e-sem.sse" done "场景 E 语义检索"
  assert_knowledge_result "$TMP/e-sem.sse" 'passwords|credentials' "场景 E: 语义检索未命中凭证校验块"
  assert_knowledge_result "$TMP/e-sem.sse" 'auth/auth\.go' "场景 E: 语义检索结果缺真实路径"
  if [[ "$E2E_EMBEDDING" == "mock" ]]; then
    # mock 供应商必须真的收到过 embedding 请求（索引 + 查询两个阶段），
    # 否则说明向量路没被走到、has_embedding=true 是假的。
    grep -q "EMBED" "$TMP/mock-embeddings.log" ||
      fail "场景 E: mock embedding 服务器未收到任何请求"
  fi
else
  [[ "$HAS_EMBEDDING" == "false" ]] || fail "场景 E: 未配置 embedding 时 has_embedding 应为 false"
  echo "（未配置 embedding：跳过语义检索断言，降级链路已通过上面的 BM25 断言验证）"
fi

echo "== 场景 F：MCP 工具接入与降级 =="
# 双模式一次跑全：calc（stdio Python MCP server，可达）断言正向链路——
# 状态端点 connected=true、工具带 <server>_ 前缀、Agent 真实调用 calc_add
# 并把算式结果写进回答；ghost（命令不存在）断言启动期降级——connected=false、
# 对话完全不受影响。两种模式都必须 PASS，任何一步失败即退出非零。
curl -fsS "http://127.0.0.1:$PORT/api/mcp/servers" >"$TMP/mcp-servers.json" ||
  fail "场景 F: /api/mcp/servers 请求失败"
python3 - "$TMP/mcp-servers.json" <<'PY' || fail "场景 F: 状态端点断言失败"
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
if data.get("code") != 0:
    sys.exit("code = %r" % data.get("code"))
servers = {s.get("name"): s for s in (data.get("data") or {}).get("servers") or []}
calc = servers.get("calc")
if not calc:
    sys.exit("calc missing: %r" % sorted(servers))
if not calc.get("connected"):
    sys.exit("calc should be connected: %r" % calc)
if calc.get("transport") != "stdio":
    sys.exit("calc transport = %r, want stdio" % calc.get("transport"))
tools = calc.get("tools") or []
if "calc_add" not in tools:
    sys.exit("calc tools = %r, want calc_add (prefixed)" % tools)
if any(not t.startswith("calc_") for t in tools):
    sys.exit("calc tools must all carry the calc_ prefix: %r" % tools)
ghost = servers.get("ghost")
if not ghost:
    sys.exit("ghost missing: %r" % sorted(servers))
if ghost.get("connected"):
    sys.exit("ghost should be disconnected: %r" % ghost)
if ghost.get("tools"):
    sys.exit("ghost should have no tools: %r" % ghost)
PY

# 正向链路：Agent 真实调用 calc_add 算一个具体算式。MCP 工具只挂在子 Agent
# 工具集（与 knowledge_search 同层，主 Agent 不持有），所以提问显式路由到
# project_qa。断言三件事：流里有 name=calc_add 的 tool_call 与 tool_result、
# tool_result 含正确结果、回答文本含正确结果（模型把工具输出讲给用户）。
post_stream /api/chat/stream '{"content":"请调用 project_qa 子 Agent，让它用 calc_add 工具计算 1234 加 5678，然后告诉我结果。"}' "$TMP/f.sse"
require_event "$TMP/f.sse" done "场景 F 调用"
CALL_ARGS=$(sse_tool_events "$TMP/f.sse" tool_call calc_add)
require_nonempty "$CALL_ARGS" "场景 F calc_add tool_call"
grep -q '1234' <<<"$CALL_ARGS" && grep -q '5678' <<<"$CALL_ARGS" ||
  fail "场景 F: calc_add arguments = $(head -c 200 <<<"$CALL_ARGS")，应含 1234 与 5678"
CALL_RESULTS=$(sse_tool_events "$TMP/f.sse" tool_result calc_add)
require_nonempty "$CALL_RESULTS" "场景 F calc_add tool_result"
grep -q '6912' <<<"$CALL_RESULTS" ||
  fail "场景 F: calc_add result = $(head -c 300 <<<"$CALL_RESULTS")，应含 6912"
TEXT_F=$(sse_text "$TMP/f.sse")
require_nonempty "$TEXT_F" "场景 F 回答"
grep -q '6912' <<<"$TEXT_F" || fail "场景 F: 回答未包含 calc_add 结果 6912"

# 降级不影响对话：ghost 连不上只是启动期一条 Warn，回合必须正常完成。
post_stream /api/chat/stream '{"content":"用一句话说明你会分析代码仓库。"}' "$TMP/f-degrade.sse"
require_event "$TMP/f-degrade.sse" done "场景 F 降级回合"

echo "== 场景 G：Skills 技能注入与按需读取 =="
# 工作区放了一个 answer-style 技能（正文带标记短语）。断言四件事：
# /api/skills 返回该技能、子 Agent 的流里出现 read_skill 的 tool_call 与
# tool_result、tool_result 载荷含技能正文、回答含正文里的标记短语——
# 清单注入与按需读取两条链路都被实测。工作区原本无 skills/ 时特性关闭
# （端点 404、instruction 原样）由本文件其他场景天然覆盖。
curl -fsS "http://127.0.0.1:$PORT/api/skills" >"$TMP/skills.json" ||
  fail "场景 G: /api/skills 请求失败"
python3 - "$TMP/skills.json" <<'PY' || fail "场景 G: 技能端点断言失败"
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
if data.get("code") != 0:
    sys.exit("code = %r" % data.get("code"))
skills = (data.get("data") or {}).get("skills") or []
if not any(s.get("name") == "answer-style" and "固定格式" in (s.get("description") or "") for s in skills):
    sys.exit("skills = %r, want answer-style with its description" % skills)
PY

post_stream /api/chat/stream '{"content":"请调用 project_qa 子 Agent 回答：这个仓库是做什么的？回答前先按可用技能的约定读取并遵循 answer-style 技能。"}' "$TMP/g.sse"
require_event "$TMP/g.sse" done "场景 G 调用"
SKILL_CALLS=$(sse_tool_events "$TMP/g.sse" tool_call read_skill)
require_nonempty "$SKILL_CALLS" "场景 G read_skill tool_call"
SKILL_RESULTS=$(sse_tool_events "$TMP/g.sse" tool_result read_skill)
require_nonempty "$SKILL_RESULTS" "场景 G read_skill tool_result"
grep -q 'SKILLMARK-E2E-8271' <<<"$SKILL_RESULTS" ||
  fail "场景 G: read_skill 结果未携带技能正文（标记缺失），载荷 = $(head -c 300 <<<"$SKILL_RESULTS")"
TEXT_G=$(sse_text "$TMP/g.sse")
require_nonempty "$TEXT_G" "场景 G 回答"
grep -q 'SKILLMARK-E2E-8271' <<<"$TEXT_G" ||
  fail "场景 G: 回答未遵循技能正文的标记短语，回答 = $(head -c 300 <<<"$TEXT_G")"

echo "== 场景 H：数据库报表子 Agent =="
# 直接往主服务 SQLite 预置一条标记 model_calls 记录（真实库、真实 schema），
# 再让 db_report 统计各模型调用次数。断言：先 db_schema 后 db_query 的完整
# 工作流、查询结果携带标记记录、回答用 Markdown 表格呈现。
python3 - "$SQLITE_PATH" <<'PY' || fail "场景 H: 预置标记记录失败"
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1], timeout=5)
conn.execute(
    "INSERT OR REPLACE INTO model_calls "
    "(id, trace_id, turn_id, session_id, message_id, agent, model, prompt_tokens, "
    " cached_tokens, completion_tokens, total_tokens, cost_micros, currency, "
    " price_version, status, error_message, started_at, duration_ms) "
    "VALUES ('e2e-report-call', 'e2e-report-trace', 'e2e-report-turn', 'e2e-report-session', "
    " NULL, 'db_report', 'E2E-REPORT-MODEL', 100, 0, 50, 150, 1500000, 'CNY', "
    " 'e2e', 'ok', '', datetime('now'), 1)"
)
conn.commit()
conn.close()
PY

post_stream /api/chat/stream '{"content":"请调用 db_report 子 Agent，统计 model_calls 表里每个模型（model）的调用次数和总 token（total_tokens），用 Markdown 表格输出。"}' "$TMP/h.sse"
require_event "$TMP/h.sse" done "场景 H 调用"
SCHEMA_CALLS=$(sse_tool_events "$TMP/h.sse" tool_call db_schema)
require_nonempty "$SCHEMA_CALLS" "场景 H db_schema tool_call"
SCHEMA_RESULTS=$(sse_tool_events "$TMP/h.sse" tool_result db_schema)
require_nonempty "$SCHEMA_RESULTS" "场景 H db_schema tool_result"
grep -q 'model_calls' <<<"$SCHEMA_RESULTS" ||
  fail "场景 H: db_schema 结果缺 model_calls，载荷 = $(head -c 300 <<<"$SCHEMA_RESULTS")"
QUERY_CALLS=$(sse_tool_events "$TMP/h.sse" tool_call db_query)
require_nonempty "$QUERY_CALLS" "场景 H db_query tool_call"
grep -q 'model_calls' <<<"$QUERY_CALLS" ||
  fail "场景 H: db_query 参数未查询 model_calls，载荷 = $(head -c 300 <<<"$QUERY_CALLS")"
QUERY_RESULTS=$(sse_tool_events "$TMP/h.sse" tool_result db_query)
require_nonempty "$QUERY_RESULTS" "场景 H db_query tool_result"
grep -q 'E2E-REPORT-MODEL' <<<"$QUERY_RESULTS" ||
  fail "场景 H: db_query 结果缺标记记录，载荷 = $(head -c 300 <<<"$QUERY_RESULTS")"
# 工作流顺序：db_schema 必须出现在第一条 db_query 之前。
python3 - "$TMP/h.sse" <<'PY' || fail "场景 H: db_schema 必须先于 db_query"
import json, sys
calls = []
for line in open(sys.argv[1], encoding="utf-8"):
    if not line.startswith("data: "):
        continue
    try:
        event = json.loads(line[6:])
    except json.JSONDecodeError:
        continue
    if event.get("type") == "tool_call" and event.get("name") in ("db_schema", "db_query"):
        calls.append(event["name"])
if "db_schema" not in calls or "db_query" not in calls:
    sys.exit("missing report calls: %r" % calls)
if calls.index("db_schema") > calls.index("db_query"):
    sys.exit("db_query ran before db_schema: %r" % calls)
PY

TEXT_H=$(sse_text "$TMP/h.sse")
require_nonempty "$TEXT_H" "场景 H 回答"
grep -q 'E2E-REPORT-MODEL' <<<"$TEXT_H" ||
  fail "场景 H: 回答未包含标记模型，回答 = $(head -c 300 <<<"$TEXT_H")"
grep 'E2E-REPORT-MODEL' <<<"$TEXT_H" | grep -q '150' ||
  fail "场景 H: 标记模型行缺总 token 150，回答 = $(head -c 300 <<<"$TEXT_H")"
grep -qE '\|[[:space:]]*:?-{3,}' <<<"$TEXT_H" || fail "场景 H: 回答缺 Markdown 表格分隔行"

echo "== 场景 D：配额预算触顶与恢复 =="
# 配额是进程内 gate（QUOTA_* 在启动时读取，运行中无法热更），且真实模型一回合
# 至少几千 token，无法在主服务上先设极小预算再放行。所以起一个独立的隔离实例：
# 同一二进制、独立端口、独立 SQLite、极小预算。「预算恢复后服务恢复」的语义由
# 集成测试 TestQuotaGateDailyWindowResetsNextDay 覆盖（次日窗口外即放行）。
E2E_QUOTA_PORT=$((PORT + 1))
SERVER_ADDR="127.0.0.1:$E2E_QUOTA_PORT" SQLITE_PATH="$TMP/quota-agent.db" \
  WORKSPACE_ROOT="$WORKSPACE_ROOT" CONFIG_PATH="$CONFIG_PATH" LOG_LEVEL=warn \
  QUOTA_ENABLED=true QUOTA_TOKEN_LIMIT=1 QUOTA_PERIOD=daily \
  "$TMP/server" >"$TMP/quota-server.log" 2>&1 &
QUOTA_PID=$!

QUOTA_BASE="http://127.0.0.1:$E2E_QUOTA_PORT"
wait_ready "$QUOTA_BASE" "quota server"

Q="$QUOTA_BASE"
# token_limit=1 时首回合 observed=0 不超限，放行并累计真实 token（真实模型
# 一回合远大于 1）；第二回合 observed 已超限，被拒。这正是 spec D5 的准入
# 语义：进行中回合完成，下一回合才拦截。
curl -fsS "$Q/api/quota" >"$TMP/q0.json" || fail "配额: /api/quota 请求失败"
python3 - "$TMP/q0.json" <<'PY' || fail "配额: 未启用态断言失败"
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
if data.get("code") != 0:
    sys.exit("quota code = %r" % data.get("code"))
status = data.get("data") or {}
if not status.get("enabled") or status.get("period") != "daily":
    sys.exit("quota status = %r, want enabled daily" % status)
if status.get("token_limit") != 1:
    sys.exit("token_limit = %r, want 1" % status.get("token_limit"))
PY

post_stream_to "$Q" /api/chat/stream '{"content":"用一句话说明你会分析代码仓库。"}' "$TMP/q1.sse" "$TMP/q1.headers"
require_event "$TMP/q1.sse" done "场景 D 首回合"
Q1_TOKENS=$(python3 - "$TMP/q1.sse" <<'PY'
import json, sys
for line in open(sys.argv[1], encoding="utf-8"):
    if line.startswith("data: "):
        try:
            event = json.loads(line[6:])
        except json.JSONDecodeError:
            continue
        if event.get("type") == "done":
            usage = event.get("usage") or {}
            print(usage.get("total_tokens", 0))
            break
PY
)
require_nonempty "$Q1_TOKENS" "场景 D 首回合 usage"
if ((Q1_TOKENS <= 1)); then
  fail "场景 D: 首回合 token=$Q1_TOKENS，应远大于 1"
fi

post_stream_to "$Q" /api/chat/stream '{"content":"再随便说一句话。"}' "$TMP/q2.sse"
require_event "$TMP/q2.sse" error "场景 D 拒绝"
python3 - "$TMP/q2.sse" <<'PY' || fail "场景 D: 拒绝事件断言失败"
import json, sys
rejections = []
for line in open(sys.argv[1], encoding="utf-8"):
    if line.startswith("data: "):
        try:
            event = json.loads(line[6:])
        except json.JSONDecodeError:
            continue
        if event.get("type") == "error":
            rejections.append(event)
if len(rejections) != 1:
    sys.exit("want exactly one error event, got %d" % len(rejections))
err = rejections[0]
if err.get("code") != 429:
    sys.exit("error code = %r, want 429" % err.get("code"))
quota = err.get("quota") or {}
if quota.get("scope") != "user" or quota.get("period") != "daily":
    sys.exit("quota object = %r" % quota)
token = quota.get("token") or {}
if token.get("limit") != 1 or token.get("observed", 0) <= 1:
    sys.exit("token dimension = %r, want limit 1 with observed > 1" % token)
if not quota.get("reset_at"):
    sys.exit("daily rejection must carry reset_at")
PY

curl -fsS "$Q/api/quota" >"$TMP/q3.json" || fail "配额: 拒绝后 /api/quota 请求失败"
python3 - "$TMP/q3.json" "$Q1_TOKENS" <<'PY' || fail "配额: 状态断言失败"
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
status = data.get("data") or {}
observed = status.get("observed") or {}
if observed.get("model_calls", 0) < 1 or observed.get("tokens", 0) <= 1:
    sys.exit("observed = %r, want at least one real call" % observed)
if not status.get("reset_at"):
    sys.exit("daily status must carry reset_at")
remaining = status.get("remaining") or {}
if remaining.get("tokens") != 0:
    sys.exit("remaining = %r, want 0 after rejection" % remaining)
PY

curl -fsS "$Q/metrics" >"$TMP/q-metrics.txt" || fail "配额: /metrics 请求失败"
grep -q '^quota_rejected_total{scope="user"} [1-9]' "$TMP/q-metrics.txt" ||
  fail "配额: quota_rejected_total 未出现在 /metrics"

# 配额的 observed 必须与成本汇总同源（同一份模型调用记录）：token 数一致。
curl -fsS "$Q/api/cost/summary?group_by=session" >"$TMP/q-cost.json" ||
  fail "配额: /api/cost/summary 请求失败"
python3 - "$TMP/q3.json" "$TMP/q-cost.json" <<'PY' || fail "配额: observed 与成本汇总口径不一致"
import json, sys
status = (json.load(open(sys.argv[1], encoding="utf-8")).get("data") or {})
observed = status.get("observed") or {}
summary = json.load(open(sys.argv[2], encoding="utf-8"))
groups = (summary.get("data") or {}).get("groups") or []
summary_tokens = sum(group.get("usage", {}).get("total_tokens", 0) for group in groups)
if observed.get("tokens", 0) != summary_tokens:
    sys.exit("quota observed tokens = %r, cost summary tokens = %r"
             % (observed.get("tokens"), summary_tokens))
PY

echo "== 场景 J：JWT 鉴权与用户隔离 =="
# 独立实例：启用 auth 后 /api/* 需要 Bearer 令牌，两个用户的数据互不可见。
# 令牌由 scripts/jwt.sh 用同一共享密钥铸造——服务本身不签发令牌。
E2E_AUTH_PORT=$((PORT + 2))
AUTH_SECRET=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
SERVER_ADDR="127.0.0.1:$E2E_AUTH_PORT" SQLITE_PATH="$TMP/auth-agent.db" \
  WORKSPACE_ROOT="$WORKSPACE_ROOT" CONFIG_PATH="$CONFIG_PATH" LOG_LEVEL=warn \
  AUTH_ENABLED=true AUTH_JWT_SECRET="$AUTH_SECRET" \
  "$TMP/server" >"$TMP/auth-server.log" 2>&1 &
AUTH_PID=$!

AUTH_BASE="http://127.0.0.1:$E2E_AUTH_PORT"
# wait_ready 本身就是无令牌访问 /healthz，公开路径同时被验证。
wait_ready "$AUTH_BASE" "auth server"

TOKEN_A=$(AUTH_JWT_SECRET="$AUTH_SECRET" "$ROOT/scripts/jwt.sh" user-a)
TOKEN_B=$(AUTH_JWT_SECRET="$AUTH_SECRET" "$ROOT/scripts/jwt.sh" user-b)

curl -sS "$AUTH_BASE/api/sessions" >"$TMP/j-no-token.json"
python3 - "$TMP/j-no-token.json" <<'PY' || fail "场景 J: 无令牌请求未被拒绝"
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
if data.get("code") != 401:
    sys.exit("code = %r, want 401" % data.get("code"))
PY

HEADER_A="Authorization: Bearer $TOKEN_A"
HEADER_B="Authorization: Bearer $TOKEN_B"
curl -sS -N -H 'Content-Type: application/json' -H "$HEADER_A" -X POST \
  "$AUTH_BASE/api/chat/stream" -d '{"content":"用一句话说明你会分析代码仓库。"}' >"$TMP/j.sse"
require_event "$TMP/j.sse" done "场景 J 用户 A 对话"
SESSION_J=$(sse_field "$TMP/j.sse" session session_id)
require_nonempty "$SESSION_J" "场景 J session_id"

curl -sS -H "$HEADER_A" "$AUTH_BASE/api/sessions" >"$TMP/j-a.json"
curl -sS -H "$HEADER_B" "$AUTH_BASE/api/sessions" >"$TMP/j-b.json"
curl -sS -H "$HEADER_B" "$AUTH_BASE/api/sessions/$SESSION_J" >"$TMP/j-cross.json"
curl -sS -H "$HEADER_A" "$AUTH_BASE/api/cost/summary" >"$TMP/j-cost-a.json"
curl -sS -H "$HEADER_B" "$AUTH_BASE/api/cost/summary" >"$TMP/j-cost-b.json"
python3 - "$TMP/j-a.json" "$TMP/j-b.json" "$TMP/j-cross.json" "$TMP/j-cost-a.json" "$TMP/j-cost-b.json" "$SESSION_J" <<'PY' || fail "场景 J: 用户隔离断言失败"
import json, sys
sessions_a, sessions_b, cross, cost_a, cost_b = (
    json.load(open(path, encoding="utf-8")) for path in sys.argv[1:6]
)
session_id = sys.argv[6]
if sessions_a.get("code") != 0 or sessions_b.get("code") != 0:
    sys.exit("sessions code = %r/%r" % (sessions_a.get("code"), sessions_b.get("code")))
items_a = (sessions_a.get("data") or {}).get("items") or []
if not any(item.get("id") == session_id for item in items_a):
    sys.exit("user-a list lacks its session: %r" % items_a)
if (sessions_b.get("data") or {}).get("items"):
    sys.exit("user-b sees sessions: %r" % sessions_b.get("data"))
if cross.get("code") != 403:
    sys.exit("cross-user get code = %r, want 403" % cross.get("code"))
calls_a = (cost_a.get("data") or {}).get("model_calls", 0)
calls_b = (cost_b.get("data") or {}).get("model_calls", 0)
if calls_a < 1:
    sys.exit("user-a cost summary calls = %r, want >= 1" % calls_a)
if calls_b != 0:
    sys.exit("user-b cost summary calls = %r, want 0" % calls_b)
PY

echo "== 场景 L：令牌吊销 =="
# 独立实例：认证开启，吊销表与业务数据在同一个 SQLite 里。tokenctl 直接写库，
# 服务端每次请求查一次，所以吊销不需要重启、不需要换密钥。只用
# GET /api/sessions 打点，不消耗模型调用。
E2E_REVOKE_PORT=$((PORT + 4))
REVOKE_SECRET=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
SERVER_ADDR="127.0.0.1:$E2E_REVOKE_PORT" SQLITE_PATH="$TMP/revoke-agent.db" \
  WORKSPACE_ROOT="$WORKSPACE_ROOT" CONFIG_PATH="$CONFIG_PATH" LOG_LEVEL=warn \
  AUTH_ENABLED=true AUTH_JWT_SECRET="$REVOKE_SECRET" \
  "$TMP/server" >"$TMP/revoke-server.log" 2>&1 &
REVOKE_PID=$!

REVOKE_BASE="http://127.0.0.1:$E2E_REVOKE_PORT"
wait_ready "$REVOKE_BASE" "revoke server"

go build -o "$TMP/tokenctl" ./cmd/tokenctl

TOKEN_L_A=$(AUTH_JWT_SECRET="$REVOKE_SECRET" "$ROOT/scripts/jwt.sh" user-a)
TOKEN_L_B=$(AUTH_JWT_SECRET="$REVOKE_SECRET" "$ROOT/scripts/jwt.sh" user-b)

curl -sS -D "$TMP/l-a-before.headers" -H "Authorization: Bearer $TOKEN_L_A" \
  "$REVOKE_BASE/api/sessions" >"$TMP/l-a-before.json"

SQLITE_PATH="$TMP/revoke-agent.db" "$TMP/tokenctl" revoke-token "$TOKEN_L_A" \
  >"$TMP/l-revoke-token.out" 2>&1 || fail "场景 L: tokenctl revoke-token 失败：$(cat "$TMP/l-revoke-token.out")"

curl -sS -D "$TMP/l-a-after.headers" -H "Authorization: Bearer $TOKEN_L_A" \
  "$REVOKE_BASE/api/sessions" >"$TMP/l-a-after.json"
curl -sS -H "Authorization: Bearer $TOKEN_L_B" "$REVOKE_BASE/api/sessions" >"$TMP/l-b.json"

python3 - "$TMP/l-a-before.json" "$TMP/l-a-after.json" "$TMP/l-b.json" <<'PY' || fail "场景 L: 单令牌吊销断言失败"
import json, sys
before, after, other = (json.load(open(path, encoding="utf-8")) for path in sys.argv[1:4])
if before.get("code") != 0:
    sys.exit("token before revocation code = %r, body = %r" % (before.get("code"), before))
if after.get("code") != 401:
    sys.exit("revoked token code = %r, want 401, body = %r" % (after.get("code"), after))
if after.get("message") != "authentication required":
    sys.exit("revoked token message = %r, body = %r" % (after.get("message"), after))
if other.get("code") != 0:
    sys.exit("another user's token code = %r, want 0, body = %r" % (other.get("code"), other))
PY

grep -qi '^www-authenticate: *Bearer' "$TMP/l-a-after.headers" ||
  fail "场景 L: 吊销后的 401 缺 WWW-Authenticate: Bearer（$(tr -d '\r' <"$TMP/l-a-after.headers" | tr '\n' ' ')）"

# 用户级吊销：旧令牌（iat 早于 cutoff）作废，之后新铸的令牌照常可用。
TOKEN_L_C_OLD=$(AUTH_JWT_SECRET="$REVOKE_SECRET" "$ROOT/scripts/jwt.sh" user-c)
curl -sS -H "Authorization: Bearer $TOKEN_L_C_OLD" "$REVOKE_BASE/api/sessions" >"$TMP/l-c-before.json"
# cutoff 是秒级（D5），等过一个整秒，旧令牌的 iat 才会严格早于 cutoff。
sleep 1.1
SQLITE_PATH="$TMP/revoke-agent.db" "$TMP/tokenctl" revoke-user user-c \
  >"$TMP/l-revoke-user.out" 2>&1 || fail "场景 L: tokenctl revoke-user 失败：$(cat "$TMP/l-revoke-user.out")"

curl -sS -H "Authorization: Bearer $TOKEN_L_C_OLD" "$REVOKE_BASE/api/sessions" >"$TMP/l-c-old.json"
TOKEN_L_C_NEW=$(AUTH_JWT_SECRET="$REVOKE_SECRET" "$ROOT/scripts/jwt.sh" user-c)
curl -sS -H "Authorization: Bearer $TOKEN_L_C_NEW" "$REVOKE_BASE/api/sessions" >"$TMP/l-c-new.json"

python3 - "$TMP/l-c-before.json" "$TMP/l-c-old.json" "$TMP/l-c-new.json" <<'PY' || fail "场景 L: 用户级吊销断言失败"
import json, sys
before, old, new = (json.load(open(path, encoding="utf-8")) for path in sys.argv[1:4])
if before.get("code") != 0:
    sys.exit("token before user revocation code = %r, body = %r" % (before.get("code"), before))
if old.get("code") != 401:
    sys.exit("old token code = %r, want 401, body = %r" % (old.get("code"), old))
if new.get("code") != 0:
    sys.exit("token minted after the cutoff code = %r, want 0, body = %r" % (new.get("code"), new))
PY

curl -fsS "$REVOKE_BASE/metrics" >"$TMP/l-metrics.txt" || fail "场景 L: /metrics 请求失败"
grep -q '^auth_rejected_total{reason="revoked"} 2' "$TMP/l-metrics.txt" ||
  fail "场景 L: auth_rejected_total{reason=\"revoked\"} 不为 2，实际：$(grep '^auth_rejected_total' "$TMP/l-metrics.txt" || echo '无该指标')"

echo "== 场景 K：按用户限流 =="
# 独立实例：认证开启、IP 桶放宽到 100/100、用户桶极小（0.01 rps、burst 2），
# 让「用户 A 打满自己的桶」在三次请求内发生。用 GET /api/sessions 打点，
# 不消耗模型调用。
E2E_RATELIMIT_PORT=$((PORT + 3))
RATELIMIT_SECRET=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
SERVER_ADDR="127.0.0.1:$E2E_RATELIMIT_PORT" SQLITE_PATH="$TMP/ratelimit-agent.db" \
  WORKSPACE_ROOT="$WORKSPACE_ROOT" CONFIG_PATH="$CONFIG_PATH" LOG_LEVEL=warn \
  AUTH_ENABLED=true AUTH_JWT_SECRET="$RATELIMIT_SECRET" \
  RATE_LIMIT_RPS=100 RATE_LIMIT_BURST=100 \
  RATE_LIMIT_USER_RPS=0.01 RATE_LIMIT_USER_BURST=2 \
  "$TMP/server" >"$TMP/ratelimit-server.log" 2>&1 &
RATELIMIT_PID=$!

RL_BASE="http://127.0.0.1:$E2E_RATELIMIT_PORT"
wait_ready "$RL_BASE" "rate limit server"

TOKEN_RL_A=$(AUTH_JWT_SECRET="$RATELIMIT_SECRET" "$ROOT/scripts/jwt.sh" user-a)
TOKEN_RL_B=$(AUTH_JWT_SECRET="$RATELIMIT_SECRET" "$ROOT/scripts/jwt.sh" user-b)

for i in 1 2; do
  curl -sS -D "$TMP/k-a$i.headers" -H "Authorization: Bearer $TOKEN_RL_A" \
    "$RL_BASE/api/sessions" >"$TMP/k-a$i.json"
done
curl -sS -D "$TMP/k-a3.headers" -H "Authorization: Bearer $TOKEN_RL_A" \
  "$RL_BASE/api/sessions" >"$TMP/k-a3.json"
curl -sS -H "Authorization: Bearer $TOKEN_RL_B" "$RL_BASE/api/sessions" >"$TMP/k-b.json"

python3 - "$TMP/k-a1.json" "$TMP/k-a2.json" "$TMP/k-a3.json" "$TMP/k-b.json" <<'PY' || fail "场景 K: 用户限流断言失败"
import json, sys
bodies = []
for path in sys.argv[1:5]:
    with open(path, encoding="utf-8") as handle:
        raw = handle.read()
    try:
        bodies.append(json.loads(raw))
    except json.JSONDecodeError:
        sys.exit("%s is not JSON: %r" % (path, raw[:300]))
a1, a2, a3, b = bodies
for name, data in (("a1", a1), ("a2", a2)):
    if data.get("code") != 0:
        sys.exit("user-a %s code = %r, body = %r" % (name, data.get("code"), data))
if a3.get("code") != 429:
    sys.exit("user-a third request code = %r, want 429, body = %r" % (a3.get("code"), a3))
if a3.get("message") != "rate limit exceeded":
    sys.exit("user-a third request message = %r, body = %r" % (a3.get("message"), a3))
if b.get("code") != 0:
    sys.exit("user-b code = %r, want 0, body = %r" % (b.get("code"), b))
PY

grep -qi '^retry-after: *[0-9]' "$TMP/k-a3.headers" ||
  fail "场景 K: 用户 A 的 429 响应缺 Retry-After 头（$(tr -d '\r' <"$TMP/k-a3.headers" | tr '\n' ' ')，body = $(cat "$TMP/k-a3.json")）"

curl -fsS "$RL_BASE/metrics" >"$TMP/k-metrics.txt" || fail "场景 K: /metrics 请求失败"
grep -q '^rate_limit_rejected_total{scope="user"} 1' "$TMP/k-metrics.txt" ||
  fail "场景 K: rate_limit_rejected_total{scope=\"user\"} 不为 1，实际：$(grep '^rate_limit_rejected_total' "$TMP/k-metrics.txt" || echo '无该指标')"


echo "== 场景 M：配置热更新（SIGHUP 触发限流速率变化）=="
# 独立实例：认证开启、用户桶初始宽松（100 rps/100 burst），用 GET /api/sessions 打点。
# 修改临时 config → kill -HUP → 断言限流生效（前 2 次 200，第 3 次 429）。
E2E_HOTRELOAD_PORT=$((PORT + 5))
HOTRELOAD_SECRET=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
HOTRELOAD_CONFIG="$TMP/hotreload-config.yaml"
cp "$CONFIG_PATH" "$HOTRELOAD_CONFIG"
# 初始速率写进临时 config 而不是 env：env 在重载时仍然优先，会把文件改动盖掉，
# 那样 SIGHUP 就测不到任何变化（见 config.Watch 的注释）。
python3 - "$HOTRELOAD_CONFIG" <<'PY'
import re, sys
path = sys.argv[1]
content = open(path, encoding="utf-8").read()
content = re.sub(r'(?m)^  user_rps:.*$', '  user_rps: 100', content, count=1)
content = re.sub(r'(?m)^  user_burst:.*$', '  user_burst: 100', content, count=1)
open(path, "w", encoding="utf-8").write(content)
PY

SERVER_ADDR="127.0.0.1:$E2E_HOTRELOAD_PORT" SQLITE_PATH="$TMP/hotreload-agent.db" \
  WORKSPACE_ROOT="$WORKSPACE_ROOT" CONFIG_PATH="$HOTRELOAD_CONFIG" LOG_LEVEL=info \
  AUTH_ENABLED=true AUTH_JWT_SECRET="$HOTRELOAD_SECRET" \
  "$TMP/server" >"$TMP/hotreload-server.log" 2>&1 &
HOTRELOAD_PID=$!

HL_BASE="http://127.0.0.1:$E2E_HOTRELOAD_PORT"
wait_ready "$HL_BASE" "hotreload server"

TOKEN_M=$(AUTH_JWT_SECRET="$HOTRELOAD_SECRET" "$ROOT/scripts/jwt.sh" user-m)
HEADER_M="Authorization: Bearer $TOKEN_M"

# Step 1: 宽松速率下 3 次均应 200
for i in 1 2 3; do
  curl -sS -H "$HEADER_M" "$HL_BASE/api/sessions" >"$TMP/m-pre$i.json"
done
python3 - "$TMP/m-pre1.json" "$TMP/m-pre2.json" "$TMP/m-pre3.json" <<'PY' || fail "场景 M: 热更前请求断言失败"
import json, sys
for path in sys.argv[1:4]:
    data = json.load(open(path, encoding="utf-8"))
    if data.get("code") != 0:
        sys.exit("pre-reload code = %r, body = %r" % (data.get("code"), data))
PY

# Step 2: 修改临时 config，把 user_rps/user_burst 调成极小
# 先尝试 sed 替换已有行；如果该行不存在则追加到 rate_limit 块末尾
if grep -q 'user_rps' "$HOTRELOAD_CONFIG"; then
  sed -i.bak -e 's/user_rps:[ ]*.*/user_rps: 0.01/' \
             -e 's/user_burst:[ ]*.*/user_burst: 2/' "$HOTRELOAD_CONFIG"
else
  # Append under rate_limit section header
  python3 -c "
import sys, re
content = open(sys.argv[1]).read()
# Insert after the first occurrence of 'rate_limit:' block
content = re.sub(
    r'(rate_limit:.*?)(\n[a-zA-Z])',
    lambda m: m.group(1) + '\\n  user_rps: 0.01\\n  user_burst: 2' + m.group(2),
    content, count=1, flags=re.DOTALL)
open(sys.argv[1], 'w').write(content)
" "$HOTRELOAD_CONFIG"
fi

# Step 3: SIGHUP → 等 2 秒让 viper 重载生效
kill -HUP "$HOTRELOAD_PID"
sleep 2

# Step 4: 新速率下发 3 次，断言前 2 次 200、第 3 次 429
for i in 1 2 3; do
  curl -sS -D "$TMP/m-post$i.h" -H "$HEADER_M" "$HL_BASE/api/sessions" >"$TMP/m-post$i.json"
done

python3 - "$TMP/m-post1.json" "$TMP/m-post2.json" "$TMP/m-post3.json" <<'PY' || fail "场景 M: 热更后速率断言失败"
import json, sys
bodies = [json.load(open(p, encoding="utf-8")) for p in sys.argv[1:4]]
if bodies[0].get("code") != 0:
    sys.exit("post[0] code = %r" % bodies[0].get("code"))
if bodies[1].get("code") != 0:
    sys.exit("post[1] code = %r" % bodies[1].get("code"))
if bodies[2].get("code") != 429:
    sys.exit("post[2] code = %r, want 429, body = %r" % (bodies[2].get("code"), bodies[2]))
if bodies[2].get("message") != "rate limit exceeded":
    sys.exit("post[2] message = %r" % bodies[2].get("message"))
PY

grep -qi '^retry-after: *[0-9]' "$TMP/m-post3.h" ||
  fail "场景 M: 429 响应缺 Retry-After 头"

curl -fsS "$HL_BASE/metrics" >"$TMP/m-metrics.txt" || fail "场景 M: /metrics 请求失败"
python3 - "$TMP/m-metrics.txt" <<'PY' || fail "场景 M: rate_limit_rejected_total{scope=user} < 1"
import sys, re
content = open(sys.argv[1], encoding="utf-8").read()
m = re.search(r'rate_limit_rejected_total\{scope="user"\}\s+(\S+)', content)
if not m:
    sys.exit("metric not found")
if float(m.group(1)) < 1:
    sys.exit("rate_limit_rejected_total{scope=user} = %r, want >= 1" % m.group(1))
PY

echo
echo "PASS: 十二个验收场景与可观测性断言通过"

