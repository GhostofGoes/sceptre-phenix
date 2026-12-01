// The State of Health graph drawn as SVG for the image exports: well formed,
// one card for each VM, escaped text, a box that holds every card, and each
// icon embedded once however many cards show it.
import fc from 'fast-check';
import { Window } from 'happy-dom';
import { describe, expect, it } from 'vitest';

import { fitText, graphSvg } from '@/utils/soh/cardSvg.js';
import { composeSvg } from '@/utils/soh/exportImage.js';
import { NODE_BOX, SOH_ERROR_COLOR } from '@/utils/soh/graph.js';
import { sohFixture } from './helpers/sohFixture.js';

// The composed SVG document, or a failure when it is not well formed: no
// parse error, and no & that does not start an entity.
function parse(svg) {
  expect(svg).not.toMatch(/&(?!(?:amp|lt|gt|quot|apos|#\d+);)/);
  const window = new Window();
  try {
    const doc = new window.DOMParser().parseFromString(svg, 'image/svg+xml');
    expect(doc.querySelector('parsererror')).toBeNull();
    return doc;
  } finally {
    window.close();
  }
}

const ICONS = {
  linux: 'data:image/png;base64,TElOVVg=',
  windows: 'data:image/png;base64,V0lORE9XUw==',
  centos: 'data:image/png;base64,Q0VOVE9T',
  router: 'data:image/png;base64,Uk9VVEVS',
  firewall: 'data:image/png;base64,RklSRVdBTEw=',
  vlan: 'data:image/png;base64,VkxBTg==',
};

// the fixture laid out on a grid, as {graph, defs, bbox} and composed
function drawn(nodes, edges, more = {}) {
  const centers = new Map(
    nodes.map((n, i) => [
      n.id,
      { x: (i % 5) * 260, y: Math.floor(i / 5) * 160 },
    ]),
  );
  const out = graphSvg({
    nodes,
    edges,
    centers,
    groups: [],
    faintEdges: new Set(),
    running: true,
    vlanIds: { corp: 202 },
    icons: ICONS,
    ...more,
  });
  const { svg } = composeSvg({
    ...out,
    transform: { k: 1, x: 0, y: 0 },
    scale: 1,
    title: 'State of Health: demo',
    subtitle: 'all',
  });
  return { ...out, svg, centers };
}

describe('graph SVG', () => {
  const { nodes, edges } = sohFixture();

  it('draws one card for each VM and a pill for each VLAN, with their text', () => {
    const { svg } = drawn(nodes, edges);
    const doc = parse(svg);
    const vms = nodes.filter((n) => n.image !== 'switch');
    expect(doc.querySelectorAll('g.soh-card')).toHaveLength(vms.length);
    expect(doc.querySelectorAll('g.soh-vlan')).toHaveLength(
      nodes.length - vms.length,
    );
    const texts = [...doc.querySelectorAll('g.soh-card text')].map(
      (t) => t.textContent,
    );
    for (const vm of vms) expect(texts).toContain(vm.label);
    // the historian fails one of its checks, and its edge says so in color
    const historian = [...doc.querySelectorAll('g.soh-card')].find((g) =>
      g.textContent.includes('historian'),
    );
    expect(historian.textContent).toContain('1 failing');
    expect(historian.textContent).toContain('Svc 1/2');
    expect(historian.querySelector('rect').getAttribute('stroke')).toBe(
      SOH_ERROR_COLOR,
    );
    // a VLAN with a known ID says it
    const corp = [...doc.querySelectorAll('g.soh-vlan')].find((g) =>
      g.textContent.includes('corp'),
    );
    expect(corp.textContent).toContain('VLAN 202');
    // corp-5's custom style draws its card
    const styled = [...doc.querySelectorAll('g.soh-card')].find((g) =>
      g.textContent.includes('corp-5'),
    );
    const [edge, band] = styled.querySelectorAll('rect');
    expect(edge.getAttribute('stroke')).toBe('#abcdef');
    expect(edge.getAttribute('stroke-dasharray')).toBe('6 4');
    expect(band.getAttribute('fill')).toBe('#123456');
  });

  it('embeds each icon once, however many cards show it', () => {
    const { svg, defs } = drawn(nodes, edges);
    // the fixture shows every icon
    for (const [key, url] of Object.entries(ICONS)) {
      expect(svg.split(url).length - 1, key).toBe(1);
    }
    expect(defs.match(/<image /g)).toHaveLength(Object.keys(ICONS).length);
    expect(svg.match(/<use href="#soh-icon-linux"/g).length).toBeGreaterThan(1);
  });

  it('leaves out an icon it has no image for', () => {
    const { svg, defs } = drawn(nodes, edges, { icons: { vlan: ICONS.vlan } });
    expect(defs).toBe(
      `<image id="soh-icon-vlan" href="${ICONS.vlan}" width="24" height="24"/>`,
    );
    expect(svg).not.toContain('#soh-icon-linux');
  });

  it('boxes each layout group behind its cards, headed with its VLAN ID', () => {
    const corp = nodes
      .filter((n) => /^corp-\d+$/.test(n.label))
      .map((n) => n.id);
    const historian = nodes.find((n) => n.label === 'historian').id;
    const { svg, bbox, centers } = drawn(nodes, edges, {
      groups: [
        { id: 'vlan-corp', label: 'CORP', members: corp },
        { id: 'block', members: [historian] },
      ],
    });
    const doc = parse(svg);
    const boxes = [...doc.querySelectorAll('rect[stroke-dasharray="6 4"]')]
      .filter((r) => !r.closest('g.soh-card'))
      .map((r) => {
        const [x, y, width, height] = ['x', 'y', 'width', 'height'].map((a) =>
          Number(r.getAttribute(a)),
        );
        return { x, y, width, height };
      });
    expect(boxes).toHaveLength(2);
    const holds = (box, ids) => {
      for (const id of ids) {
        const c = centers.get(id);
        expect(c.x).toBeGreaterThan(box.x);
        expect(c.x).toBeLessThan(box.x + box.width);
        expect(c.y).toBeGreaterThan(box.y);
        expect(c.y).toBeLessThan(box.y + box.height);
      }
    };
    holds(boxes[0], corp);
    holds(boxes[1], [historian]);
    // a VLAN group says its VLAN ID; a host block has no heading
    const headings = [...doc.querySelectorAll('text')]
      .map((t) => t.textContent)
      .filter((t) => /^CORP/.test(t));
    expect(headings).toEqual(['CORP (202)']);
    // the drawing's box holds the group boxes too
    for (const box of boxes) {
      expect(bbox.x).toBeLessThanOrEqual(box.x);
      expect(bbox.y).toBeLessThanOrEqual(box.y);
      expect(bbox.x + bbox.width).toBeGreaterThanOrEqual(box.x + box.width);
      expect(bbox.y + bbox.height).toBeGreaterThanOrEqual(box.y + box.height);
    }
  });

  it('draws faint lines for the edges of hosts in a VLAN block', () => {
    const faint = new Set([edges[0].id]);
    const { graph } = drawn(nodes, edges, { faintEdges: faint });
    const lines = graph.match(/<line [^>]*>/g);
    expect(lines).toHaveLength(edges.length);
    expect(
      lines.filter((l) => l.includes('stroke-opacity="0.2"')),
    ).toHaveLength(1);
  });

  it('escapes any text, and its box holds every card', () => {
    const label = fc.string({ maxLength: 30 });
    fc.assert(
      fc.property(
        fc.array(
          fc.tuple(label, fc.constantFrom('linux', 'switch', 'Router')),
          {
            minLength: 1,
            maxLength: 12,
          },
        ),
        fc.array(fc.string({ maxLength: 20 }), { maxLength: 4 }),
        (rows, ips) => {
          const list = rows.map(([text, image], id) => ({
            id,
            label: text,
            image,
            status: 'running',
            tags: {},
            soh: null,
            ips,
          }));
          const { svg, bbox, centers } = drawn(list, []);
          const doc = parse(svg);
          expect(doc.querySelectorAll('g.soh-card, g.soh-vlan')).toHaveLength(
            list.length,
          );
          for (const n of list) {
            const c = centers.get(n.id);
            const box = n.image === 'switch' ? NODE_BOX.vlan : NODE_BOX.vm;
            expect(bbox.x).toBeLessThanOrEqual(c.x - box.width / 2);
            expect(bbox.y).toBeLessThanOrEqual(c.y - box.height / 2);
            expect(bbox.x + bbox.width).toBeGreaterThanOrEqual(
              c.x + box.width / 2,
            );
            expect(bbox.y + bbox.height).toBeGreaterThanOrEqual(
              c.y + box.height / 2,
            );
          }
        },
      ),
      { numRuns: 50 },
    );
  });

  it('cuts long text with an ellipsis, by character', () => {
    expect(fitText('historian', 22)).toBe('historian');
    expect(fitText('abcdef', 4)).toBe('abc…');
    expect(fitText('漢字漢字漢字', 3)).toBe('漢字…');
    fc.assert(
      fc.property(
        fc.string({ unit: 'grapheme' }),
        fc.integer({ min: 1, max: 40 }),
        (s, max) => {
          const out = [...fitText(s, max)];
          expect(out.length).toBeLessThanOrEqual(max);
          if ([...s].length <= max) expect(out.join('')).toBe(s);
          else expect(out.at(-1)).toBe('…');
        },
      ),
      { numRuns: 100 },
    );
  });
});
