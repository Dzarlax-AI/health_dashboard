#!/usr/bin/env python3
"""Capture the briefing/stress results pinned from the former Go consumers on the synthetic fixture."""
import json
import os
from pathlib import Path
import sys

PILOT = Path(__file__).resolve().parents[1]
ROOT = PILOT.parents[1]
sys.path.insert(0, str(PILOT / 'scripts'))
from run_briefing_components import fixtures, golden


def main():
    out = os.environ.get('HEALTH_METRIC_AUDIT_DIR')
    if not out:
        raise SystemExit('HEALTH_METRIC_AUDIT_DIR is required')
    observed = golden('briefing_components_expected.json', fixtures())
    mappings = {
        'sustained_hr_load': ('load', 'golden:SustainedHRLoad'),
        'acute_stress': ('acute', 'golden:AcuteStress'),
        'sustained_load': ('sustained', 'golden:SustainedLoadFlag'),
        'illness_signature': ('illness_signature', 'golden:IllnessSignature'),
        'recovery_debt': ('recovery_debt', 'golden:RecoveryDebt'),
        'parasympathetic_rebound': ('rebound', 'golden:ParasympatheticRebound'),
    }
    results = []
    for index, row in enumerate(observed):
        for metric, (field, reader) in mappings.items():
            results.append({'metric_id': metric, 'key': {'capture': index}, 'value': row[field], 'source': reader, 'profile': 'synthetic'})
        for section in ('activity', 'cardio'):
            results.append({'metric_id': section + '_section_status', 'key': {'capture': index},
                            'value': row['sections'].get(section), 'source': 'golden:ComputeBriefing', 'profile': 'synthetic'})
    destination = Path(out) / 'briefing.json'
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(json.dumps(results, indent=2, allow_nan=False) + '\n')
    print(f'{len(results)} synthetic reader observations: {destination}')


if __name__ == '__main__':
    main()
