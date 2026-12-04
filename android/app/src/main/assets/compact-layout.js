(() => {
    if (window !== window.top) return;

    function applyLayout() {
        const style = document.createElement('style');
        style.textContent = `
            @media (max-width: 767px) {
                .shopping-list-page > header { padding-top: 0; }
                .shopping-list-page > header > .container > .flex {
                    height: max(48px, 3rem);
                    margin-bottom: 4px;
                }
                .shopping-list-page .shopping-list-content > #sections-list { margin-top: 0; }
                .shopping-list-page > .shopping-list-controls { margin-bottom: 4px; }
            }
        `;
        document.head.append(style);
    }

    if (document.head) applyLayout();
    else document.addEventListener('DOMContentLoaded', applyLayout, { once: true });
})();
