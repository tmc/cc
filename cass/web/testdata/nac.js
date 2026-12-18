const fs = require('node:fs');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const html = fs.readFileSync(process.argv[2], 'utf8');
const context = vm.createContext({ Set, URLSearchParams });
function load(name) {
  const start = html.indexOf('function ' + name + '(');
  assert(start >= 0, name);
  const end = html.indexOf('\n}\n', start) + 2;
  assert(end > start, name);
  vm.runInContext(html.slice(start, end), context);
}
for (const name of ['refreshPaths', 'refreshTouchesSession', 'shellQuote', 'resumeCommand', 'qs']) load(name);
const hit = { agent: 'nac', session_id: 'opaque/id', source_path: '/data/custom store.db#nac:opaque%2Fid', workspace: '/work/project' };
for (const path of ['/data/custom store.db', '/data/custom store.db-wal', '/data/custom store.db-shm']) {
  assert(context.refreshTouchesSession({ paths: [path] }, hit));
}
assert(!context.refreshTouchesSession({ paths: ['/other/store.db-wal'] }, hit));
assert.equal(context.resumeCommand(hit), "cd /work/project && nac resume opaque/id --store-path '/data/custom store.db'");

// Execute the actual refresh effect with a rewritten snapshot. An existing
// loaded window must be replaced, and a removed entry must not survive.
const page = Array.from({ length: 90 }, (_, i) => ({ uuid: 'new:' + i }));
const setters = {};
Object.assign(context, {
  hit, detailRefreshTick: 1, needsSessionEntries: true, activeTab: 'conversation',
  entries: Array.from({ length: 100 }, (_, i) => ({ uuid: 'stale:' + i })),
  sessionEntryPageSize: 80, hasEarlierEntries: true,
  setEntries: value => setters.entries = value,
  setEntryCount: value => setters.count = value,
  setHasEarlierEntries: value => setters.earlier = value,
  setDetailError: value => { throw new Error(value); },
  useEffect: fn => fn(),
  api: path => {
    assert(path.includes('limit=100'), path);
    return Promise.resolve(page);
  },
});
const pathStart = html.indexOf('  function sessionEntriesPath(');
const pathEnd = html.indexOf('\n  }', pathStart) + 4;
vm.runInContext(html.slice(pathStart, pathEnd), context);
const trigger = html.indexOf('if (detailRefreshTick === 0');
const effectStart = html.lastIndexOf('useEffect(() => {', trigger);
const effectEnd = html.indexOf('\n\n  // Apply initialFilter', trigger);
vm.runInContext(html.slice(effectStart, effectEnd), context);
setImmediate(() => {
  assert.equal(setters.entries, page);
  assert.equal(setters.count, 90);
  assert.equal(setters.earlier, false);
  console.log('NAC browser helper checks passed');
});
