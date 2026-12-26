#!/usr/bin/env python3
"""Takes the README's pictures of the desktop app: a made-up run on a throwaway daemon with fake agents, on a hidden
screen (ui.sh), never the user's own daemon, runs or repos.

    uv run --no-project --with pillow python app/scripts/pictures.py [--out docs/media]
                                                   # the pictures and the hero clip's frames (<out>/frames/hero)
    … pictures.py --hold DIR                       # stages the run and keeps it up for the phone's clip and the shell's
                                                   # (android/README.md, scripts/termclip.py) until DIR/release exists

Then `scripts/clips.py` makes the clip and `scripts/promo.py` the framed ones. Needs what ui.sh needs. Look at every picture
before it is committed: sample data only.
"""
import argparse
import glob
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import threading
import time
from datetime import datetime, timedelta, timezone

from PIL import Image

HERE = os.path.dirname(os.path.abspath(__file__))
os.environ['AGENT_MESH_UI_NAME'] = 'pictures'

PLAN = """# Plan: return `restockedAt` on GET /products/:id

## Findings
- `products.restocked_at` is there (migration 0042); `ProductDto` drops it.

## Steps
1. Add `restockedAt: string | null` (ISO 8601) to `ProductDto` and its mapper.
2. Document the field in `openapi.yaml`.
3. Tests: the field is present, and `null` for a product never restocked.

## Done when
`pnpm test && pnpm lint && pnpm build` pass."""

LEAD_ASK = 'shop-web needs restockedAt from shop-api for a "back in stock" badge. Build the badge here too, and show prices in the shop\'s currency'
LEAD_TURN = [
    'This splits across two repos: shop-api has to return the field, shop-web shows the badge. I will start a worker in shop-api for the field (it plans first) and two here: the badge, and the prices.',
    ('Bash', {'command': 'mesh spawn --repo ../shop-api --slug restocked-at --tier strong', 'description': 'Start a worker in shop-api'}, 'started shop-api-restocked-at (claude, opus, planning)'),
    ('Bash', {'command': 'mesh spawn --repo . --slug badge --tier mid', 'description': 'Start a worker for the badge'}, 'started shop-web-badge'),
    ('Bash', {'command': 'mesh spawn --repo . --slug price-format --tier mid', 'description': 'Start a worker for the prices'}, 'started shop-web-price-format'),
    'All three are running. `shop-api-restocked-at` sends its plan before it changes anything; the other two build already.',
]
PRICE_ASK = 'Show every price with the shop\'s own currency, and open the PR'
PRICE = 'export const formatPrice = (value: number, currency: string) =>\n  new Intl.NumberFormat(undefined, { style: "currency", currency }).format(value)\n'
# Stands in for GitHub's CLI: the one pull request of the made-up run, on the branch it is asked for.
GH = '''#!/bin/sh
case "$*" in
  "pr list "*"--head BRANCH "*|"pr view "*"/214 "*) ;;
  "pr list "*) echo '[]'; exit ;;
  *) echo "not in this sample: $*" >&2; exit 1 ;;
esac
pr="$(cat "$0.json")"
case "$2" in list) echo "[$pr]" ;; *) echo "$pr" ;; esac
'''
API_ASK = 'Return restockedAt on GET /products/:id for the badge in shop-web. Send the plan first.'
API_TURN = [
    'I will look at how the product is read and returned before I plan.',
    ('Read', {'file_path': 'src/products/dto.ts'}, 'export interface ProductDto {\n  id: string\n  name: string\n  price: number\n}\n'),
    'The column exists and only the DTO drops it, so this is a small change. The plan is sent.',
]
BADGE_ASK = 'Add the back-in-stock badge to the product card: show it when restockedAt is within the last 7 days'
CARD = 'export function ProductCard({ product }: { product: Product }) {\n  return (\n    <article className="card">\n      <h3>{product.name}</h3>\n      <Price value={product.price} />\n    </article>\n  )\n}\n'
CARD_NEW = CARD.replace('product.price} />\n', 'product.price} />\n      {isBackInStock(product.restockedAt) && <Badge>Back in stock</Badge>}\n')
BADGE_TURN = [
    'I will start from the product card and its tests.',
    ('Read', {'file_path': 'src/components/ProductCard.tsx'}, CARD),
    ('Edit', {'file_path': 'src/components/ProductCard.tsx', 'old_string': '      <Price value={product.price} />', 'new_string': '      <Price value={product.price} />\n      {isBackInStock(product.restockedAt) && <Badge>Back in stock</Badge>}'}, 'The file src/components/ProductCard.tsx has been updated.'),
    ('Bash', {'command': 'pnpm test -- ProductCard', 'description': 'Run the card tests'}, ' ✓ src/components/ProductCard.test.tsx (5 tests) 41ms\n\n Test Files  1 passed (1)\n      Tests  5 passed (5)'),
    'The badge shows when `restockedAt` is within the last 7 days and is hidden for `null` (the field `shop-api-restocked-at` is adding). `isBackInStock` has its own tests; `pnpm test` passes.',
]


def ui(*args):
    done = subprocess.run([os.path.join(HERE, 'ui.sh'), *args], capture_output=True, text=True)
    if done.returncode:
        sys.exit(f'ui.sh {" ".join(args)[:200]}: {done.stdout[-400:]}{done.stderr[-800:]}')
    return done.stdout


class Stage:
    """The made-up run, through the throwaway daemon's own CLI."""

    def __init__(self):
        with open(os.path.join(os.environ.get('XDG_CACHE_HOME', os.path.expanduser('~/.cache')), 'agent-mesh-app-ui/pictures')) as f:
            self.dir = f.read().strip()
        self.home = f'{self.dir}/home'
        self.env = {'PATH': f'{self.dir}/bin:/usr/bin:/bin', 'HOME': self.home, 'GIT_CONFIG_GLOBAL': '/dev/null',
                    'GIT_AUTHOR_NAME': 'dev', 'GIT_AUTHOR_EMAIL': 'dev@example.com', 'GIT_COMMITTER_NAME': 'dev', 'GIT_COMMITTER_EMAIL': 'dev@example.com'}

    def mesh(self, *args, by=None):
        env = dict(self.env)
        if by:
            with open(f'{self.dir}/state/agents/{by}/token') as f:
                env['AGENT_MESH_TOKEN'] = f.read().strip()
        done = subprocess.run([f'{self.dir}/bin/mesh', '--state', f'{self.dir}/state', *args], env=env, capture_output=True, text=True)
        if done.returncode:
            sys.exit(f'mesh {" ".join(args)[:200]}: {done.stderr[-800:]}')
        return done.stdout

    def repo(self, name, files):
        folder = f'{self.home}/{name}'
        for path, text in {'README.md': f'# {name}\n', **files}.items():
            os.makedirs(os.path.dirname(f'{folder}/{path}'), exist_ok=True)
            with open(f'{folder}/{path}', 'w') as f:
                f.write(text)
        # GitHub's address in name only: git itself is sent to this folder.
        github = ['remote', 'add', 'origin', f'https://github.com/example-shop/{name}.git']
        for args in (['init', '-q', '-b', 'main'], github, ['config', f'url.{folder}.insteadOf', f'https://github.com/example-shop/{name}.git'], ['add', '.'], ['commit', '-q', '-m', 'init']):
            subprocess.run(['git', '-C', folder, *args], env=self.env, check=True)
        return folder

    def agents(self):
        return {a['name']: a for a in json.loads(self.mesh('agents'))['agents']}

    def idle(self, *names):
        for _ in range(240):
            agents = self.agents()
            if all(agents.get(n, {}).get('state') == 'AGENT_STATE_IDLE' for n in names):
                return agents
            time.sleep(0.5)
        sys.exit(f'not idle: {names}: { {n: a.get("state") for n, a in self.agents().items()} }')

    def lead(self, title, repo, slug):
        started = json.loads(self.mesh('start-run', '--title', title))
        run = started.get('run', started)['id']
        self.mesh('spawn', '--run-id', run, '--repo', repo, '--role', 'root', '--slug', slug, '--kind', 'claude', '--tier', 'mid')
        return f'{os.path.basename(repo)}-{slug}'

    def work(self, *names):
        """Starts a turn that goes on until the end, so the agent shows as working."""
        agents = self.idle(*names)
        for name in names:
            # Mail left unread is rung for again, and the line typed for that ends the turn.
            self.mesh('inbox', by=agents[name]['id'])
            self.mesh('prompt', agents[name]['id'], '--text', '/hold')

    def tell(self, name, prompt, turn, until=None):
        """Writes a believable conversation over what the fake agent recorded (its own names real paths), before its chat is opened."""
        agent = self.agents()[name]
        session = agent['sessionId']
        if agent['kind'] == 'opencode':
            return self.tell_opencode(session, agent['model'], prompt, turn)
        for _ in range(60):
            files = glob.glob(f'{self.home}/.claude/projects/*/{session}.jsonl')
            if files:
                break
            time.sleep(0.25)
        else:
            sys.exit(f'{name} has no conversation yet')
        lines = []

        def line(kind, content):
            at = (until or datetime.now(timezone.utc)) - timedelta(milliseconds=(30 - len(lines)) * 10)
            told = {'role': kind, 'content': content}
            if kind == 'assistant':
                told |= {'id': f'msg_{session}_{len(lines)}', 'model': agent['model'], 'usage': {'input_tokens': 2_400, 'cache_creation_input_tokens': 31_000, 'cache_read_input_tokens': 96_000, 'output_tokens': 3_100}}
            lines.append(json.dumps({'type': kind, 'uuid': f'{session}-{len(lines)}', 'timestamp': at.isoformat(), 'sessionId': session,
                                     'isSidechain': False, 'requestId': f'req_{session}_{len(lines)}', 'message': told}))
        line('user', prompt)
        for i, step in enumerate(turn):
            if isinstance(step, str):
                line('assistant', [{'type': 'text', 'text': step}])
            else:
                tool, given, result = step
                line('assistant', [{'type': 'tool_use', 'id': f'toolu_{session}_{i}', 'name': tool, 'input': given}])
                line('user', [{'type': 'tool_result', 'tool_use_id': f'toolu_{session}_{i}', 'content': result}])
        # A new file in its place: the daemon reads on from where it was in one that only grew.
        with open(f'{files[0]}.new', 'w') as f:
            f.write('\n'.join(lines) + '\n')
        os.replace(f'{files[0]}.new', files[0])

    def tell_opencode(self, session, model, prompt, turn):
        db = sqlite3.connect(f'{self.home}/.local/share/opencode/opencode.db', timeout=10)
        provider, _, name = model.partition('/')
        at = int(time.time() * 1000) - 3_000
        for table in ('part', 'message'):
            db.execute(f'DELETE FROM {table} WHERE session_id = ?', (session,))

        def message(role, *parts, done=True):
            nonlocal at
            at += 100
            told = {'role': role, 'time': {'created': at, **({'completed': at + 90} if done else {})}}
            if role == 'assistant':
                told |= {'providerID': provider, 'modelID': name, 'tokens': {'input': 38_000, 'output': 2_600, 'reasoning': 0, 'cache': {'read': 74_000, 'write': 0}}, **({'finish': 'stop'} if done else {})}
            db.execute('INSERT INTO message VALUES (?, ?, ?, ?, ?)', (f'msg_{at}', session, at, at, json.dumps(told)))
            for i, part in enumerate(parts):
                db.execute('INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)', (f'prt_{at}_{i}', f'msg_{at}', session, at, at, json.dumps(part)))
        message('user', {'type': 'text', 'text': prompt})
        for step in turn:
            if isinstance(step, str):
                message('assistant', {'type': 'text', 'text': step})
            else:
                tool, given, result = step
                message('assistant', {'type': 'tool', 'tool': tool.lower(), 'callID': f'call_{at}', 'state': {'status': 'completed', 'input': given, 'output': result}})
        message('assistant', done=False)  # still at work
        db.commit()
        db.close()

    def pull_request(self, agent, title):
        """The agent's branch has a pull request, by a `gh` of our own: nothing asks GitHub."""
        head = subprocess.run(['git', '-C', agent['worktree'], 'rev-parse', 'HEAD'], env=self.env, check=True, capture_output=True, text=True).stdout.strip()
        done = {'__typename': 'CheckRun', 'status': 'COMPLETED', 'conclusion': 'SUCCESS'}
        pr = {'number': 214, 'title': title, 'url': 'https://github.com/example-shop/shop-web/pull/214', 'state': 'OPEN', 'isDraft': False, 'baseRefName': 'main', 'headRefOid': head,
              'headRefName': agent['branch'], 'headRepository': {'name': 'shop-web'}, 'headRepositoryOwner': {'login': 'example-shop'},
              'statusCheckRollup': [{**done, 'name': 'lint'}, {**done, 'name': 'test'}, {**done, 'name': 'build'}]}
        with open(f'{self.dir}/bin/gh', 'w') as f:
            f.write(GH.replace('BRANCH', agent['branch']))
        with open(f'{self.dir}/bin/gh.json', 'w') as f:
            json.dump(pr, f)
        os.chmod(f'{self.dir}/bin/gh', 0o755)

    def quota(self):
        """Claude's plan windows as `mesh statusline` records them, made up; the host reads a file under five minutes old."""
        now = datetime.now(timezone.utc)
        windows = {'five_hour': {'used': 31, 'resets': (now + timedelta(hours=2)).isoformat()}, 'seven_day': {'used': 47, 'resets': (now + timedelta(days=2.5)).isoformat()}}
        with open(f'{self.dir}/state/claude-usage.json', 'w') as f:
            json.dump({'windows': windows, 'fetched': time.time(), 'source': 'statusline'}, f)

    def meters(self):
        """The other plans' windows, made up as the host caches them, one close to its limit. After the run is staged: at 90 %
        the host starts nothing new on a plan."""
        self.quota()
        now = datetime.now(timezone.utc)
        at = lambda **later: (now + timedelta(**later)).strftime('%Y-%m-%dT%H:%M:%SZ')
        with open(f'{self.dir}/state/agy-usage.txt', 'w') as f:
            f.write(f'Gemini Models\tFive Hour Limit Remaining\t82%\t{at(hours=3)}\nGemini Models\tWeekly Limit Remaining\t36%\t{at(days=3)}\n')
        windows = [{'key': key, 'status': 'ok', 'percent': used, 'resets_at': at(**later)}
                   for key, used, later in (('rolling', 24, {'hours': 4}), ('weekly', 93, {'days': 2}), ('monthly', 58, {'days': 19}))]
        with open(f'{self.dir}/state/go-usage.json', 'w') as f:
            json.dump({'windows': windows, 'fetched_at': at()}, f)

    def plan(self):
        self.mesh('send', 'parent', '--type', 'plan', '--body', PLAN, by=self.agents()['shop-api-restocked-at']['id'])

    def play(self):
        self.quota()
        self.mesh('set', '--key', 'titles.model', '--value', 'off')
        api, web = self.repo('shop-api', {}), self.repo('shop-web', {'src/components/ProductCard.tsx': CARD})
        weather = self.repo('weather-api', {})
        self.mesh('set', '--key', 'projects.looks', '--value', json.dumps({web: {'colour': 'teal'}, api: {'colour': 'violet'}, weather: {'colour': 'sky'}}))
        self.mesh('set', '--key', 'projects.groups', '--value', json.dumps({'Shop': [web, api]}))
        self.mesh('set', '--key', 'repos.user_approves_plans', '--value', json.dumps([api]))
        self.mesh('set', '--key', 'projects.shown', '--value', json.dumps([web, api, weather]))
        lead, search, hourly = self.lead('Back-in-stock badge', web, 'lead'), self.lead('Fix the search filters', web, 'search'), self.lead('Add hourly forecasts', weather, 'lead')
        by = self.idle(lead, search, hourly)[lead]['id']
        self.mesh('spawn', '--repo', api, '--role', 'worker', '--slug', 'restocked-at', '--kind', 'claude', '--tier', 'strong', '--why', 'sample', '--about', 'Return restockedAt on GET /products/:id', by=by)
        self.mesh('spawn', '--repo', web, '--role', 'worker', '--slug', 'badge', '--kind', 'opencode', '--model', 'opencode-go/glm-5.3', '--why', 'sample', '--about', 'Show the back-in-stock badge', by=by)
        self.mesh('spawn', '--repo', web, '--role', 'worker', '--slug', 'price-format', '--kind', 'agy', '--model', 'gemini-4-neon-high', '--why', 'sample', '--about', 'Show prices in the shop\'s currency', by=by)
        agents = self.idle('shop-api-restocked-at', 'shop-web-badge', 'shop-web-price-format')
        badge, price = agents['shop-web-badge'], agents['shop-web-price-format']
        with open(f'{price["worktree"]}/src/components/formatPrice.ts', 'w') as f:
            f.write(PRICE)
        for args in (['add', '.'], ['commit', '-q', '-m', 'Prices in the shop\'s currency']):
            subprocess.run(['git', '-C', price['worktree'], *args], env=self.env, check=True)
        self.pull_request(price, 'Prices in the shop\'s currency')
        self.mesh('prompt', price['id'], '--text', PRICE_ASK)
        with open(f'{badge["worktree"]}/src/components/ProductCard.tsx', 'w') as f:
            f.write(CARD_NEW)
        with open(f'{badge["worktree"]}/src/components/isBackInStock.ts', 'w') as f:
            f.write('const WEEK = 7 * 24 * 60 * 60 * 1000\n\nexport function isBackInStock(restockedAt: string | null): boolean {\n  return restockedAt !== null && Date.now() - Date.parse(restockedAt) < WEEK\n}\n')
        planned = datetime.now(timezone.utc)
        self.plan()
        time.sleep(2)  # the lead is told of the plan
        self.idle(lead)
        self.work('shop-web-badge', search, hourly)
        time.sleep(3)
        self.tell(lead, LEAD_ASK, LEAD_TURN, planned)
        self.tell('shop-web-badge', BADGE_ASK, BADGE_TURN)
        self.tell('shop-api-restocked-at', API_ASK, API_TURN, planned)
        self.mesh('prs', '--run-id', agents['shop-web-badge']['runId'])  # read now, not at the next look
        self.tell(search, 'The price filter drops products that cost exactly the maximum', ['The upper bound is exclusive in `filterByPrice`. I am changing it to include the maximum and adding the missing case.'])
        self.tell(hourly, 'Return the next 24 hours beside the daily forecast', ['The provider already sends hourly values; the handler drops them. I will keep the first 24.'])

    def servers(self):
        """Settings › Knowledge: example names, documentation addresses (RFC 5737) and a made-up secret."""
        def host(name, address, about, *services):
            given = [v for service, port, what in services for v in ('--services', json.dumps({'name': service, 'port': port, 'about': what}))]
            self.mesh('knowledge', 'host-set', '--name', name, '--address', address, '--user', 'deploy', '--about', about, *given)
        host('web-1', '203.0.113.10', 'the shop front end and its nginx', ('shop-web', 3000, 'the storefront'), ('nginx', 443, 'TLS and the static files'))
        host('db-1', '203.0.113.11', 'Postgres for shop-api', ('postgres', 5432, 'the shop database'))
        host('jobs-1', '203.0.113.12', 'order mails and the nightly import', ('worker', 8080, 'the job queue'))
        self.mesh('knowledge', 'host-owner', '--name', 'web-1', '--owner', 'work', '--org', 'Example Shop')
        self.mesh('knowledge', 'note-set', '--name', 'deploys', '--about', 'how a release goes out', '--body', 'Merge to main, then run the deploy script on web-1. Never deploy on a Friday.')
        self.mesh('knowledge', 'note-set', '--name', 'backups', '--about', 'where the nightly copies are', '--body', 'db-1 is copied to jobs-1 every night at 03:00 and kept for 30 days.')
        made_up = f'{self.dir}/made-up-token'
        with open(made_up, 'w') as f:
            f.write('made-up-token-0000')
        self.mesh('secret', 'set', '--name', 'registry-token', '--kind', 'env', '--about', 'token for the shop container registry', '--from-file', made_up)


class Camera:
    """Drives the window and takes its pictures. Places are in points of the 1440x900 window, which is drawn at double size."""

    def __init__(self, stage, out):
        self.out, self.raw = out, f'{stage.dir}/raw.png'
        os.makedirs(out, exist_ok=True)

    def do(self, *steps):
        for line in ui('do', *steps).splitlines():
            if not json.loads(line)['ok']:
                sys.exit(f'{steps}: {line}')

    def press(self, label, wait=1500):
        if label.endswith(','):  # a row whose end says what it does now, which depends on the moment
            label = next((found for found in self.labels() if found.startswith(label)), label)
        self.do(f'click "label:{label}"', f'wait {wait}')

    def labels(self):
        return [e['label'] for e in json.loads(ui('do', 'find role:button'))['elements']]

    def limits(self):
        """Waits for the title bar to show every plan (the app reads them once a minute), then takes the opened table."""
        for _ in range(80):
            label = next((found for found in self.labels() if found.startswith('Limits:')), '')
            if all(name in label for name in ('Claude', 'agy', 'OpenCode')):
                break
            time.sleep(1)
        else:
            sys.exit(f'the title bar does not show every plan: {label!r}')
        self.press(label, 2500)
        self.take(('feature-limits.jpg', (429, 0, 955, 256), 1052))
        self.do('key escape', 'wait 600')

    def rest(self):
        """The pointer off every control, and no notification card over the corner."""
        self.do('move 720 890', 'wait 600')
        for _ in range(30):
            if 'Close' not in self.labels():
                return
            time.sleep(1)
        sys.exit('a notification card stays')

    def take(self, *made):
        """One look at the window, as (file, box in points or None, width in pixels)."""
        ui('shot', self.raw)
        whole = Image.open(self.raw).convert('RGB')
        for name, box, width in made:
            im = whole.crop([2 * v for v in box]) if box else whole
            im = im.resize((width, round(im.height * width / im.width)), Image.Resampling.LANCZOS)
            path = f'{self.out}/{name}'
            if name.endswith('.png'):
                im.save(path, optimize=True)
            else:
                im.save(path, 'JPEG', quality=86, optimize=True, progressive=True)
            print(f'{path}: {im.width}x{im.height}, {os.path.getsize(path) // 1024} KB')


class Clip:
    """Looks at the window as often as it can while the steps run, for scripts/clips.py."""

    def __init__(self, stage, folder):
        self.folder, self.starts, self.lasted, self.poster, self.on = folder, [], [], 0, True
        self.showing = threading.Event()
        self.showing.set()
        os.makedirs(folder, exist_ok=True)
        for old in glob.glob(f'{folder}/*.png'):
            os.remove(old)
        with open(f'{stage.dir}/screen.sh') as f:
            self.display = f.read().split('DISPLAY=:')[1].split()[0]
        self.stage = stage
        self.thread = threading.Thread(target=self.run)
        self.thread.start()

    def run(self):
        while self.on:
            self.showing.wait()
            self.starts.append(time.time())
            shot = f'{self.stage.dir}/frame.png'
            subprocess.run(['docker', 'exec', '-e', f'DISPLAY=:{self.display}', 'agent-mesh-ui-pictures', 'import', '-window', 'root', '-resize', '50%', shot], check=True)
            shutil.move(shot, f'{self.folder}/{len(self.starts) - 1:03d}.png')
            self.lasted.append(time.time() - self.starts[-1])

    def cut(self):
        """Leaves out what happens until `go_on`."""
        self.showing.clear()
        time.sleep(1)  # the look under way

    def go_on(self):
        self.showing.set()

    def mark(self):
        self.poster = len(self.starts)

    def end(self):
        self.on = False
        self.thread.join()
        with open(f'{self.folder}/clips.json', 'w') as f:
            json.dump({'durations': [round(s * 1000) for s in self.lasted], 'poster': min(self.poster, len(self.starts) - 1)}, f)
        print(f'{self.folder}: {len(self.starts)} frames')


LEAD, PLANNER, BADGE = 'Lead Back-in-stock badge,', 'Planner Restocked at, Needs you', 'Builder Badge, Building'


def pictures(stage, out):
    cam = Camera(stage, out)
    stage.meters()
    cam.limits()
    cam.press('shop-web', 2500)
    cam.press(BADGE, 2500)
    cam.press('Changes panel', 2500)
    cam.rest()
    cam.take(('desktop-chat.png', None, 1440))
    cam.press('Changes panel, open')
    cam.press(PLANNER, 2500)
    cam.rest()
    cam.take(('desktop-run.png', None, 1440), ('feature-plan.jpg', (430, 60, 1340, 890), 1600))
    cam.press(LEAD, 2000)
    cam.press('Overview panel')
    cam.rest()
    cam.take(('feature-watch.jpg', (0, 50, 1440, 720), 1800))
    cam.press('Settings')
    cam.press('Knowledge', 2000)
    cam.press('web-1')
    cam.rest()
    cam.take(('desktop-knowledge.png', None, 1440), ('feature-knowledge.jpg', (430, 60, 1430, 640), 1600))

    # The clip: the plan waits, is opened and approved, and its worker goes on. Last, as it answers the plan.
    cam.press('shop-web', 1000)
    cam.press(LEAD, 1000)
    cam.do('move 720 890', 'wait 600')
    hero = Clip(stage, f'{out}/frames/hero')
    time.sleep(1.8)
    cam.press(PLANNER, 1500)
    hero.mark()
    time.sleep(2.5)
    # The plan is built by the CLI that wrote it.
    stage.mesh('set', '--key', 'agents.kinds_off', '--value', '["agy","opencode"]')
    # Without the pop-up, which says what the changed row does too, over the list of tasks.
    hero.cut()
    cam.press('Approve', 900)
    cam.press(LEAD, 400)
    stage.idle('shop-api-restocked-at')
    stage.work('shop-api-restocked-at')
    time.sleep(11)  # it goes by itself after ten seconds
    hero.go_on()
    time.sleep(4)
    hero.end()


def hold(stage, folder):
    """Keeps the run up for the phone (its pairing link) and the shell (its environment)."""
    os.makedirs(folder, exist_ok=True)
    pairing = json.loads(stage.mesh('pair', '--name', 'phone', '--ttl-seconds', '7200', '--direct-url', f'https://{os.environ["AGENT_MESH_UI_LISTEN"]}', '--format', 'json'))
    with open(f'{folder}/pair.uri', 'w') as f:
        f.write(pairing['uri'])
    with open(f'{folder}/env.sh', 'w') as f:
        f.write(f"export PATH='{stage.dir}/bin':\"$PATH\"\nexport MESH_STATE='{stage.dir}/state'\n")
    print(f'up until {folder}/release exists', flush=True)
    while not os.path.exists(f'{folder}/release'):
        time.sleep(1)


def main():
    args = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    args.add_argument('--out', default=os.path.join(HERE, '../../docs/media'))
    args.add_argument('--hold', metavar='DIR')
    args = args.parse_args()
    if args.hold:
        os.environ.setdefault('AGENT_MESH_UI_LISTEN', '127.0.0.1:47931')
    os.environ |= {'AGENT_MESH_UI_SCALE': '2', 'AGENT_MESH_UI_CLIS': '1'}
    ui('start', '1440x900')
    try:
        stage = Stage()
        stage.play()
        stage.servers()
        if args.hold:
            hold(stage, args.hold)
        else:
            pictures(stage, os.path.abspath(args.out))
    finally:
        if not os.environ.get('PICTURES_KEEP'):
            ui('stop')


if __name__ == '__main__':
    main()
