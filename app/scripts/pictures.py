#!/usr/bin/env python3
"""Takes the README's pictures of the desktop app: a made-up run on a throwaway daemon with fake agents, on a hidden
screen (ui.sh), never the user's own daemon, runs or repos.

    app/scripts/pictures.py [--out docs/media]     # the pictures and the hero clip's frames (<out>/frames/hero)
    app/scripts/pictures.py --hold DIR             # stages the run and keeps it up for the phone's clip and the shell's
                                                   # (android/README.md, scripts/termclip.py) until DIR/release exists

Then `scripts/clips.py` makes the clip and `scripts/promo.py` the framed ones. Needs what ui.sh needs. Look at every picture
before it is committed: sample data only.
"""
import argparse
import glob
import json
import os
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
os.environ['AGENT_MESH_UI_NAME'] = 'pictures'

PLAN = """# Plan: return `restockedAt` on GET /products/:id

## Findings
- `products.restocked_at` already exists (migration 0042) but `ProductDto` drops it (`src/products/dto.ts:18`).
- The handler reads through `ProductRepo.find`, which selects every column.

## Steps
1. Add `restockedAt: string | null` (ISO 8601) to `ProductDto` and its mapper.
2. Document the field in `openapi.yaml`.
3. Tests: the field is present, and `null` for a product never restocked.

## Done when
`pnpm test && pnpm lint && pnpm build` pass."""

LEAD_ASK = 'shop-web needs restockedAt from shop-api for the "back in stock" badge: hand shop-api the field and build the badge here'
LEAD_TURN = [
    'This splits across two repos: shop-api has to return the field, shop-web shows the badge. I will start a worker in shop-api for the field (it plans first) and one here for the badge.',
    ('Bash', {'command': 'mesh spawn --repo ../shop-api --slug restocked-at --tier strong', 'description': 'Start a worker in shop-api'}, 'started shop-api-restocked-at (claude, opus, planning)'),
    ('Bash', {'command': 'mesh spawn --repo . --slug badge --tier mid', 'description': 'Start a worker for the badge'}, 'started shop-web-badge (claude, sonnet)'),
    'Both workers are running. `shop-api-restocked-at` sends its plan before it changes anything; the badge worker already has its task.',
]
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
        for args in (['init', '-q', '-b', 'main'], ['add', '.'], ['commit', '-q', '-m', 'init']):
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
            self.mesh('prompt', agents[name]['id'], '--text', '/hold')

    def tell(self, name, prompt, turn):
        """Writes a believable conversation over what the fake agent recorded (its own names real paths), before its chat is opened."""
        session = self.agents()[name]['sessionId']
        for _ in range(60):
            files = glob.glob(f'{self.home}/.claude/projects/*/{session}.jsonl')
            if files:
                break
            time.sleep(0.25)
        else:
            sys.exit(f'{name} has no conversation yet')
        lines = []

        def line(kind, content):
            at = datetime.now(timezone.utc) - timedelta(seconds=(30 - len(lines)) * 20)
            lines.append(json.dumps({'type': kind, 'uuid': f'{session}-{len(lines)}', 'timestamp': at.isoformat(), 'sessionId': session,
                                     'isSidechain': False, 'message': {'role': kind, 'content': content}}))
        line('user', prompt)
        for i, step in enumerate(turn):
            if isinstance(step, str):
                line('assistant', [{'type': 'text', 'text': step}])
            else:
                tool, given, result = step
                line('assistant', [{'type': 'tool_use', 'id': f'toolu_{session}_{i}', 'name': tool, 'input': given}])
                line('user', [{'type': 'tool_result', 'tool_use_id': f'toolu_{session}_{i}', 'content': result}])
        with open(files[0], 'w') as f:
            f.write('\n'.join(lines) + '\n')

    def quota(self):
        """Claude's plan windows as `mesh statusline` records them, made up; the host reads a file under five minutes old."""
        now = datetime.now(timezone.utc)
        windows = {'five_hour': {'used': 31, 'resets': (now + timedelta(hours=2)).isoformat()}, 'seven_day': {'used': 47, 'resets': (now + timedelta(days=2.5)).isoformat()}}
        with open(f'{self.dir}/state/claude-usage.json', 'w') as f:
            json.dump({'windows': windows, 'fetched': time.time(), 'source': 'statusline'}, f)

    def plan(self):
        self.mesh('send', 'parent', '--type', 'plan', '--body', PLAN, by=self.agents()['shop-api-restocked-at']['id'])

    def play(self):
        self.quota()
        self.mesh('set', '--key', 'titles.model', '--value', 'off')
        api, web = self.repo('shop-api', {}), self.repo('shop-web', {'src/components/ProductCard.tsx': CARD})
        weather = self.repo('weather-api', {})
        self.mesh('set', '--key', 'repos.user_approves_plans', '--value', json.dumps([api]))
        self.mesh('set', '--key', 'projects.shown', '--value', json.dumps([web, api, weather]))
        lead, search, hourly = self.lead('Back-in-stock badge', web, 'lead'), self.lead('Fix the search filters', web, 'search'), self.lead('Add hourly forecasts', weather, 'lead')
        by = self.idle(lead, search, hourly)[lead]['id']
        self.mesh('spawn', '--repo', api, '--role', 'worker', '--slug', 'restocked-at', '--kind', 'claude', '--tier', 'strong', '--why', 'sample', '--about', 'Return restockedAt on GET /products/:id', by=by)
        self.mesh('spawn', '--repo', web, '--role', 'worker', '--slug', 'badge', '--kind', 'claude', '--tier', 'mid', '--why', 'sample', '--about', 'Show the back-in-stock badge', by=by)
        badge = self.idle('shop-api-restocked-at', 'shop-web-badge')['shop-web-badge']
        with open(f'{badge["worktree"]}/src/components/ProductCard.tsx', 'w') as f:
            f.write(CARD_NEW)
        with open(f'{badge["worktree"]}/src/components/isBackInStock.ts', 'w') as f:
            f.write('const WEEK = 7 * 24 * 60 * 60 * 1000\n\nexport function isBackInStock(restockedAt: string | null): boolean {\n  return restockedAt !== null && Date.now() - Date.parse(restockedAt) < WEEK\n}\n')
        self.plan()
        time.sleep(2)  # the lead is told of the plan
        self.idle(lead)
        self.work('shop-web-badge', search, hourly)
        time.sleep(3)
        self.tell(lead, LEAD_ASK, LEAD_TURN)
        self.tell('shop-web-badge', BADGE_ASK, BADGE_TURN)
        self.tell('shop-api-restocked-at', API_ASK, API_TURN)
        self.tell(search, 'The price filter drops products that cost exactly the maximum', ['The upper bound is exclusive in `filterByPrice`. I am changing it to include the maximum and adding the missing case.'])
        self.tell(hourly, 'Return the next 24 hours beside the daily forecast', ['The provider already sends hourly values; the handler drops them. I will keep the first 24.'])

    def servers(self):
        """Settings › Knowledge: example names, documentation addresses (RFC 5737) and a made-up secret."""
        host = lambda name, address, about, service, port, what: self.mesh('knowledge', 'host-set', '--name', name, '--address', address, '--user', 'deploy', '--about', about,
                                                                           '--services', json.dumps({'name': service, 'port': port, 'about': what}))
        host('web-1', '203.0.113.10', 'the shop front end and its nginx', 'shop-web', 3000, 'the storefront')
        host('db-1', '203.0.113.11', 'Postgres for shop-api', 'postgres', 5432, 'the shop database')
        self.mesh('knowledge', 'note-set', '--name', 'deploys', '--about', 'how a release goes out', '--body', 'Merge to main, then run the deploy script on web-1. Never deploy on a Friday.', '--kinds', 'claude')
        made_up = f'{self.dir}/made-up-token'
        with open(made_up, 'w') as f:
            f.write('made-up-token-0000')
        self.mesh('secret', 'set', '--name', 'registry-token', '--kind', 'env', '--about', 'token for the shop container registry', '--from-file', made_up)


def main():
    args = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    args.add_argument('--out', default=os.path.join(HERE, '../../docs/media'))
    args.add_argument('--hold', metavar='DIR')
    args = args.parse_args()
    if args.hold:
        os.environ.setdefault('AGENT_MESH_UI_LISTEN', '127.0.0.1:47831')
    os.environ['AGENT_MESH_UI_SCALE'] = '2'
    ui('start', '1440x900')
    stage = Stage()
    stage.play()
    stage.servers()


if __name__ == '__main__':
    main()
