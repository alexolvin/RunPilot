// Новый API-шлюз (паттерн W6 new-session/add-server): имя → POST
// /api/v1/api-clients. Ключ показывается один раз (в диалоге, с копированием);
// список на экране «API шлюзы» переснимается по actions.bumpApiRev.
import { html } from '../html.js';
import { useState } from 'preact/hooks';
import { actions } from '../store.js';
import { post } from '../api.js';
import { T } from '../i18n/index.js';
import { W6 } from '../constants.js';
import { Dialog } from './dialog.js';
import { Button } from './button.js';

export function NewApiClientDialog() {
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [newKey, setNewKey] = useState('');
  const [keyCopied, setKeyCopied] = useState(false);

  const close = () => actions.closeDialog();

  const create = () => {
    if (!name.trim() || busy) return;
    setBusy(true); setErr('');
    post('/api/v1/api-clients', { name: name.trim() }).then((r) => {
      if (r.ok && r.data) {
        setNewKey(r.data.key || '');
        actions.addToast({ kind: 'success', text: T.queue.apiCreated });
        actions.bumpApiRev();
      } else {
        setErr((r.data && r.data.detail) || ('HTTP ' + r.status));
      }
    }).catch(() => setErr('network'))
      .finally(() => setBusy(false));
  };

  const copyKey = async () => {
    try {
      await navigator.clipboard.writeText(newKey);
      setKeyCopied(true);
      setTimeout(() => setKeyCopied(false), W6.copyFlashMs);
    } catch { /* clipboard недоступен (не-secure context) */ }
  };

  // После создания ключ показывается один раз — диалог переключается на ключ.
  if (newKey) {
    return html`<${Dialog} title=${T.apiPoints.dialogTitle} onClose=${close}
      footer=${html`<${Button} variant="primary" label=${T.apiPoints.done} onClick=${close} />`}>
      <p class="dialog-note">${T.apiPoints.keyOnce}</p>
      <div class="api-key">
        <code class="mono">${newKey}</code>
        <${Button} variant="text" label=${keyCopied ? T.apiSession.copied : T.apiSession.copy}
          onClick=${copyKey} />
      </div>
    </${Dialog}>`;
  }

  return html`<${Dialog} title=${T.apiPoints.dialogTitle} onClose=${close}
    footer=${html`
      <${Button} variant="secondary" label=${T.dialog.cancel} onClick=${close} />
      <${Button} variant="primary" label=${T.queue.apiCreate} loading=${busy}
        disabled=${!name.trim()} onClick=${create} />`}>
    <div class="field">
      <label>${T.queue.apiName}</label>
      <input value=${name} placeholder=${T.apiPoints.namePh}
        onInput=${(e) => setName(e.target.value)}
        onKeyDown=${(e) => { if (e.key === 'Enter') create(); }} />
    </div>
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
  </${Dialog}>`;
}