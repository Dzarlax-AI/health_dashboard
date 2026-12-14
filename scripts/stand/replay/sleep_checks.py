"""Render the retrospective SQL with the repository's exact scoring macros."""
from pathlib import Path

HERE = Path(__file__).resolve().parent
MACROS = HERE.parents[2] / "experiments/dbt_metrics/macros"


def body(name):
    lines = (MACROS / (name + ".sql")).read_text().strip().splitlines()
    if not lines[0].startswith("{% macro ") or lines[-1] != "{% endmacro %}":
        raise ValueError(name)
    return "\n".join(lines[1:-1])


def render():
    quality = body("semantic_sleep_quality").replace("{{ inputs }}", "inputs")
    bouts = body("sleep_architecture_days")
    # Keep the selected source and unioned bouts identical for both arms.
    token = "count(*) filter(where awake) as explicit_bouts,"
    if bouts.count(token) != 1:
        raise ValueError("Changed architecture macro")
    bouts = bouts.replace(token, token + " count(*) filter(where awake and hours>=5.0/60) as long_bouts,")
    bouts = bouts.replace("select o.day,", "select o.day,long_bouts,")
    sql = (HERE / "sleep_checks.sql").read_text()
    sql = sql.replace("{{ quality }}", quality).replace("{{ bouts }}", bouts)
    if "{{" in sql or "{%" in sql:
        raise ValueError("Unresolved SQL template")
    return sql


if __name__ == "__main__":
    print(render())
