// The fallback State of Health layout: a d3 force layout computed once, not a
// live simulation. Linked nodes pull together, all nodes push apart, and no
// two boxes overlap. It ticks in short batches and gives the page back the
// event loop between them, so a big graph does not freeze the page.
import {
  forceCenter,
  forceCollide,
  forceLink,
  forceManyBody,
  forceSimulation,
} from 'd3';

export const kind = 'static';

const TICKS = 300;
// ticks with only the collision force, after the others, to part boxes that
// still overlap
const SETTLE_TICKS = 60;
const BATCH_MS = 12;
const BUDGET_MS = 3000;

const yieldToPage = () => new Promise((resolve) => setTimeout(resolve, 0));

// Runs ticks of the simulation in batches of about batchMs, until it has run
// count ticks or the time is past deadline.
async function tickFor(sim, count, { batchMs, deadline, now }) {
  let done = 0;
  while (done < count && now() < deadline) {
    const end = Math.min(now() + batchMs, deadline);
    do {
      sim.tick();
      done += 1;
    } while (done < count && now() < end);
    if (done < count) await yieldToPage();
  }
}

// The positions of the nodes, the same for the same graph and tick count:
// d3 starts the nodes on a phyllotaxis spiral and uses a seeded random
// source. options are for tests: ticks, batchMs, budgetMs and now.
export async function compute(
  graph,
  {
    ticks = TICKS,
    batchMs = BATCH_MS,
    budgetMs = BUDGET_MS,
    now = () => performance.now(),
  } = {},
) {
  const nodes = graph.nodes.map((n) => ({
    id: n.id,
    r: Math.hypot(n.width, n.height) / 2 + 8,
  }));
  const ids = new Set(nodes.map((n) => n.id));
  const links = graph.edges
    .filter((e) => ids.has(e.source) && ids.has(e.target))
    .map((e) => ({ source: e.source, target: e.target }));

  const collide = forceCollide((d) => d.r).iterations(2);
  const sim = forceSimulation(nodes)
    .force(
      'link',
      forceLink(links)
        .id((d) => d.id)
        .distance(240),
    )
    .force('charge', forceManyBody().strength(-1200))
    .force('collide', collide)
    .force('center', forceCenter(0, 0))
    .stop();

  const deadline = now() + budgetMs;
  const timing = { batchMs, deadline, now };
  await tickFor(sim, ticks, timing);
  // the rest of the budget parts what the other forces left overlapping
  sim
    .force('link', null)
    .force('charge', null)
    .force('center', null)
    .velocityDecay(0.6);
  collide.iterations(4);
  await tickFor(sim, SETTLE_TICKS, { ...timing, deadline: Infinity });

  return {
    positions: new Map(nodes.map((n) => [n.id, { x: n.x, y: n.y }])),
  };
}
