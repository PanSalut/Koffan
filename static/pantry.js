// Pantry notifications: the button on the pantry page that turns Web Push on
// and off for this browser. Used as x-data="pantryPush()".
function pantryKeyBytes(base64url) {
    const padded = (base64url + '='.repeat((4 - base64url.length % 4) % 4)).replace(/-/g, '+').replace(/_/g, '/');
    return Uint8Array.from(atob(padded), c => c.charCodeAt(0));
}

// pantrySameKey tells whether a subscription was made with this server key.
// After the server's keys change (a new database), the old subscription is
// useless: push services reject what the server sends to it.
function pantrySameKey(subscription, keyBytes) {
    const current = subscription.options && subscription.options.applicationServerKey;
    if (!current) return false;
    const bytes = new Uint8Array(current);
    return bytes.length === keyBytes.length && bytes.every((b, i) => b === keyBytes[i]);
}

// pantryWithin rejects when a promise takes longer than ms: some browsers
// (no push service, blocked network) never settle pushManager.subscribe().
function pantryWithin(promise, ms) {
    return Promise.race([promise, new Promise((_, reject) => setTimeout(() => reject(new Error('timeout')), ms))]);
}

function pantryPush() {
    return {
        // unsupported | denied | off | on | busy
        state: 'busy',
        message: '',
        timeoutMs: 15000,

        async init() {
            if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
                this.state = 'unsupported';
                return;
            }
            if (Notification.permission === 'denied') {
                this.state = 'denied';
                return;
            }
            try {
                const registration = await navigator.serviceWorker.ready;
                const subscription = await registration.pushManager.getSubscription();
                if (!subscription) {
                    this.state = 'off';
                    return;
                }
                const response = await fetch('/pantry/push/key?endpoint=' + encodeURIComponent(subscription.endpoint));
                const { subscribed } = await response.json();
                this.state = subscribed ? 'on' : 'off';
            } catch (e) {
                this.state = 'off';
            }
        },

        async post(path, body) {
            const response = await fetch(path, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body || {})
            });
            if (!response.ok) throw new Error(path + ': ' + response.status);
            return response.json();
        },

        async enable() {
            this.state = 'busy';
            this.message = '';
            try {
                if (await Notification.requestPermission() !== 'granted') {
                    this.state = Notification.permission === 'denied' ? 'denied' : 'off';
                    return;
                }
                const { key } = await (await fetch('/pantry/push/key')).json();
                const keyBytes = pantryKeyBytes(key);
                const registration = await navigator.serviceWorker.ready;
                let subscription = await registration.pushManager.getSubscription();
                if (subscription && !pantrySameKey(subscription, keyBytes)) {
                    await subscription.unsubscribe();
                    subscription = null;
                }
                if (!subscription) {
                    subscription = await pantryWithin(registration.pushManager.subscribe({
                        userVisibleOnly: true,
                        applicationServerKey: keyBytes
                    }), this.timeoutMs);
                }
                await this.post('/pantry/push/subscribe', subscription.toJSON());
                this.state = 'on';
            } catch (e) {
                console.warn('[Pantry] push subscribe failed: ' + e);
                this.state = 'off';
                this.message = t('pantry.push_error');
            }
        },

        async disable() {
            this.state = 'busy';
            try {
                const registration = await navigator.serviceWorker.ready;
                const subscription = await registration.pushManager.getSubscription();
                if (subscription) {
                    await this.post('/pantry/push/unsubscribe', { endpoint: subscription.endpoint });
                    await subscription.unsubscribe();
                }
            } catch (e) {
                console.warn('[Pantry] push unsubscribe failed: ' + e);
            }
            this.state = 'off';
            this.message = '';
        },

        async test() {
            this.message = '';
            try {
                const { sent } = await this.post('/pantry/push/test');
                this.message = t('pantry.push_sent', { count: sent });
            } catch (e) {
                this.message = t('pantry.push_error');
            }
        }
    };
}

if (typeof module !== 'undefined') module.exports = { pantryKeyBytes, pantryPush, pantrySameKey, pantryWithin };
