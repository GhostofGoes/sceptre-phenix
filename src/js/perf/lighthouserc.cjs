// Lighthouse CI: audits the built UI served by a running `phenix ui`.
// Override the target with E2E_BASE_URL (same variable as the e2e suite).
// LIGHTHOUSE_SHARD=<n>/<count> does one part of the audits: CI collects the
// parts in jobs of their own, then asserts on all of them.
const base = (process.env.E2E_BASE_URL || 'http://127.0.0.1:3197').replace(
  /\/$/,
  '',
);

const routes = [
  '/experiments',
  '/hosts',
  '/configs/',
  '/disks/',
  '/users',
  '/log',
  '/settings',
  '/scorch',
];

// Lighthouse audits each route this many times, and the budgets apply to the
// median.
const runs = 3;

// The routes to audit, and how many times each.
function collected(shard) {
  if (!shard) {
    return { url: routes, numberOfRuns: runs };
  }
  // A part takes single runs, not whole routes. So the runs of one route are on
  // different machines, and one slow machine cannot move a median. The first
  // audit on a machine is slow too (about 120 ms of blocking time, and up to
  // 640, where the rest have 5), so each part starts at another route.
  const all = routes.flatMap((route) => Array(runs).fill(route));
  const [, n, count] = (/^(\d+)\/(\d+)$/.exec(shard) ?? []).map(Number);
  if (!(n >= 1 && n <= count && count <= all.length)) {
    throw new Error(
      `LIGHTHOUSE_SHARD must be <n>/<count>, with at most ${all.length} parts, not "${shard}"`,
    );
  }

  const part = all.filter((_, i) => i % count === n - 1);
  const first = (n - 1) % part.length;

  return {
    url: [...part.slice(first), ...part.slice(0, first)],
    numberOfRuns: 1,
  };
}

const { url, numberOfRuns } = collected(process.env.LIGHTHOUSE_SHARD);

module.exports = {
  ci: {
    collect: {
      url: url.map((route) => base + route),
      numberOfRuns,
      settings: {
        preset: 'desktop',
        // the UI talks to the backend over a websocket that never goes idle
        skipAudits: ['bf-cache'],
        chromeFlags: '--headless=new --no-sandbox',
      },
    },
    assert: {
      // each metric's median across runs, so one cold first run cannot fail
      // a budget; see README.md for how to adjust budgets
      aggregationMethod: 'median',
      assertions: {
        'categories:performance': ['error', { minScore: 0.9 }],
        'first-contentful-paint': ['error', { maxNumericValue: 1500 }],
        'largest-contentful-paint': ['error', { maxNumericValue: 2000 }],
        'total-blocking-time': ['error', { maxNumericValue: 200 }],
        'cumulative-layout-shift': ['error', { maxNumericValue: 0.1 }],
        // static assets and API responses must be compressed, and static
        // assets long-cached, by the server
        'uses-text-compression': 'error',
        'uses-long-cache-ttl': 'error',
        // byte budgets leave room for growth: the UI runs on desktops and
        // laptops over fast links. About 910 kB of it is the Builder files
        // prefetched after load (prefetchListedFiles), measured at 1,670 kB.
        'total-byte-weight': ['error', { maxNumericValue: 1800000 }],
        // transferred script bytes, including the route chunks the UI
        // prefetches once idle (src/utils/prefetch.js), so it is well above
        // the entry chunk alone (measured at 631 kB)
        'resource-summary:script:size': ['error', { maxNumericValue: 680000 }],
      },
    },
    upload: {
      target: 'filesystem',
      outputDir: './lighthouse-results',
    },
  },
};
