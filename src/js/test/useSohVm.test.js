// One VM's State of Health (utils/soh/useSohVm.js): what it loads and when it
// loads again, the bar of a run that checks the VM, and "Run checks".
import { flushPromises } from '@vue/test-utils';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { defineComponent, h, ref } from 'vue';

const { axios, modules, notify, rbac, resetMocks, ws } = await vi.hoisted(
  () => import('./helpers/mocks.js'),
);
vi.mock('@/utils/axios.js', modules.axios);
vi.mock('@/utils/errorNotif', modules.errorNotif);
vi.mock('@/utils/rbac.js', modules.rbac);
vi.mock('@/utils/websocket', modules.websocket);

import { useSohVm } from '@/utils/soh/useSohVm.js';
import {
  httpError,
  sohProgress,
  sohVmDetail,
  wsMsg,
} from './helpers/fixtures.js';
import { mountComponent } from './helpers/mount.js';
import { allowOnly } from './helpers/permissions.js';

const url = (vm) => `experiments/demo/soh/vms/${vm}`;

// the composable in a component on demo's VM `vm` (a ref the test changes)
async function useVm(name = 'web') {
  const vm = ref(name);
  let soh;
  const Host = defineComponent({
    setup() {
      soh = useSohVm('demo', vm);
      return () => h('div');
    },
  });
  const wrapper = await mountComponent(Host);
  await flushPromises();
  return { soh, vm, wrapper };
}

// passes a websocket message to every handler, and waits for its reloads
async function publish(msg) {
  for (const handler of [...ws.handlers]) handler(msg);
  await flushPromises();
}

const loads = () => axios.get.mock.calls.map(([got]) => got);

beforeEach(() => {
  resetMocks();
  axios.get.mockImplementation(async (got) => ({
    data: sohVmDetail({ name: got.split('/').at(-1) }),
  }));
});

describe('loading', () => {
  it('loads the VM detail on mount', async () => {
    const { soh } = await useVm();
    expect(loads()).toEqual([url('web')]);
    expect(soh.detail.value.name).toBe('web');
    expect(soh.loading.value).toBe(false);
    expect(soh.error.value).toBe('');
  });

  it('says why the detail did not load', async () => {
    axios.get.mockRejectedValue(
      httpError(404, { message: 'VM web is not in experiment demo' }),
    );
    const { soh } = await useVm();
    expect(soh.error.value).toContain('VM web is not in experiment demo');
    expect(soh.detail.value).toBe(null);
  });

  it('shows the stored progress of a run that checks the VM', async () => {
    axios.get.mockResolvedValue({
      data: sohVmDetail({
        soh_running: true,
        soh_progress: sohProgress({ hosts: ['web'] }),
      }),
    });
    const { soh } = await useVm();
    expect(soh.progress.value).toMatchObject({
      operation: 'soh',
      phase: 'files',
    });
    expect(soh.runReason.value).toBe('A State of Health run is in progress.');
  });

  it.each([
    ['of a finished run', false, ['web']],
    ['of a run of another VM', true, ['db']],
  ])('drops the stored progress %s', async (_, running, hosts) => {
    axios.get.mockResolvedValue({
      data: sohVmDetail({
        soh_running: running,
        soh_progress: sohProgress({ hosts }),
      }),
    });
    const { soh } = await useVm();
    expect(soh.progress.value).toBe(null);
  });

  it('keeps the failure of a stored run of another VM off this VM', async () => {
    axios.get.mockImplementation(async (got) => ({
      data: sohVmDetail({
        name: got.split('/').at(-1),
        soh_running: true,
        soh_progress: sohProgress({ hosts: ['web'] }),
      }),
    }));
    const { soh } = await useVm('db');
    await publish(
      wsMsg(
        'apps/soh',
        'demo',
        'progress',
        sohProgress({ hosts: ['web'], phase: 'done', percent: 1 }),
      ),
    );
    await publish(wsMsg('apps/soh', 'demo', 'error', { error: 'web failed' }));
    expect(soh.progress.value).toBe(null);
    expect(soh.failure.value).toBe(null);
  });

  it('reloads for another VM, dropping the bar and the failure', async () => {
    const { soh, vm } = await useVm();
    await publish(wsMsg('apps/soh', 'demo', 'progress', sohProgress()));
    await publish(wsMsg('apps/soh', 'demo', 'error', { error: 'no C2' }));
    expect(soh.failure.value).toMatchObject({ error: 'no C2' });
    await publish(wsMsg('apps/soh', 'demo', 'progress', sohProgress()));
    expect(soh.progress.value).not.toBe(null);

    vm.value = 'db';
    await flushPromises();

    expect(loads().at(-1)).toBe(url('db'));
    expect(soh.detail.value.name).toBe('db');
    expect(soh.progress.value).toBe(null);
    expect(soh.failure.value).toBe(null);
  });
});

describe('the websocket', () => {
  it.each([
    ['success', {}],
    ['canceled', {}],
    ['error', { error: 'no C2' }],
  ])('reloads after a run ends with %s', async (action, body) => {
    const { soh } = await useVm();
    await publish(wsMsg('apps/soh', 'demo', 'start', {}));
    expect(soh.progress.value).toMatchObject({ operation: 'soh', percent: 0 });

    await publish(wsMsg('apps/soh', 'demo', action, body));

    expect(loads()).toEqual([url('web'), url('web')]);
    expect(soh.progress.value).toBe(null);
    expect(soh.failure.value).toEqual(
      action === 'error'
        ? { operation: 'soh', phase: '', error: 'no C2' }
        : null,
    );
  });

  it("ignores another experiment's runs", async () => {
    const { soh } = await useVm();
    await publish(wsMsg('apps/soh', 'other', 'progress', sohProgress()));
    await publish(wsMsg('apps/soh', 'other', 'success', {}));
    expect(loads()).toHaveLength(1);
    expect(soh.progress.value).toBe(null);
  });

  it.each([
    ['start', 'demo/web', 2],
    ['stop', 'demo/web', 2],
    ['delete', 'demo/web', 2],
    ['start', 'demo/db', 1],
    ['start', 'demo/web2', 1],
    ['start', 'other/web', 1],
    ['screenshot', 'demo/web', 1],
  ])('loads %d times after experiment/vm %s of %s', async (action, name, n) => {
    await useVm();
    await publish(wsMsg('experiment/vm', name, action, {}));
    expect(loads()).toHaveLength(n);
  });

  it.each([
    ['a run of every VM', undefined, true],
    ['a run of this VM', ['web'], true],
    ['a run of another VM', ['db'], false],
  ])(
    'shows the bar of %s only when it checks the VM',
    async (_, hosts, shown) => {
      const { soh } = await useVm();
      const body = sohProgress(hosts ? { hosts } : {});
      await publish(wsMsg('apps/soh', 'demo', 'start', hosts ? { hosts } : {}));
      await publish(wsMsg('apps/soh', 'demo', 'progress', body));

      expect(soh.progress.value !== null).toBe(shown);
      // any run of the experiment blocks another
      expect(soh.runReason.value).toBe('A State of Health run is in progress.');
    },
  );

  it('keeps the failure of another VM run off this VM', async () => {
    const { soh } = await useVm();
    await publish(wsMsg('apps/soh', 'demo', 'start', { hosts: ['db'] }));
    await publish(wsMsg('apps/soh', 'demo', 'error', { error: 'db failed' }));
    expect(soh.failure.value).toBe(null);
  });

  it('keeps a run of another VM off this VM after the start of its apps', async () => {
    const { soh } = await useVm('db');
    await publish(
      wsMsg('apps/soh', 'demo', 'start', sohProgress({ hosts: ['web'] })),
    );
    await publish(wsMsg('apps/soh', 'demo', 'start', { stage: 'running' }));
    expect(soh.progress.value).toBe(null);

    await publish(wsMsg('apps/soh', 'demo', 'error', { error: 'web failed' }));
    expect(soh.failure.value).toBe(null);
  });

  it('keeps a run of another VM off this VM after a reload with no stored progress', async () => {
    const { soh } = await useVm('db');
    await publish(
      wsMsg('apps/soh', 'demo', 'start', sohProgress({ hosts: ['web'] })),
    );
    axios.get.mockResolvedValue({
      data: sohVmDetail({ name: 'db', soh_running: true }),
    });
    await publish(wsMsg('experiment/vm', 'demo/db', 'start', {}));
    await publish(wsMsg('apps/soh', 'demo', 'start', { stage: 'running' }));
    expect(soh.progress.value).toBe(null);

    await publish(wsMsg('apps/soh', 'demo', 'error', { error: 'web failed' }));
    expect(soh.failure.value).toBe(null);
  });

  it('removes its handler on unmount', async () => {
    const { wrapper } = await useVm();
    expect(ws.handlers).toHaveLength(1);
    wrapper.unmount();
    expect(ws.handlers).toHaveLength(0);
  });
});

describe('Run checks', () => {
  it('triggers the VM alone, with a sending bar until the server answers', async () => {
    const { soh } = await useVm();
    const answer = Promise.withResolvers();
    axios.post.mockReturnValue(answer.promise);

    expect(soh.canRun.value).toBe(true);
    const done = soh.run();
    await flushPromises();

    expect(axios.post.mock.calls).toEqual([
      [
        'experiments/demo/trigger',
        null,
        { params: { apps: 'soh', hosts: 'web' } },
      ],
    ]);
    expect(soh.pending.value).toBe(true);
    expect(soh.progress.value).toMatchObject({
      operation: 'soh',
      phase: 'request',
    });
    expect(soh.canRun.value).toBe(false);

    answer.resolve({ status: 204 });
    await done;

    expect(soh.pending.value).toBe(false);
    expect(soh.progress.value).toEqual({
      operation: 'soh',
      percent: 0,
      phase: '',
      hosts: ['web'],
    });
  });

  it('shows a refusal and drops the sending bar', async () => {
    const { soh } = await useVm();
    const refused = httpError(409, {
      message: 'a State of Health run is already in progress',
    });
    axios.post.mockRejectedValue(refused);

    await soh.run();

    expect(notify.error).toHaveBeenCalledWith(refused);
    expect(soh.progress.value).toBe(null);
    expect(soh.pending.value).toBe(false);
  });

  it.each([
    ['allowed', allowOnly(['experiments/trigger', 'create', 'demo']), true],
    ['refused', allowOnly(['experiments', 'get']), false],
  ])('runs only for a role %s the trigger', async (_, role, can) => {
    rbac.allowed = role;
    const { soh } = await useVm();
    expect(soh.canRun.value).toBe(can);
    await soh.run();
    expect(axios.post).toHaveBeenCalledTimes(can ? 1 : 0);
  });

  it('waits for the first full run of the experiment', async () => {
    axios.get.mockResolvedValue({
      data: sohVmDetail({ soh_initialized: false }),
    });
    const { soh } = await useVm();
    expect(soh.canRun.value).toBe(false);
    expect(soh.runReason.value).toBe(
      'Run the checks of the whole experiment first.',
    );
  });
});
