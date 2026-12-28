# Provision only the local demo application's Beacon publisher. Tug stores the
# one-time secret in its private value store; never send it to the terminal.
set -eu
exec python3 - <<'PY'
import json, os, sys, urllib.request, urllib.error
from urllib.parse import quote
app = os.environ['TUG_APP']
root = 'http://127.0.0.1:18084/v1/admin/apps'
path = root + '/' + quote(app, safe='')
def request(url, data=None, allow_missing=False):
    payload = json.dumps(data).encode() if data is not None else None
    req = urllib.request.Request(url, payload, headers={
        'Authorization': 'Bearer mo_' + os.environ['TUG_MAST_OPERATOR'],
        'Content-Type': 'application/json'})
    try:
        with urllib.request.urlopen(req, timeout=10) as response:
            return json.load(response)
    except urllib.error.HTTPError as err:
        if allow_missing and err.code == 404:
            return None
        sys.exit(f'Mast demo setup returned HTTP {err.code}')
if request(path, allow_missing=True) is None:
    request(root, {'appId': app})
keys = request(path + '/keys').get('keys', [])
saved = os.getenv('TUG_BEACON_MAST_KEY_ID')
if saved and os.getenv('TUG_BEACON_MAST_KEY') and any(k['keyId'] == saved for k in keys):
    sys.exit(0)
result = request(path + '/keys', {'name': 'Beacon (local)', 'kind': 'APP_KEY_KIND_PUBLISH'})
print('beacon_mast_key=' + result['secret'])
print('beacon_mast_key_id=' + result['key']['keyId'])
PY
