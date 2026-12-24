"""Build Wails with the Darwin ExecJS ownership fix (specs/domains/tray.md)."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

pkg = 'github.com/wailsapp/wails/v2/internal/frontend/desktop/darwin'
info = json.loads(subprocess.check_output(['go', 'list', '-json', pkg]))
module = info['Module']
if module.get('Replace') or module.get('Version') != 'v2.16.0':
    sys.exit('Recheck wails#6214 before building with a different Wails module')
source = Path(info['Dir']) / 'Application.m'
original = source.read_bytes()
if hashlib.sha256(original).hexdigest() != '322ded4809ed966e21c75b71bcaa64a35a4dd341a9a2ba4db48f5664fbd20db6':
    sys.exit('Unexpected Wails Application.m; review ExecJS ownership')

# Balance the explicit release independently of the block capture and caller pool.
patched = original.replace(b'nsscript = safeInit(script);',
                           b'nsscript = script ? [[NSString alloc] initWithUTF8String:script] : nil;')
if patched == original:
    sys.exit('Missing Wails ExecJS initializer')

# Go rejects -overlay under GOMODCACHE. Key the Clang flag by content for cgo caching.
cache = Path('.cache/wails').resolve() / hashlib.sha256(patched).hexdigest()
cache.mkdir(parents=True, exist_ok=True)
copy = cache / 'Application.m'
overlay = cache / 'overlay.json'
config = {'version': 0, 'use-external-names': False, 'roots': [
    {'type': 'file', 'name': str(source), 'external-contents': str(copy)}]}
for target, data in [(copy, patched), (overlay, json.dumps(config).encode())]:
    with tempfile.NamedTemporaryFile(dir=cache, delete=False) as tmp:
        tmp.write(data)
    os.replace(tmp.name, target)

flags = subprocess.check_output(['go', 'env', 'CGO_CPPFLAGS'], text=True).strip()
os.environ['CGO_CPPFLAGS'] = f'{flags} -ivfsoverlay "{overlay}"'.strip()
os.execvp(sys.argv[1], sys.argv[1:])
