// @vitest-environment node
// perf/lighthouserc.cjs: how the CI jobs share the Lighthouse audits (see
// perf/README.md).
import fs from 'node:fs';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

import { afterEach, describe, expect, it, vi } from 'vitest';

const require = createRequire(import.meta.url);
const config = require.resolve('../perf/lighthouserc.cjs');
const workflow = fileURLToPath(
  new URL('../../../.github/workflows/e2e.yml', import.meta.url),
);

function collect(shard) {
  vi.stubEnv('LIGHTHOUSE_SHARD', shard);
  delete require.cache[config];

  return require(config).ci.collect;
}

afterEach(() => {
  vi.unstubAllEnvs();
});

describe('LIGHTHOUSE_SHARD', () => {
  // The count that CI uses, so a change of it is checked too.
  const count = Number(
    /LIGHTHOUSE_SHARD=\$PART\/(\d+)/.exec(fs.readFileSync(workflow, 'utf8'))[1],
  );
  const parts = () =>
    Array.from({ length: count }, (_, i) => collect(`${i + 1}/${count}`));

  it('shares out every audit once', () => {
    const whole = collect('');
    const audits = parts().flatMap(({ url, numberOfRuns }) =>
      url.flatMap((page) => Array(numberOfRuns).fill(page)),
    );

    expect(audits.sort()).toEqual(
      whole.url.flatMap((page) => Array(whole.numberOfRuns).fill(page)).sort(),
    );
  });

  it('audits a page once at most on each machine', () => {
    for (const { url, numberOfRuns } of parts()) {
      expect(numberOfRuns).toBe(1);
      expect(new Set(url).size).toBe(url.length);
    }
  });

  // The first audit on a machine is slow: a page that is first in most of its
  // parts fails the blocking time budget now and then.
  it('starts each part at another page', () => {
    const first = parts().map(({ url }) => url[0]);

    expect(new Set(first).size).toBe(count);
  });

  it.each(['0/6', '7/6', '1/25', 'x'])('refuses %s', (shard) => {
    expect(() => collect(shard)).toThrow('LIGHTHOUSE_SHARD must be');
  });
});
