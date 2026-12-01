// VLAN-grouped constraint layout with cola.js (webcola): one box per VLAN
// holding the VLAN and the hosts only on it, with routers and multi-homed
// hosts free to sit between the boxes they join. Only the layout engine is
// imported; webcola's d3 adaptor targets an older d3.
import { Layout } from 'webcola/dist/src/layout';
import { Rectangle, removeOverlaps } from 'webcola/dist/src/rectangle';

import { adjacency, isVlan } from '../graph.js';

export const kind = 'static';

const GAP_X = 24;
const GAP_Y = 20;
// cola's room around the members of a VLAN box, more than the box drawn
const GROUP_PADDING = 24;

// a small deterministic generator, so the same graph gets the same picture
function lcg(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
    return s / 4294967296;
  };
}

export function compute(graph) {
  const positions = new Map();
  if (!graph.nodes.length) return { positions, groups: [] };

  const adj = adjacency(graph);
  const idx = new Map(graph.nodes.map((n, i) => [n.id, i]));
  const rnd = lcg(11);
  // the drawing grows with the graph, so the cards have room
  const scale = Math.sqrt(graph.nodes.length);
  const size = [Math.max(800, 300 * scale), Math.max(560, 210 * scale)];
  // each box with a gap around it, which cola keeps clear
  const nodes = graph.nodes.map((n) => ({
    width: n.width + GAP_X,
    height: n.height + GAP_Y,
    x: rnd() * size[0],
    y: rnd() * size[1],
  }));
  const links = () =>
    graph.edges.map((e) => ({
      source: idx.get(e.source),
      target: idx.get(e.target),
    }));

  const groups = [];
  const boxes = [];
  for (const n of graph.nodes) {
    if (!isVlan(n)) continue;
    const members = [n.id];
    for (const v of adj.get(n.id)) if (adj.get(v).length === 1) members.push(v);
    groups.push({
      leaves: members.map((id) => idx.get(id)),
      padding: GROUP_PADDING,
    });
    boxes.push({ id: `vlan-${n.id}`, label: n.label, members, padding: 8 });
  }

  // With groups, cola's own first pass starts every node at one point, which
  // can leave the graph in one column; this pass starts from the seeded spread.
  new Layout()
    .size(size)
    .nodes(nodes)
    .links(links())
    .linkDistance(160)
    .handleDisconnected(true)
    .start(10, 0, 0, 0, false);
  new Layout()
    .size(size)
    .nodes(nodes)
    .links(links())
    .groups(groups)
    .linkDistance(160)
    .avoidOverlaps(true)
    .handleDisconnected(true)
    .start(0, 15, 20, 0, false);

  // cola can leave a few boxes overlapping: part them, gaps kept
  const rects = nodes.map(
    (n) =>
      new Rectangle(
        n.x - n.width / 2,
        n.x + n.width / 2,
        n.y - n.height / 2,
        n.y + n.height / 2,
      ),
  );
  removeOverlaps(rects);
  graph.nodes.forEach((n, i) =>
    positions.set(n.id, { x: rects[i].cx(), y: rects[i].cy() }),
  );
  return { positions, groups: boxes };
}
