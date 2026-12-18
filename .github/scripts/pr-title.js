// Checks a pull request title, which becomes the squashed commit's message:
// type(scope): summary. A network name as scope means the change touches
// that network alone; any other scope means a shared or repo-only change.
// Loaded by .github/workflows/pr-title.yaml from master, never from the
// pull request's branch.

const TYPES = ['feat', 'fix', 'docs', 'chore', 'ci', 'refactor', 'test', 'revert'];
const TITLE = new RegExp(`^(${TYPES.join('|')})\\(([a-z0-9][a-z0-9._-]*(?:,[a-z0-9][a-z0-9._-]*)*)\\): (\\S.*)$`);

// Files that deploy nothing, as deploy.yaml's "Pick networks" step decides,
// except deploy.yaml itself. Keep the two in step.
const NEUTRAL = /^(networks-archive\/|docs\/|[^/]*\.md$|\.github\/|\.githooks\/|\.gitleaks|\.gitignore$)/;

// networkOf returns <family>-<name> for a file in a network's directory,
// the name devnetctl requires network.yaml to have.
function networkOf(file) {
  const m = file.match(/^networks\/([^/]+)\/([^/]+)\//);
  return m ? `${m[1]}-${m[2]}` : null;
}

// changes reports which networks the files touch, and whether any of them
// reaches every network.
function changes(files) {
  const nets = new Set();
  let shared = false;
  for (const f of files) {
    const n = networkOf(f);
    if (n) nets.add(n);
    else if (f === '.github/workflows/deploy.yaml' || !NEUTRAL.test(f)) shared = true;
  }
  return { nets: [...nets].sort(), shared };
}

// check returns the problems with title for a pull request changing files.
// live holds the networks under networks/; known adds the archived ones, so
// a shared change can't borrow any network name as its scope.
function check(title, files, live, known) {
  if (/^Revert ".+"$/.test(title)) return [];
  const m = title.match(TITLE);
  if (!m) {
    return [`Use \`type(scope): summary\`, with type one of ${TYPES.map((t) => '`' + t + '`').join(', ')} and a lowercase scope, such as \`fix(orb-devnet-0): lodestar proposes local blocks only\`.`];
  }
  const [, , scopeList, summary] = m;
  const problems = [];
  if (!/^[a-z0-9`]/.test(summary)) problems.push('Start the summary with a lowercase letter, digit or backtick.');
  if (/\.$/.test(summary)) problems.push("Don't end the summary with a period.");
  const scopes = scopeList.split(',');
  const { nets, shared } = changes(files);
  const netScopes = scopes.filter((s) => known.has(s) || nets.includes(s));
  const want = nets.join(',');
  // A change to every live network, such as render refreshing SSH keys, is
  // fleet-wide: it may name the networks or the area.
  const everyLive = nets.length > 0 && [...live].every((n) => nets.includes(n));
  if (everyLive && !shared) {
    if (netScopes.length && (nets.length > 3 || [...scopes].sort().join(',') !== want)) {
      const or = nets.length <= 3 ? `, or \`(${want})\`` : '';
      problems.push(`This changes every network: scope it by the area, such as \`render\`${or}.`);
    }
  } else if (shared || nets.length === 0) {
    if (netScopes.length) {
      const why = shared ? 'it changes files every network shares' : 'it changes no network';
      problems.push(`Don't scope this to ${netScopes.join(', ')}: ${why}. Use the area instead, such as \`defaults\`, \`ansible\`, \`deploy\` or a client name.`);
    }
  } else if (nets.length === 1) {
    if (scopeList !== nets[0]) problems.push(`This changes only ${nets[0]}, so scope it \`(${nets[0]})\`.`);
  } else if (nets.length <= 3) {
    if (netScopes.length && [...scopes].sort().join(',') !== want) {
      problems.push(`This changes ${nets.join(', ')}: scope it \`(${want})\`, or name the shared area instead.`);
    }
  } else if (netScopes.length) {
    problems.push(`This changes ${nets.length} networks: scope it by the shared area, not by network.`);
  }
  return problems;
}

module.exports = { check, changes, networkOf };
