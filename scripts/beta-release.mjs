import { execFileSync, spawnSync } from 'node:child_process';
import { createReadStream } from 'node:fs';
import { appendFile, readFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { Readable } from 'node:stream';
import { fileURLToPath } from 'node:url';
import { compareVersions, nextVersion, parseVersion } from './release-version.mjs';
import { assembleRelease, expectedFiles, releaseFiles, versionPaths } from './release-control.mjs';
import { isMainModule } from './is-main-module.mjs';

const repoRoot = fileURLToPath(new URL('../', import.meta.url));
const shaPattern = /^[0-9a-f]{40}$/;

function checkContext(context) {
  if (context.repository !== 'Lee-xeo/Claude-Cage' || !shaPattern.test(context.sourceSha) || !/^\d+$/.test(context.runId) || context.defaultBranch !== 'main') {
    throw new Error('Invalid beta release repository, source commit, run ID or default branch.');
  }
}

const sourceMarker = sha => `<!-- cage-beta-source:${sha} -->`;
const runMarker = context => `<!-- cage-beta-run:${context.runId}; commit:${context.commitSha}; source:${context.sourceSha} -->`;
const betaCommitMessage = (version, runId) => `chore(beta): v${version}\n\nCage-Beta-Run: ${runId}`;
const betaBranch = runId => `codex/beta/${runId}`;
const apiRoot = context => `/repos/${context.repository}`;

async function optional(api, path) {
  try { return await api('GET', path); }
  catch (error) { if (error.status === 404) return null; throw error; }
}

async function listReleases(api, base) {
  const all = [];
  for (let page = 1; ; page++) {
    const chunk = await api('GET', `${base}/releases?per_page=100&page=${page}`);
    all.push(...chunk);
    if (chunk.length < 100) return all;
  }
}

async function verifyBetaCandidate(api, context, expected) {
  checkContext(context);
  parseVersion(context.version);
  if (!context.version.includes('-')) throw new Error('Beta release version must be a prerelease.');
  if (!shaPattern.test(context.commitSha)) throw new Error('Invalid beta candidate commit.');
  const base = apiRoot(context);
  const commit = await api('GET', `${base}/git/commits/${context.commitSha}`);
  if (commit.message !== betaCommitMessage(context.version, context.runId) || commit.parents?.length !== 1 || commit.parents[0].sha !== context.sourceSha) {
    throw new Error('Beta candidate does not belong to this run and main commit.');
  }
  const diff = await api('GET', `${base}/compare/${context.sourceSha}...${context.commitSha}`);
  if (diff.status !== 'ahead' || diff.ahead_by !== 1 || diff.files?.length !== versionPaths.length ||
      diff.files.some(file => file.status !== 'modified' || !versionPaths.includes(file.filename))) {
    throw new Error('Beta candidate must change only the application version files.');
  }
  for (const [path, content] of expected) {
    const file = await api('GET', `${base}/contents/${path}?ref=${context.commitSha}`);
    if (file.type !== 'file' || file.encoding !== 'base64' || Buffer.from(file.content, 'base64').toString('utf8') !== content) {
      throw new Error(`Beta candidate contains an unexpected change: ${path}`);
    }
  }
}

export async function prepareBeta({ api, root, force = false, ...context }) {
  checkContext(context);
  const base = apiRoot(context);
  const main = await api('GET', `${base}/git/ref/heads/${context.defaultBranch}`);
  if (main.object.sha !== context.sourceSha) {
    throw new Error('Main advanced after trigger; skipping stale beta run.');
  }

  const refs = await api('GET', `${base}/git/matching-refs/tags/v`);
  const releases = await listReleases(api, base);

  if (!force) {
    const taggedAlready = refs.some(ref => ref.object?.sha === context.sourceSha);
    const releasedAlready = releases.some(rel => !rel.draft && rel.body?.includes(sourceMarker(context.sourceSha)));
    if (taggedAlready || releasedAlready) {
      return { skipped: true, reason: 'already-released', sourceSha: context.sourceSha };
    }
  }

  const existing = await optional(api, `${base}/git/ref/heads/${betaBranch(context.runId)}`);
  if (existing) {
    const commit = await api('GET', `${base}/git/commits/${existing.object.sha}`);
    const version = /^chore\(beta\): v([^\n]+)\n\nCage-Beta-Run: \d+$/.exec(commit.message)?.[1];
    parseVersion(version);
    const result = { ...context, skipped: false, version, commitSha: existing.object.sha };
    await verifyBetaCandidate(api, result, await expectedFiles(root, context.sourceSha, version));
    return result;
  }

  const current = execFileSync('git', ['show', `${context.sourceSha}:VERSION`], { cwd: root, encoding: 'utf8' }).trim();
  const reserved = [
    ...refs.map(ref => ref.ref.replace('refs/tags/', '')),
    ...releases.map(rel => rel.tag_name),
  ];
  const version = nextVersion(current, 'beta', reserved);
  if (compareVersions(version, current) <= 0 || !version.includes('-')) {
    throw new Error(`Computed invalid beta version: ${version}`);
  }
  if (releases.some(rel => rel.tag_name === `v${version}`)) {
    throw new Error(`Beta release v${version} is already reserved.`);
  }

  const files = await expectedFiles(root, context.sourceSha, version);
  const source = await api('GET', `${base}/git/commits/${context.sourceSha}`);
  const tree = await api('POST', `${base}/git/trees`, {
    base_tree: source.tree.sha,
    tree: [...files].map(([path, content]) => ({ path, mode: '100644', type: 'blob', content })),
  });
  const candidate = await api('POST', `${base}/git/commits`, {
    message: betaCommitMessage(version, context.runId),
    tree: tree.sha,
    parents: [context.sourceSha],
  });
  await api('POST', `${base}/git/refs`, {
    ref: `refs/heads/${betaBranch(context.runId)}`,
    sha: candidate.sha,
  });
  const result = { ...context, skipped: false, version, commitSha: candidate.sha };
  await verifyBetaCandidate(api, result, files);
  return result;
}

function correctAsset(asset, file) {
  return asset?.state === 'uploaded' && asset.size === file.size && asset.digest === file.digest;
}

export async function publishBeta({ api, upload, pushTag, cleanupBranch, root, files, ...context }) {
  checkContext(context);
  await verifyBetaCandidate(api, context, await expectedFiles(root, context.sourceSha, context.version));
  const base = apiRoot(context);
  const tag = await optional(api, `${base}/git/ref/tags/v${context.version}`);
  if (tag && tag.object.sha !== context.commitSha) {
    throw new Error('Beta version tag already points to another commit.');
  }
  await pushTag(context);

  const releases = await listReleases(api, base);
  let release = releases.find(rel => rel.tag_name === `v${context.version}`) || null;
  if (release) {
    if (!release.body?.includes(runMarker(context))) {
      throw new Error('Existing Beta Release belongs to another run; refusing to modify it.');
    }
    if (!release.draft) {
      return release;
    }
  } else {
    const notes = await api('POST', `${base}/releases/generate-notes`, {
      tag_name: `v${context.version}`,
      target_commitish: context.commitSha,
    });
    release = await api('POST', `${base}/releases`, {
      tag_name: `v${context.version}`,
      target_commitish: context.commitSha,
      name: `Cage ${context.version} (Beta)`,
      draft: true,
      prerelease: true,
      body: [
        runMarker(context),
        sourceMarker(context.sourceSha),
        '',
        `Automated signed Beta build from \`main\` commit \`${context.sourceSha.slice(0, 12)}\`.`,
        '',
        notes.body || '',
      ].join('\n'),
    });
  }

  const assets = await api('GET', `${base}/releases/${release.id}/assets?per_page=100`);
  for (const file of files) {
    const prior = assets.find(asset => asset.name === file.name);
    if (correctAsset(prior, file)) continue;
    if (prior) await api('DELETE', `${base}/releases/assets/${prior.id}`);
    await upload(context.repository, release.id, file);
  }
  const uploaded = await api('GET', `${base}/releases/${release.id}/assets?per_page=100`);
  if (uploaded.length !== files.length || files.some(file => !correctAsset(uploaded.find(asset => asset.name === file.name), file))) {
    throw new Error('Uploaded Beta assets do not match verified files.');
  }
  const published = await api('PATCH', `${base}/releases/${release.id}`, {
    draft: false,
    prerelease: true,
    make_latest: 'false',
  });
  if (cleanupBranch) await cleanupBranch(context);
  return published;
}

export function betaWorkflowContext(env, event) {
  const context = {
    repository: env.GITHUB_REPOSITORY,
    sourceSha: env.BETA_SOURCE_SHA || env.GITHUB_SHA,
    runId: env.GITHUB_RUN_ID,
    defaultBranch: event.repository?.default_branch || 'main',
    version: env.BETA_VERSION,
    commitSha: env.BETA_COMMIT_SHA,
    force: String(event.inputs?.force || '').toLowerCase() === 'true',
  };
  checkContext(context);
  if (env.GITHUB_ACTIONS !== 'true' || !['schedule', 'workflow_dispatch'].includes(env.GITHUB_EVENT_NAME) || env.GITHUB_REF !== 'refs/heads/main') {
    throw new Error('Beta builds require a scheduled or manually dispatched run on main.');
  }
  return context;
}

async function main() {
  const event = JSON.parse(await readFile(process.env.GITHUB_EVENT_PATH, 'utf8'));
  const context = betaWorkflowContext(process.env, event);
  const token = process.env.GH_TOKEN || process.env.GITHUB_TOKEN;
  if (!token) throw new Error('Missing beta release token.');
  const headers = {
    authorization: `Bearer ${token}`,
    accept: 'application/vnd.github+json',
    'X-GitHub-Api-Version': '2022-11-28',
  };
  const api = async (method, path, body) => {
    const response = await fetch(`https://api.github.com${path}`, {
      method,
      headers: { ...headers, 'content-type': 'application/json' },
      redirect: 'error',
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(60000),
    });
    if (!response.ok) {
      const error = new Error(`GitHub ${method} ${path.split('?')[0]} failed (${response.status}).`);
      error.status = response.status;
      throw error;
    }
    return response.status === 204 ? null : response.json();
  };
  const output = async values => {
    if (!process.env.GITHUB_OUTPUT) throw new Error('Missing workflow output file.');
    await appendFile(process.env.GITHUB_OUTPUT, Object.entries(values).map(([k, v]) => `${k}=${v}\n`).join(''));
  };

  if (process.argv[2] === 'prepare') {
    const prepared = await prepareBeta({ api, root: repoRoot, ...context });
    if (prepared.skipped) {
      await output({ skip: 'true', source_sha: prepared.sourceSha });
      console.log(`Skipping beta build: ${prepared.sourceSha} already released.`);
      return;
    }
    await output({ skip: 'false', version: prepared.version, commit_sha: prepared.commitSha, source_sha: prepared.sourceSha });
    console.log(`Prepared Beta v${prepared.version} from ${prepared.sourceSha}; candidate ${prepared.commitSha}.`);
  } else if (process.argv[2] === 'publish') {
    const directory = resolve('_output/release-artifacts');
    const destination = resolve('_output/publish');
    await assembleRelease({ directory, output: destination, version: context.version, commitSha: context.commitSha });
    const files = await releaseFiles(destination);
    const release = await publishBeta({
      api,
      root: repoRoot,
      files,
      ...context,
      pushTag: async candidate => {
        const result = spawnSync('git', [
          '-c', 'credential.helper=!gh auth git-credential',
          'push', `https://github.com/${candidate.repository}.git`,
          `${candidate.commitSha}:refs/tags/v${candidate.version}`,
        ], { cwd: repoRoot, env: { ...process.env, GH_TOKEN: token }, encoding: 'utf8' });
        if (result.status !== 0) throw new Error('Failed to push beta tag; no release published.');
      },
      cleanupBranch: async candidate => {
        try { await api('DELETE', `${apiRoot(candidate)}/git/refs/heads/${betaBranch(candidate.runId)}`); }
        catch { /* Best-effort cleanup of temporary beta ref. */ }
      },
      upload: async (repository, id, file) => {
        const response = await fetch(`https://uploads.github.com/repos/${repository}/releases/${id}/assets?name=${encodeURIComponent(file.name)}`, {
          method: 'POST',
          headers: { ...headers, 'content-type': 'application/octet-stream', 'content-length': String(file.size) },
          redirect: 'error',
          body: Readable.toWeb(createReadStream(file.path)),
          duplex: 'half',
          signal: AbortSignal.timeout(20 * 60 * 1000),
        });
        if (!response.ok) throw new Error(`Uploading ${file.name} failed (${response.status}).`);
        if (!correctAsset(await response.json(), file)) throw new Error(`GitHub did not confirm checksum of ${file.name}.`);
      },
    });
    await output({ tag: `v${context.version}`, url: release.html_url });
    console.log(`Published Beta ${release.html_url}`);
  } else {
    throw new Error('Usage: beta-release.mjs prepare|publish');
  }
}

if (isMainModule(import.meta.url)) {
  main().catch(error => { console.error(error.message); process.exitCode = 1; });
}
