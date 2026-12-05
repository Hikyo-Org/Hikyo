#!/usr/bin/env node
// Generates the README's themed SVG images: node docs/assets/readme/generate.mjs
//
// Each image is HTML and CSS inside an SVG <foreignObject>, written as a light and
// a dark file: GitHub follows its own theme only through <picture> sources, not
// through media queries inside the SVG. Text uses system font stacks because an
// SVG shown as an image cannot load web fonts.

import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const repo = resolve(here, '../../..');

const themes = {
	light: {
		bg: '#ffffff', card: '#f6f8fa', text: '#1f2328', dim: '#59636e', faint: '#818b98', line: '#d1d9e0',
		accent: '#13707f', accentQuiet: '#13707f14', sun: '#f2611f', sun2: '#fead7e', slate: '#4c5f7d',
		changed: '#3a5a88', heroFrom: '#fbf7f3', heroTo: '#eef6f7', ridge: '.22',
		set: '#1a7f37', absent: '#818b98', shadow: '#1f232822',
	},
	dark: {
		bg: '#0d1117', card: '#151b23', text: '#f0f6fc', dim: '#9198a1', faint: '#7d8590', line: '#3d444d',
		accent: '#7fd3d6', accentQuiet: '#7fd3d61f', sun: '#fe8a4c', sun2: '#fead7e', slate: '#8390a7',
		changed: '#9db7da', heroFrom: '#121a26', heroTo: '#0f1a1f', ridge: '.35',
		set: '#3fb950', absent: '#6e7681', shadow: '#0009',
	},
};

const sans = `-apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans", Helvetica, Arial, sans-serif`;
const mono = `ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace`;
const logo = `data:image/svg+xml;base64,${readFileSync(join(repo, 'docs/site/public/favicon.svg')).toString('base64')}`;
const lock = (color) => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="15" height="15" fill="${color}"><path d="M4 7V5a4 4 0 1 1 8 0v2h.5A1.5 1.5 0 0 1 14 8.5v5a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 13.5v-5A1.5 1.5 0 0 1 3.5 7H4Zm1.5 0h5V5a2.5 2.5 0 0 0-5 0v2Z"/></svg>`;

function svg({ w, h, title, css, html }) {
	return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" role="img" aria-label="${title}">
<title>${title}</title>
<foreignObject width="100%" height="100%">
<div xmlns="http://www.w3.org/1999/xhtml" class="root">
<style>
*{box-sizing:border-box;margin:0;padding:0}
.root{width:${w}px;height:${h}px;font-family:${sans};-webkit-font-smoothing:antialiased}
${css}
@media (prefers-reduced-motion: reduce){*{animation:none !important}}
</style>
${html}
</div>
</foreignObject>
</svg>
`;
}

const hero = (c) => svg({
	w: 1200, h: 400, title: 'Hikyo. Secrets and configuration you can reason about.',
	css: `
.hero{position:relative;height:100%;border-radius:20px;overflow:hidden;border:1px solid ${c.line};
  background:linear-gradient(160deg, ${c.heroFrom} 0%, ${c.bg} 55%, ${c.heroTo} 100%)}
.sun{position:absolute;left:96px;top:60px;width:280px;height:280px;border-radius:50%;
  background:radial-gradient(circle, ${c.sun}55 0%, ${c.sun2}22 45%, transparent 70%);animation:glow 6s ease-in-out infinite}
@keyframes glow{50%{transform:scale(1.12);opacity:.7}}
.ridge{position:absolute;bottom:0;left:0;right:0;height:120px;opacity:${c.ridge};background:linear-gradient(to top, ${c.slate}, transparent)}
.row{position:absolute;inset:0;display:flex;align-items:center;gap:56px;padding:0 80px}
.logo{width:224px;height:224px;flex:none;filter:drop-shadow(0 12px 28px ${c.sun}40)}
h1{font-size:88px;line-height:1;font-weight:800;letter-spacing:-2px;color:${c.text}}
.tag{margin-top:14px;font-size:30px;font-weight:600;color:${c.text}}
.tag b{color:${c.sun};font-weight:700}
.sub{margin-top:12px;font-size:23px;line-height:1.45;color:${c.dim};max-width:640px}
.pills{display:flex;gap:10px;margin-top:26px;flex-wrap:wrap}
.pill{font:600 17px ${mono};padding:7px 12px;border-radius:999px;border:1px solid ${c.line};color:${c.dim};background:${c.card}}
.pill.on{border-color:${c.accent};color:${c.accent};background:${c.accentQuiet}}`,
	html: `<div class="hero"><div class="sun"></div><div class="ridge"></div>
<div class="row"><img class="logo" src="${logo}" alt=""/>
<div><h1>Hikyo</h1>
<p class="tag">Secrets and configuration you can <b>reason about.</b></p>
<p class="sub">A fully open-source, self-hosted control plane for explicit values across development, staging, and production.</p>
<div class="pills"><span class="pill on">self-hosted</span><span class="pill">one Go binary</span><span class="pill">SQLite · PostgreSQL</span><span class="pill">no /ee, ever</span></div>
</div></div></div>`,
});

// The desktop matrix: the product window at full README width.
const demoRows = [
	['DATABASE_URL', 'secret', [['set'], ['set'], ['set']]],
	['LOG_LEVEL', 'config', [['val', 'debug'], ['draft', 'warn'], ['val', 'info']]],
	['SENTRY_DSN', 'secret', [['absent'], ['set'], ['set']]],
	['FEATURE_CHECKOUT_V2', 'config', [['val', 'true'], ['val', 'true'], ['absent']]],
	['STRIPE_API_KEY', 'secret', [['set'], ['set'], ['set']]],
];

const matrix = (c) => {
	const cell = ([k, t], r, e) => {
		if (k === 'set') return `<span class="c set"><i class="dot"></i><b>••••••••</b></span>`;
		if (k === 'absent') return `<span class="c absent${r === 2 && e === 0 ? ' pulse' : ''}"><i class="ring"></i>absent</span>`;
		if (k === 'draft') return `<span class="c val draft"><s>info</s> <code>${t}</code><em>draft</em></span>`;
		return `<span class="c val"><code>${t}</code></span>`;
	};
	return svg({
		w: 1200, h: 560, title: 'The Hikyo environment matrix',
		css: `
.win{position:relative;height:100%;border:1px solid ${c.line};border-radius:16px;overflow:hidden;background:${c.bg};box-shadow:0 24px 60px ${c.shadow}}
.bar{display:flex;align-items:center;gap:10px;height:52px;padding:0 20px;border-bottom:1px solid ${c.line};background:${c.card}}
.bar i{width:13px;height:13px;border-radius:50%;background:${c.line}}
.crumb{margin-left:18px;font-size:19px;color:${c.dim}}.crumb b{color:${c.text}}
.pub{margin-left:auto;font-size:17px;font-weight:600;padding:7px 14px;border-radius:8px;background:${c.sun};color:#1b0f08;animation:nudge 4s ease-in-out infinite}
@keyframes nudge{0%,70%,100%{box-shadow:0 0 0 0 ${c.sun}00}80%{box-shadow:0 0 0 8px ${c.sun}33}}
table{width:100%;border-collapse:collapse}
th{font-size:17px;font-weight:600;text-transform:uppercase;letter-spacing:1px;color:${c.faint};text-align:left;padding:20px 22px 12px}
td{padding:15px 22px;border-top:1px solid ${c.line};font-size:20px;color:${c.text};vertical-align:middle}
td.k{font:600 19px ${mono}}td.k small{display:block;margin-top:4px;font:500 15px ${sans};color:${c.faint};text-transform:uppercase;letter-spacing:1px}
.c{display:inline-flex;align-items:center;gap:10px}
.dot{width:12px;height:12px;border-radius:50%;background:${c.set}}
.set b{font:600 18px ${mono};letter-spacing:2px;color:${c.dim}}
.ring{width:12px;height:12px;border-radius:50%;border:2px solid ${c.absent}}
.absent{color:${c.faint};font-style:italic}
.pulse{padding:6px 12px;margin:-6px -12px;border-radius:8px;animation:ping 3s ease-in-out infinite}
@keyframes ping{0%,100%{background:transparent}50%{background:${c.accentQuiet};box-shadow:0 0 0 2px ${c.accent}}}
code{font:600 19px ${mono};color:${c.accent}}
s{font:500 17px ${mono};color:${c.faint}}
em{font:700 13px ${sans};font-style:normal;text-transform:uppercase;letter-spacing:1px;padding:3px 8px;border-radius:6px;background:${c.sun}26;color:${c.sun}}
.note{position:absolute;left:290px;bottom:34px;font-size:18px;color:${c.dim}}
.note b{color:${c.accent}}`,
		html: `<div class="win"><div class="bar"><i></i><i></i><i></i>
<span class="crumb">acme / <b>payments-api</b> / matrix</span><span class="pub">Publish 1 draft</span></div>
<table><tr><th>Key</th><th>development</th><th>staging</th><th>production</th></tr>
${demoRows.map(([k, kind, cs], r) => `<tr><td class="k">${k}<small>${kind}</small></td>${cs.map((x, e) => `<td>${cell(x, r, e)}</td>`).join('')}</tr>`).join('\n')}
</table>
<p class="note"><b>absent</b> is a value. Development never borrows staging's DSN.</p></div>`,
	});
};

// The phone matrix. Marks follow DESIGN.md: plain mono values, masked secrets with a lock on the key,
// `· absent`, and drafts in the slate "changed" tone with the word beside the mark.
const rows = [
	['DATABASE_URL', true, [['secret'], ['secret'], ['secret']]],
	['LOG_LEVEL', false, [['value', 'debug'], ['draft', 'warn'], ['value', 'info']]],
	['SENTRY_DSN', true, [['absent'], ['secret'], ['secret']]],
	['CHECKOUT_V2', false, [['value', 'true'], ['value', 'true'], ['absent']]],
];

// Drawn at 640px wide so the text stays legible when a phone scales it to about 360px.
const matrixCompact = (c) => {
	const mark = ([kind, value]) => ({
		secret: `<span class="secret">••••••</span>`,
		value: `<span class="value">${value}</span>`,
		absent: `<span class="absent">· absent</span>`,
		draft: `<span class="value draft">${value}</span><span class="badge">draft</span>`,
	})[kind];
	return svg({
		w: 640, h: 352, title: 'The Hikyo environment matrix',
		css: `
.win{height:100%;border:1px solid ${c.line};border-radius:14px;overflow:hidden;background:${c.bg}}
.bar{display:flex;align-items:center;gap:7px;height:40px;padding:0 16px;border-bottom:1px solid ${c.line};background:${c.card}}
.bar i{width:11px;height:11px;border-radius:50%;background:${c.line}}
.bar span{margin-left:12px;font-size:17px;color:${c.dim}}.bar b{color:${c.text};font-weight:600}
table{width:100%;border-collapse:collapse;table-layout:fixed}
col.k{width:200px}
th{font-size:17px;font-weight:600;color:${c.faint};text-align:left;padding:12px 14px 8px}
td{height:54px;padding:0 14px;font:500 20px ${mono};color:${c.text};white-space:nowrap}
tr:nth-child(even) td{background:${c.card}}
td.k{font-weight:650}td.k svg{margin-left:7px;vertical-align:-1px}
.secret{color:${c.dim};letter-spacing:2px}
.value{color:${c.accent}}
.absent{color:${c.faint}}
.draft{color:${c.changed}}
.badge{margin-left:8px;font:700 13px ${sans};text-transform:uppercase;letter-spacing:.5px;padding:2px 7px;border-radius:6px;
  color:${c.changed};border:1px solid ${c.changed}66;background:${c.changed}1a;vertical-align:3px}
.pulse{animation:ping 3.2s ease-in-out infinite}
@keyframes ping{0%,100%{box-shadow:none}50%{box-shadow:inset 0 0 0 2px ${c.accent}}}
.note{padding:12px 14px 0;font-size:17px;color:${c.dim}}.note b{color:${c.text};font-weight:650}`,
		html: `<div class="win"><div class="bar"><i></i><i></i><i></i><span>acme / <b>payments-api</b></span></div>
<table><colgroup><col class="k"/><col/><col/><col/></colgroup>
<tr><th>Key</th><th>development</th><th>staging</th><th>production</th></tr>
${rows.map(([key, secret, cells]) => `<tr><td class="k">${key}${secret ? lock(c.faint) : ''}</td>${cells.map((cell) =>
	`<td${key === 'SENTRY_DSN' && cell[0] === 'absent' ? ' class="pulse"' : ''}>${mark(cell)}</td>`).join('')}</tr>`).join('\n')}
</table>
<p class="note"><b>· absent</b> is a value: development never borrows staging's DSN.</p></div>`,
	});
};

for (const [name, draw] of [['hero', hero], ['matrix', matrix], ['matrix-compact', matrixCompact]]) {
	for (const [theme, tokens] of Object.entries(themes)) {
		writeFileSync(join(here, `${name}-${theme}.svg`), draw(tokens));
	}
}
