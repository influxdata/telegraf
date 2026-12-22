'use strict';

// First-pass checks for pull requests. The script only reads PR data through
// the GitHub API and never runs code from the PR. It keeps one comment per PR
// up to date and labels PRs that need the author's attention.

const marker = '<!-- telegraf-pr-checks -->';
const label = 'waiting for response';
const botLogin = 'github-actions[bot]';
const ignoredAuthors = new Set(['dependabot[bot]']);
const pluginTypes = 'inputs|outputs|processors|aggregators|parsers|serializers|secretstores';
const pluginScopeRe = new RegExp(`^(?:${pluginTypes}|common)\\.[\\w-]+$`);
const pluginDirRe = new RegExp(`^plugins/(${pluginTypes}|common)/([^/]+)/`);
const newPluginRe = new RegExp(`^plugins/(${pluginTypes})/([^/]+)/README\\.md$`);
// Files a plugin PR may touch outside the plugin directory
const sharedFiles = new Set(['go.mod', 'go.sum', 'CHANGELOG.md', 'docs/LICENSE_OF_DEPENDENCIES.md']);
const failedConclusions = new Set(['failure', 'timed_out', 'cancelled', 'startup_failure']);
const claCheck = 'CLA Signed';

function pass(name, detail = '') {
  return {name, state: 'pass', detail};
}

function fail(name, detail) {
  return {name, state: 'fail', detail};
}

function pending(name, detail) {
  return {name, state: 'pending', detail};
}

// Returns the text under a "## <heading>" of the PR body without the template
// comments, or null if the heading is missing.
function section(body, heading) {
  const match = new RegExp(`^##\\s+${heading}\\s*$`, 'mi').exec(body);
  if (!match) {
    return null;
  }
  const rest = body.slice(match.index + match[0].length);
  const next = rest.search(/^##\s/m);
  const text = next === -1 ? rest : rest.slice(0, next);
  return text.replace(/<!--[\s\S]*?-->/g, '').trim();
}

function pluginOf(filename) {
  const match = pluginDirRe.exec(filename);
  if (!match || match[2] === 'all') {
    return null;
  }
  return `${match[1]}.${match[2]}`;
}

function checkTitle(title, files) {
  const match = /^(\w+)(?:\(([^)]*)\))?!?: (.*)$/.exec(title);
  if (!match) {
    return fail('Title', 'please use the conventional commit format, for example `fix(inputs.cpu): Report the correct core count`.');
  }
  const [, , scope, subject] = match;
  const problems = [];
  if (!/^[A-Z0-9`"']/.test(subject)) {
    problems.push('start the text after the colon with a capital letter');
  }

  const scopes = scope ? scope.split(',').map((s) => s.trim()) : [];
  const plugins = new Set(files.map((f) => pluginOf(f.filename)).filter(Boolean));
  for (const s of scopes) {
    if (s.includes('/')) {
      problems.push(`write the scope as \`${s.replace('/', '.')}\`, with a dot`);
    } else if (pluginScopeRe.test(s) && !plugins.has(s)) {
      problems.push(`the scope \`${s}\` doesn't match any plugin changed in this PR`);
    }
  }

  // A PR that only touches one plugin should name it as the scope
  const onlyPlugin = plugins.size === 1 && files.every((f) => pluginOf(f.filename) || sharedFiles.has(f.filename) || /^plugins\/\w+\/all\//.test(f.filename));
  if (onlyPlugin && !scopes.includes('deps')) {
    const [plugin] = plugins;
    if (!scopes.includes(plugin) && !scopes.some((s) => s.includes('/'))) {
      problems.push(`use \`${plugin}\` as the scope, since that's the plugin this PR changes`);
    }
  }

  if (problems.length > 0) {
    return fail('Title', `${problems.join(', ')}.`);
  }
  return pass('Title');
}

function checkDescription(rawBody) {
  const body = (rawBody || '').replace(/\r\n/g, '\n');
  if (body.trim() === '') {
    return fail('Description', 'the description is empty, please fill in the [PR template](https://github.com/influxdata/telegraf/blob/master/.github/PULL_REQUEST_TEMPLATE.md).');
  }

  const problems = [];
  // Accept a summary written above the first heading when the author dropped
  // the Summary heading itself
  const firstHeading = body.search(/^##\s/m);
  const summary = section(body, 'Summary') ?? body.slice(0, firstHeading === -1 ? body.length : firstHeading).replace(/<!--[\s\S]*?-->/g, '').trim();
  if (summary === '') {
    problems.push('please explain the why of the change under Summary');
  }

  const noAi = /^\s*[-*]\s*\[([ xX])\]\s*No AI generated code/m.exec(body);
  const withAi = /^\s*[-*]\s*\[([ xX])\]\s*AI generated code used/m.exec(body);
  if (!noAi && !withAi) {
    problems.push('the AI checklist of the template is missing');
  } else {
    const ticked = [noAi, withAi].filter((m) => m && m[1] !== ' ').length;
    if (ticked !== 1) {
      problems.push('please tick exactly one box of the AI checklist');
    }
  }

  const issues = section(body, 'Related issues') ?? body;
  if (!/#\d+|github\.com\/influxdata\/telegraf\/issues\/\d+/.test(issues)) {
    problems.push('please link the issue this PR resolves under Related issues, for example `resolves #1234`');
  }

  if (problems.length > 0) {
    return fail('Description', `${problems.join(', ')}.`);
  }
  return pass('Description');
}

// Keeps the most recent check run per name, reruns leave older runs behind
function latestRuns(runs) {
  const latest = new Map();
  for (const run of runs) {
    const seen = latest.get(run.name);
    if (!seen || run.id > seen.id) {
      latest.set(run.name, run);
    }
  }
  return [...latest.values()];
}

function checkCla(runs) {
  const cla = runs.find((r) => r.name === claCheck);
  if (!cla || cla.status !== 'completed') {
    return pending('CLA', 'waiting for the CLA check.');
  }
  if (cla.conclusion !== 'success') {
    return fail('CLA', `please sign the [CLA](https://www.influxdata.com/legal/cla/), see the [CLA check](${cla.html_url}).`);
  }
  return pass('CLA');
}

function checkCi(runs, statuses) {
  const failed = [];
  let running = 0;
  for (const run of runs) {
    if (run.name === claCheck) {
      continue;
    }
    if (run.status !== 'completed' || run.conclusion === 'action_required') {
      running++;
    } else if (failedConclusions.has(run.conclusion)) {
      failed.push(`[${run.name}](${run.html_url})`);
    }
  }
  for (const status of statuses) {
    if (status.state === 'pending') {
      running++;
    } else if (status.state === 'failure' || status.state === 'error') {
      failed.push(status.target_url ? `[${status.context}](${status.target_url})` : status.context);
    }
  }

  if (failed.length > 0) {
    return fail('CI', `failing: ${failed.join(', ')}.`);
  }
  if (running > 0 || runs.length + statuses.length === 0) {
    return pending('CI', 'still running.');
  }
  return pass('CI');
}

function checkHousekeeping(files) {
  const problems = [];

  // Release tooling writes the Bugfixes and Features lines at release time
  const changelog = files.find((f) => f.filename === 'CHANGELOG.md');
  if (changelog && /^\+- \[#\d+\]\(/m.test(changelog.patch || '')) {
    problems.push('please drop the `CHANGELOG.md` entry, release tooling adds it (only `Important Changes` notes belong in a PR)');
  }

  const names = new Set(files.map((f) => f.filename));
  for (const f of files) {
    const match = newPluginRe.exec(f.filename);
    if (f.status === 'added' && match && !names.has(`plugins/${match[1]}/all/${match[2]}.go`)) {
      problems.push(`the new plugin needs a registration file at \`plugins/${match[1]}/all/${match[2]}.go\``);
    }
  }

  if (problems.length > 0) {
    return fail('Housekeeping', `${problems.join(', ')}.`);
  }
  return pass('Housekeeping');
}

async function evaluate(github, owner, repo, pr) {
  const files = await github.paginate('GET /repos/{owner}/{repo}/pulls/{pull_number}/files', {owner, repo, pull_number: pr.number, per_page: 100});
  const runs = latestRuns(await github.paginate('GET /repos/{owner}/{repo}/commits/{ref}/check-runs', {owner, repo, ref: pr.head.sha, per_page: 100}));
  const {data: combined} = await github.request('GET /repos/{owner}/{repo}/commits/{ref}/status', {owner, repo, ref: pr.head.sha, per_page: 100});

  return [
    checkTitle(pr.title, files),
    checkDescription(pr.body),
    checkCla(runs),
    checkCi(runs, combined.statuses),
    checkHousekeeping(files),
  ];
}

function render(results) {
  const icons = {pass: '✅', fail: '❌', pending: '⏳'};
  const lines = results.map((r) => `- ${icons[r.state]} **${r.name}**${r.detail ? `: ${r.detail}` : ''}`);
  const intro = results.some((r) => r.state === 'fail')
    ? 'Thanks for the PR! Please have a look at the items below before a maintainer reviews it.'
    : 'Thanks for the PR! The first-pass checks look good, a maintainer will pick it up for review.';
  return [
    marker,
    intro,
    '',
    ...lines,
    '',
    'This comment updates itself when the PR changes. These checks are automated, so if something looks wrong just say so in a comment.',
  ].join('\n');
}

function skipped(pr) {
  return pr.draft || pr.base.ref !== 'master' || ignoredAuthors.has(pr.user.login);
}

async function botAddedLabel(github, owner, repo, number) {
  const events = await github.paginate('GET /repos/{owner}/{repo}/issues/{issue_number}/events', {owner, repo, issue_number: number, per_page: 100});
  const labeled = events.filter((e) => e.event === 'labeled' && e.label && e.label.name === label);
  return labeled.length > 0 && labeled[labeled.length - 1].actor.login === botLogin;
}

async function apply(github, owner, repo, pr, results) {
  const failing = results.some((r) => r.state === 'fail');
  const body = render(results);
  const comments = await github.paginate('GET /repos/{owner}/{repo}/issues/{issue_number}/comments', {owner, repo, issue_number: pr.number, per_page: 100});
  const existing = comments.find((c) => c.user.login === botLogin && c.body.startsWith(marker));

  // Stay quiet on PRs that never had a problem
  if (existing && existing.body !== body) {
    await github.request('PATCH /repos/{owner}/{repo}/issues/comments/{comment_id}', {owner, repo, comment_id: existing.id, body});
  } else if (!existing && failing) {
    await github.request('POST /repos/{owner}/{repo}/issues/{issue_number}/comments', {owner, repo, issue_number: pr.number, body});
  }

  // Only remove the label if this workflow added it, maintainers set it by hand too
  const labeled = pr.labels.some((l) => l.name === label);
  if (failing && !labeled) {
    await github.request('POST /repos/{owner}/{repo}/issues/{issue_number}/labels', {owner, repo, issue_number: pr.number, labels: [label]});
  } else if (!failing && labeled && results.every((r) => r.state === 'pass') && await botAddedLabel(github, owner, repo, pr.number)) {
    await github.request('DELETE /repos/{owner}/{repo}/issues/{issue_number}/labels/{name}', {owner, repo, issue_number: pr.number, name: label});
  }
}

async function run({github, context, core}) {
  const {owner, repo} = context.repo;
  let prs;
  if (context.payload.pull_request) {
    // Use fresh data, the event payload may be outdated by the time the job runs
    const {data} = await github.request('GET /repos/{owner}/{repo}/pulls/{pull_number}', {owner, repo, pull_number: context.payload.pull_request.number});
    prs = [data];
  } else {
    prs = await github.paginate('GET /repos/{owner}/{repo}/pulls', {owner, repo, state: 'open', per_page: 100});
  }

  for (const pr of prs) {
    if (skipped(pr)) {
      continue;
    }
    try {
      const results = await evaluate(github, owner, repo, pr);
      await apply(github, owner, repo, pr, results);
      core.info(`#${pr.number}: ${results.map((r) => `${r.name}=${r.state}`).join(' ')}`);
    } catch (err) {
      core.warning(`checking #${pr.number} failed: ${err.message}`);
    }
  }
}

module.exports = run;
module.exports.evaluate = evaluate;
module.exports.render = render;
module.exports.skipped = skipped;
