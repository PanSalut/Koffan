const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const root = path.join(__dirname, '..');
const cli = path.join(root, 'node_modules', '.bin', 'tailwindcss');

// static/app.css is committed so `go run .` works without Node. Rebuilding it
// must not change it, otherwise a class used in a template has no CSS.
test('static/app.css matches the templates', { skip: !fs.existsSync(cli) && 'run npm install first' }, () => {
    const output = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'koffan-css-')), 'app.css');
    execFileSync(cli, ['-c', 'tailwind.config.js', '-i', 'tailwind/input.css', '-o', output, '--minify'], { cwd: root, stdio: 'ignore' });
    assert.ok(fs.readFileSync(output, 'utf8') === fs.readFileSync(path.join(root, 'static', 'app.css'), 'utf8'),
        'static/app.css is out of date; run `npm run build:css`');
});

// Item actions are hidden with opacity-0 and revealed by group-hover, which
// hoverOnlyWhenSupported limits to (hover: hover) and (pointer: fine). Touch
// devices, tablets included, must still see them (#167).
test('item actions stay visible on devices without hover', () => {
    const css = fs.readFileSync(path.join(root, 'static', 'app.css'), 'utf8');
    const touch = css.indexOf('@media not all and (hover:hover) and (pointer:fine){.item-active-actions,.item-completed-delete{opacity:1}}');
    assert.ok(touch !== -1, 'missing the no-hover rule for item actions');
    assert.ok(touch > css.indexOf('.opacity-0{'), 'the no-hover rule must come after opacity-0 to override it');
});
