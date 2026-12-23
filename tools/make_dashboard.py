"""Writes the Grafana dashboard. A script is easier to read and change than the
JSON that Grafana wants.

    python tools/make_dashboard.py
"""

import json
from pathlib import Path

RATE = "[$__rate_interval]"
SOURCE = {"type": "prometheus", "uid": "prometheus"}


def panel(title, queries, x, y, w, h, kind="timeseries", unit="short", about="", stack=False, colors=None):
    """queries is a list of (expression, legend)."""
    defaults = {"unit": unit, "min": 0, "custom": {"fillOpacity": 25 if stack else 6, "lineWidth": 2, "showPoints": "never"}}
    if stack:
        defaults["custom"]["stacking"] = {"mode": "normal"}
    options = {"legend": {"displayMode": "list", "placement": "bottom"}, "tooltip": {"mode": "multi", "sort": "desc"}}
    if kind == "stat":
        defaults = {"unit": unit, "decimals": 0 if unit == "none" else None, "color": {"mode": "fixed", "fixedColor": "text"}, "noValue": "0"}
        options = {"colorMode": "value", "graphMode": "none", "reduceOptions": {"calcs": ["lastNotNull"]}}
    overrides = [
        {"matcher": {"id": "byName", "options": name}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": color}}]}
        for name, color in (colors or {}).items()
    ]
    return {
        "title": title, "description": about, "type": kind, "datasource": SOURCE,
        "gridPos": {"x": x, "y": y, "w": w, "h": h},
        "fieldConfig": {"defaults": defaults, "overrides": overrides}, "options": options,
        "targets": [
            {"refId": chr(65 + i), "expr": expression, "legendFormat": legend, "datasource": SOURCE}
            for i, (expression, legend) in enumerate(queries)
        ],
    }


BAD_LEGS = 'result!~"ok|cancelled|bad_request"'
p95 = "histogram_quantile(0.95, sum by (le, {by}) (rate({name}_bucket{rate})))"

panels = [
    panel("Answered", [('sum(rate(baton_requests_total{result="answered"}[5m])) / sum(rate(baton_requests_total{result=~"answered|failed"}[5m]))', "")],
          0, 0, 5, 4, "stat", "percentunit", "Of the requests that were let in, in the last 5 minutes"),
    panel("Calls to providers that failed", [(f"sum(rate(baton_legs_total{{{BAD_LEGS}}}[5m])) / sum(rate(baton_legs_total[5m]))", "")],
          5, 0, 5, 4, "stat", "percentunit", "What the clients would have noticed without a gateway"),
    panel("Handovers", [("sum(increase(baton_handovers_total[1h]))", "")], 10, 0, 5, 4, "stat", "none",
          "Answers finished by another provider, in the last hour"),
    panel("Spent", [("sum(increase(baton_cost_dollars_total[24h]))", "")], 15, 0, 5, 4, "stat", "currencyUSD", "In the last 24 hours"),
    panel("Being answered", [("sum(baton_running_requests)", "")], 20, 0, 4, 4, "stat", "none"),

    panel("Requests by result", [(f"sum by (result) (rate(baton_requests_total{RATE}))", "{{result}}")], 0, 4, 12, 8, unit="reqps", stack=True,
          colors={"answered": "blue", "failed": "red", "cancelled": "gray"}),
    panel("Failed calls by provider and reason", [(f"sum by (target, result) (rate(baton_legs_total{{{BAD_LEGS}}}{RATE}))", "{{target}}: {{result}}")],
          12, 4, 12, 8, unit="reqps", stack=True),
    panel("Time until the first word, 95 of 100", [(p95.format(by="target", name="baton_first_word_seconds", rate=RATE), "{{target}}")],
          0, 12, 12, 8, unit="s"),
    panel("Handovers and races", [
        (f"sum(rate(baton_handovers_total{RATE}))", "handovers"),
        (f'sum(rate(baton_races_total{{won="yes"}}{RATE}))', "races won by the second provider"),
        (f'sum(rate(baton_races_total{{won="no"}}{RATE}))', "races won by the first"),
    ], 12, 12, 12, 8, unit="reqps"),
    panel("Cost by team", [(f"sum by (team) (rate(baton_cost_dollars_total{RATE})) * 3600", "{{team}}")], 0, 20, 12, 8, unit="currencyUSD",
          about="Dollars per hour", stack=True),
    panel("Tokens written by model", [(f'sum by (target) (rate(baton_tokens_total{{kind="output"}}{RATE}))', "{{target}}")],
          12, 20, 12, 8, unit="short", about="Per second", stack=True),
]

dashboard = {
    "uid": "baton", "title": "Baton", "schemaVersion": 39, "refresh": "5s", "time": {"from": "now-15m", "to": "now"},
    "panels": [{"id": i + 1, **p} for i, p in enumerate(panels)],
}
path = Path(__file__).parent.parent / "deploy/grafana/dashboards/baton.json"
path.write_text(json.dumps(dashboard, indent=1) + "\n")
print("wrote", path)
