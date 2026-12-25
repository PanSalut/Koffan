// Item prices are whole hundredths of the currency unit, 0 means no price.
(function (root, factory) {
    const price = factory(root);
    if (typeof module === 'object' && module.exports) module.exports = price;
    if (root) root.Price = price;
})(typeof window !== 'undefined' ? window : null, function (root) {
    'use strict';

    const MAX = 99999999;
    // For the form fields: the browser refuses to submit anything parse() cannot read.
    const pattern = '\\s*[0-9۰-۹]{0,6}([.,٫][0-9۰-۹]{1,2})?\\s*';
    const amount = value => Number.isSafeInteger(Number(value)) && Number(value) > 0 ? Number(value) : 0;

    // Reads "2.49" or "2,49"; empty text is 0 and unreadable text is null.
    function parse(text) {
        const value = String(text ?? '').trim()
            .replace(/[۰-۹]/g, digit => String(digit.charCodeAt(0) - 0x06F0))
            .replace(/[,٫]/, '.');
        if (!value) return 0;
        const match = value.match(/^(\d{0,6})(?:\.(\d{1,2}))?$/);
        return match ? Number(match[1] || 0) * 100 + Number((match[2] || '').padEnd(2, '0')) : null;
    }

    function formatter(options, lang) {
        const locale = lang || root?.currentLang || undefined;
        // The app calls Ukrainian "ua"; the locale tag is "uk".
        return new Intl.NumberFormat(locale === 'ua' ? 'uk' : locale, options);
    }

    function format(value, currency = root?.currency, lang) {
        const number = amount(value) / 100;
        if (currency) {
            try {
                const { minimumFractionDigits } = formatter({ style: 'currency', currency }, lang).resolvedOptions();
                return formatter({ style: 'currency', currency, minimumFractionDigits: Math.min(2, minimumFractionDigits), maximumFractionDigits: 2 }, lang).format(number);
            } catch (_) { /* unknown currency: plain number */ }
        }
        return formatter({ minimumFractionDigits: 2, maximumFractionDigits: 2 }, lang).format(number);
    }

    // Text for the edit field, without currency and grouping.
    function input(value, lang) {
        return amount(value) ? formatter({ minimumFractionDigits: 2, maximumFractionDigits: 2, useGrouping: false }, lang).format(amount(value) / 100) : '';
    }

    // An item without a quantity counts once.
    function totals(items) {
        const result = { toBuy: 0, bought: 0, total: 0 };
        for (const item of items) {
            const sum = amount(item.price) * Math.max(1, amount(item.quantity));
            result[item.completed ? 'bought' : 'toBuy'] += sum;
            result.total += sum;
        }
        return result;
    }

    return { MAX, pattern, parse, format, input, totals };
});
