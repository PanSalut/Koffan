const test = require('node:test');
const assert = require('node:assert/strict');
const Price = require('../static/price.js');
const plain = value => value.replace(/[\u00a0\u202f]/g, ' ');

test('prices are read with a point or a comma into hundredths', () => {
    for (const [text, expected] of [['2.49', 249], ['2,49', 249], [' 3 ', 300], ['0,5', 50], [',99', 99], ['19.99', 1999], ['۲٫۴۹', 249], ['', 0], [undefined, 0], ['999999.99', Price.MAX]]) {
        assert.equal(Price.parse(text), expected, String(text));
    }
});

test('unreadable prices are rejected by parse and by the field pattern alike', () => {
    const field = new RegExp(`^(?:${Price.pattern})$`, 'v');
    for (const text of ['abc', '-1', '1.234,56', '2.499', '1000000', '2.', '2 49']) {
        assert.equal(Price.parse(text), null, text);
        assert.equal(field.test(text), false, text);
    }
    for (const text of ['2.49', '2,49', ',99', ' 3 ', '۲٫۴۹', '']) assert.equal(field.test(text), true, text);
});

test('prices are shown with the configured currency and language', () => {
    assert.equal(plain(Price.format(249, 'EUR', 'de')), '2,49 €');
    assert.equal(Price.format(123456, 'USD', 'en'), '$1,234.56');
    assert.equal(Price.format(249, '', 'en'), '2.49');
    assert.equal(Price.format(15000, 'JPY', 'en'), '¥150');
    assert.equal(Price.format(249, 'not a code', 'en'), '2.49');
});

test('the edit field text reads back as the same price', () => {
    for (const lang of ['en', 'de', 'fa', 'ua']) {
        for (const value of [1, 50, 249, 123456, Price.MAX]) assert.equal(Price.parse(Price.input(value, lang)), value, `${lang} ${value}`);
    }
    assert.equal(Price.input(0, 'en'), '');
});

test('totals multiply by the quantity and split bought from open items', () => {
    assert.deepEqual(Price.totals([
        { price: 249, quantity: 2, completed: false }, { price: 100, quantity: 0, completed: false },
        { price: 50, quantity: 3, completed: true }, { quantity: 4, completed: true }
    ]), { toBuy: 598, bought: 150, total: 748 });
});
