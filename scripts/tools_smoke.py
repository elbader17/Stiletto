"""Exercise an installed CLI, the stdio protocol and a disposable public catalog."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
from functools import partial
from http.server import ThreadingHTTPServer

sys.dont_write_bytecode = True
from serve_examples import ExampleHandler


cli = Path(sys.argv[1]).resolve()
root = Path(__file__).resolve().parents[1]
site = root / "testdata" / "site"


def execute(*args, data=None):
    return subprocess.check_output(
        [cli, *args], cwd=work, input=data, timeout=30, text=True, env=env
    )


def rpc(calls, *args):
    requests = [
        {"id": 1, "method": "initialize", "params": {
            "protocolVersion": "2025-11-25", "capabilities": {},
            "clientInfo": {"name": "stiletto-smoke", "version": "1"}
        }},
        {"method": "notifications/initialized"},
        {"id": 2, "method": "tools/list"},
    ]
    for name, arguments in calls.items():
        requests.append({"id": name, "method": "tools/call",
                         "params": {"name": name, "arguments": arguments}})
    data = "".join(json.dumps(dict(req, jsonrpc="2.0")) + "\n" for req in requests)
    lines = execute("mcp", *args, data=data).splitlines()
    assert len(lines) == len(requests) - 1
    responses = [json.loads(line) for line in lines]
    assert all(r["jsonrpc"] == "2.0" and "result" in r for r in responses)
    return {r["id"]: r["result"] for r in responses}


with tempfile.TemporaryDirectory() as tmp:
    work = Path(tmp)
    state = work / "state.sqlite"
    env = dict(os.environ, STILETTO_STATE=str(state), STILETTO_CONTACT="",
               STILETTO_PROXY="", OTEL_EXPORTER_OTLP_ENDPOINT="",
               OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="")
    index = json.loads(execute("tools"))
    preview = json.loads(execute("tools", "preview", "--example"))
    response = rpc({"preview": preview})
    assert response[1]["protocolVersion"] == "2025-11-25"
    expected = [{k: v for k, v in t.items() if k != "example"} for t in index["tools"]]
    assert response[2]["tools"] == expected
    result = json.loads(execute("call", "preview", data=json.dumps(preview)))
    assert response["preview"]["structuredContent"] == result
    assert result["records"][0]["fields"]["price"] == 18.5

    # A plain text client can use the JSON request from the short guide.
    sample = (root / "llms.txt").read_text().split("```json\n", 1)[1].split("```", 1)[0]
    first = json.loads(execute("call", "preview", data=sample))
    assert first["records"][0]["fields"] == {"isbn": "001", "price": 18.5}

    diagnosis = json.loads(execute("tools", "diagnose", "--example"))
    change = rpc({"diagnose": diagnosis})["diagnose"]["structuredContent"]
    assert change["proposed_status"] == "healthy"
    comparison = rpc({"compare": {
        "spec": diagnosis["spec"], "candidate": change["candidate"],
        "fixtures": [
            dict(diagnosis["fixture"], expect=[{"price": 18.5}]),
            {"url": "/old", "body": '<article><h2>Notes</h2><b class="price">$5</b></article>',
             "expect": [{"price": 5}]},
        ],
    }})["compare"]["structuredContent"]
    assert comparison["passed"] and comparison["comparable"]
    assert comparison["updated"] == comparison["unchanged"] == 1
    assert comparison["examples"][0]["fields"] == ["price"]
    assert not state.exists()
    handler = partial(ExampleHandler, directory=str(site))
    with ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            for name, count in [("paged-api", 3), ("jsonl", 2)]:
                text = (root / "examples" / f"{name}.yaml").read_text()
                spec = work / f"{name}.yaml"
                spec.write_text(text.replace(":8080", f":{server.server_port}"))
                summary = json.loads(execute("run", spec))
                assert summary["quality"]["records"] == count, summary
                assert len(execute("replay", spec).splitlines()) == count
        finally:
            server.shutdown()
    spec = work / "jsonl.yaml"
    assert json.loads(execute("profile", spec))["fields"]["price"]["mean"] == 15.25
    shared = rpc({
        "catalog_profile": {},
        "catalog_query": {"sort": "price", "desc": True, "limit": 1},
    }, "--catalog", spec, "--state", state, "--fields", "title,price")
    assert set(shared["catalog_profile"]["structuredContent"]["fields"]) == {"title", "price"}
    record = shared["catalog_query"]["structuredContent"]["records"][0]
    assert record["fields"] == {"title": "River Atlas", "price": 18}
    assert "isbn" not in record["provenance"]
    assert set(record) == {"key", "fields", "provenance"}
    print("Tool discovery, MCP, JSON pagination, JSON Lines, replay and shared columns passed.")
