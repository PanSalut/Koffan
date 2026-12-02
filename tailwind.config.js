/** @type {import('tailwindcss').Config} */
module.exports = {
    darkMode: 'class',
    future: {
        // Touch screens keep :hover after a tap; apply hover styles only on
        // devices that can really hover.
        hoverOnlyWhenSupported: true
    },
    // Class names are only discovered in these files. Build class strings
    // from whole literals (not concatenated fragments) so they stay visible.
    content: [
        './templates/**/*.html',
        './static/app.js',
        './static/offline-*.js',
        './static/realtime.js',
        './static/viewport.js',
        './static/ui-scale.js'
    ],
    theme: {
        extend: {
            colors: {
                yuzu: {
                    50: '#f0f9fd',
                    100: '#e0f3fc',
                    200: '#c9e8f7',
                    300: '#b0def3',
                    400: '#9ad3ef',
                    500: '#5aa2c8',
                    600: '#28759b',
                    700: '#1f5d7b',
                    800: '#1b4c65',
                    900: '#173f53',
                    950: '#102b39'
                },
                uncertain: '#fef3c7'
            }
        }
    }
};
