#!/usr/bin/env python3
"""Check an isolated deletion against the cloud recycle bin and WebDAV.

Run after finish-upload.py and verify-absence.py. Their independent cloud,
mounted sentinel, and final Finder evidence remain separate requirements.
"""
import argparse
import json
from pathlib import Path
import subprocess
import urllib.error
import urllib.parse
import urllib.request

ROOT = Path(__file__).resolve().parents[2]
p = argparse.ArgumentParser(description=__doc__)
p.add_argument('session', type=Path)
p.add_argument('relative_path')
p.add_argument('output', type=Path)
a = p.parse_args()
rel = Path(a.relative_path)
if rel.is_absolute() or '..' in rel.parts or len(rel.parts) < 2:
    p.error('requires a file inside an isolated fixture directory')
if ROOT/'evidence' not in a.output.resolve().parents:
    p.error('output must be in repository evidence/')
if a.output.exists():
    p.error('output must be fresh')
plan = json.loads((a.session/'fault-session.json').read_text())
env = plan['environment']
remote = env['TBOX_LAB_REMOTE']
if not remote.startswith('sjtu:codex-api-lab/ops-') or plan['transport'] != 'direct':
    p.error('requires direct isolated ops session')
live = json.loads(subprocess.check_output(['docker','inspect','tboxrclone-webdav-1'], timeout=15))[0]
actual = dict(item.split('=',1) for item in live['Config']['Env'])
if not live['State']['Running'] or remote not in live['Config']['Cmd'] or actual.get('RCLONE_CONFIG_SJTU_STATE_DIR') != env['TBOX_STATE_DIR']:
    p.error('live service differs from session')
state = ROOT/'.state'/Path(env['TBOX_STATE_DIR']).name
path = remote.removeprefix('sjtu:')+'/'+rel.as_posix()
if not state.is_dir():
    p.error('session state directory is unavailable')
records, pending = [], []
for file in sorted([*state.glob('*.json'), *(state/'delete-receipts').glob('*.json')]):
    record = json.loads(file.read_text())
    if record.get('path') != path:
        continue
    safe = {key:record.get(key) for key in ['id','kind','path','state','size','old_size','recycled_item_id']}
    records.append(safe)
    if record.get('state') not in ['Committed','Rejected','Aborted']:
        pending.append(safe['id'])
uploads = [r for r in records if r['kind'] in (None, '', 'upload', 'simple', 'multipart')]
# Finder can create a zero-byte placeholder before uploading the actual file.
reference = a.output.parent/'reference'/rel.name
if not reference.is_file():
    p.error('output must be beside the prepared reference directory')
expected_size = reference.stat().st_size
# Query only the isolated path. The inspector omits unrelated recycle entries.
command = ['docker', 'compose', 'run', '--rm', '-T', '-v', str(ROOT/'.secrets')+':/secrets:ro',
           'go-tests', 'go', 'run', './cmd/finder-inspect', '--recycled-file', rel.as_posix(),
           remote.removeprefix('sjtu:')]
receipt = subprocess.run(command, cwd=ROOT, stdout=subprocess.PIPE, timeout=120)
recycled = json.loads(receipt.stdout) if receipt.returncode == 0 else {}
req = urllib.request.Request('http://127.0.0.1:8686/'+urllib.parse.quote(rel.as_posix()), method='HEAD')
try:
    response = urllib.request.urlopen(req, timeout=30)
except urllib.error.HTTPError as exc:
    response = exc
with response:
    status = response.status
deletes = [r for r in records if r['kind'] == 'delete']
checks = {
    'one_completed_delete':len(records) == len(uploads) + 1 and len(deletes) == 1 and
        deletes[0]['state'] == 'Committed' and deletes[0]['old_size'] == expected_size,
    'receipt_matches_when_returned': all(not r['recycled_item_id'] or
        str(r['recycled_item_id']) == str(recycled.get('recycled_item_id')) for r in deletes),
    'unique_cloud_recycle_item':recycled.get('path') == path and bool(recycled.get('recycled_item_id')),
    'matches_uploaded_size':expected_size > 0 and recycled.get('size') == expected_size and any(
        r['state'] == 'Committed' and r['size'] == expected_size for r in uploads),
    'no_pending_exact_path':not pending,
    'webdav_reports_absent_not_busy':status == 404,
}
report = dict(path=path, records=records, recycled=recycled, checks=checks, head_status=status,
    passed=all(checks.values()),
    limits='The recycle ID tracks the isolated fixture. Restore and later writes are untested. Independent cloud/mount absence and final UI review required separately.')
a.output.write_text(json.dumps(report, indent=2)+'\n')
print(json.dumps(report, indent=2))
raise SystemExit(0 if report['passed'] else 1)
