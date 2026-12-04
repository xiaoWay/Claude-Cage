import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { betaWorkflowContext, prepareBeta } from './beta-release.mjs';

function gitFixture(t, version = '0.2.5') {
  const root = mkdtempSync(join(tmpdir(), 'cage-beta-release-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  writeFileSync(join(root, 'VERSION'), `${version}\n`);
  writeFileSync(join(root, 'package.json'), `{"name":"claude-cage","version":"${version}"}\n`);
  for (const dir of ['ui', 'www']) {
    mkdirSync(join(root, dir));
    writeFileSync(join(root, dir, 'package.json'), `{"name":"${dir}","version":"${version}"}\n`);
    writeFileSync(join(root, dir, 'package-lock.json'), JSON.stringify({
      name: dir, version, lockfileVersion: 3, packages: { '': { name: dir, version } },
    }, null, 2) + '\n');
  }
  const git = (...args) => execFileSync('git', args, { cwd: root, encoding: 'utf8' }).trim();
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.com');
  git('config', 'user.name', 'Test');
  git('add', '.');
  git('commit', '-m', 'init');
  return { root, sha: git('rev-parse', 'HEAD') };
}

test('betaWorkflowContext allows schedule and workflow_dispatch on main only', () => {
  const sha = 'a'.repeat(40);
  const env = { GITHUB_ACTIONS: 'true', GITHUB_REPOSITORY: 'Lee-xeo/Claude-Cage', GITHUB_SHA: sha, GITHUB_RUN_ID: '42', GITHUB_REF: 'refs/heads/main' };
  const sched = betaWorkflowContext({ ...env, GITHUB_EVENT_NAME: 'schedule' }, { repository: { default_branch: 'main' } });
  assert.equal(sched.force, false);
  const manual = betaWorkflowContext({ ...env, GITHUB_EVENT_NAME: 'workflow_dispatch' }, { repository: { default_branch: 'main' }, inputs: { force: 'true' } });
  assert.equal(manual.force, true);
  assert.throws(() => betaWorkflowContext({ ...env, GITHUB_EVENT_NAME: 'pull_request' }, { repository: { default_branch: 'main' } }), /scheduled or manually dispatched/);
});

test('prepareBeta skips when main commit was already released unless forced', async t => {
  const { root, sha } = gitFixture(t, '0.2.5');
  const api = async (method, path) => {
    if (method === 'GET' && path.endsWith('/git/ref/heads/main')) return { object: { sha } };
    if (method === 'GET' && path.includes('/git/matching-refs/tags/v')) return [{ ref: 'refs/tags/v0.2.5', object: { sha } }];
    if (method === 'GET' && path.includes('/releases?')) return [];
    throw new Error(`Unexpected API call: ${method} ${path}`);
  };
  const skipped = await prepareBeta({ api, root, repository: 'Lee-xeo/Claude-Cage', sourceSha: sha, runId: '101', defaultBranch: 'main' });
  assert.equal(skipped.skipped, true);
  assert.equal(skipped.reason, 'already-released');
});

test('prepareBeta creates version-only beta candidate commit on top of main', async t => {
  const { root, sha } = gitFixture(t, '0.2.5');
  const candidateSha = 'b'.repeat(40);
  let createdTree = null;
  let createdCommit = null;
  let createdRef = null;
  const api = async (method, path, body) => {
    if (method === 'GET' && path.endsWith('/git/ref/heads/main')) return { object: { sha } };
    if (method === 'GET' && path.includes('/git/matching-refs/tags/v')) return [{ ref: 'refs/tags/v0.2.5', object: { sha: 'c'.repeat(40) } }];
    if (method === 'GET' && path.includes('/releases?')) return [];
    if (method === 'GET' && path.endsWith('/git/ref/heads/codex/beta/202')) { const e = new Error('404'); e.status = 404; throw e; }
    if (method === 'GET' && path.endsWith(`/git/commits/${sha}`)) return { tree: { sha: 'd'.repeat(40) } };
    if (method === 'POST' && path.endsWith('/git/trees')) { createdTree = body; return { sha: 'e'.repeat(40) }; }
    if (method === 'POST' && path.endsWith('/git/commits')) { createdCommit = body; return { sha: candidateSha }; }
    if (method === 'POST' && path.endsWith('/git/refs')) { createdRef = body; return {}; }
    if (method === 'GET' && path.endsWith(`/git/commits/${candidateSha}`)) return { message: createdCommit.message, parents: [{ sha }] };
    if (method === 'GET' && path.includes(`/compare/${sha}...${candidateSha}`)) {
      return { status: 'ahead', ahead_by: 1, files: createdTree.tree.map(entry => ({ filename: entry.path, status: 'modified' })) };
    }
    if (method === 'GET' && path.includes('/contents/')) {
      const filePath = path.split('/contents/')[1].split('?')[0];
      const entry = createdTree.tree.find(item => item.path === filePath);
      return { type: 'file', encoding: 'base64', content: Buffer.from(entry.content, 'utf8').toString('base64') };
    }
    throw new Error(`Unexpected API call: ${method} ${path}`);
  };
  const result = await prepareBeta({ api, root, repository: 'Lee-xeo/Claude-Cage', sourceSha: sha, runId: '202', defaultBranch: 'main' });
  assert.equal(result.skipped, false);
  assert.equal(result.version, '0.2.6-beta.1');
  assert.equal(result.commitSha, candidateSha);
  assert.equal(createdRef.ref, 'refs/heads/codex/beta/202');
});
