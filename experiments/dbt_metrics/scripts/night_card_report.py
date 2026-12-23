"""Standalone private readback of the local night cards, with no external assets."""
from datetime import datetime
from html import escape
from pathlib import Path
import json
import os
import tempfile
from zoneinfo import ZoneInfo

REASONS = {
    'episode_intervals': 'Intervals of the main night', 'same_source_day_summary': 'Daily sum of the same source',
    'unavailable': 'Not enough data', 'continuous_recording': 'Continuous recording',
    'no_canonical_night': 'The main night is not recorded', 'capture_incomplete': 'Incomplete recording',
    'incomplete_capture': 'Incomplete recording', 'duration_not_plausible': 'Duration outside the allowed range',
    'overlapping_stage_labels': 'Different stages overlap', 'interval_duration_mismatch': 'Intervals do not match the night duration',
    'no_same_source_stage_evidence': 'No stages from the selected source', 'unknown_summary_quantity': 'The daily sum is incomplete',
    'day_duration_mismatch': 'The daily sum does not match the duration', 'recorded_episode': 'Stages match the main night',
    'matched_day_summary': 'The daily sum agrees with the duration', 'daily_sum_has_no_timing': 'Daily sum without timestamps',
    'gaps_in_episode': 'Gaps between intervals', 'open_awake_boundary': 'Awake interval at the edge of the recording',
    'coarse_sleep_only': 'Sleep recorded without stage detail', 'night_not_final_eligible': 'Preliminary recording',
    'missing_stage_components': 'Stages or awake time are missing for the score', 'no_positive_duration': 'No positive duration',
    'low': 'Low confidence', 'final': 'Complete input data', 'partial': 'Partial data', 'missing': 'No data',
    'available': 'Norm calculated', 'insufficient_history': 'Not enough history for a norm', 'no_night': 'No recording of the main night',
    'ineligible_night': 'The night is not suitable for comparison', 'recorded': 'Awake time measured',
    'structural_zero': 'No awake time: the stages add up to the total, so this is a recorded zero',
    'not_observed': 'Awake time not recorded: continuity is unknown, no score is given',
    'awake_not_observed': 'Awake time not recorded, no score is given'
}

def label(value):
    return escape(REASONS.get(value, value or 'No data'))

def number(value, suffix='', precision=1):
    if value is None:
        return '—'
    n = f'{value:.{precision}f}'.rstrip('0').rstrip('.') if precision else str(round(value))
    return n + suffix

def local_time(value):
    if not value:
        return '—'
    t = datetime.fromisoformat(value.replace('Z','+00:00')).astimezone(ZoneInfo('Europe/Belgrade'))
    return t.strftime('%d.%m %H:%M %z')

def night_html(card, first, source_name):
    dur, stages, cont, quality = (card[k] for k in ('duration','stages','continuity','quality'))
    day = escape(card['wake_date'])
    stage_rows = []
    for key, name in [('deep','Deep'), ('rem','REM'), ('core','Core'), ('unspecified','No stage detail'), ('awake','Awake')]:
        fraction = stages.get(key+'_fraction')
        share = number(fraction*100,'%') if fraction is not None else '—'
        stage_rows.append(f"<tr><th>{name}</th><td>{number(stages.get(key+'_minutes'))}</td><td>{share}</td></tr>")
    awaken = cont['awakening_count']
    count = number(awaken, precision=0)
    if awaken is None and cont.get('observed_internal_awake_bouts',0):
        count = 'at least '+str(cont['observed_internal_awake_bouts'])
    delta = dur['delta_minutes']
    delta_text = f'{delta:+d} min' if delta is not None else '—'
    quality_score = number(quality.get('score_pct'), ' out of 100', precision=0)
    source = escape(str(source_name or card.get('source') or '—'))
    return f"""<details {'open' if first else ''}><summary><time>{day}</time> · {number(dur['duration_minutes'],' min',0)} of sleep · quality {quality_score}</summary>
<div><h3>Duration and personal norm</h3><p>{label(dur['status'])}. Norm {number(dur['reference_minutes'],' min',0)}, difference {delta_text}. Comparable nights: {number(dur['eligible_nights'],precision=0)}.</p>
<h3>Recorded stages</h3><p>{label(stages['stage_basis'])}. {label(stages['stage_reason'])}.</p><table><thead><tr><th>Stage</th><th>Minutes</th><th>Share of sleep</th></tr></thead><tbody>{''.join(stage_rows)}</tbody></table>
<h3>Continuity</h3><p>Awakenings inside the night: {count}. {label(cont['continuity_reason'])}. Gaps {number(cont['gap_minutes'],' min')}. Recording from {local_time(cont['episode_start'])} to {local_time(cont['episode_end'])}.</p>
<h3>Quality score</h3><p>{quality_score}. {label(quality['confidence'])}. {label(card['quality_basis'])}. {label(card['quality_awake_basis'])}.</p><p>Score components: duration {number(quality.get('duration_pct') if quality['confidence']!='missing' else None,'%',0)}, continuity {number(quality.get('continuity_pct'),'%',0)}, structure {number(quality.get('structure_pct'),'%',0)}.</p>
<small>Source in the snapshot <code>{source}</code></small></div></details>"""

def write_night_cards(cur, output: Path, reconciled_replay=None):
    cur.execute('select card from semantic_sleep_night_card_v1 order by wake_date desc')
    cards=[r[0] for r in cur.fetchall()]
    names = {}
    if reconciled_replay:
        # The loader has already reconciled the dated source and epoch. Names
        # are used only in the private owner-readable HTML, never in aggregates.
        with reconciled_replay.open() as packets:
            for line in packets:
                item = json.loads(line)
                if item['kind'] == 'night':
                    names[item['day']] = item['source']
    sections=''.join(night_html(c,i==0,names.get(c['wake_date'])) for i,c in enumerate(cards))
    doc=f"""<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Main night: local check</title>
<style>body{{margin:0;background:#f4f7f6;color:#172d31;font:16px/1.5 system-ui,sans-serif}}main{{max-width:48rem;margin:auto;padding:clamp(1rem,4vw,2.5rem)}}details{{background:white;border:1px solid #b5c9c3;border-radius:8px;margin:8px 0}}details div,summary{{padding:12px 16px}}summary{{cursor:pointer;font-weight:650}}details[open] summary{{background:#e8f2ee}}h3{{margin:.8em 0 .2em}}p{{margin:.4em 0}}table{{width:100%;border-collapse:collapse}}td,th{{padding:3px 8px;text-align:right;border-bottom:1px solid #d6e2dc}}th:first-child{{text-align:left}}code{{overflow-wrap:anywhere}}</style>
<main><h1>Main night</h1><p>{len(cards)} dates · {escape(cards[-1]['wake_date'])} — {escape(cards[0]['wake_date'])} · Europe/Belgrade</p>
<p>Choose a date. A dash means the value could not be determined. Zero is shown separately. The score uses the app formula on the available data of the main night.</p>{sections}</main></html>"""
    with tempfile.NamedTemporaryFile(mode='w',dir=output.parent,prefix='.night-cards-',delete=False,encoding='utf-8') as f:
        f.write(doc)
    os.replace(f.name,output)
