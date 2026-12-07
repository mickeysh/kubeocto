#!/usr/bin/env python3
"""KubeOcto optional DuckDB Analytics Sidecar.

Exposes a read-only HTTP JSON API (:8096) for querying offloaded S3 / Kubernetes COSI
Parquet and JSON benchmark artifacts directly with DuckDB + httpfs.
"""

import json
import os
import re
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse

import duckdb

PORT = int(os.environ.get("ANALYTICS_PORT", "8096"))
SECRET_DIR = os.environ.get("KUBEOCTO_S3_SECRET_DIR", "/etc/kubeocto-s3")
DEFAULT_PREFIX = os.environ.get("KUBEOCTO_S3_PREFIX", "benchmarks").strip("/")
INSECURE_TLS = os.environ.get("KUBEOCTO_S3_INSECURE", "false").lower() == "true"

# Strictly read-only SQL guardrails
ALLOWED_START_RE = re.compile(r"^\s*(SELECT|WITH|DESCRIBE|SHOW|SUMMARIZE|EXPLAIN)\b", re.IGNORECASE)
FORBIDDEN_RE = re.compile(
    r"\b(COPY|ATTACH|DETACH|INSTALL|LOAD|CREATE|DROP|ALTER|INSERT|UPDATE|DELETE|TRUNCATE|MERGE|CALL|PRAGMA|EXPORT|IMPORT|SET)\b",
    re.IGNORECASE,
)


def load_s3_config():
    """Load S3 config from mounted COSI BucketInfo Secret, standard S3 Secret files, or env vars."""
    cfg = {
        "endpoint": os.environ.get("KUBEOCTO_S3_ENDPOINT", "").strip(),
        "bucket": os.environ.get("KUBEOCTO_S3_BUCKET", "").strip(),
        "prefix": DEFAULT_PREFIX,
        "region": os.environ.get("KUBEOCTO_S3_REGION", "us-east-1").strip() or "us-east-1",
        "access_key": os.environ.get("KUBEOCTO_S3_ACCESS_KEY", "").strip(),
        "secret_key": os.environ.get("KUBEOCTO_S3_SECRET_KEY", "").strip(),
        "insecure": INSECURE_TLS,
    }

    if os.path.isdir(SECRET_DIR):
        bucket_info_path = os.path.join(SECRET_DIR, "BucketInfo")
        if os.path.isfile(bucket_info_path):
            try:
                with open(bucket_info_path, "r", encoding="utf-8") as f:
                    bi = json.load(f)
                spec = bi.get("spec", {})
                s3 = spec.get("secretS3") or {}
                cfg["bucket"] = cfg["bucket"] or str(spec.get("bucketName", "")).strip()
                cfg["endpoint"] = cfg["endpoint"] or str(s3.get("endpoint", "")).strip()
                cfg["region"] = str(s3.get("region", "")).strip() or cfg["region"]
                cfg["access_key"] = cfg["access_key"] or str(s3.get("accessKeyID", "")).strip()
                cfg["secret_key"] = cfg["secret_key"] or str(s3.get("accessSecretKey", "")).strip()
            except Exception:
                pass
        else:
            def read_first(*keys):
                for k in keys:
                    p = os.path.join(SECRET_DIR, k)
                    if os.path.isfile(p):
                        with open(p, "r", encoding="utf-8") as f:
                            v = f.read().strip()
                            if v:
                                return v
                return ""

            cfg["access_key"] = cfg["access_key"] or read_first("access_key", "accessKey", "accessKeyID", "AWS_ACCESS_KEY_ID")
            cfg["secret_key"] = cfg["secret_key"] or read_first("secret_key", "secretKey", "accessSecretKey", "AWS_SECRET_ACCESS_KEY")
            cfg["endpoint"] = cfg["endpoint"] or read_first("endpoint", "s3_endpoint", "S3_ENDPOINT")
            cfg["bucket"] = cfg["bucket"] or read_first("bucket", "bucketName", "S3_BUCKET")
            cfg["region"] = read_first("region", "AWS_REGION") or cfg["region"]

    return cfg


def s3_globs(cfg):
    bucket = cfg.get("bucket", "")
    prefix = cfg.get("prefix", "benchmarks").strip("/")
    base = f"s3://{bucket}/{prefix}" if prefix else f"s3://{bucket}"
    return {
        "telemetryGlob": f"{base}/*/*/requests.parquet",
        "resultsGlob": f"{base}/*/*/results.json",
    }


def preset_queries(cfg):
    g = s3_globs(cfg)
    t = g["telemetryGlob"]
    r = g["resultsGlob"]
    return [
        {
            "id": "all-runs",
            "title": "All Benchmarks Summary (JSON)",
            "description": "Overview of all completed runs in S3 (perf, quality, lm-eval, kv-cache, workload, custom runners).",
            "sql": (
                "SELECT benchmark, model, suite,\n"
                "       hardware.server AS server,\n"
                "       hardware.engine AS engine,\n"
                "       round(quality.overallScore, 1) AS quality_pct,\n"
                "       round(performance.singleStreamTokPerSec, 1) AS c1_tok_s,\n"
                "       round(performance.peakTokPerSec, 1) AS peak_tok_s,\n"
                "       round(performance.ttftP95Ms, 1) AS ttft_p95_ms\n"
                f"FROM read_json_auto('{r}', union_by_name=true)\n"
                "ORDER BY quality_pct DESC NULLS LAST, peak_tok_s DESC NULLS LAST;"
            ),
        },
        {
            "id": "lmeval-harness",
            "title": "External Harness & Quality (lm-eval)",
            "description": "Compare accuracy scores and throughput across EleutherAI lm-eval Jobs and quality suites.",
            "sql": (
                "SELECT benchmark, model, suite,\n"
                "       hardware.server AS server,\n"
                "       hardware.engine AS engine,\n"
                "       hardware.configLabel AS config,\n"
                "       round(quality.overallScore, 2) AS overall_score_pct,\n"
                "       quality.passedCount AS passed,\n"
                "       quality.totalCount AS total,\n"
                "       round(performance.singleStreamTokPerSec, 1) AS c1_tok_s,\n"
                "       round(performance.peakTokPerSec, 1) AS peak_tok_s\n"
                f"FROM read_json_auto('{r}', union_by_name=true)\n"
                "WHERE suite IN ('lm-eval', 'custom-runner', 'quality', 'standard', 'deep', 'full-qualification')\n"
                "   OR quality IS NOT NULL\n"
                "ORDER BY overall_score_pct DESC NULLS LAST;"
            ),
        },
        {
            "id": "pareto-quality-speed",
            "title": "Quality vs. Speed Pareto (JSON)",
            "description": "Best quality score and peak throughput per model and hardware across built-in & external harnesses.",
            "sql": (
                "SELECT model,\n"
                "       hardware.server AS server,\n"
                "       hardware.engine AS engine,\n"
                "       count(*) AS runs,\n"
                "       round(max(quality.overallScore), 1) AS best_quality_pct,\n"
                "       round(max(performance.singleStreamTokPerSec), 1) AS best_c1_tok_s,\n"
                "       round(max(performance.peakTokPerSec), 1) AS best_peak_tok_s,\n"
                "       round(min(performance.ttftP95Ms), 1) AS best_ttft_p95_ms\n"
                f"FROM read_json_auto('{r}', union_by_name=true)\n"
                "GROUP BY ALL\n"
                "ORDER BY best_quality_pct DESC NULLS LAST, best_peak_tok_s DESC NULLS LAST;"
            ),
        },
        {
            "id": "leaderboard",
            "title": "Per-Request Leaderboard (Parquet)",
            "description": "Compare p50/p95/p99 TTFT, avg decode tok/s, and SLO compliance across all Parquet runs.",
            "sql": (
                "SELECT model, server, engine, stage, concurrency,\n"
                "       count(*) AS reqs,\n"
                "       round(quantile_cont(ttft_ms, 0.50), 1) AS ttft_p50_ms,\n"
                "       round(quantile_cont(ttft_ms, 0.95), 1) AS ttft_p95_ms,\n"
                "       round(quantile_cont(ttft_ms, 0.99), 1) AS ttft_p99_ms,\n"
                "       round(avg(tok_per_s), 1) AS avg_tok_s,\n"
                "       round(100.0 * avg(CASE WHEN slo_met THEN 1 ELSE 0 END), 1) AS slo_pct\n"
                f"FROM read_parquet('{t}')\n"
                "GROUP BY ALL\n"
                "ORDER BY avg_tok_s DESC;"
            ),
        },
        {
            "id": "outliers",
            "title": "Top 50 Slowest Tail Requests",
            "description": "Pinpoint individual outlier requests with highest TTFT or total latency.",
            "sql": (
                "SELECT benchmark, model, server, stage, concurrency,\n"
                "       prompt_tokens, output_tokens, ttft_ms, tpot_ms, total_ms, tok_per_s, slo_met\n"
                f"FROM read_parquet('{t}')\n"
                "ORDER BY ttft_ms DESC\n"
                "LIMIT 50;"
            ),
        },
        {
            "id": "kvcache",
            "title": "KV-Cache Hit vs. Cold Prefill",
            "description": "Quantify TTFT speedup between cold prefill and warm prefix cache hits.",
            "sql": (
                "SELECT model, server, cache_hit,\n"
                "       count(*) AS reqs,\n"
                "       round(avg(prompt_tokens), 0) AS avg_prompt_toks,\n"
                "       round(quantile_cont(ttft_ms, 0.50), 1) AS ttft_p50_ms,\n"
                "       round(quantile_cont(ttft_ms, 0.95), 1) AS ttft_p95_ms\n"
                f"FROM read_parquet('{t}')\n"
                "WHERE stage LIKE 'kv-%'\n"
                "GROUP BY ALL\n"
                "ORDER BY model, cache_hit;"
            ),
        },
        {
            "id": "slo-whatif",
            "title": "SLO What-If Analysis (TTFT ≤ 200ms)",
            "description": "Re-evaluate historical runs against a stricter 200ms TTFT / 20ms TPOT SLO without re-running.",
            "sql": (
                "SELECT benchmark, model, server, stage,\n"
                "       count(*) AS total_reqs,\n"
                "       sum(CASE WHEN ttft_ms <= 200 AND tpot_ms <= 20 AND status_code = 200 THEN 1 ELSE 0 END) AS strict_slo_met,\n"
                "       round(100.0 * avg(CASE WHEN ttft_ms <= 200 AND tpot_ms <= 20 AND status_code = 200 THEN 1 ELSE 0 END), 1) AS strict_slo_pct\n"
                f"FROM read_parquet('{t}')\n"
                "GROUP BY ALL\n"
                "ORDER BY strict_slo_pct DESC;"
            ),
        },
        {
            "id": "errors",
            "title": "Errors & Failed Requests",
            "description": "Inspect non-200 responses and error messages across benchmark sweeps.",
            "sql": (
                "SELECT benchmark, model, server, stage, concurrency, status_code, error, count(*) AS occurrences\n"
                f"FROM read_parquet('{t}')\n"
                "WHERE status_code != 200 OR error != ''\n"
                "GROUP BY ALL\n"
                "ORDER BY occurrences DESC;"
            ),
        },
    ]


def validate_sql(sql: str):
    cleaned = sql.strip().rstrip(";").strip()
    if not cleaned:
        raise ValueError("SQL query is required")
    if ";" in cleaned:
        raise ValueError("Only a single read-only SQL statement is allowed")
    if not ALLOWED_START_RE.match(cleaned):
        raise ValueError("Only read-only SELECT / WITH / DESCRIBE / SHOW / SUMMARIZE / EXPLAIN queries are permitted")
    if FORBIDDEN_RE.search(cleaned):
        raise ValueError("Query contains forbidden write or extension statement")
    return cleaned


def execute_query(sql: str, limit: int = 500):
    cfg = load_s3_config()
    cleaned = validate_sql(sql)
    limit = max(1, min(int(limit or 500), 2000))

    # Support optional template placeholders
    g = s3_globs(cfg)
    cleaned = cleaned.replace("{{telemetry_glob}}", g["telemetryGlob"]).replace("{{results_glob}}", g["resultsGlob"])

    t0 = time.monotonic()
    con = duckdb.connect(":memory:")
    try:
        ext_dir = os.environ.get("DUCKDB_EXTENSION_DIRECTORY", "").strip()
        if ext_dir:
            ext_esc = ext_dir.replace("'", "''")
            con.execute(f"SET extension_directory='{ext_esc}';")
        con.execute("LOAD httpfs;")
        if cfg["endpoint"] and cfg["bucket"]:
            ep = cfg["endpoint"]
            use_ssl = ep.startswith("https://")
            parsed = urlparse(ep if "://" in ep else f"http://{ep}")
            host_port = parsed.netloc or parsed.path
            region = cfg["region"] or "us-east-1"
            key_id = cfg["access_key"].replace("'", "''")
            secret = cfg["secret_key"].replace("'", "''")
            host_esc = host_port.replace("'", "''")
            reg_esc = region.replace("'", "''")
            con.execute(
                f"CREATE SECRET kubeocto_s3 ("
                f"TYPE S3, KEY_ID '{key_id}', SECRET '{secret}', "
                f"REGION '{reg_esc}', ENDPOINT '{host_esc}', "
                f"URL_STYLE 'path', USE_SSL {'true' if use_ssl else 'false'}"
                f");"
            )
            if cfg.get("insecure"):
                con.execute("SET s3_use_ssl=false;")

        cur = con.execute(cleaned)
        cols = [d[0] for d in (cur.description or [])]
        raw_rows = cur.fetchmany(limit)
        rows = []
        for r in raw_rows:
            row_out = []
            for v in r:
                if v is None or isinstance(v, (bool, int, float, str)):
                    row_out.append(v)
                else:
                    row_out.append(str(v))
            rows.append(row_out)
        elapsed_ms = round((time.monotonic() - t0) * 1000.0, 1)
        return {
            "columns": cols,
            "rows": rows,
            "rowCount": len(rows),
            "truncated": len(rows) == limit,
            "durationMs": elapsed_ms,
        }
    finally:
        con.close()


class AnalyticsHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        # Quiet standard access logs except errors
        pass

    def _write_json(self, code, payload):
        body = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        cfg = load_s3_config()
        g = s3_globs(cfg)
        if self.path == "/healthz" or self.path == "/status":
            self._write_json(
                200,
                {
                    "status": "ok",
                    "enabled": True,
                    "duckdbVersion": duckdb.__version__,
                    "s3Configured": bool(cfg["endpoint"] and cfg["bucket"]),
                    "bucket": cfg["bucket"],
                    "prefix": cfg["prefix"],
                    "telemetryGlob": g["telemetryGlob"] if cfg["bucket"] else "",
                    "resultsGlob": g["resultsGlob"] if cfg["bucket"] else "",
                    "presets": preset_queries(cfg) if cfg["bucket"] else [],
                },
            )
            return
        if self.path == "/presets":
            self._write_json(200, {"presets": preset_queries(cfg)})
            return
        self._write_json(404, {"error": "not found"})

    def do_POST(self):
        if self.path != "/query":
            self._write_json(404, {"error": "not found"})
            return
        try:
            n = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(min(n, 256 * 1024))
            req = json.loads(raw.decode("utf-8") or "{}")
            res = execute_query(req.get("sql", ""), req.get("limit", 500))
            self._write_json(200, res)
        except ValueError as e:
            self._write_json(400, {"error": str(e)})
        except Exception as e:
            self._write_json(422, {"error": str(e)})


def main():
    srv = ThreadingHTTPServer(("0.0.0.0", PORT), AnalyticsHandler)
    print(f"kubeocto-analytics (DuckDB {duckdb.__version__}) listening on :{PORT}", flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    main()
